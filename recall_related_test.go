package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/anyproto/any-agents/internal/pureengine"
)

func titleIDs(titles []promptDelivery) string { return deliveredIDs(titles) }

func TestPromptListsRelatedTitles(t *testing.T) {
	const q = "Which worker queues imports?"
	var rows []rankedRecord
	for i := range 10 {
		rows = append(rows, rankedRecord{fmt.Sprintf("r%d", i), "learning", .96 - float64(i)/100, fmt.Sprintf("Secret body %d.", i)})
	}
	d, idx, hits := promptCandidates(rows...)
	for i := 6; i < len(hits); i++ {
		hits[i].related = true
	}
	// A withdrawn rule never shows, not even by its title.
	key := pureengine.ObjectRef{SpaceID: "workspace", ObjectID: "r4"}
	withdrawn := d.Learnings[key]
	withdrawn.Applicability = pureengine.ApplicabilityHistorical
	d.Learnings[key] = withdrawn

	seen := map[string]bool{}
	chosen, _ := promptPassagesFor(hits, d, idx, seen, q)
	titles := relatedTitles(hits, chosen, d, seen, q)
	if deliveredIDs(chosen) != "r0 r1 r2" || titleIDs(titles) != "r3 r5 r6 r7 r8" {
		t.Fatalf("delivered %q, listed %q", deliveredIDs(chosen), titleIDs(titles))
	}
	text := renderRelated(titles)
	if strings.Contains(text, "Secret body") || !strings.Contains(text, "- observed learning \"r3\" r3\n") {
		t.Fatalf("a related record is named, never quoted:\n%s", text)
	}

	conv := &StoredConversation{}
	for _, p := range titles {
		p.remember(seen, conv, q)
	}
	if len(conv.Shown) != 5 || len(conv.Seen) != 0 {
		t.Fatalf("titles need withdrawal tracking and do not count as read: %+v", conv)
	}
	// Another question lists only what this session has not named yet, but
	// can still receive the text of a record it knows by title.
	const next = "Why does the import worker stall?"
	if got := relatedTitles(hits, chosen, d, seen, next); titleIDs(got) != "r9" {
		t.Fatalf("repeated titles: %q", titleIDs(got))
	}
	if got, _ := promptPassagesFor(hits[3:4], d, idx, seen, next); deliveredIDs(got) != "r3" || got[0].text != "Secret body 3." {
		t.Fatalf("a listed title blocked the passage: %+v", got)
	}
	// A revision is a different record version and can be named again.
	key.ObjectID = "r3"
	revised := d.Learnings[key]
	revised.Ref.Version = "v2"
	d.Learnings[key] = revised
	if got := relatedTitles(hits, chosen, d, seen, next); titleIDs(got) != "r3 r9" {
		t.Fatalf("revised record: %q", titleIDs(got))
	}
}

func TestPickReturnsWhatTheCapLeavesOut(t *testing.T) {
	sp, d := testRecallViews()
	rows := []SearchHit{
		{ObjectId: "diagnosis", Scope: "basic", Dataset: "prop", RecordId: "name", Score: .91},
		{ObjectId: "guard", Scope: "basic", Dataset: "prop", RecordId: "name", Score: .84},
	}
	vec := &SearchResult{Mode: searchModeVector, VectorStatus: "used", Hits: rows}
	pick := func(seen map[string]bool) string {
		picked, related, _ := recallPickWithRelated(nil, sp, "", "", "", "Which helper should I use to protect selection during synchronization?", false, rows, .90, seen, 1, &d, nil, vec)
		var ids []string
		for _, h := range picked {
			ids = append(ids, h.ObjectId)
		}
		ids = append(ids, "|")
		for _, h := range related {
			ids = append(ids, h.ObjectId)
		}
		return strings.Join(ids, " ")
	}
	if got := pick(nil); got != "diagnosis | guard" {
		t.Fatalf("got %q", got)
	}
	// A record this session has already read needs no title either.
	if got := pick(map[string]bool{"obj:workspace/guard@approved-v1": true}); got != "diagnosis |" {
		t.Fatalf("got %q", got)
	}
}

// A near miss about the same topic must not take the place of the accepted
// record, even when it names the folder the prompt asks about.
func TestPickKeepsAcceptedOverNearMissSibling(t *testing.T) {
	sp := &Space{Id: "workspace", Kind: kindPrivate}
	d := pureengine.DerivedState{Learnings: map[pureengine.ObjectRef]pureengine.LearningView{}}
	add := func(id, title, body string) {
		ref := pureengine.VersionRef{SpaceID: sp.Id, ObjectID: id, Version: "v1"}
		d.Learnings[ref.ObjectRef()] = pureengine.LearningView{Ref: ref, Title: title, Summary: body, Repo: "team/project", Applicability: pureengine.ApplicabilityCurrent}
	}
	for i := range 160 {
		add(fmt.Sprintf("padding-%d", i), "Filler note about an unrelated module", "")
	}
	add("accepted", "Import worker keeps staging uploads", "")
	add("sibling", "Import worker keeps staging uploads", "Lives in ~/work/queue today")
	pick := func(sibling float64) string {
		rows := []SearchHit{
			{ObjectId: "accepted", Scope: "basic", Dataset: "prop", RecordId: "name", Score: .55},
			{ObjectId: "sibling", Scope: "basic", Dataset: "prop", RecordId: "name", Score: sibling},
		}
		vec := &SearchResult{Mode: searchModeVector, VectorStatus: "used", Hits: rows}
		picked, related, _ := recallPickWithRelated(nil, sp, "", "", "", "How often should our import worker retry staging uploads in ~/work/queue?", false, rows, .90, nil, 3, &d, nil, vec)
		if len(picked) != 1 || len(related) != 0 {
			t.Fatalf("picked %+v, related %+v", picked, related)
		}
		return picked[0].ObjectId
	}
	if got := pick(.549); got != "sibling" {
		t.Fatalf("fixture needs siblings of one topic, got %q", got)
	}
	if got := pick(.48); got != "accepted" {
		t.Fatalf("a near miss replaced the accepted record: %q", got)
	}
}

func TestPromptRelatedIsNeverQuoted(t *testing.T) {
	const a = "Which worker queues imports?"
	const b = "How long do we keep import logs?"
	d, idx, hits := promptCandidates(
		rankedRecord{"queue", "decision", .96, "Queue imports on the staging worker."},
		rankedRecord{"limits", "learning", .90, "One worker takes four imports."},
		rankedRecord{"logs", "decision", .72, "Keep them for a week."},
	)
	hits[0].question, hits[1].question, hits[2].question = a, a, b
	hits[2].related = true
	picked := prioritizeQuestions(hits, []string{a, b}, d, idx)
	got, leads := promptPassagesFor(picked, d, idx, nil, a+"\n"+b)
	if deliveredIDs(got) != "queue limits" || len(leads) != 1 {
		t.Fatalf("a near miss was quoted as the answer: %q", deliveredIDs(got))
	}
	if titles := relatedTitles(picked, got, d, nil, a+"\n"+b); titleIDs(titles) != "logs" {
		t.Fatalf("the near miss should still be named: %q", titleIDs(titles))
	}
}

func TestRenderRelatedWritesEachSpaceOnce(t *testing.T) {
	private := &Space{Id: "space-one", Kind: kindPrivate}
	team := &Space{Id: "space-two", Name: "Team notes", Kind: kindCollab}
	title := func(sp *Space, id string) promptDelivery {
		return promptDelivery{promptHit{sp: sp, h: SearchHit{ObjectId: id}}, promptPassage{label: "approved decision \"" + id + "\""}}
	}
	got := renderRelated([]promptDelivery{title(team, "a"), title(private, "b"), title(team, "c")})
	want := "\nRelated records in Team notes, by title only. Read one as any://o/space-two/<id> before relying on it:\n" +
		"- approved decision \"a\" a\n- approved decision \"c\" c\n" +
		"\nRelated records, by title only. Read one as any://o/space-one/<id> before relying on it:\n" +
		"- approved decision \"b\" b\n"
	if got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if renderRelated(nil) != "" {
		t.Fatal("no titles, no heading")
	}
}

// relatedFixture is a private space of synthetic records behind the real
// prompt hook. Its server also keeps the local records between calls.
type relatedFixture struct {
	st        *State
	names     map[string]string
	summaries map[string]string
	cosines   map[string]map[string]float64
	run       func(session, quality string, prompt ...string) string
}

func newRelatedFixture(t *testing.T) *relatedFixture {
	t.Helper()
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	const space, coll = "sp-related", "lrn-coll"
	names := map[string]string{"lrn-answer": "Retry staging uploads twice in the import worker, wait ninety seconds, then page whoever holds the operations phone"}
	cosines := map[string]map[string]float64{
		"answer": {"lrn-answer": .82},
		"nearly": {"lrn-answer": .30},
		"not":    {"lrn-answer": .20},
	}
	for i, tail := range []string{
		"arrive as gzip archives from several regional brokers",
		"share one memory pool with nightly billing exports",
		"lose their colour profile during thumbnail conversion",
		"follow the holiday calendar of each warehouse",
		"skip virus scanning when signed by finance partners",
		"print duplicate barcodes under heavy rain sensors",
	} {
		id := fmt.Sprintf("lrn-close-%d", i)
		names[id] = "Import worker staging uploads " + tail
		cosines["nearly"][id], cosines["not"][id] = .545-float64(i)/1000, .20
	}
	for i := range 5 {
		cosines["answer"][fmt.Sprintf("lrn-close-%d", i)] = .545 - float64(i)/1000
	}
	// Words are only rare, and so only count as evidence, among other records.
	for i := range 160 {
		names[fmt.Sprintf("padding-%d", i)] = fmt.Sprintf("Filler note about unrelated module %d", i)
	}
	var ids []string
	docs := map[string]map[string]any{}
	for id, name := range names {
		ids = append(ids, id)
		docs[id] = map[string]any{
			"id": id, "_ver": "v1-" + id,
			"any": map[string]any{"name": name, "collections": []string{coll}},
			coll:  map[string]any{"rp": "", "sl": false},
		}
	}
	slices.Sort(ids)
	var match string
	summaries := map[string]string{}
	local := map[string]map[string]any{}
	var mu sync.Mutex
	ts := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		path := strings.TrimPrefix(r.URL.Path, "/v1/spaces/"+space)
		id, rest, _ := strings.Cut(strings.TrimPrefix(path, "/objects/"), "/")
		switch {
		case r.URL.Path == "/v1/local/get" || r.URL.Path == "/v1/local/upsert":
			var req struct {
				Coll localCollRef
				Id   string
				Docs []map[string]any
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			defer mu.Unlock()
			for _, doc := range req.Docs {
				local[fmt.Sprint(req.Coll.Name, "/", doc["id"])] = doc
			}
			if doc := local[req.Coll.Name+"/"+req.Id]; doc != nil {
				reply(map[string]any{"record": doc})
			} else if req.Docs == nil {
				w.WriteHeader(404)
			}
		case r.URL.Path == "/v1/local/query":
			reply(map[string]any{"records": []any{}})
		case path == "":
			reply(map[string]any{"id": space, "name": "Agents", "ownRole": "owner"})
		case path == "/members":
			reply(map[string]any{"members": []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}})
		case path == "/objects/query":
			var rows []map[string]any
			for _, id := range ids {
				rows = append(rows, docs[id])
			}
			reply(map[string]any{"records": rows, "storeEpoch": "ep"})
		case path == "/search":
			var req struct{ Mode string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			hits := []map[string]any{}
			if req.Mode == searchModeVector {
				for id, cosine := range cosines[match] {
					hits = append(hits, map[string]any{"objectId": id, "scope": "basic", "dataset": "prop", "recordId": "name", "score": cosine})
				}
			}
			reply(map[string]any{"mode": req.Mode, "vectorStatus": "used", "hits": hits})
		case docs[id] != nil && rest == "history":
			reply(map[string]any{"changes": []map[string]any{{"version": "v1-" + id, "author": "me", "dataset": "objects"}}})
		case docs[id] != nil && rest == "history/diff":
			reply(map[string]any{"datasets": []map[string]any{
				{"dataset": "objects", "records": []map[string]any{{"id": id, "kind": "create", "fields": []map[string]any{
					{"path": []string{"any", "name"}, "after": names[id]}, {"path": []string{"any", "description"}, "after": summaries[id]}, {"path": []string{coll, "rp"}, "after": ""}}}}},
				{"dataset": "editor_blocks", "records": []map[string]any{{"id": "b1", "kind": "create", "fields": []map[string]any{
					{"path": []string{"text"}, "after": "Body of " + id}}}}},
			}})
		case docs[id] != nil:
			reply(map[string]any{"record": docs[id]})
		default:
			reply(map[string]any{})
		}
	})
	prevAddr, prevSource := resolvedAddr, resolvedAddrSource
	resolvedAddr, resolvedAddrSource = "", ""
	t.Cleanup(func() { resolvedAddr, resolvedAddrSource = prevAddr, prevSource })
	t.Setenv("ANY_AGENTS_ADDR", strings.TrimPrefix(ts.base, "http://"))
	bundles := map[string]*BundleState{}
	for _, n := range bundleNames {
		if !optionalBundles[n] {
			bundles[n] = &BundleState{RootId: n + "-root"}
		}
	}
	bundles["learning"] = &BundleState{RootId: coll, Props: map[string]string{"repo": "rp", "stale": "sl"}}
	st := &State{Identity: "me", Private: space, Spaces: map[string]*Space{
		space: {Id: space, Name: "Agents", Kind: kindPrivate, Usecases: map[string]bool{"collections": true}, Bundles: bundles},
	}}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}
	run := func(session, quality string, prompt ...string) string {
		match = quality
		question := "How often should our import worker retry staging uploads?"
		if len(prompt) > 0 {
			question = prompt[0]
		}
		stdin, stdout := os.Stdin, os.Stdout
		defer func() { os.Stdin, os.Stdout = stdin, stdout }()
		rIn, wIn, _ := os.Pipe()
		rOut, wOut, _ := os.Pipe()
		_ = json.NewEncoder(wIn).Encode(map[string]any{"session_id": session, "cwd": "/tmp", "prompt": question})
		_ = wIn.Close()
		os.Stdin, os.Stdout = rIn, wOut
		hookPrompt(&claudeTool{})
		_ = wOut.Close()
		out, _ := io.ReadAll(rOut)
		var reply struct {
			HookSpecificOutput struct{ AdditionalContext string }
		}
		if len(out) > 0 {
			if err := json.Unmarshal(out, &reply); err != nil {
				t.Fatalf("%v in %q", err, out)
			}
		}
		return reply.HookSpecificOutput.AdditionalContext
	}
	return &relatedFixture{st: st, names: names, summaries: summaries, cosines: cosines, run: run}
}

// The whole hook: one answer with related titles, a prompt that matches
// only nearly, and one that matches nothing.
func TestPromptHookNamesRelatedAndHints(t *testing.T) {
	f := newRelatedFixture(t)
	names, run := f.names, f.run
	line := "- observed learning \"" + names["lrn-close-0"] + "\" lrn-close-0\n"

	got := run("related-answer", "answer")
	if !strings.Contains(got, "Body of lrn-answer") || !strings.Contains(got, line) || strings.Count(got, "\n- ") != 3 || strings.Contains(got, searchHint) {
		t.Fatalf("want one answer and the closest related titles, got:\n%s", got)
	}
	if again := run("related-answer", "answer"); again != "" {
		t.Fatalf("repeated answered prompt paged to another title:\n%s", again)
	}
	got = run("related-nearly", "nearly")
	if !strings.HasPrefix(got, searchHint+"\n\n") || !strings.Contains(got, line) || strings.Count(got, "\n- ") != maxRelatedTitles || strings.Contains(got, "Body of") || strings.Contains(got, "lrn-answer") {
		t.Fatalf("want the hint and the near misses by title, got:\n%s", got)
	}
	listed := 0
	for key := range loadRagSeen("related-nearly") {
		if strings.HasPrefix(key, "listed:") {
			listed++
		}
	}
	if listed != maxRelatedTitles {
		t.Fatalf("the session remembers %d titles", listed)
	}
	if got = run("related-nearly", "nearly"); got != "" {
		t.Fatalf("the same prompt paged on to the next title:\n%s", got)
	}
	if got = run("related-not", "not"); got != "" {
		t.Fatalf("an unrelated prompt must stay silent, got:\n%s", got)
	}
}

// The session already has the answer. Asking again in other words must not
// repeat it, and must not claim that no record answers the question.
func TestPromptHookKnowsTheAnswerWasGiven(t *testing.T) {
	f := newRelatedFixture(t)
	const again = "Remind me, what is the retry rule for staging uploads in our import worker?"
	if got := f.run("given", "answer"); !strings.Contains(got, "Body of lrn-answer") {
		t.Fatalf("got:\n%s", got)
	}
	got := f.run("given", "answer", again)
	if strings.Contains(got, searchHint) || strings.Contains(got, "Body of") || strings.Contains(got, "lrn-answer") {
		t.Fatalf("an answered question got the hint or a repeated answer:\n%s", got)
	}
	if n := strings.Count(got, "\n- "); n == 0 || n > maxAnsweredTitles {
		t.Fatalf("listed %d titles next to a known answer:\n%s", n, got)
	}
	// Without that history the same words are answered, and a question
	// that only has near misses still says so.
	if got := f.run("fresh", "answer", again); !strings.Contains(got, "Body of lrn-answer") {
		t.Fatalf("fixture should answer the second wording:\n%s", got)
	}
	if got := f.run("given", "nearly", "How often should our import worker rotate staging uploads?"); !strings.HasPrefix(got, searchHint) {
		t.Fatalf("an unanswered question in the same session lost the hint:\n%s", got)
	}
}

// The start of a session can name a record without its text. That must not
// count as having delivered it.
func TestDigestTitleDoesNotBlockTheAnswer(t *testing.T) {
	for _, tc := range []struct {
		name, summary, digest string
		delivered             bool
	}{
		{"title and summary", "Retries are limited.", "Retries are limited.\n  " + pureengine.RecallReadNotice, false},
		{"whole record", "", "Body of lrn-answer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRelatedFixture(t)
			f.summaries["lrn-answer"] = tc.summary
			c := NewClient()
			caller, err := ValidateCaller(c, "", &CallerProof{VerifiedRoot: true, RootID: "digest", SeatID: currentSeatID()})
			if err != nil {
				t.Fatal(err)
			}
			res, err := ConnectContext(c, f.st, caller, ContextArgs{MaxItems: 1000, BudgetTokens: 100000})
			if err != nil || !strings.Contains(res.Text, f.names["lrn-answer"]+" — "+tc.digest) && !strings.Contains(res.Text, f.names["lrn-answer"]+"\n  "+tc.digest) {
				t.Fatalf("%v: digest without the expected entry", err)
			}
			conv, _, err := loadConversation(c, "digest")
			if err != nil || conv == nil {
				t.Fatalf("%v, %v", conv, err)
			}
			ref := pureengine.VersionRef{SpaceID: "sp-related", ObjectID: "lrn-answer", Version: "v1-lrn-answer"}
			if !slices.ContainsFunc(conv.Shown, func(s pureengine.ShownItem) bool { return s.Ref == ref }) {
				t.Fatal("a named record needs withdrawal tracking")
			}
			if got := slices.Contains(conv.Seen, ref); got != tc.delivered {
				t.Fatalf("counted as delivered: %t", got)
			}
			// The first prompt lists the record by title, the next one asks for it.
			seen := loadRagSeen("digest")
			seen["listed:"+ref.String()] = true
			saveRagSeen("digest", seen)
			if got := f.run("digest", "answer"); strings.Contains(got, "Body of lrn-answer") == tc.delivered {
				t.Fatalf("got:\n%s", got)
			}
		})
	}
}

// Old memory notes have no Decision or Learning behind them. A note this
// session was given answers a repeated question just the same.
func TestPickKnowsASeenMemoryAnswers(t *testing.T) {
	sp := &Space{Id: "workspace", Kind: kindPrivate, Bundles: map[string]*BundleState{
		"app": {RootId: "app", Collections: map[string]string{dsMemories: "memories"}},
	}}
	hit := []SearchHit{{Dataset: "memories", RecordId: "scope:note", Score: .95, Data: "Retry twice."}}
	for score, want := range map[float64]bool{.95: true, .40: false} {
		hit[0].Score = score
		picked, related, answered := recallPickWithRelated(nil, sp, "scope", "", "", "How often do we retry imports?", false, hit, .90, map[string]bool{"memories/scope:note": true}, 3, &pureengine.DerivedState{}, nil, nil)
		if len(picked)+len(related) != 0 || answered != want {
			t.Fatalf("score %.2f: picked %v, related %v, answered %t", score, picked, related, answered)
		}
	}
}
