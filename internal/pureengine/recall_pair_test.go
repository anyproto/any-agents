package pureengine

import (
	"fmt"
	"slices"
	"testing"
)

func TestRankSpaceRecallPairIsNotANearMiss(t *testing.T) {
	d := DerivedState{
		Decisions: map[ObjectRef]DecisionView{{"s", "rule"}: {Ref: VersionRef{SpaceID: "s", ObjectID: "rule", Version: "v1"}, Title: "Parcel postage", Summary: "Parcel postage costs two credits.", Applicability: ApplicabilityCurrent}},
		Learnings: map[ObjectRef]LearningView{{"s", "extra"}: {Ref: VersionRef{SpaceID: "s", ObjectID: "extra", Version: "v1"}, Title: "Parcel insurance", Summary: "Insurance for fragile items costs one credit.", Applicability: ApplicabilityCurrent}},
	}
	for i := range 160 {
		ref := VersionRef{SpaceID: "s", ObjectID: fmt.Sprintf("padding-%d", i), Version: "v1"}
		d.Learnings[ref.ObjectRef()] = LearningView{Ref: ref, Title: "Filler note about an unrelated module", Applicability: ApplicabilityCurrent}
	}
	srv := []RecallServerHit{vec("rule", 1), vec("extra", .98)}
	srv[0].BothLegs, srv[1].BothLegs = true, true
	verdicts := map[string][]string{}
	var near []RecallScoredHit
	got := RankSpaceRecall(BuildRecallCorpusIndex("s", &d, nil, nil), "Calculate parcel postage. Include parcel insurance for fragile items.", srv, RecallRankOptions{
		VectorHits: []RecallServerHit{vec("rule", .56), vec("extra", .52)},
		Trace: func(c RecallCandidate) {
			verdicts[c.ObjectID] = append(verdicts[c.ObjectID], fmt.Sprintf("%s %.3f %d", c.Verdict, c.Score, c.SharedWords))
		},
		Near: func(h RecallScoredHit) { near = append(near, h) },
	})
	// The second record misses alone and returns as part of the pair.
	if len(got) != 2 || len(verdicts["extra"]) != 2 || len(near) != 0 {
		t.Fatalf("got %v, near %v, verdicts %v", rankedIDs(got), near, verdicts)
	}
}

func TestRankSpaceRecallComplementaryTask(t *testing.T) {
	const prompt = "Calculate parcel postage. Include parcel insurance for fragile items."
	rule := VersionRef{SpaceID: "s", ObjectID: "rule", Version: "v2"}
	extra := VersionRef{SpaceID: "s", ObjectID: "extra", Version: "v1"}
	for _, scenario := range []string{"pair", "reversed", "strong rule", "independent", "ambiguous", "same terms", "incidental", "shared in summary", "single clause", "different subject", "other repo", "out of scope", "summary absent", "search snippet only", "different chunk", "weak", "only one leg", "question", "ticket", "higher threshold", "inactive"} {
		t.Run(scenario, func(t *testing.T) {
			d := DerivedState{
				Decisions: map[ObjectRef]DecisionView{rule.ObjectRef(): {Ref: rule, Title: "Parcel postage", Summary: "Parcel postage costs two credits.", Applicability: ApplicabilityCurrent}},
				Learnings: map[ObjectRef]LearningView{extra.ObjectRef(): {Ref: extra, Title: "Parcel insurance", Summary: "Insurance for fragile items costs one credit.", Applicability: ApplicabilityCurrent}},
			}
			srv := []RecallServerHit{vec("rule", 1), vec("extra", .98)}
			srv[0].BothLegs, srv[1].BothLegs = true, true
			opts := RecallRankOptions{VectorHits: []RecallServerHit{vec("rule", .42), vec("extra", .38)}}
			q := prompt
			m := d.Learnings[extra.ObjectRef()]
			want := false
			switch scenario {
			case "pair":
				want = true
			case "reversed":
				slices.Reverse(srv)
				slices.Reverse(opts.VectorHits)
				want = true
			case "independent":
				opts.VectorHits[0].Score, opts.VectorHits[1].Score = .89, .76
				want = true
			case "strong rule":
				opts.VectorHits[0].Score = .86
				want = true
			case "ambiguous":
				other := m
				other.Ref.ObjectID = "other"
				d.Learnings[other.Ref.ObjectRef()] = other
				h := vec("other", .97)
				h.BothLegs = true
				srv = append(srv, h)
				opts.VectorHits = append(opts.VectorHits, vec("other", .38))
			case "same terms":
				m.Title = "Parcel postage exceptions"
			case "incidental":
				m.Title = "Parcel insurance display"
				m.Summary = "Parcel insurance runs on the dashboard."
			case "shared in summary":
				m.Title = "Fragile items"
				m.Summary = "Buy insurance for each fragile parcel."
				want = true
			case "single clause":
				q = "Calculate parcel postage insurance for fragile items."
			case "different subject":
				m.Title = "Fragile items"
			case "other repo":
				m.Repo = "another"
			case "out of scope":
				opts.IsCollab = true
				opts.SoloVault = true
				opts.CheckoutRepoMatchFn = func(string) bool { return false }
			case "summary absent":
				m.Summary = ""
			case "search snippet only":
				srv[1].Data = m.Summary
				m.Summary = "Miscellaneous"
			case "different chunk":
				srv[1].RecordID = "description"
			case "weak":
				opts.VectorHits[1].Score = .09
			case "only one leg":
				srv[0].BothLegs = false
			case "question":
				q += " Is this a good idea?"
			case "ticket":
				q += " See TASK-117."
			case "higher threshold":
				opts.MinScore = .95
			case "inactive":
				m.Applicability = ""
			}
			d.Learnings[m.Ref.ObjectRef()] = m
			idx := BuildRecallCorpusIndex("s", &d, nil, nil)
			hits := RankSpaceRecall(idx, q, srv, opts)
			got := rankedIDs(hits)
			if want && len(hits) == 2 && (hits[0].Companion != hits[1].ObjectID || hits[1].Companion != hits[0].ObjectID) {
				t.Fatal("lost relationship between the two passages")
			}
			if (want && !slices.Equal(got, []string{"rule", "extra"})) || (!want && len(got) != 0) {
				t.Fatalf("got %v, want pair %v", got, want)
			}
		})
	}
}
