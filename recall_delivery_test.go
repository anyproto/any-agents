package main

import (
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/anyproto/any-agents/internal/pureengine"
)

func testRecallViews() (*Space, pureengine.DerivedState) {
	sp := &Space{Id: "workspace", Kind: kindPrivate}
	decision := pureengine.VersionRef{SpaceID: sp.Id, ObjectID: "guard", Version: "approved-v1"}
	learning := pureengine.VersionRef{SpaceID: sp.Id, ObjectID: "diagnosis", Version: "seen-v2"}
	return sp, pureengine.DerivedState{
		Decisions: map[pureengine.ObjectRef]pureengine.DecisionView{
			decision.ObjectRef(): {
				Ref: decision, AcceptedVersion: decision.Version, DerivedStatus: pureengine.StatusAccepted,
				Applicability: pureengine.ApplicabilityCurrent, Title: "Remote update guard",
				Body: "Context\nOnly when the root has focus.\nDecision\nUse $skipDOMSelectionUnlessRootHasFocus.",
			},
		},
		Learnings: map[pureengine.ObjectRef]pureengine.LearningView{
			learning.ObjectRef(): {
				Ref: learning, Applicability: pureengine.ApplicabilityCurrent,
				Title: "Dirty nodes in the editor", Body: "Reconciliation calls setBaseAndExtent.",
			},
		},
	}
}

func TestPromptUsesProjectedRevision(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	sp, cold := testRecallViews()
	if err := saveCachedSlim("verified", cold); err != nil {
		t.Fatal(err)
	}
	warm, ok := loadCachedSlim("verified")
	if !ok {
		t.Fatal("warm projection missing")
	}
	for _, oid := range []string{"guard", "diagnosis"} {
		key := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: oid}
		wantRef, wantBody := cold.Decisions[key].Ref, cold.Decisions[key].Body
		if oid == "diagnosis" {
			wantRef, wantBody = cold.Learnings[key].Ref, cold.Learnings[key].Body
		}
		for _, d := range []*pureengine.DerivedState{&cold, &warm} {
			for _, dataset := range []string{"prop", "editor_blocks"} {
				// Neither a search chunk nor a later unversioned read is evidence.
				h := SearchHit{ObjectId: oid, Dataset: dataset, Data: "Decision: Replace the rule with revision B."}
				got, ok := promptPassageForHit(sp, h, d, "Which helper?", promptPassageBudget)
				if !ok || got.shown.Ref != wantRef || got.text != wantBody {
					t.Fatalf("%s %s: got %+v, want %s and %q", oid, dataset, got, wantRef, wantBody)
				}
			}
			hit, version, ok := projectedSearchHit(d, key, "Which helper?")
			if !ok || version != wantRef.Version || hit.Ref != wantRef.String() || hit.Snippet != oneLine(wantBody) {
				t.Fatalf("manual and automatic recall disagree: %+v", hit)
			}
		}
	}
}

func TestPromptRejectsUnusablePassage(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	sp, d := testRecallViews()
	h := SearchHit{ObjectId: "guard", Dataset: "editor_blocks", Data: "Never display unverified search text."}
	key := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: h.ObjectId}
	original := d.Decisions[key]
	for _, mutate := range []func(*pureengine.DecisionView){
		func(v *pureengine.DecisionView) { v.Ref.Version = "v2" },
		func(v *pureengine.DecisionView) { v.Ref.SpaceID = "elsewhere" },
		func(v *pureengine.DecisionView) { v.Ref.Version = "" },
		func(v *pureengine.DecisionView) { v.Applicability = pureengine.ApplicabilityUnknown },
		func(v *pureengine.DecisionView) { v.AccessDenied = true },
		func(v *pureengine.DecisionView) { v.AuthorExcluded = true },
		func(v *pureengine.DecisionView) { v.DerivedStatus = pureengine.StatusProposed },
		func(v *pureengine.DecisionView) { v.Body = "" },
	} {
		dv := original
		mutate(&dv)
		d.Decisions[key] = dv
		if got, ok := promptPassageForHit(sp, h, &d, "Which helper?", promptPassageBudget); ok || got != (promptPassage{}) {
			t.Fatalf("unusable passage escaped: %+v", got)
		}
	}
	dv := original
	dv.AccessDenied = true
	d.Decisions[key] = dv
	lkey := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: "diagnosis"}
	lv := d.Learnings[lkey]
	lv.Stale = true
	d.Learnings[lkey] = lv
	if err := saveCachedSlim("blocked", d); err != nil {
		t.Fatal(err)
	}
	warm, ok := loadCachedSlim("blocked")
	if !ok || warm.Decisions[key].Body != "" || warm.Learnings[lkey].Body != "" {
		t.Fatal("ineligible bodies retained in prompt cache")
	}
}

func TestLongRuleUsesOnlyRemainingPromptBudget(t *testing.T) {
	sp, d := testRecallViews()
	key := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: "guard"}
	dv := d.Decisions[key]
	dv.Body = "Scope: Only in production for " + strings.Repeat("ø", 520) + ".\nDecision: Require a second reviewer."
	d.Decisions[key] = dv
	h := SearchHit{ObjectId: key.ObjectID, Dataset: "prop"}
	if got, ok := promptPassageForHit(sp, h, &d, "Reviewers?", promptPassageBudget); !ok || got.text != pureengine.RecallReadNotice || got.shown.Ref != dv.Ref {
		t.Fatalf("instruction escaped without the full scope, or the rule went unnamed: %+v", got)
	}
	if got, ok := promptPassageForHit(sp, h, &d, "Reviewers?", 600); !ok || got.text != dv.Body {
		t.Fatalf("unused prompt space should preserve the full rule: %+v", got)
	}
}

func TestChangedPromptCanRecallLowerRankedDetail(t *testing.T) {
	sp, d := testRecallViews()
	const question = "Which helper should I use to protect selection during synchronization?"
	// The seen Learning still ranks first. The Decision is inside the
	// ranker's relevance window but outside the 0.02 repeat cutoff.
	rows := []SearchHit{
		{ObjectId: "diagnosis", Scope: "basic", Dataset: "prop", RecordId: "name", Score: .91},
		{ObjectId: "guard", Scope: "basic", Dataset: "prop", RecordId: "name", Score: .84},
	}
	vec := &SearchResult{Mode: searchModeVector, VectorStatus: "used", Hits: rows}
	pick := func(seen map[string]bool) []SearchHit {
		return recallPickVerifiedWithVector(nil, sp, "", "", "", question, false, rows, .90, seen, 3, &d, nil, vec)
	}
	both := pick(nil)
	if len(both) != 2 || both[0].ObjectId != "diagnosis" || both[0].Score-both[1].Score <= .02 {
		t.Fatalf("fixture requires both candidates and a clear leader, got %+v", both)
	}
	for _, marker := range []string{"obj:workspace/diagnosis@seen-v1", "obj:other/diagnosis@seen-v2"} {
		if got := pick(map[string]bool{marker: true}); len(got) != 2 {
			t.Fatalf("mismatched marker %q suppressed a current result: %+v", marker, got)
		}
	}
	for _, previous := range []string{
		"Why is reconciliation stealing focus on dirty nodes?",
		"Why does setBaseAndExtent fire during a remote edit?",
		"What moves the caret when a network update arrives?",
		"How can I reproduce focus jumping in the editor?",
	} {
		seen := map[string]bool{"obj:workspace/diagnosis@seen-v2": true, recallPromptKey(sp.Id, previous): true}
		got := pick(seen)
		if len(got) != 1 || got[0].ObjectId != "guard" {
			t.Fatalf("follow-up after %q lost the unseen detail: %+v", previous, got)
		}
		seen[recallPromptKey(sp.Id, " "+question+"\n")] = true
		if got := pick(seen); len(got) != 0 {
			t.Fatalf("repeated question revealed weaker results: %+v", got)
		}
	}
	prefix := strings.Repeat("Long context. ", 50)
	if recallPromptKey(sp.Id, prefix+"A") == recallPromptKey(sp.Id, prefix+"B") {
		t.Fatal("changed tail counted as a repeat")
	}
}

func TestFusionRequiresBothSearchModes(t *testing.T) {
	vec := &SearchResult{Mode: searchModeVector, VectorStatus: "used"}
	fts := &SearchResult{Mode: searchModeFTS}
	hybrid := &SearchResult{Mode: searchModeHybrid, VectorStatus: "used", ScoreScale: scoreScaleUnit}
	for _, pair := range [][2]*SearchResult{
		{nil, fts}, {vec, nil}, {nil, nil}, {vec, vec}, {fts, fts},
		{hybrid, nil}, {vec, hybrid}, {hybrid, fts},
		{{Mode: searchModeVector, VectorStatus: "unavailable"}, fts},
		{hybrid, {Mode: searchModeHybrid, VectorStatus: "used"}},
	} {
		if got := fuseVectorAndFTS(pair[0], pair[1]); got != nil {
			t.Fatalf("partial search passed the gate: %+v", got)
		}
	}
	for _, pair := range [][2]*SearchResult{{vec, fts}, {hybrid, hybrid}} {
		if _, ok := ragFloor(fuseVectorAndFTS(pair[0], pair[1])); !ok {
			t.Fatal("empty successful replies should pass the transport gate")
		}
	}
}

func TestFusionDeterministicTies(t *testing.T) {
	want := []SearchHit{
		{ObjectId: "a", Dataset: "editor_blocks", RecordId: "x", Score: 1},
		{ObjectId: "a", Dataset: "editor_blocks", RecordId: "y", Score: 1},
		{ObjectId: "a", Dataset: "prop", RecordId: "x", Score: 1},
		{ObjectId: "z", Dataset: "editor_blocks", RecordId: "x", Score: 1},
	}
	for i := 1; i < len(want); i++ {
		for range 50 {
			vec := &SearchResult{Mode: searchModeVector, VectorStatus: "used", Hits: want[i : i+1]}
			fts := &SearchResult{Mode: searchModeFTS, Hits: want[i-1 : i]}
			got := fuseVectorAndFTS(vec, fts)
			if !reflect.DeepEqual(got.Hits, want[i-1:i+1]) {
				t.Fatalf("tied first-place results changed order: %+v", got.Hits)
			}
		}
	}
}

func TestPromptLeadKeepsVerifiedSummaryAndScope(t *testing.T) {
	sp, d := testRecallViews()
	key := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: "guard"}
	h := SearchHit{ObjectId: key.ObjectID, Dataset: "prop"}
	v := d.Decisions[key]
	v.Summary = "Recheck access for each new reviewer. Never reuse an earlier grant."
	v.Body = "Scope: Only in a private workspace.\nDecision: Require a new review.\nContext: " + strings.Repeat("ø", 520)
	d.Decisions[key] = v
	got, ok := promptPassageForHit(sp, h, &d, "Who can see it?", promptBodyBudget)
	if !ok || got.text != v.Summary+"\n"+v.Body || got.shown.Ref != v.Ref {
		t.Fatalf("complete leading rule should fit alongside another record: %+v", got)
	}
}

func TestPromptLongLeadKeepsSummaryBeforeSecondaryMatches(t *testing.T) {
	sp, d := testRecallViews()
	key := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: "diagnosis"}
	l := d.Learnings[key]
	l.Summary = "The service returns 410 on reuse of a cancelled upload ticket."
	l.Body = "Upload diagnostics: " + strings.Repeat("ø", 430) + ". " + strings.Repeat("Incidental notes. ", 70)
	d.Learnings[key] = l
	const q = "What happens when an upload ticket is cancelled?"
	if strings.Contains(pureengine.SelectRecallSnippet(l.Summary, l.Body, q, "learning", promptPassageBudget), l.Summary) {
		t.Fatal("fixture should require more than the normal allowance")
	}
	h := SearchHit{ObjectId: key.ObjectID, Dataset: "editor_blocks", Data: "unverified replacement"}
	got, ok := promptPassageForHit(sp, h, &d, q, promptBodyBudget)
	if !ok || !strings.HasPrefix(got.text, pureengine.RecallReadNotice+"\n"+l.Summary) ||
		!strings.Contains(got.text, "Upload diagnostics") || strings.Contains(got.text, h.Data) ||
		utf8.RuneCountInString(got.text) > promptBodyBudget-promptPassageBudget {
		t.Fatalf("missing verified summary or excessive preview: %q", got.text)
	}
}

func TestPromptSecondaryEvidence(t *testing.T) {
	idx := &pureengine.RecallCorpusIndex{Docs: map[string]*pureengine.RecallDoc{
		"lead":   {Words: []string{"menu"}},
		"detail": {Words: []string{"anchor", "menu"}},
		"other":  {Words: []string{"menu", "store"}},
	}}
	check := func(score float64, a, b bool, next string) bool {
		kind := map[bool]string{true: "decision", false: "learning"}
		idx.Docs["lead"].Kind, idx.Docs[next].Kind = kind[a], kind[b]
		return supportsPrompt(idx, "Which menu anchor?", SearchHit{ObjectId: "lead", Score: .91}, SearchHit{ObjectId: next, Score: score})
	}
	if !check(.89, true, true, "other") || !check(.8, false, true, "other") || !check(.8, true, false, "detail") {
		t.Fatal("lost close or complementary evidence")
	}
	if check(.88, true, true, "other") || check(.8, true, true, "other") || check(.8, false, false, "other") || check(.8, true, false, "other") {
		t.Fatal("kept a weak or tangential secondary match")
	}
}

func TestPromptLongSectionKeepsSummary(t *testing.T) {
	sp, d := testRecallViews()
	key := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: "guard"}
	v := d.Decisions[key]
	v.Summary = "Use an isolated test account for checkout previews."
	for _, duplicate := range []string{"", v.Summary} {
		v.Body = "Decision: " + strings.Repeat("x", 540) + ".\nContext: " + strings.Repeat("a", 600) + " " + duplicate
		d.Decisions[key] = v
		h := SearchHit{ObjectId: key.ObjectID, Dataset: "prop"}
		got, ok := promptPassageForHit(sp, h, &d, "Checkout previews?", promptBodyBudget)
		if !ok || strings.Count(got.text, v.Summary) != 1 || !strings.Contains(got.text, "Decision:") {
			t.Fatalf("dropped summary or decision: %q", got.text)
		}
	}
}

func TestFusionRequiresCompleteIndependentChunks(t *testing.T) {
	a := SearchHit{ObjectId: "item", Dataset: "editor_blocks", RecordId: "one"}
	b := a
	b.RecordId = "two"
	vec := &SearchResult{Mode: searchModeVector, VectorStatus: "used", Hits: []SearchHit{a, a}}
	fts := &SearchResult{Mode: searchModeFTS, Hits: []SearchHit{b, b}}
	for _, h := range fuseVectorAndFTS(vec, fts).Hits {
		if h.bothLegs {
			t.Fatal("same object or repeated leg mistaken for independent support")
		}
	}
	fts.Hits = []SearchHit{a}
	if !fuseVectorAndFTS(vec, fts).Hits[0].bothLegs {
		t.Fatal("lost corroborated chunk")
	}
	for _, leg := range []*SearchResult{vec, fts} {
		leg.Truncated = true
		if fuseVectorAndFTS(vec, fts) != nil {
			t.Fatal("used incomplete result")
		}
		leg.Truncated = false
	}
}

func TestPromptLeadCanRecoverVerifiedSummary(t *testing.T) {
	sp, d := testRecallViews()
	key := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: "diagnosis"}
	l := d.Learnings[key]
	l.Summary = "Expired token renewal returns an authentication error."
	l.Body = "Token renewal: " + strings.Repeat("ø", 920) + ". " + strings.Repeat("Incidental notes. ", 70)
	d.Learnings[key] = l
	const q = "How does token renewal work?"
	preview := pureengine.SelectRecallSnippet(l.Summary, l.Body, q, "learning", promptBodyBudget-promptPassageBudget)
	if strings.Contains(preview, l.Summary) || preview == pureengine.RecallReadNotice {
		t.Fatal("fixture should first omit only the summary")
	}
	got, ok := promptPassageForHit(sp, SearchHit{ObjectId: key.ObjectID, Dataset: "prop"}, &d, q, promptBodyBudget)
	if !ok || !strings.Contains(got.text, l.Summary) || utf8.RuneCountInString(got.text) > promptBodyBudget {
		t.Fatal("failed to restore a verified summary inside the total budget")
	}
}

func TestPromptOverflowIsLocalToQuestionAndRevision(t *testing.T) {
	sp, d := testRecallViews()
	key := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: "diagnosis"}
	l := d.Learnings[key]
	h := SearchHit{ObjectId: key.ObjectID, Dataset: "prop"}
	seen := map[string]bool{recallPromptKey(l.Ref.String(), "Token renewal"): true}
	if !heldForPrompt(seen, &d, sp.Id, h, "Token renewal") || heldForPrompt(seen, &d, sp.Id, h, "Token renewal errors") {
		t.Fatal("overflow should only affect the same prompt")
	}
	l.Ref.Version = "new"
	d.Learnings[key] = l
	if heldForPrompt(seen, &d, sp.Id, h, "Token renewal") {
		t.Fatal("overflow suppressed revised evidence")
	}
}

func TestPromptNamesRecordWithoutUsablePassage(t *testing.T) {
	sp, d := testRecallViews()
	key := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: "guard"}
	v := d.Decisions[key]
	v.Body = "Only when " + strings.Repeat("x", 510)
	d.Decisions[key] = v
	h := SearchHit{ObjectId: key.ObjectID, Dataset: "editor_blocks", Data: "Never display unverified search text."}
	got, ok := promptPassageForHit(sp, h, &d, "Which helper?", promptPassageBudget)
	want := promptPassage{
		label: `approved decision "Remote update guard" ` + globalLink(sp.Id, key.ObjectID),
		text:  pureengine.RecallReadNotice,
		shown: pureengine.ShownItem{Ref: v.Ref, Kind: "decision"},
	}
	if !ok || got != want {
		t.Fatalf("a verified rule without a complete passage should be named and nothing else: %+v", got)
	}
	if got, ok := promptPassageForHit(sp, h, &d, "Which helper?", 0); !ok || got != want {
		t.Fatalf("a pointer is free, so a spent budget must not hide the record: %+v", got)
	}
}

type rankedRecord struct {
	id, kind string
	score    float64
	body     string
}

// promptCandidates returns verified records as the ranker accepts them,
// best first, in one space with separate vector and full-text evidence.
func promptCandidates(rows ...rankedRecord) (*pureengine.DerivedState, map[string]*pureengine.RecallCorpusIndex, []promptHit) {
	sp := &Space{Id: "workspace", Kind: kindPrivate}
	d := &pureengine.DerivedState{
		Decisions: map[pureengine.ObjectRef]pureengine.DecisionView{},
		Learnings: map[pureengine.ObjectRef]pureengine.LearningView{},
	}
	docs := map[string]*pureengine.RecallDoc{}
	var picked []promptHit
	for _, r := range rows {
		ref := pureengine.VersionRef{SpaceID: sp.Id, ObjectID: r.id, Version: "v1"}
		if r.kind == "decision" {
			d.Decisions[ref.ObjectRef()] = pureengine.DecisionView{
				Ref: ref, AcceptedVersion: ref.Version, DerivedStatus: pureengine.StatusAccepted,
				Applicability: pureengine.ApplicabilityCurrent, Title: r.id, Body: r.body,
			}
		} else {
			d.Learnings[ref.ObjectRef()] = pureengine.LearningView{
				Ref: ref, Applicability: pureengine.ApplicabilityCurrent, Title: r.id, Body: r.body,
			}
		}
		docs[r.id] = &pureengine.RecallDoc{Kind: r.kind}
		picked = append(picked, promptHit{sp: sp, h: SearchHit{ObjectId: r.id, Dataset: "prop", Score: r.score}, evidence: true})
	}
	return d, map[string]*pureengine.RecallCorpusIndex{sp.Id: {Docs: docs}}, picked
}

func deliveredIDs(got []promptDelivery) string {
	var ids []string
	for _, p := range got {
		ids = append(ids, p.h.ObjectId)
	}
	return strings.Join(ids, " ")
}

func TestPromptRunnerUpUsesFreeBudget(t *testing.T) {
	const q = "Which worker queues imports?"
	// No runner-up is close enough to support the lead. They still fill
	// the free slots in rank order, and the slot limit holds.
	d, idx, picked := promptCandidates(
		rankedRecord{"lead", "decision", .96, "Queue every import on the staging worker."},
		rankedRecord{"runner-up", "decision", .90, "Retry a failed import once after ten minutes."},
		rankedRecord{"third", "learning", .84, "Imports fail when the worker has no disk space."},
		rankedRecord{"fourth", "learning", .83, "The staging worker restarts every night."},
	)
	for _, next := range picked[1:] {
		if supportsPrompt(idx["workspace"], q, picked[0].h, next.h) {
			t.Fatalf("fixture requires %q outside the support margin", next.h.ObjectId)
		}
	}
	got, leads := promptPassagesFor(picked, d, idx, nil, q)
	if deliveredIDs(got) != "lead runner-up third" || leads[picked[0].group()].ObjectId != "lead" {
		t.Fatalf("accepted records lost with slots and budget free: %q", deliveredIDs(got))
	}
	// A candidate held back for this prompt earlier stays out.
	runnerUp := pureengine.VersionRef{SpaceID: "workspace", ObjectID: "runner-up", Version: "v1"}
	held := map[string]bool{recallPromptKey(runnerUp.String(), q): true}
	if got, _ := promptPassagesFor(picked, d, idx, held, q); deliveredIDs(got) != "lead third fourth" {
		t.Fatalf("held runner-up delivered or its slot wasted: %q", deliveredIDs(got))
	}
}

func TestPromptSupportingRecordGoesFirst(t *testing.T) {
	sentence := func(start string, n int) string { return start + " " + strings.Repeat("ø", n) + "." }
	// The Learning is close enough to support the lead. The nearer rule of
	// the same kind is not, and only one of the two bodies fits.
	d, idx, picked := promptCandidates(
		rankedRecord{"lead", "decision", .96, sentence("Queue imports", 880)},
		rankedRecord{"rule", "decision", .92, sentence("Retry imports", 430)},
		rankedRecord{"finding", "learning", .915, sentence("Imports stall", 430)},
	)
	got, _ := promptPassagesFor(picked, d, idx, nil, "Why do imports stall?")
	if deliveredIDs(got) != "lead finding rule" || got[1].text != sentence("Imports stall", 430) || got[2].text != pureengine.RecallReadNotice {
		t.Fatalf("supporting record should keep its place and the other be named: %q", deliveredIDs(got))
	}
}

func TestPromptPointerLeavesLeadAllowance(t *testing.T) {
	var steps []string
	for _, verb := range strings.Fields("Download Verify Unpack Convert Index Publish Announce Archive") {
		steps = append(steps, verb+" the batch "+strings.Repeat("ø", 85)+".")
	}
	body := strings.Join(steps, " ")
	const q = "How does the import run?"
	if preview := pureengine.SelectRecallSnippet("", body, q, "learning", promptPassageBudget); preview == body || preview == pureengine.RecallReadNotice {
		t.Fatal("fixture should be abbreviated in a normal passage")
	}
	// The best match cannot be shown in the whole budget. It is named,
	// and the next record is still the leading passage.
	d, idx, picked := promptCandidates(
		rankedRecord{"unshowable", "decision", .96, "Only when " + strings.Repeat("x", promptBodyBudget)},
		rankedRecord{"next", "learning", .95, body},
	)
	got, leads := promptPassagesFor(picked, d, idx, nil, q)
	if deliveredIDs(got) != "unshowable next" || got[0].text != pureengine.RecallReadNotice || got[1].text != body || leads[picked[0].group()].ObjectId != "unshowable" {
		t.Fatalf("pointer consumed the leading allowance: %+v", got)
	}
}

func TestPromptQuestionsBounded(t *testing.T) {
	const a = "Which worker handles our staging imports?"
	const b = "When do we retry a failed staging import?"
	for _, tc := range []struct {
		in   string
		want []string
	}{
		{a + "\n" + b, []string{a, b}},
		{"- " + b + "\r\n\n2) " + a + "\n* " + b, []string{b, a}},
		{a + " Separately, " + b, []string{a, b}}, {a + " " + b, nil}, {a + "\nAnd then?", nil}, {"A stack trace follows\n" + a, nil},
		{a + "\n!" + b, nil}, {a + "\n" + b + "\nWho reviews the staging report?\nHow many workers are available?", nil},
	} {
		want := tc.want
		if want == nil {
			want = []string{tc.in}
		}
		if got := promptQuestions(tc.in); !reflect.DeepEqual(got, want) {
			t.Fatalf("split %q into %q, want %q", tc.in, got, want)
		}
	}
}

func TestPromptIndependentQuestionsShareOneBudget(t *testing.T) {
	const a = "Which worker handles our staging imports?"
	const b = "When do we retry a failed staging import?"
	// The first complete rule is too long for half the budget. Its condition
	// must survive even when the other rule has optional background.
	long := "Only when " + strings.Repeat("ø", 820) + "."
	short := "Decision: Retry once after a timeout."
	for _, order := range [][]string{{a, b}, {b, a}} {
		d, idx, hits := promptCandidates(
			rankedRecord{"queue", "decision", 1.08, long},
			rankedRecord{"other", "decision", .97, "Irrelevant background."},
			rankedRecord{"retry", "decision", .77, short + "\nBackground: " + strings.Repeat("Details. ", 110)},
		)
		hits[0].question = a
		hits[1].question = a
		hits[2].question = b
		got, _ := promptPassagesFor(prioritizeQuestions(hits, order, d, idx), d, idx, nil, strings.Join(order, "\n"))
		// The runner-up only gets the slot and the room both answers leave.
		if len(got) != 3 || got[0].question != order[0] || got[1].question != order[1] || got[2].h.ObjectId != "other" {
			t.Fatalf("lost an independent answer: %s", deliveredIDs(got))
		}
		text := got[0].text + got[1].text + got[2].text
		if !strings.Contains(text, long) || !strings.Contains(text, short) || !strings.Contains(text, pureengine.RecallReadNotice) || utf8.RuneCountInString(text) > promptBodyBudget {
			t.Fatalf("unsafe or excessive passage: %d runes", utf8.RuneCountInString(text))
		}
	}
}

func TestPromptPointerExposureAndRead(t *testing.T) {
	sp, d := testRecallViews()
	h := SearchHit{ObjectId: "guard", Dataset: "prop"}
	const first = "What is the focus rule?"
	const next = "Which helper protects titles from a remote update?"
	item, ok := promptPassageForHit(sp, h, &d, first, len(pureengine.RecallReadNotice))
	if !ok || item.text != pureengine.RecallReadNotice {
		t.Fatal("expected a pointer")
	}
	ref := item.shown.Ref
	seen := map[string]bool{}
	conv := &StoredConversation{}
	item.remember(seen, conv, first)
	item.remember(seen, conv, first)
	restoreSeen(seen, conv)
	if seen["obj:"+ref.String()] || len(conv.Seen) != 0 || len(conv.Shown) != 1 || !heldForPrompt(seen, &d, sp.Id, h, first) || heldForPrompt(seen, &d, sp.Id, h, next) {
		t.Fatal("a pointer must be tracked for withdrawal, suppressed only on an identical prompt")
	}
	if conv.trackExposure(item.shown, false) {
		t.Fatal("partial reads must not promote a pointer")
	}
	if !conv.trackExposure(item.shown, true) {
		t.Fatal("a full read must count as delivery")
	}
	restoreSeen(seen, conv)
	if !seen["obj:"+ref.String()] || len(conv.Shown) != 1 || len(conv.Seen) != 1 {
		t.Fatal("a full read should suppress a repeated passage without duplicating withdrawal state")
	}
	revised := ref
	revised.Version = "new"
	if seen["obj:"+revised.String()] {
		t.Fatal("a different revision was suppressed")
	}
}

func TestPromptSameKindComplement(t *testing.T) {
	idx := &pureengine.RecallCorpusIndex{Docs: map[string]*pureengine.RecallDoc{
		"queue": {Kind: "learning", Words: []string{"import", "queue"}},
		"retry": {Kind: "learning", Words: []string{"fail", "import", "job", "retry"}},
		"other": {Kind: "learning", Words: []string{"import", "monitor"}},
	}}
	q := "Where do we queue imports, and when do we retry failed jobs?"
	lead := SearchHit{ObjectId: "queue", Score: .96}
	if !supportsPrompt(idx, q, lead, SearchHit{ObjectId: "retry", Score: .89}) || supportsPrompt(idx, q, lead, SearchHit{ObjectId: "other", Score: .89}) {
		t.Fatal("a second operation must add evidence to the same topic")
	}
}

func TestPromptOverlappingLeads(t *testing.T) {
	const a = "Which worker queues imports?"
	const b = "How should the worker retry imports?"
	d, idx, hits := promptCandidates(
		rankedRecord{"queue", "decision", .96, "Queue imports on the staging worker."},
		rankedRecord{"batch", "decision", .95, "Batches contain ten rows."},
		rankedRecord{"limits", "decision", .94, "Process one file at a time."},
		rankedRecord{"retry", "decision", .88, "Retry only on timeout."},
	)
	for i := range hits {
		hits[i].question = a
	}
	shared := hits[0]
	shared.question = b
	shared.h.Score = .89
	hits[3].question = b
	picked := prioritizeQuestions([]promptHit{hits[0], hits[1], hits[2], shared, hits[3]}, []string{a, b}, d, idx)
	got, _ := promptPassagesFor(picked, d, idx, nil, a+"\n"+b)
	if deliveredIDs(got) != "queue retry batch" || got[1].question != b || !got[1].primary {
		t.Fatalf("shared lead crowded out a distinct answer: %q", deliveredIDs(got))
	}
}

func TestPromptCompanionAndSecondaryPointer(t *testing.T) {
	const a = "Calculate parcel postage. Include insurance for fragile items."
	const b = "Which worker schedules pickup?"
	d, idx, hits := promptCandidates(
		rankedRecord{"postage", "decision", .96, "Postage is two credits."},
		rankedRecord{"insurance", "learning", .735, "Add one credit for fragile items."},
		rankedRecord{"worker", "decision", .92, "Pickup uses the regional worker."},
		rankedRecord{"extra", "decision", .95, "Only when " + strings.Repeat("x", promptBodyBudget)},
	)
	hits[0].h.companion = hits[1].h.ObjectId
	got, _ := promptPassagesFor(hits[:2], d, idx, nil, a)
	if deliveredIDs(got) != "postage insurance" {
		t.Fatalf("lost verified companion: %s", deliveredIDs(got))
	}
	hits[0].question, hits[2].question, hits[3].question = a, b, a
	got, _ = promptPassagesFor(prioritizeQuestions([]promptHit{hits[0], hits[2], hits[3]}, []string{a, b}, d, idx), d, idx, nil, a+"\n"+b)
	if deliveredIDs(got) != "postage worker" {
		t.Fatalf("redundant pointer: %s", deliveredIDs(got))
	}
}

func TestPromptNearTieNeedsNoSharedAcronym(t *testing.T) {
	const q = "Why does the import worker drop HTTP connections?"
	d, idx, picked := promptCandidates(
		rankedRecord{"protocol", "learning", .960, "HTTP connections close after a minute."},
		rankedRecord{"cause", "learning", .955, "The import worker restarts when its lease expires."},
		rankedRecord{"rule", "decision", .900, "Keep one import worker per region."},
	)
	idx["workspace"].Docs["protocol"].Title = "HTTP connections close after a minute"
	idx["workspace"].Docs["cause"].Title = "Import worker restarts on lease expiry"
	if !supportsPrompt(idx["workspace"], q, picked[0].h, picked[1].h) {
		t.Fatal("a near tie supports the lead whether or not it repeats an acronym")
	}
	if got, _ := promptPassagesFor(picked, d, idx, nil, q); deliveredIDs(got) != "protocol cause rule" {
		t.Fatalf("near tie lost its place: %q", deliveredIDs(got))
	}
}

func TestPromptNamesBetterMatchWithoutRoom(t *testing.T) {
	const a = "Which worker schedules pickup?"
	const b = "Why do imports stall?"
	// Decisions are listed first, so the best match for the second question
	// is not its lead. It cannot be shown, but it must still be named.
	d, idx, hits := promptCandidates(
		rankedRecord{"pickup", "decision", 1.10, "Pickup uses the regional worker."},
		rankedRecord{"rule", "decision", .94, "Queue every import."},
		rankedRecord{"cause", "learning", .96, "Only when " + strings.Repeat("x", promptBodyBudget)},
	)
	hits[0].question, hits[1].question, hits[2].question = a, b, b
	deliver := func() []promptDelivery {
		got, _ := promptPassagesFor(prioritizeQuestions(hits, []string{a, b}, d, idx), d, idx, nil, a+"\n"+b)
		return got
	}
	if got := deliver(); deliveredIDs(got) != "pickup rule cause" || got[2].text != pureengine.RecallReadNotice {
		t.Fatalf("best match for the second question went unnamed: %q", deliveredIDs(got))
	}
	hits[2].h.Score = .93
	if got := deliver(); deliveredIDs(got) != "pickup rule" {
		t.Fatalf("weaker match added a bare pointer: %q", deliveredIDs(got))
	}
	// The same when the two leads leave no room even for the notice.
	long := func(n int) string { return "Only when " + strings.Repeat("ø", n) + "." }
	d, idx, hits = promptCandidates(
		rankedRecord{"pickup", "decision", 1.10, long(735)},
		rankedRecord{"rule", "decision", .94, long(735)},
		rankedRecord{"cause", "learning", .96, long(100)},
	)
	hits[0].question, hits[1].question, hits[2].question = a, b, b
	if got := deliver(); deliveredIDs(got) != "pickup rule cause" || got[0].text != long(735) || got[1].text != long(735) || got[2].text != pureengine.RecallReadNotice {
		t.Fatalf("spent budget hid the best match: %q", deliveredIDs(got))
	}
}
