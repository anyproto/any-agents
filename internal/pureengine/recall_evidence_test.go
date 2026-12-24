package pureengine

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
)

// evidenceCorpus is large enough that a prompt word no record has counts as specific
// (IDF >= 5.6): the condition under which the lexical gates reject a paraphrased question.
func evidenceCorpus(t *testing.T) (*RecallCorpusIndex, RecallRankOptions) {
	t.Helper()
	derived := DerivedState{
		Decisions: map[ObjectRef]DecisionView{},
		Learnings: map[ObjectRef]LearningView{},
	}
	for i := 0; i < 160; i++ {
		oid := fmt.Sprintf("filler-%03d", i)
		derived.Learnings[ObjectRef{SpaceID: "sp1", ObjectID: oid}] = LearningView{
			Ref:           VersionRef{SpaceID: "sp1", ObjectID: oid, Version: "v1"},
			Title:         fmt.Sprintf("Filler note qq%d about module%d", i, i),
			Summary:       fmt.Sprintf("Unrelated remark zz%d on subsystem%d.", i, i),
			Repo:          "anyproto/any-ui",
			Applicability: ApplicabilityCurrent,
		}
	}
	dec := func(oid, title, summary string) {
		derived.Decisions[ObjectRef{SpaceID: "sp1", ObjectID: oid}] = DecisionView{
			Ref:           VersionRef{SpaceID: "sp1", ObjectID: oid, Version: "v1"},
			Title:         title,
			Summary:       summary,
			Subject:       SubjectSpec{CanonicalRepoID: "anyproto/any-ui"},
			Applicability: ApplicabilityCurrent,
		}
	}
	lrn := func(oid, title, summary string) {
		derived.Learnings[ObjectRef{SpaceID: "sp1", ObjectID: oid}] = LearningView{
			Ref:           VersionRef{SpaceID: "sp1", ObjectID: oid, Version: "v1"},
			Title:         title,
			Summary:       summary,
			Repo:          "anyproto/any-ui",
			Applicability: ApplicabilityCurrent,
		}
	}
	dec("dec-drawer", "Zoom and Return animate the side drawer and its full map as one sheet",
		"The map grows from the edge of the drawer; nothing jumps in at the top.")
	lrn("lrn-scroll", "The side drawer keeps its scroll position when the full map closes",
		"Return restores the scroll offset of the drawer.")
	dec("dec-gate", "Booking cards edit the gate in a Gate row under the seat plan",
		"APP-101: the input takes A12.")
	lrn("lrn-audit", "The nightly audit check rejects ledgers created during import",
		"Seen in production for users on the checkout page: open them lazily once per run.")

	idx := BuildRecallCorpusIndex("sp1", &derived,
		func(DecisionView) bool { return false },
		func(LearningView) bool { return false },
	)
	opts := RecallRankOptions{
		IsCollab:             true,
		SoloVault:            true,
		MinScore:             0.90,
		CheckoutRepoMatchFn:  func(r string) bool { return r == "anyproto/any-ui" },
		PromptMentionsRepoFn: func(string) bool { return false },
		SiblingRepoFn:        func(string) bool { return false },
	}
	return idx, opts
}

func vec(oid string, cos float64) RecallServerHit {
	return RecallServerHit{ObjectID: oid, Dataset: "prop", Scope: "basic", RecordID: "name", Score: cos}
}

func rankedIDs(res []RecallScoredHit) []string {
	out := make([]string, 0, len(res))
	for _, r := range res {
		out = append(out, r.ObjectID)
	}
	return out
}

const drawerQuestion = "Hitting Zoom on the side panel makes the full map jump in at the top and then slide down, " +
	"which looks broken. How should the transition between the drawer and the full map be animated?"

// A question in the user's own words names things the record does not, so the lexical gates
// reject it even when the server ranks the record first. Cosine recovers it.
func TestRankSpaceRecallEvidenceRecoversParaphrase(t *testing.T) {
	idx, opts := evidenceCorpus(t)
	hybrid := []RecallServerHit{{ObjectID: "dec-drawer", Dataset: "prop", Scope: "basic", RecordID: "name", Score: 1.0}}

	if res := RankSpaceRecall(idx, drawerQuestion, hybrid, opts); len(res) != 0 {
		t.Fatalf("lexical mode should reject the paraphrase (this is the miss being fixed), got %v", rankedIDs(res))
	}

	opts.VectorHits = []RecallServerHit{vec("dec-drawer", 0.66), vec("filler-001", 0.31)}
	res := RankSpaceRecall(idx, drawerQuestion, hybrid, opts)
	if len(res) == 0 || res[0].ObjectID != "dec-drawer" {
		t.Fatalf("evidence mode should recall dec-drawer first, got %v", rankedIDs(res))
	}
	for _, r := range res {
		if r.ObjectID == "filler-001" {
			t.Fatalf("an unrelated record must not ride along, got %v", rankedIDs(res))
		}
	}
}

// Shared words alone never recall a record: the server must also find it semantically close.
func TestRankSpaceRecallEvidenceNeedsCosine(t *testing.T) {
	idx, opts := evidenceCorpus(t)
	var seen []RecallCandidate
	opts.Trace = func(c RecallCandidate) { seen = append(seen, c) }
	opts.VectorHits = []RecallServerHit{vec("dec-drawer", 0.45), vec("filler-001", 0.30)}
	if res := RankSpaceRecall(idx, drawerQuestion, nil, opts); len(res) != 0 {
		t.Fatalf("cosine 0.45 is under the floor, got %v", rankedIDs(res))
	}
	verdict := ""
	for _, c := range seen {
		if c.ObjectID == "dec-drawer" {
			verdict = c.Verdict
			if c.Mode != "evidence" || c.MatchedIDF <= 0 || c.Coverage <= 0 {
				t.Fatalf("trace should carry the evidence, got %+v", c)
			}
		}
	}
	if verdict != "cosine below floor" {
		t.Fatalf("trace verdict = %q, want cosine below floor", verdict)
	}
}

// Cosine alone is not enough either: a close record that shares none of the prompt's words
// stays out unless the cosine clears the whole threshold by itself.
func TestRankSpaceRecallEvidenceNeedsBothSignals(t *testing.T) {
	idx, opts := evidenceCorpus(t)
	prompt := "What is the usual way to memoize an expensive derived value?"
	opts.VectorHits = []RecallServerHit{vec("lrn-audit", 0.62)}
	if res := RankSpaceRecall(idx, prompt, nil, opts); len(res) != 0 {
		t.Fatalf("cosine 0.62 with no shared words should stay under the threshold, got %v", rankedIDs(res))
	}
	opts.VectorHits = []RecallServerHit{vec("lrn-audit", 0.80)}
	if res := RankSpaceRecall(idx, prompt, nil, opts); len(res) != 1 || res[0].ObjectID != "lrn-audit" {
		t.Fatalf("cosine 0.80 clears the threshold alone, got %v", rankedIDs(res))
	}
}

// A record that names the work item the prompt names is recalled on that alone.
func TestRankSpaceRecallEvidenceWorkItemReference(t *testing.T) {
	idx, opts := evidenceCorpus(t)
	opts.VectorHits = []RecallServerHit{vec("filler-002", 0.40), vec("dec-drawer", 0.41)}
	res := RankSpaceRecall(idx, "What did we settle in APP-101?", nil, opts)
	if len(res) != 1 || res[0].ObjectID != "dec-gate" {
		t.Fatalf("expected dec-gate through its work-item reference, got %v", rankedIDs(res))
	}
	if res := RankSpaceRecall(idx, "What did we settle in APP-999?", nil, opts); len(res) != 0 {
		t.Fatalf("an unknown work item recalls nothing, got %v", rankedIDs(res))
	}
}

// A long pasted prompt shares words with many records by chance. The lexical credit is scaled
// by how much of the prompt a record covers, so a middling cosine no longer carries it.
func TestRankSpaceRecallEvidenceLongPromptNeedsMoreCosine(t *testing.T) {
	idx, opts := evidenceCorpus(t)
	short := "Why does the audit check reject ledgers created during import on the checkout page?"
	long := "Here is the stack trace from production, can you tell me what is going on? " +
		"TypeError: Cannot read properties of undefined (reading 'map') at ProductList (ProductList.jsx:42:27) " +
		"at renderWithHooks (react-dom.development.js:16305:18) at mountIndeterminateComponent " +
		"(react-dom.development.js:20074:13) at beginWork (react-dom.development.js:21587:16). " +
		"It only happens for users whose cart is empty when they open the checkout page from a saved bookmark."

	opts.VectorHits = []RecallServerHit{vec("lrn-audit", 0.52)}
	if res := RankSpaceRecall(idx, short, nil, opts); len(res) != 1 || res[0].ObjectID != "lrn-audit" {
		t.Fatalf("a short on-topic prompt at cosine 0.52 should recall lrn-audit, got %v", rankedIDs(res))
	}
	if res := RankSpaceRecall(idx, long, nil, opts); len(res) != 0 {
		t.Fatalf("a pasted trace at cosine 0.52 should stay silent, got %v", rankedIDs(res))
	}
	opts.VectorHits = []RecallServerHit{vec("lrn-audit", 0.72)}
	if res := RankSpaceRecall(idx, long, nil, opts); len(res) != 1 || res[0].ObjectID != "lrn-audit" {
		t.Fatalf("a pasted trace with a strong cosine is still recalled, got %v", rankedIDs(res))
	}
}

// Only records that come close to the best one are kept.
func TestRankSpaceRecallEvidenceRelativeCut(t *testing.T) {
	idx, opts := evidenceCorpus(t)
	opts.VectorHits = []RecallServerHit{vec("dec-drawer", 0.80), vec("lrn-scroll", 0.56)}
	res := RankSpaceRecall(idx, drawerQuestion, nil, opts)
	if len(res) != 1 || res[0].ObjectID != "dec-drawer" {
		t.Fatalf("a far weaker second record should be cut, got %v", rankedIDs(res))
	}
	opts.VectorHits = []RecallServerHit{vec("dec-drawer", 0.80), vec("lrn-scroll", 0.78)}
	res = RankSpaceRecall(idx, drawerQuestion, nil, opts)
	if len(res) != 2 || res[0].ObjectID != "dec-drawer" || res[1].ObjectID != "lrn-scroll" {
		t.Fatalf("a close second record should be kept after the decision, got %v", rankedIDs(res))
	}
}

// Without a vector reply (an FTS-only server, a failed request) ranking is the lexical path.
func TestRankSpaceRecallWithoutVectorHitsIsLexical(t *testing.T) {
	idx, opts := evidenceCorpus(t)
	var modes []string
	opts.Trace = func(c RecallCandidate) { modes = append(modes, c.Mode) }
	res := RankSpaceRecall(idx, "booking cards edit the gate in a gate row under the seat plan", nil, opts)
	if len(res) == 0 || res[0].ObjectID != "dec-gate" {
		t.Fatalf("lexical mode should still recall a keyword-style prompt, got %v", rankedIDs(res))
	}
	for _, m := range modes {
		if m != "lexical" {
			t.Fatalf("no vector hits must mean lexical mode, got %q", m)
		}
	}
}

func TestIsEligibleRecallPromptRejectsConversationalMetaTurns(t *testing.T) {
	for _, neg := range []string{
		"What did you end up changing?",
		"Can you explain that part a bit more?",
		"Did you finish running everything yet?",
		"Show me the summary of what is left.",
		"Where are we right now on this task?",
		"Looks clean, let's move on to the next step.",
		"Great, keep going with the remaining items.",
		"Wait, hold on a second before doing that.",
	} {
		if IsEligibleRecallPrompt(neg) {
			t.Errorf("conversational meta-turn %q should be ineligible", neg)
		}
	}
	for _, pos := range []string{
		"print so I can check the table fix on a fresh proof",
		"How should sidebar sections drag and reorder?",
		"Order panel stutters on reopen",
		"What did we settle in APP-101?",
		"Cmd+D row menu shortcut",
	} {
		if !IsEligibleRecallPrompt(pos) {
			t.Errorf("substantive prompt %q should stay eligible", pos)
		}
	}
}

// Even a single-document space rejects unrelated prompts when vector cosine is low,
// despite a rank-normalized hybrid score of 1.0 (01 D12).
func TestRankSpaceRecallEvidenceSmallSpaceRejectsNoise(t *testing.T) {
	derived := DerivedState{
		Learnings: map[ObjectRef]LearningView{
			{SpaceID: "sp-small", ObjectID: "lrn-photo"}: {
				Ref:           VersionRef{SpaceID: "sp-small", ObjectID: "lrn-photo", Version: "v1"},
				Title:         "Count unique photo files across import and backup folders",
				Summary:       "Count shared links before estimating how much a cleanup frees.",
				Applicability: ApplicabilityCurrent,
			},
		},
	}
	idx := BuildRecallCorpusIndex("sp-small", &derived, nil, nil)
	opts := RecallRankOptions{MinScore: 0.90}
	hybrid := []RecallServerHit{{ObjectID: "lrn-photo", Dataset: "prop", Scope: "basic", RecordID: "name", Score: 1.0}}

	// Unrelated query with unit score 1.0 but low cosine must be rejected.
	opts.VectorHits = []RecallServerHit{vec("lrn-photo", 0.25)}
	if res := RankSpaceRecall(idx, "Why does TCP have a TIME_WAIT state after closing?", hybrid, opts); len(res) != 0 {
		t.Fatalf("small space must reject unrelated low-cosine query, got %v", rankedIDs(res))
	}

	// Genuine matching query with high cosine is still recalled.
	opts.VectorHits = []RecallServerHit{vec("lrn-photo", 0.85)}
	if res := RankSpaceRecall(idx, "How should we count unique photo files across import folders?", hybrid, opts); len(res) != 1 || res[0].ObjectID != "lrn-photo" {
		t.Fatalf("small space should recall matching high-cosine query, got %v", rankedIDs(res))
	}
}

func TestIsConceptualReferencePrompt(t *testing.T) {
	for _, textbook := range []string{
		"How does React useLayoutEffect differ from useEffect relative to browser paint?",
		"How do Radix Dialog components trap and restore focus when closed?",
		"What does Lexical DecoratorNode.updateDOM return and when does Lexical recreate the DOM element?",
		"Explain why a React component renders twice under StrictMode in development.",
		"What is the difference between EditorState.read() and editor.update() in Lexical?",
		"In Lexical, how does $getSelection() differ from $getPreviousSelection()?",
		"What does git config core.hooksPath do in standard Git repositories?",
		"How do CSS custom properties inherit across the DOM tree?",
		"Are CSS custom properties inherited across shadow boundaries?",
		"Does SQLite enforce foreign key constraints automatically?",
		"Does the HTML5 Drag and Drop API expose dataTransfer.getData() during dragover?",
		"Which browser event fires first when clicking a focusable button: pointerdown or mousedown?",
		"Walk me through how capability files control which IPC commands a webview window is allowed to invoke.",
		"Tell me how Go's http.Server.Shutdown handles active keep-alive connections versus in-flight requests.",
		"Can CSS contain: layout trap position: fixed descendants inside that container?",
	} {
		if !IsConceptualReferencePrompt(textbook) {
			t.Errorf("expected conceptual reference prompt: %q", textbook)
		}
	}
	for _, anchored := range []string{
		"How should the Stamps add-on be registered in the sidebar?",
		"How do I switch between Light, Dim, and Dark themes in Playwright?",
		"Why does the audit check reject ledgers created during import on the checkout page?",
		"Why does going Back to a product table feel much slower and look like a regression?",
		"Order panel stutters when reopening. What should stay mounted?",
		"What does tools/warmup.sh configure in a worktree?",
		"Cmd+D does nothing after clicking a single row handle.",
		"For APP-101, what format does the Gate row expect?",
		"What is the usual way to memoize an expensive derived value?",
	} {
		if IsConceptualReferencePrompt(anchored) {
			t.Errorf("anchored/project prompt must not be classified as conceptual reference: %q", anchored)
		}
	}
}

func TestRankSpaceRecallEvidenceSuppressesStackSpecificTextbookFPs(t *testing.T) {
	idx, opts := evidenceCorpus(t)
	// Add a stack-specific project learning that shares terms with a textbook React question.
	derived := DerivedState{
		Decisions: map[ObjectRef]DecisionView{},
		Learnings: map[ObjectRef]LearningView{},
	}
	for oid, d := range idx.Docs {
		if d.Kind == "decision" {
			derived.Decisions[ObjectRef{SpaceID: "sp1", ObjectID: oid}] = DecisionView{
				Ref:           VersionRef{SpaceID: "sp1", ObjectID: oid, Version: "v1"},
				Title:         d.Title,
				Summary:       d.Summary,
				Subject:       SubjectSpec{CanonicalRepoID: d.Repo},
				Applicability: ApplicabilityCurrent,
			}
		} else {
			derived.Learnings[ObjectRef{SpaceID: "sp1", ObjectID: oid}] = LearningView{
				Ref:           VersionRef{SpaceID: "sp1", ObjectID: oid, Version: "v1"},
				Title:         d.Title,
				Summary:       d.Summary,
				Repo:          d.Repo,
				Applicability: ApplicabilityCurrent,
			}
		}
	}
	derived.Learnings[ObjectRef{SpaceID: "sp1", ObjectID: "lrn-strict"}] = LearningView{
		Ref:           VersionRef{SpaceID: "sp1", ObjectID: "lrn-strict", Version: "v1"},
		Title:         "React StrictMode runs mount effects twice in dev, doubling dev request counts",
		Summary:       "StrictMode mounts twice in development so effects must clean up idempotently.",
		Repo:          "anyproto/any-ui",
		Applicability: ApplicabilityCurrent,
	}
	idx = BuildRecallCorpusIndex("sp1", &derived,
		func(DecisionView) bool { return false },
		func(LearningView) bool { return false },
	)

	// 1. Textbook question with moderate cosine (0.64) and shared terms -> suppressed.
	var verdicts []string
	opts.Trace = func(c RecallCandidate) {
		if c.ObjectID == "lrn-strict" {
			verdicts = append(verdicts, c.Verdict)
		}
	}
	opts.VectorHits = []RecallServerHit{vec("lrn-strict", 0.64)}
	if res := RankSpaceRecall(idx, "Explain why a React component renders twice under StrictMode in development.", nil, opts); len(res) != 0 {
		t.Fatalf("textbook StrictMode question at cos 0.64 must be suppressed, got %v", rankedIDs(res))
	}
	if len(verdicts) == 0 || verdicts[len(verdicts)-1] != "conceptual reference below elevated threshold" {
		t.Fatalf("expected conceptual reference verdict, got %v", verdicts)
	}

	// 2. Same topic anchored to the project (symptom / first-person) -> recalled even at cos 0.60!
	opts.VectorHits = []RecallServerHit{vec("lrn-strict", 0.60)}
	if res := RankSpaceRecall(idx, "My dev request counts are doubled under StrictMode in this app, why?", nil, opts); len(res) != 1 || res[0].ObjectID != "lrn-strict" {
		t.Fatalf("project-anchored StrictMode symptom should recall lrn-strict, got %v", rankedIDs(res))
	}

	// 3. Same topic naming the repo -> exempt from conceptual penalty!
	opts.PromptMentionsRepoFn = func(r string) bool { return r == "anyproto/any-ui" }
	opts.VectorHits = []RecallServerHit{vec("lrn-strict", 0.62)}
	if res := RankSpaceRecall(idx, "Explain why any-ui mount effects run twice under StrictMode in development.", nil, opts); len(res) != 1 || res[0].ObjectID != "lrn-strict" {
		t.Fatalf("repo-mentioned prompt should recall lrn-strict, got %v", rankedIDs(res))
	}

	// 4. Even an unanchored conceptual prompt with direct high cosine (0.76) + high evidence still clears!
	opts.PromptMentionsRepoFn = func(string) bool { return false }
	opts.VectorHits = []RecallServerHit{vec("lrn-strict", 0.76)}
	if res := RankSpaceRecall(idx, "How does StrictMode run mount effects twice in development?", nil, opts); len(res) != 1 || res[0].ObjectID != "lrn-strict" {
		t.Fatalf("high-confidence direct hit (cos=0.76) should still clear elevated threshold, got %v", rankedIDs(res))
	}
}

func TestScoreSearchLexicalAndEvidenceShortcutParity(t *testing.T) {
	derived := DerivedState{
		Learnings: map[ObjectRef]LearningView{
			{SpaceID: "sp1", ObjectID: "lrn-cmdd"}: {
				Ref:           VersionRef{SpaceID: "sp1", ObjectID: "lrn-cmdd", Version: "v1"},
				Title:         "The row menu grabs the keyboard, so table shortcuts do nothing until it closes.",
				Summary:       "Cmd+D failed for one selected row because the menu only knew Delete and Enter.",
				Applicability: ApplicabilityCurrent,
			},
			{SpaceID: "sp1", ObjectID: "lrn-cmdc"}: {
				Ref:           VersionRef{SpaceID: "sp1", ObjectID: "lrn-cmdc", Version: "v1"},
				Title:         "Check copy flows on a spare machine using Cmd+C and Cmd+V",
				Summary:       "Real Cmd+C and Cmd+V with a comparison before and after.",
				Applicability: ApplicabilityCurrent,
			},
		},
	}
	idx := BuildRecallCorpusIndex("sp1", &derived, nil, nil)
	qWords, qIDs, qBigrams := TokenizeRecall("Cmd+D")
	lexHits := idx.ScoreSearchLexical(qWords, qIDs, qBigrams, 5)
	if len(lexHits) == 0 || lexHits[0].ObjectID != "lrn-cmdd" {
		t.Fatalf("expected ScoreSearchLexical(\"Cmd+D\") to surface lrn-cmdd first, got %+v", lexHits)
	}
	// Even if server hybrid ranked Cmd+C higher at cosine 0.62 vs Cmd+D at 0.55,
	// exact identifier evidence ranks lrn-cmdd strictly above lrn-cmdc.
	scD, mD := ScoreSearchEvidence(idx, "lrn-cmdd", "", qWords, qIDs, 0.55, 0.80, true)
	scC, mC := ScoreSearchEvidence(idx, "lrn-cmdc", "", qWords, qIDs, 0.62, 1.00, true)
	if mD == 0 || mC != 0 || scD <= scC {
		t.Fatalf("expected lrn-cmdd (sc=%.3f idMatches=%d) to outrank lrn-cmdc (sc=%.3f idMatches=%d)", scD, mD, scC, mC)
	}
}

func TestRankSpaceRecallPreparedPrompts(t *testing.T) {
	idx, opts := evidenceCorpus(t)
	prompts := []string{drawerQuestion, "What did we settle in APP-101?", "How does the nightly audit check work in a worktree?"}
	prepared := idx.WithPrompts(prompts...)
	if len(prepared.prepared) != len(prompts) || idx.prepared != nil {
		t.Fatal("prepared results must belong to this request only")
	}
	// The final query was not prepared. It must not reuse a related question.
	for _, prompt := range append(prompts, "Gate row: how do we edit the gate under the seat plan?") {
		for _, hits := range [][]RecallServerHit{nil, {vec("dec-drawer", .72), vec("lrn-audit", .57)}} {
			opts.VectorHits = hits
			run := func(index *RecallCorpusIndex) ([]RecallScoredHit, map[string]RecallCandidate) {
				traces := map[string]RecallCandidate{}
				opts.Trace = func(c RecallCandidate) { traces[c.ObjectID] = c }
				return RankSpaceRecall(index, prompt, hits, opts), traces
			}
			want, wantTrace := run(idx)
			got, gotTrace := run(prepared)
			if !slices.Equal(got, want) || !maps.Equal(gotTrace, wantTrace) {
				t.Fatalf("preparing %q changed ranking or trace (vector=%v)", prompt, len(hits) > 0)
			}
		}
	}
}

// Measure the ranking work remaining once search replies arrive. In the
// prepared case the corpus scan has already run alongside the HTTP requests.
func BenchmarkRankAfterSearch(b *testing.B) {
	d := DerivedState{Learnings: map[ObjectRef]LearningView{}}
	var hits []RecallServerHit
	for i := range 3100 {
		ref := VersionRef{SpaceID: "vault", ObjectID: fmt.Sprint(i), Version: "rev"}
		d.Learnings[ref.ObjectRef()] = LearningView{
			Ref: ref, Applicability: ApplicabilityCurrent,
			Title:   fmt.Sprintf("Keep section %d ordering when moving a widget", i),
			Summary: "Preserve the sidebar order across desktop windows during a drag.",
		}
		if i < 50 {
			hits = append(hits, vec(ref.ObjectID, .8-float64(i)*.01))
		}
	}
	idx := BuildRecallCorpusIndex("vault", &d, nil, nil)
	const prompt = "How do we preserve the sidebar ordering while dragging widgets between desktop windows?"
	for _, tc := range []struct {
		name string
		idx  *RecallCorpusIndex
	}{{"serial", idx}, {"prepared", idx.WithPrompts(prompt)}} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				RankSpaceRecall(tc.idx, prompt, hits, RecallRankOptions{VectorHits: hits})
			}
		})
	}
}

// A question and the record that answers it rarely share the same nouns.
// Neither a quantity nor a condition may be required word for word.
func TestRankSpaceRecallAcceptsOtherWording(t *testing.T) {
	const ticket = "OPS-12 warehouse export policy"
	for _, tc := range []struct{ query, title, body string }{
		{"On OPS-12, what should my warehouse export do if there is no default?", ticket, "Pause when the default is unset."},
		{"On OPS-12, what should my warehouse export do if there is no saved default?", ticket, "Pause without a default."},
		{"On OPS-12, what should my warehouse export do when there is no way to reach the server?", ticket, "Queue the export until the server is reachable."},
		{"On OPS-12, what should my warehouse export do if no one approves it?", ticket, "Cancel an unapproved export after a day."},
		{"How many times should our warehouse export worker retry?", "Warehouse export retry limit in the worker", "The worker retries a warehouse export twice."},
		{"How much time do our warehouse exports get before the worker stops?", "Warehouse export timeout in the worker", "Stop warehouse exports after ten minutes."},
	} {
		ref := VersionRef{SpaceID: "s", ObjectID: "rule", Version: "v1"}
		d := DerivedState{Decisions: map[ObjectRef]DecisionView{ref.ObjectRef(): {
			Ref: ref, Title: tc.title, Body: tc.body, Applicability: ApplicabilityCurrent,
		}}}
		hit := vec("rule", .68)
		hit.Dataset, hit.Data = "editor_blocks", tc.body
		if got := RankSpaceRecall(BuildRecallCorpusIndex("s", &d, nil, nil), tc.query, nil, RecallRankOptions{VectorHits: []RecallServerHit{hit}}); len(got) != 1 {
			t.Errorf("%q did not recall %q", tc.query, tc.body)
		}
	}
}

func TestRankSpaceRecallGoverningDecisionNeedsCorroboratedLeader(t *testing.T) {
	const prompt = "Implement our warehouse export encoder with pallet validation."
	rule := VersionRef{SpaceID: "s", ObjectID: "rule", Version: "v2"}
	detail := VersionRef{SpaceID: "s", ObjectID: "detail", Version: "v1"}
	other := VersionRef{SpaceID: "s", ObjectID: "other", Version: "v1"}
	d := DerivedState{
		Decisions: map[ObjectRef]DecisionView{rule.ObjectRef(): {
			Ref: rule, Title: "Warehouse export layout", Summary: "Warehouse export fields place pallet numbers first.", Applicability: ApplicabilityCurrent,
		}},
		Learnings: map[ObjectRef]LearningView{
			detail.ObjectRef(): {Ref: detail, Title: "Warehouse export pallet validation", Applicability: ApplicabilityCurrent},
			other.ObjectRef():  {Ref: other, Title: "Alternative validation", Applicability: ApplicabilityCurrent},
		},
	}
	idx := BuildRecallCorpusIndex("s", &d, nil, nil)
	hits := []RecallServerHit{vec("detail", 1), vec("rule", .96)}
	hits[0].BothLegs, hits[1].BothLegs = true, true
	check := func(label string, want bool, vectors ...RecallServerHit) {
		t.Helper()
		got := RankSpaceRecall(idx, prompt, hits, RecallRankOptions{VectorHits: append(vectors, vec("rule", .42))})
		if ids := rankedIDs(got); slices.Contains(ids, "rule") != want {
			t.Errorf("%s: got %v, want rule %t", label, ids, want)
		}
	}
	strong := vec("detail", .84)
	check("leader", true, strong)
	check("tie", false, strong, vec("other", .84))
	check("stronger candidate", false, strong, vec("other", .87))
	strong.RecordID = "description"
	check("weak chunk is corroborated", false, strong, vec("detail", .42))
}

// Near misses are reported for naming only. They never change the result.
func TestRankSpaceRecallReportsNearMisses(t *testing.T) {
	const prompt = "How often should our import worker retry staging uploads after lease expiry?"
	idx, opts := learningCorpus(t, map[string]string{
		"best":      "Import worker should retry staging uploads twice after lease expiry",
		"close":     "Import worker keeps staging uploads after lease expiry",
		"far":       "Staging uploads need an import worker lease",
		"few":       "Staging uploads expiry",
		"weak":      "Import worker retry of staging uploads",
		"elsewhere": "Import worker retry limit for staging uploads",
	}, 160)
	idx.Docs["elsewhere"].Repo = "team/other"
	var near []RecallScoredHit
	var verdicts map[string]RecallCandidate
	opts.Near = func(h RecallScoredHit) { near = append(near, h) }
	opts.Trace = func(c RecallCandidate) { verdicts[c.ObjectID] = c }
	rank := func(hits ...RecallServerHit) string {
		near, verdicts = nil, map[string]RecallCandidate{}
		opts.VectorHits = hits
		got := rankedIDs(RankSpaceRecall(idx, prompt, nil, opts))
		plain := opts
		plain.Near = nil
		if again := rankedIDs(RankSpaceRecall(idx, prompt, nil, plain)); !slices.Equal(got, again) {
			t.Fatalf("collecting near misses changed the result: %v, then %v", got, again)
		}
		return strings.Join(got, " ")
	}
	hits := []RecallServerHit{vec("best", .80), vec("close", .47), vec("far", .55), vec("few", .58), vec("weak", .30)}
	if got := rank(hits...); got != "best" || strings.Join(rankedIDs(near), " ") != "far close" {
		t.Fatalf("result %q, near %v, candidates %+v", got, near, verdicts)
	}
	if c := verdicts["few"]; c.Score < recallNearMin || c.SharedWords >= recallNearSharedWords {
		t.Fatalf("fixture should fail on shared words alone: %+v", c)
	}
	if c := verdicts["weak"]; c.Score >= recallNearMin || c.SharedWords < recallNearSharedWords {
		t.Fatalf("fixture should fail on evidence alone: %+v", c)
	}
	// Without any accepted record the near misses are still reported.
	if got := rank(hits[1]); got != "" || strings.Join(rankedIDs(near), " ") != "close" {
		t.Fatalf("result %q, near %v", got, near)
	}
	// A record that gives way to this repository's own answer is still named.
	if got := rank(vec("best", .62), vec("elsewhere", .66)); got != "best" || strings.Join(rankedIDs(near), " ") != "elsewhere" {
		t.Fatalf("result %q, near %v", got, near)
	}
	// Another repository's record is not even named in a project space.
	opts.SoloVault = false
	opts.ConfirmedRepoMatchFn = func(r string) bool { return r == "team/project" }
	rank(vec("best", .80), vec("elsewhere", .60))
	if c := verdicts["elsewhere"]; len(near) != 0 || c.Verdict != "other repository in a project space" {
		t.Fatalf("record from another repository reported: %v, %+v", near, c)
	}
}

// Every case would be named without the one rule it is about, and the last
// two show that neither rule goes further than that.
func TestRankSpaceRecallNearMissRules(t *testing.T) {
	const (
		lexicalQ = "In Lexical, what is the difference between a RangeSelection and a NodeSelection?"
		gitQ     = "What does git rebase --onto do when moving a branch between two base commits?"
	)
	idx, opts := learningCorpus(t, map[string]string{
		"lexical":   "Lexical RangeSelection and NodeSelection difference inside editor commands",
		"git":       "Moving a branch with git rebase onto between two base commits",
		"otherRepo": "Import worker retry staging uploads lease expiry rules",
		"stack":     "Import worker retry staging uploads lease expiry handler",
		"bodyOnly":  "Storage incident notes",
	}, 160)
	idx.Docs["otherRepo"].Repo = "team/other"
	idx.Docs["bodyOnly"].Words, _, _ = TokenizeRecall("Storage incident notes")
	bodyOnly := vec("bodyOnly", .44)
	bodyOnly.Dataset, bodyOnly.Data = "editor_blocks", "The import worker must retry staging uploads after lease expiry."
	for _, tc := range []struct {
		name   string
		prompt string
		hit    RecallServerHit
		named  bool
	}{
		{"conceptual lexical", lexicalQ, vec("lexical", .45), false},
		{"conceptual git", gitQ, vec("git", .45), false},
		{
			"low-coverage trace",
			"Why does our import worker retry staging uploads after lease expiry? " + func() string {
				var parts []string
				for i := range 20 {
					parts = append(parts, fmt.Sprintf("frame%02dToken%d", i, i*37))
				}
				return strings.Join(parts, " ")
			}(),
			vec("stack", .56), false,
		},
		{"same question without the trace", "Why does our import worker retry staging uploads after lease expiry?", vec("stack", .44), true},
		{"another repository", "How often should our import worker retry staging uploads after lease expiry?", vec("otherRepo", .48), true},
		{"words only in the text", "How often should our import worker retry staging uploads after lease expiry?", bodyOnly, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var near []RecallScoredHit
			var trace RecallCandidate
			o := opts
			o.VectorHits = []RecallServerHit{tc.hit}
			o.Near = func(h RecallScoredHit) { near = append(near, h) }
			o.Trace = func(c RecallCandidate) {
				if c.ObjectID == tc.hit.ObjectID {
					trace = c
				}
			}
			got := RankSpaceRecall(idx, tc.prompt, nil, o)
			if len(got) != 0 || len(near) == 1 != tc.named || len(near) > 1 {
				t.Fatalf("got=%v near=%v trace=%+v", got, near, trace)
			}
			if trace.SharedWords < recallNearSharedWords || trace.Score < recallNearMin {
				t.Fatalf("fixture fails on another rule: %+v", trace)
			}
			if low := trace.Coverage < recallCovFull; low != strings.HasPrefix(tc.name, "low-coverage") {
				t.Fatalf("coverage %.2f in %q", trace.Coverage, tc.name)
			}
		})
	}
}
