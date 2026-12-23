package pureengine

import (
	"slices"
	"testing"
)

func TestRecallLocationTerms(t *testing.T) {
	for _, literal := range []string{"git worktree add ../example", "open src/worktree.go", "use worktree_id"} {
		if got := locationTerms(literal); got != literal {
			t.Fatalf("rewrote literal %q as %q", literal, got)
		}
	}
	if got := locationTerms("two builds in the same worktree?"); got != "two builds in the same checkout?" {
		t.Fatal(got)
	}
}

func TestRecallDualEvidence(t *testing.T) {
	c := RecallCandidate{SameRepo: true, Cosine: .56, SharedWords: 3, Coverage: .25, ServerScore: .75, Score: .71}
	if !c.supportedByBothLegs(.735, 2) || c.supportedByBothLegs(.76, 2) || c.supportedByBothLegs(.735, 1) {
		t.Fatal("insufficient title support or wrong floor")
	}
	for i, mutate := range []func(*RecallCandidate){
		func(x *RecallCandidate) { x.SameRepo = false },
		func(x *RecallCandidate) { x.Cosine = .49 },
		func(x *RecallCandidate) { x.SharedWords = 2 },
		func(x *RecallCandidate) { x.Coverage = .24 },
		func(x *RecallCandidate) { x.ServerScore = .1 },
	} {
		bad := c
		mutate(&bad)
		if bad.supportedByBothLegs(.735, 2) {
			t.Errorf("weak match %d accepted", i)
		}
	}
}

func TestRecallComparisonEvidence(t *testing.T) {
	const prompt = "Archive an invoice versus deleting it"
	if !comparesBoth(prompt, "Archive or delete an invoice") || comparesBoth(prompt, "Invoice deletion") || comparesBoth(prompt, "Archive invoice") || comparesBoth("archive invoices", "Archive invoices") {
		t.Fatal("only titles covering both concepts qualify")
	}
	// A symptom names what appeared and what was expected. The title
	// that repeats both is not thereby the better answer.
	for _, report := range []string{
		"The export shows the draft title instead of the published title",
		"The export shows the draft title rather than the published title",
	} {
		if comparesBoth(report, "Draft and published titles in the export") {
			t.Fatalf("symptom report treated as a comparison: %q", report)
		}
	}
	if !comparesBoth("The export shows the draft title versus the published title", "Draft and published titles in the export") {
		t.Fatal("fixture title should cover both sides")
	}
}

func TestRecallDifferentKindsCanComplement(t *testing.T) {
	const title = "Envelope serial number format"
	idx := &RecallCorpusIndex{Docs: map[string]*RecallDoc{
		"a": {Kind: "decision", Summary: "Preserve leading zeroes."},
		"b": {Kind: "learning", Summary: "Never preserve leading zeroes."},
	}}
	duplicate := func() bool {
		return IsNearDuplicateDocs(idx, "a", "b", PrecomputeTopicSig("same", title, idx.Docs["a"].Summary), PrecomputeTopicSig("same", title, idx.Docs["b"].Summary))
	}
	if duplicate() {
		t.Fatal("different evidence collapsed")
	}
	idx.Docs["b"].Summary = idx.Docs["a"].Summary
	if !duplicate() {
		t.Fatal("identical summaries repeated")
	}
}

func TestRecallGoverningDecision(t *testing.T) {
	const prompt = "Implement our warehouse export encoder with pallet validation."
	const summary = "Warehouse export fields place pallet numbers first."
	const title = "Warehouse export layout"
	for _, tc := range []struct {
		name, query, ruleTitle, ruleSummary string
		ruleCos, detailCos                  float64
		both, sameRepo, want                bool
	}{
		{"shared subject", prompt, title, summary, .42, .84, true, true, true},
		{"unrelated scope", prompt, title, summary, .42, .84, true, false, false},
		{"generic", "What is a warehouse export encoder with pallet validation?", title, summary, .42, .84, true, true, false},
		{"single leg", prompt, title, summary, .42, .84, false, true, false},
		{"weak detail", prompt, title, summary, .42, .57, true, true, false},
		{"weak rule", prompt, title, summary, .24, .84, true, true, false},
		{"shared title only", prompt, title, "Warehouse export is offline.", .42, .84, true, true, false},
		{"different topic", prompt, "Warehouse deliveries", summary, .42, .84, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := VersionRef{SpaceID: "s", ObjectID: "rule", Version: "v2"}
			detail := VersionRef{SpaceID: "s", ObjectID: "detail", Version: "v1"}
			d := DerivedState{
				Decisions: map[ObjectRef]DecisionView{rule.ObjectRef(): {
					Ref: rule, Title: tc.ruleTitle, Summary: tc.ruleSummary, Applicability: ApplicabilityCurrent,
				}},
				Learnings: map[ObjectRef]LearningView{detail.ObjectRef(): {
					Ref: detail, Title: "Warehouse export pallet validation", Applicability: ApplicabilityCurrent,
				}},
			}
			idx := BuildRecallCorpusIndex("s", &d, nil, nil)
			if !tc.sameRepo {
				idx.Docs["detail"].Repo = "another/repo"
			}
			opts := RecallRankOptions{VectorHits: []RecallServerHit{vec("detail", tc.detailCos), vec("rule", tc.ruleCos)}}
			hits := []RecallServerHit{vec("detail", 1), vec("rule", .96)}
			hits[0].BothLegs = true
			hits[1].BothLegs = tc.both
			hits[1].Data = summary // unverified snippet cannot replace missing summary evidence
			got := RankSpaceRecall(idx, tc.query, hits, opts)
			found := false
			for _, h := range got {
				found = found || h.ObjectID == "rule"
			}
			if found != tc.want || (found && (len(got) != 2 || got[0].ObjectID != "detail")) {
				t.Fatalf("unexpected ranking: %v", rankedIDs(got))
			}
			if tc.want {
				other := VersionRef{SpaceID: "s", ObjectID: "other", Version: "v2"}
				d.Decisions[other.ObjectRef()] = DecisionView{Ref: other, Title: "Warehouse export checks", Summary: summary, Applicability: ApplicabilityCurrent}
				idx = BuildRecallCorpusIndex("s", &d, nil, nil)
				opts.VectorHits = append(opts.VectorHits, vec("other", tc.ruleCos))
				also := vec("other", .94)
				also.BothLegs = true
				got = RankSpaceRecall(idx, tc.query, append(hits, also), opts)
				if len(got) != 1 || got[0].ObjectID != "detail" {
					t.Fatalf("ambiguous prefix must not promote either rule: %v", rankedIDs(got))
				}
			}
		})
	}
}

func TestPortableLeadKeepsCloseMatchFromOtherRepo(t *testing.T) {
	const prompt = "How do we retry failed uploads after lease expiry?"
	idx, opts := learningCorpus(t, map[string]string{
		"portable": "Retry failed uploads after lease expiry in the desktop app",
		"other":    "Retry failed uploads after lease expiry in the mobile app",
	}, 160)
	idx.Docs["portable"].Portable = true
	idx.Docs["other"].Repo = "team/mobile"
	// Portable guidance says nothing about which repository is meant. A
	// record from another one can still hold the specific answer.
	opts.VectorHits = []RecallServerHit{vec("portable", .70), vec("other", .62)}
	if got := rankedIDs(RankSpaceRecall(idx, prompt, nil, opts)); !slices.Equal(got, []string{"portable", "other"}) {
		t.Fatalf("portable lead hid the other close match: %v", got)
	}
	opts.VectorHits[1].Score = .52
	if got := rankedIDs(RankSpaceRecall(idx, prompt, nil, opts)); !slices.Equal(got, []string{"portable"}) {
		t.Fatalf("distant match from another repository returned: %v", got)
	}
}

func TestRecallExplicitDetail(t *testing.T) {
	idx := &RecallCorpusIndex{Docs: map[string]*RecallDoc{
		"rule":      {Kind: "decision", Title: "Warehouse export layout"},
		"detail":    {Kind: "learning", Title: "Pallet validation in warehouse exports"},
		"near":      {Kind: "learning", Title: "Container validation in warehouse exports"},
		"elsewhere": {Kind: "learning", Title: "Pallet validation for train loading"},
	}}
	const prompt = "Implement warehouse exports, including pallet validation."
	if !idx.CoversDetail(prompt, "rule", "detail") || idx.CoversDetail(prompt, "rule", "near") || idx.CoversDetail(prompt, "rule", "elsewhere") || idx.CoversDetail(prompt, "detail", "detail") {
		t.Fatal("only the requested detail for the same subject should bypass relative pruning")
	}
}
