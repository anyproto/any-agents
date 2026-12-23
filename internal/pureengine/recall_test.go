package pureengine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNormalizeAndTokenizeRecall(t *testing.T) {
	q := NormalizeRecallQuery("can we implement this cleanly https://linear.app/anyorg/issue/APP-103/column-filter-matches-all")
	if strings.Contains(q, "https://") || strings.Contains(q, "linear.app") {
		t.Fatalf("expected URL wrapper stripped, got %q", q)
	}
	if !strings.Contains(q, "APP") || !strings.Contains(q, "103") || !strings.Contains(q, "column") || !strings.Contains(q, "filter") {
		t.Fatalf("expected ticket key and slug tokens preserved, got %q", q)
	}

	w1, ids1, _ := TokenizeRecall("select all cmd+a behaviour in grid view")
	_, ids2, _ := TokenizeRecall("Select-all grows from one section to the whole grid")
	if !slices.Contains(ids1, "sc:cmd+a") {
		t.Fatalf("expected sc:cmd+a in %v", ids1)
	}
	if !slices.Contains(w1, "behavior") {
		t.Fatalf("expected British->US stem behavior in %v", w1)
	}
	if !slices.Contains(ids1, "id:selectall") || !slices.Contains(ids2, "id:selectall") {
		t.Fatalf("expected unified id:selectall in both sets: %v vs %v", ids1, ids2)
	}

	_, idsD1, _ := TokenizeRecall("cmd+d duplicate selected rows")
	_, idsD2, _ := TokenizeRecall("Cmd/Ctrl+D duplicates the rows")
	if !slices.Contains(idsD1, "sc:cmd+d") || !slices.Contains(idsD2, "sc:cmd+d") {
		t.Fatalf("expected unified sc:cmd+d: %v vs %v", idsD1, idsD2)
	}

	if IsEligibleRecallPrompt("yes please commit") {
		t.Fatalf("expected short directive prompt ineligible")
	}
	if !IsEligibleRecallPrompt("cmd+f find bar") {
		t.Fatalf("expected shortcut query eligible")
	}
	if !IsEligibleRecallPrompt("can we implement this cleanly https://linear.app/anyorg/issue/APP-103/column-filter-matches-all") {
		t.Fatalf("expected Linear URL prompt eligible")
	}
}

func TestRecallCorpusTokensRemainIndependent(t *testing.T) {
	// Exercise serial and parallel batches with changing token counts.
	for _, count := range []int{20, 300} {
		d := DerivedState{Learnings: make(map[ObjectRef]LearningView)}
		for i := range count {
			ref := VersionRef{SpaceID: "space", ObjectID: fmt.Sprint(i), Version: "v1"}
			d.Learnings[ref.ObjectRef()] = LearningView{
				Ref: ref, Applicability: ApplicabilityCurrent,
				Title:   fmt.Sprintf("report-%d ViewAPI%d alpha", i, i),
				Summary: strings.Repeat("details on loading graph widgets ⌘K ", i%12),
			}
		}
		idx := BuildRecallCorpusIndex("space", &d, nil, nil)
		for ref, view := range d.Learnings {
			doc := idx.Docs[ref.ObjectID]
			w, ids, bi := TokenizeRecall(view.Title + " " + view.Summary)
			if doc == nil || !slices.Equal(doc.Words, w) || !slices.Equal(doc.IDs, ids) || !slices.Equal(doc.Bigrams, bi) {
				t.Fatalf("batch of %d changed tokens for %v", count, ref)
			}
		}
	}
}

func TestRankSpaceRecallFusionAndSpecificityGate(t *testing.T) {
	derived := DerivedState{
		Decisions: map[ObjectRef]DecisionView{},
		Learnings: map[ObjectRef]LearningView{},
	}
	// Seed 38 distinct unrelated filler items so IDF reflects a realistic corpus.
	for i := 0; i < 38; i++ {
		oid := fmt.Sprintf("filler-%02d", i)
		derived.Learnings[ObjectRef{SpaceID: "sp1", ObjectID: oid}] = LearningView{
			Ref:           VersionRef{SpaceID: "sp1", ObjectID: oid, Version: "v1"},
			Title:         fmt.Sprintf("Subsystem topic %c widget alpha%d behavior note", rune('A'+i%26), i),
			Summary:       fmt.Sprintf("Unrelated note about module%d rendering pipeline and state sync.", i),
			Repo:          "anyproto/any-ui",
			Applicability: ApplicabilityCurrent,
		}
	}
	derived.Decisions[ObjectRef{SpaceID: "sp1", ObjectID: "dec-dup"}] = DecisionView{
		Ref:           VersionRef{SpaceID: "sp1", ObjectID: "dec-dup", Version: "v1"},
		Title:         "Cmd/Ctrl+D duplicates the rows inside the current selection",
		Summary:       "Duplicates selected rows through the shared table action.",
		Subject:       SubjectSpec{CanonicalRepoID: "anyproto/any-ui"},
		Applicability: ApplicabilityCurrent,
	}
	derived.Learnings[ObjectRef{SpaceID: "sp1", ObjectID: "lrn-dup"}] = LearningView{
		Ref:           VersionRef{SpaceID: "sp1", ObjectID: "lrn-dup", Version: "v1"},
		Title:         "Cmd/Ctrl+D duplicates the rows inside the current selection",
		Summary:       "Duplicates selected rows through the shared table action.",
		Repo:          "anyproto/any-ui",
		Applicability: ApplicabilityCurrent,
	}
	derived.Learnings[ObjectRef{SpaceID: "sp1", ObjectID: "lrn-generic"}] = LearningView{
		Ref:           VersionRef{SpaceID: "sp1", ObjectID: "lrn-generic", Version: "v1"},
		Title:         "Unit tests for picker tooltips cold load slowly",
		Summary:       "Generic testing note mentioning empty state once.",
		Repo:          "anyproto/any-ui",
		Applicability: ApplicabilityCurrent,
	}
	derived.Decisions[ObjectRef{SpaceID: "sp1", ObjectID: "dec-sel"}] = DecisionView{
		Ref:           VersionRef{SpaceID: "sp1", ObjectID: "dec-sel", Version: "v1"},
		Title:         "Select-all grows from one section to the whole grid",
		Summary:       "Grid row then section then everything with header.",
		Subject:       SubjectSpec{CanonicalRepoID: "anyproto/any-ui"},
		Applicability: ApplicabilityCurrent,
	}

	idx := BuildRecallCorpusIndex("sp1", &derived,
		func(dv DecisionView) bool { return false },
		func(lv LearningView) bool { return false },
	)
	opts := RecallRankOptions{
		IsCollab:            true,
		SoloVault:           true,
		MinScore:            0.90,
		CheckoutRepoMatchFn: func(r string) bool { return r == "anyproto/any-ui" },
		PromptMentionsRepoFn: func(r string) bool {
			return false
		},
		SiblingRepoFn: func(r string) bool { return false },
	}

	// 1. Pure lexical shortcut match (zero server hits) recovers Cmd/Ctrl+D and ranks Decision above Learning.
	res := RankSpaceRecall(idx, "cmd+d duplicate selected rows in table", nil, opts)
	if len(res) < 2 || res[0].ObjectID != "dec-dup" || res[1].ObjectID != "lrn-dup" {
		t.Fatalf("expected [dec-dup, lrn-dup] from pure lexical shortcut fusion, got %+v", res)
	}

	// 2. Hyphenated Select-all unified match succeeds.
	res = RankSpaceRecall(idx, "select all cmd+a behaviour in grid view", nil, opts)
	if len(res) == 0 || res[0].ObjectID != "dec-sel" {
		t.Fatalf("expected dec-sel on 'select all cmd+a behaviour', got %+v", res)
	}

	// 3. Single-word / out-of-corpus negative query with fake server score=1.0 is BLOCKED!
	negRes := RankSpaceRecall(idx, "add unit tests for empty input and nil pointer", []RecallServerHit{
		{ObjectID: "lrn-generic", Dataset: "prop", Scope: "basic", RecordID: "name", Score: 1.0, Data: "Unit tests for picker tooltips cold load slowly"},
	}, opts)
	if len(negRes) != 0 {
		t.Fatalf("expected out-of-corpus negative query blocked despite server=1.0, got %+v", negRes)
	}
}

func TestBuildAndRankRecall3000DocsSpeed(t *testing.T) {
	derived := DerivedState{
		Decisions: make(map[ObjectRef]DecisionView, 750),
		Learnings: make(map[ObjectRef]LearningView, 2250),
	}
	for i := 0; i < 750; i++ {
		oid := fmt.Sprintf("dec-%04d", i)
		derived.Decisions[ObjectRef{SpaceID: "sp1", ObjectID: oid}] = DecisionView{
			Ref:           VersionRef{SpaceID: "sp1", ObjectID: oid, Version: "v1"},
			Title:         fmt.Sprintf("Decision rule %d for sidebar section dragging and widget state", i),
			Summary:       "Keep section state synced across desktop windows and preserve user ordering.",
			Subject:       SubjectSpec{CanonicalRepoID: "anyproto/any-ui", CanonicalAreas: []string{"ui", "editor"}},
			Applicability: ApplicabilityCurrent,
		}
	}
	for i := 0; i < 2250; i++ {
		oid := fmt.Sprintf("lrn-%04d", i)
		derived.Learnings[ObjectRef{SpaceID: "sp1", ObjectID: oid}] = LearningView{
			Ref:           VersionRef{SpaceID: "sp1", ObjectID: oid, Version: "v1"},
			Title:         fmt.Sprintf("Learning trap %d about Lexical caret selection in Chromium module %c", i, rune('A'+i%26)),
			Summary:       "Verify behavior with unit test and isolated live server smoke before opening PR.",
			Repo:          "anyproto/any-ui",
			Areas:         []string{"editor"},
			Applicability: ApplicabilityCurrent,
		}
	}
	t0 := time.Now()
	idx := BuildRecallCorpusIndex("sp1", &derived,
		func(dv DecisionView) bool { return false },
		func(lv LearningView) bool { return false },
	)
	_ = RankSpaceRecall(idx, "lexical caret selection chromium smoke", nil, RecallRankOptions{
		IsCollab:            true,
		SoloVault:           true,
		MinScore:            0.90,
		CheckoutRepoMatchFn: func(r string) bool { return r == "anyproto/any-ui" },
	})
	dur := time.Since(t0)
	t.Logf("3000-doc BuildRecallCorpusIndex+RankSpaceRecall: %s", dur.Round(time.Millisecond))
	if dur >= 250*time.Millisecond {
		t.Fatalf("3000-doc recall index+rank too slow: %s", dur)
	}
}
