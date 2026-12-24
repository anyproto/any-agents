package pureengine

// Adversarial unit and fuzz tests for the pure projection engine.
//
// All identifiers are prefixed `advt` / `TestAdv_` / `FuzzAdv_` to avoid
// collisions with adversarial_fuzz_test.go (prefix `advx`).

import (
	"encoding/json"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"sync"
	"testing"
)

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

const (
	advtSp  = "spA"
	advtSp2 = "spB"
)

var advtExport = []string{"export"}

func advtDefect(t *testing.T, format string, args ...any) {
	t.Helper()
	msg := fmt.Sprintf(format, args...)
	t.Log("DEFECT: " + msg)
	t.Error(msg)
}

func advtGrant(sp string) SignedFact {
	return makeOwnershipGrant(sp, "term1", "owner", nil, true, 3, "owner", "sam", "jo")
}

func advtM(title, summary, key string, areas, sup []string, created int64) *DecisionMaterialPayload {
	return fullMaterial(title, summary, "body "+title, "p1", "repo1", key, areas, sup, created)
}

func advtClone(m *DecisionMaterialPayload) *DecisionMaterialPayload {
	c := *m
	c.Areas = slices.Clone(m.Areas)
	c.Supersedes = slices.Clone(m.Supersedes)
	return &c
}

func advtCID(obj, matVer, signer string) string { return "c_" + obj + "_" + matVer + "_" + signer }

func advtAccept(sp, obj, matVer, signer string, basis ReviewBasis) []SignedFact {
	st, cm := makeReviewStageAndCommit(sp, obj, "s_"+obj+"_"+matVer+"_"+signer, advtCID(obj, matVer, signer),
		signer, ActorHuman, matVer, ReviewActionAccept, StatusAccepted, []string{matVer}, basis)
	return []SignedFact{st, cm}
}

func advtRejectID(obj, signer string) string { return "cr_" + obj + "_" + signer }

func advtReject(sp, obj, matVer, signer string, prior []string) []SignedFact {
	st, cm := makeReviewStageAndCommit(sp, obj, "sr_"+obj+"_"+signer, advtRejectID(obj, signer),
		signer, ActorHuman, matVer, ReviewActionReject, StatusRejected, prior, ReviewBasis{PriorStatusChanges: prior})
	return []SignedFact{st, cm}
}

func advtControls(sp, proj, ver, signer, term string, parents []string, rev, auth *ControlChoice) SignedFact {
	return SignedFact{
		Key:            FactKey{Kind: FactOwnerControlsSigned, SpaceID: sp, ObjectID: proj, Version: ver},
		Signer:         signer,
		Actor:          ActorHuman,
		ParentVersions: parents,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID: proj, OwnerTerm: term, DescendsFromOwnerTerm: true, HeldGrantAtSign: true,
			Reviewers: rev, Authors: auth,
		},
	}
}

func advtList(accts ...string) *ControlChoice {
	return &ControlChoice{Mode: ChoiceList, Accounts: accts}
}

func advtDefault() *ControlChoice { return &ControlChoice{Mode: ChoiceDefault} }

func advtFacts(groups ...any) []SignedFact {
	var out []SignedFact
	for _, g := range groups {
		switch v := g.(type) {
		case SignedFact:
			out = append(out, v)
		case []SignedFact:
			out = append(out, v...)
		default:
			panic(fmt.Sprintf("advtFacts: unsupported %T", g))
		}
	}
	return out
}

func advtStateJSON(t *testing.T, s DerivedState, e []EffectRequest) string {
	t.Helper()
	b, err := json.Marshal(struct {
		S DerivedState
		E []EffectRequest
	}{s, e})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// advtConverge projects the facts forward, reversed+duplicated (via the existing
// helper) and under several seeded shuffles, failing on any divergence.
func advtConverge(t *testing.T, facts []SignedFact, ext ExtrinsicInputs) DerivedState {
	t.Helper()
	s, e := assertOrderIndependentConvergence(t, facts, ext)
	want := advtStateJSON(t, s, e)
	for seed := int64(1); seed <= 4; seed++ {
		cp := slices.Clone(facts)
		r := rand.New(rand.NewSource(seed))
		r.Shuffle(len(cp), func(i, j int) { cp[i], cp[j] = cp[j], cp[i] })
		s2, e2 := Project(NewFactSet(cp...), ext)
		if got := advtStateJSON(t, s2, e2); got != want {
			t.Fatalf("CONVERGENCE FAILURE under shuffle seed %d", seed)
		}
	}
	return s
}

func advtApp(s DerivedState, sp, id string) Applicability {
	return s.Decisions[ObjectRef{SpaceID: sp, ObjectID: id}].Applicability
}

func advtDigestHas(d DigestResult, id string) bool {
	for _, it := range d.Items {
		if it.Ref.ObjectID == id {
			return true
		}
	}
	return false
}

func advtPendingKind(s DerivedState, k PendingKind) []PendingItem {
	var out []PendingItem
	for _, p := range s.Pending {
		if p.Kind == k {
			out = append(out, p)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// 1. A <- B <- C with B finally rejected (01 §7 "Find the heads", 02 §5
//    "Repairing stored status" lines 698-702, 05 §4.3 row "Accept B over A,
//    then C over B before confirming a late rejection of B").
// ---------------------------------------------------------------------------

func advtChainFacts(sp, key string, cSigner string) (base []SignedFact, accC []SignedFact, rejB []SignedFact) {
	g := advtGrant(sp)
	A := makeDecisionMat(sp, "A", "a1", "sam", ActorHuman, nil, advtM("A", "tabs", key, advtExport, nil, 10))
	B := makeDecisionMat(sp, "B", "b1", "sam", ActorHuman, nil, advtM("B", "commas", key, advtExport, []string{"A"}, 20))
	C := makeDecisionMat(sp, "C", "c1", cSigner, ActorHuman, nil, advtM("C", "pipes", key, advtExport, []string{"B"}, 30))
	base = advtFacts(g, A, B, C,
		advtAccept(sp, "A", "a1", "sam", ReviewBasis{}),
		advtAccept(sp, "B", "b1", "sam", ReviewBasis{Predecessors: []VersionRef{{SpaceID: sp, ObjectID: "A", Version: "a1"}}}),
	)
	accC = advtAccept(sp, "C", "c1", cSigner, ReviewBasis{Predecessors: []VersionRef{{SpaceID: sp, ObjectID: "B", Version: "b1"}}})
	rejB = advtReject(sp, "B", "b1", "owner", []string{advtCID("B", "b1", "sam")})
	return
}

func TestAdv_ChainABC_Keyless_FinalRejectionOfBMakesAAndCCompete(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	base, accC, rejB := advtChainFacts(sp, "", "jo")

	// Order 1: C accepted, B not yet rejected -> C is the single current rule.
	s1 := advtConverge(t, advtFacts(base, accC), ext)
	if advtApp(s1, sp, "C") != ApplicabilityCurrent || advtApp(s1, sp, "A") != ApplicabilityHistorical {
		advtDefect(t, "keyless chain before rejection: want C current, A historical; got A=%s B=%s C=%s",
			advtApp(s1, sp, "A"), advtApp(s1, sp, "B"), advtApp(s1, sp, "C"))
	}

	// Order 2: B rejected before C's acceptance syncs -> A is current again (C is a proposal).
	s2 := advtConverge(t, advtFacts(base, rejB), ext)
	if advtApp(s2, sp, "A") != ApplicabilityCurrent {
		advtDefect(t, "keyless chain, B rejected, C unaccepted: want A current; got A=%s", advtApp(s2, sp, "A"))
	}

	// Full set (either sync order): A and C are independently valid and MUST compete.
	s3 := advtConverge(t, advtFacts(base, accC, rejB), ext)
	a, c := s3.Decisions[ObjectRef{SpaceID: sp, ObjectID: "A"}], s3.Decisions[ObjectRef{SpaceID: sp, ObjectID: "C"}]
	if a.Applicability != ApplicabilityWithheld || c.Applicability != ApplicabilityWithheld {
		advtDefect(t, "keyless A<-B<-C with B finally rejected: spec 01 §7 L362-364 / 02 L698-702 require A and C to compete (both withheld); got A=%s (subject %q) C=%s (subject %q). decisions.go:2295-2335 roots the rejected B (adj excludes rejected sources) so C inherits B's keyless subject instead of A's lineage",
			a.Applicability, a.SubjectID, c.Applicability, c.SubjectID)
	}
	if a.SubjectID != c.SubjectID {
		advtDefect(t, "keyless lineage split: A and C must share the original root's subject (02 §5 table 'Replacement: subject of the original root'); got %q vs %q", a.SubjectID, c.SubjectID)
	}
	if advtDigestHas(s3.DefaultDigest, "A") || advtDigestHas(s3.DefaultDigest, "C") {
		advtDefect(t, "keyless A<-B<-C: neither A nor C may guide work until reviewed, digest has %+v", s3.DefaultDigest.Items)
	}
}

func TestAdv_ChainABC_Keyed_AuthorExcludedCDoesNotReviveA(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	base, accC, rejB := advtChainFacts(sp, "sep", "jo")
	ctl := advtControls(sp, "p1", "ctl1", "owner", "term1", nil, advtDefault(), advtList("owner", "sam"))

	// Without B rejection: C is the sole head but its author is excluded -> NO fallback to A.
	s1 := advtConverge(t, advtFacts(base, accC, ctl), ext)
	if advtApp(s1, sp, "A") == ApplicabilityCurrent || advtDigestHas(s1.DefaultDigest, "A") || advtDigestHas(s1.DefaultDigest, "C") {
		advtDefect(t, "author-excluded winner C must suppress A without fallback (01 §10 'Never fall back'); A=%s digest=%+v", advtApp(s1, sp, "A"), s1.DefaultDigest.Items)
	}
	// With B finally rejected: A and C compete (withheld) regardless of C's author.
	for _, order := range [][]SignedFact{advtFacts(base, accC, rejB, ctl), advtFacts(rejB, ctl, accC, base)} {
		s := advtConverge(t, order, ext)
		if advtApp(s, sp, "A") != ApplicabilityWithheld || advtApp(s, sp, "C") != ApplicabilityWithheld {
			advtDefect(t, "keyed A<-B<-C, B rejected, C author-excluded: want A,C withheld; got A=%s C=%s", advtApp(s, sp, "A"), advtApp(s, sp, "C"))
		}
		if advtDigestHas(s.DefaultDigest, "A") || advtDigestHas(s.DefaultDigest, "C") {
			advtDefect(t, "digest must contain neither A nor C, got %+v", s.DefaultDigest.Items)
		}
	}
}

func TestAdv_ChainABC_Keyed_AMaterialEditedNothingCurrent(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	base, accC, rejB := advtChainFacts(sp, "sep", "jo")
	a2m := advtM("A", "spaces", "sep", advtExport, nil, 10)
	a2 := makeDecisionMat(sp, "A", "a2", "jo", ActorHuman, []string{"a1"}, a2m)
	for name, facts := range map[string][]SignedFact{
		"noReject": advtFacts(base, accC, a2),
		"rejectB":  advtFacts(base, accC, rejB, a2),
	} {
		s := advtConverge(t, facts, ext)
		for _, id := range []string{"A", "B", "C"} {
			if advtApp(s, sp, id) == ApplicabilityCurrent {
				advtDefect(t, "%s: offline edit of A's material after approval must reopen review through the chain (02 L558-574), but %s is current", name, id)
			}
		}
	}
}

// ---------------------------------------------------------------------------
// 2. Post-approval any.description (summary) edits (02 L558-568, 05 L440,
//    04 §6 control 4).
// ---------------------------------------------------------------------------

func TestAdv_DescriptionOnlyEdits(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	g := advtGrant(sp)
	m1 := advtM("D", "Use tabs", "sep", []string{"ui", "chat"}, nil, 10)
	d1 := makeDecisionMat(sp, "D", "d1", "sam", ActorHuman, nil, m1)
	acc := advtAccept(sp, "D", "d1", "sam", ReviewBasis{})

	edit := func(ver string, parents []string, mut func(m *DecisionMaterialPayload)) SignedFact {
		m := advtClone(m1)
		mut(m)
		return makeDecisionMat(sp, "D", ver, "jo", ActorHuman, parents, m)
	}

	cases := []struct {
		name  string
		extra []SignedFact
		want  Applicability
	}{
		{"cleared_to_absent_or_empty", []SignedFact{edit("d2", []string{"d1"}, func(m *DecisionMaterialPayload) { m.Summary = "" })}, ApplicabilityWithheld},
		{"changed_then_reverted", []SignedFact{
			edit("d2", []string{"d1"}, func(m *DecisionMaterialPayload) { m.Summary = "Use commas" }),
			edit("d3", []string{"d2"}, func(m *DecisionMaterialPayload) {}),
		}, ApplicabilityWithheld},
		{"concurrent_offline_summary_edit", []SignedFact{edit("d2x", nil, func(m *DecisionMaterialPayload) { m.Summary = "Use commas" })}, ApplicabilityWithheld},
		{"partial_read_of_summary_is_unknown", []SignedFact{edit("d2", []string{"d1"}, func(m *DecisionMaterialPayload) {
			m.Summary = ""
			m.SummaryPresent = false
			m.MaterialFieldsComplete = false
		})}, ApplicabilityUnknown},
		{"area_reorder_dup_only_is_equivalent", []SignedFact{edit("d2", []string{"d1"}, func(m *DecisionMaterialPayload) { m.Areas = []string{"chat", "ui", "ui"} })}, ApplicabilityCurrent},
		{"title_only", []SignedFact{edit("d2", []string{"d1"}, func(m *DecisionMaterialPayload) { m.Title = "D (renamed)" })}, ApplicabilityWithheld},
		{"repo_only", []SignedFact{edit("d2", []string{"d1"}, func(m *DecisionMaterialPayload) { m.Repo = "repo2" })}, ApplicabilityWithheld},
		{"project_binding_only", []SignedFact{edit("d2", []string{"d1"}, func(m *DecisionMaterialPayload) { m.ProjectID = "p2" })}, ApplicabilityWithheld},
		{"supersedes_only", []SignedFact{edit("d2", []string{"d1"}, func(m *DecisionMaterialPayload) { m.Supersedes = []string{"Zed"} })}, ApplicabilityWithheld},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := advtConverge(t, advtFacts(g, d1, acc, tc.extra), ext)
			got := advtApp(s, sp, "D")
			if got != tc.want {
				advtDefect(t, "summary/material edit %s: want %s got %s (reason %q)", tc.name, tc.want, got, s.Decisions[ObjectRef{SpaceID: sp, ObjectID: "D"}].Reason)
			}
			if tc.want != ApplicabilityCurrent && advtDigestHas(s.DefaultDigest, "D") {
				advtDefect(t, "%s: edited Decision must not enter digest", tc.name)
			}
			if tc.want == ApplicabilityWithheld && len(advtPendingKind(s, PendingMaterialEditAfterReview)) == 0 {
				advtDefect(t, "%s: post-approval edit must reopen D17 (material_edit_after_review pending)", tc.name)
			}
		})
	}

	// A fresh acceptance of the edited summary restores current at the NEW revision.
	e2 := edit("d2", []string{"d1"}, func(m *DecisionMaterialPayload) { m.Summary = "Use commas" })
	reacc := advtAccept(sp, "D", "d2", "sam", ReviewBasis{PriorStatusChanges: []string{advtCID("D", "d1", "sam")}})
	// make the re-acceptance stage causally after the first commit
	reacc[0].ParentVersions = []string{"d2", advtCID("D", "d1", "sam")}
	s := advtConverge(t, advtFacts(g, d1, acc, e2, reacc), ext)
	dv := s.Decisions[ObjectRef{SpaceID: sp, ObjectID: "D"}]
	if dv.Applicability != ApplicabilityCurrent || dv.Ref.Version != "d2" || dv.Summary != "Use commas" {
		advtDefect(t, "fresh re-acceptance of edited summary must be current at d2, got %s @%s %q", dv.Applicability, dv.Ref.Version, dv.Summary)
	}
}

// ---------------------------------------------------------------------------
// 3. ownerTerm Sam -> Jo -> Sam (02 L434-458, 04 §6 control 2).
// ---------------------------------------------------------------------------

func TestAdv_OwnerTermBounceSamJoSam(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	t1 := makeOwnershipGrant(sp, "t1", "sam", nil, true, 3, "sam", "jo", "pat")
	t2 := makeOwnershipGrant(sp, "t2", "jo", []string{"t1"}, true, 3, "sam", "jo", "pat")
	t3 := makeOwnershipGrant(sp, "t3", "sam", []string{"t2"}, true, 3, "sam", "jo", "pat")
	D := makeDecisionMat(sp, "D", "d1", "pat", ActorHuman, nil, advtM("D", "tabs", "sep", advtExport, nil, 10))
	accD := advtAccept(sp, "D", "d1", "sam", ReviewBasis{})
	samT1 := advtControls(sp, "p1", "c_t1", "sam", "t1", nil, advtList("sam"), nil)

	t.Run("term1_list_not_reused_in_term3", func(t *testing.T) {
		s := advtConverge(t, advtFacts(t1, t2, t3, D, accD, samT1), ext)
		if s.Spaces[sp].Status != ApplicabilityWithheld || advtApp(s, sp, "D") == ApplicabilityCurrent {
			advtDefect(t, "Sam->Jo->Sam without a term-3 choice must withhold (02 L452-458); space=%s D=%s", s.Spaces[sp].Status, advtApp(s, sp, "D"))
		}
	})
	t.Run("jo_term2_list_does_not_leak_into_term3", func(t *testing.T) {
		joT2 := advtControls(sp, "p1", "c_t2", "jo", "t2", nil, advtList("jo"), nil)
		samT3 := advtControls(sp, "p1", "c_t3", "sam", "t3", []string{"c_t2"}, advtDefault(), advtDefault())
		s := advtConverge(t, advtFacts(t1, t2, t3, D, accD, samT1, joT2, samT3), ext)
		if advtApp(s, sp, "D") != ApplicabilityCurrent || s.Spaces[sp].CurrentTerm != "t3" {
			advtDefect(t, "term-3 explicit default must apply alone; D=%s term=%s reviewers=%+v", advtApp(s, sp, "D"), s.Spaces[sp].CurrentTerm, s.Spaces[sp].Reviewers)
		}
	})
	t.Run("pre_promotion_writer_edit_ignored", func(t *testing.T) {
		joPre := advtControls(sp, "p1", "c_jo_pre", "jo", "t1", nil, advtList("jo"), nil)
		joT2 := advtControls(sp, "p1", "c_t2", "jo", "t2", []string{"c_jo_pre"}, advtDefault(), advtDefault())
		s := advtConverge(t, advtFacts(t1, t2, D, accD, joPre, joT2), ext)
		if advtApp(s, sp, "D") != ApplicabilityCurrent {
			advtDefect(t, "Jo's pre-promotion list must be ignored even after Jo becomes owner (02 L445); D=%s reviewers=%+v", advtApp(s, sp, "D"), s.Spaces[sp].Reviewers)
		}
	})
	t.Run("concurrent_choices_same_term", func(t *testing.T) {
		a := advtControls(sp, "p1", "c_t3a", "sam", "t3", nil, advtDefault(), nil)
		b := advtControls(sp, "p1", "c_t3b", "sam", "t3", nil, advtList("sam"), nil)
		s := advtConverge(t, advtFacts(t1, t2, t3, D, accD, a, b), ext)
		if s.Spaces[sp].Status != ApplicabilityWithheld || len(advtPendingKind(s, PendingOwnerControlsConflict)) == 0 {
			advtDefect(t, "concurrent term-3 choices must withhold + owner_controls_conflict; status=%s", s.Spaces[sp].Status)
		}
	})
	t.Run("reviewer_removed_in_term3", func(t *testing.T) {
		samT3 := advtControls(sp, "p1", "c_t3", "sam", "t3", nil, advtList("jo"), advtDefault())
		s := advtConverge(t, advtFacts(t1, t2, t3, D, accD, samT3), ext)
		if advtApp(s, sp, "D") != ApplicabilityWithheld {
			advtDefect(t, "today's reviewers restriction excluding Sam must withhold Sam's acceptance (02 L427-430); D=%s", advtApp(s, sp, "D"))
		}
	})
}

// ---------------------------------------------------------------------------
// 4. Competing keyless rootAssignments (02 L347-392).
// ---------------------------------------------------------------------------

func advtRootFacts(sp string) (base, yp, rejE []SignedFact, subjK, subjL SubjectSpec) {
	g := advtGrant(sp)
	subjK = SubjectSpec{SpaceID: sp, ProjectID: "p1", CanonicalRepoID: "repo1", CanonicalAreas: advtExport, Key: "K"}
	subjL = SubjectSpec{SpaceID: sp, ProjectID: "p1", CanonicalRepoID: "repo1", CanonicalAreas: advtExport, Key: "L"}
	mk := func(id, signer string, key string, sup []string, c int64) SignedFact {
		return makeDecisionMat(sp, id, id+"1", signer, ActorHuman, nil, advtM(id, "s"+id, key, advtExport, sup, c))
	}
	base = advtFacts(g,
		mk("X", "sam", "", nil, 10), advtAccept(sp, "X", "X1", "sam", ReviewBasis{}),
		mk("Y", "sam", "", nil, 20), advtAccept(sp, "Y", "Y1", "sam", ReviewBasis{}),
		mk("Z", "jo", "", nil, 30), advtAccept(sp, "Z", "Z1", "jo", ReviewBasis{}),
		mk("D", "sam", "K", []string{"X", "Y"}, 40), advtAccept(sp, "D", "D1", "sam", ReviewBasis{RootAssignments: []RootAssignment{
			{SpaceID: sp, RootID: "X", SubjectKey: subjK}, {SpaceID: sp, RootID: "Y", SubjectKey: subjK}}}),
		mk("E", "jo", "L", []string{"Y", "Z"}, 45), advtAccept(sp, "E", "E1", "jo", ReviewBasis{RootAssignments: []RootAssignment{
			{SpaceID: sp, RootID: "Y", SubjectKey: subjL}, {SpaceID: sp, RootID: "Z", SubjectKey: subjL}}}),
	)
	yp = advtFacts(mk("Yp", "sam", "", []string{"Y"}, 35), advtAccept(sp, "Yp", "Yp1", "sam", ReviewBasis{}))
	st, cm := makeReviewStageAndCommit(sp, "E", "sre", "cre", "owner", ActorHuman, "E1", ReviewActionReject, StatusRejected,
		[]string{advtCID("E", "E1", "jo")}, ReviewBasis{
			PriorStatusChanges:     []string{advtCID("E", "E1", "jo")},
			CompetingReviewChanges: []string{advtCID("D", "D1", "sam"), advtCID("E", "E1", "jo")},
			RemainingAssignments:   []RootAssignment{{SpaceID: sp, RootID: "X", SubjectKey: subjK}, {SpaceID: sp, RootID: "Y", SubjectKey: subjK}},
		})
	rejE = []SignedFact{st, cm}
	return
}

func TestAdv_RootAssignments_LateSiblingBeforeAndAfterRejection(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	base, yp, rejE, _, _ := advtRootFacts(sp)

	sNoYp := advtConverge(t, advtFacts(base, rejE), ext)
	if advtApp(sNoYp, sp, "D") != ApplicabilityCurrent || advtApp(sNoYp, sp, "Z") != ApplicabilityCurrent {
		advtDefect(t, "after final rejection of E without Y': D must be K's single head and Z independent; D=%s Z=%s X=%s Y=%s",
			advtApp(sNoYp, sp, "D"), advtApp(sNoYp, sp, "Z"), advtApp(sNoYp, sp, "X"), advtApp(sNoYp, sp, "Y"))
	}
	// Y' arriving before the rejection or after it yields the identical set.
	for name, facts := range map[string][]SignedFact{
		"YpBeforeRej": advtFacts(base, yp, rejE),
		"YpAfterRej":  advtFacts(rejE, base, yp),
	} {
		s := advtConverge(t, facts, ext)
		if advtApp(s, sp, "D") != ApplicabilityWithheld || advtApp(s, sp, "Yp") != ApplicabilityWithheld || advtApp(s, sp, "Z") != ApplicabilityCurrent {
			advtDefect(t, "%s: D and late sibling Y' must compete under K, Z independent; D=%s Yp=%s Z=%s", name, advtApp(s, sp, "D"), advtApp(s, sp, "Yp"), advtApp(s, sp, "Z"))
		}
	}
	// Disputed rejection of E (concurrent re-accept vs reject, neither citing the other) keeps all withheld.
	st, cm := makeReviewStageAndCommit(sp, "E", "sre2", "cre2", "jo", ActorHuman, "E1", ReviewActionAccept, StatusAccepted,
		[]string{advtCID("E", "E1", "jo")}, ReviewBasis{PriorStatusChanges: []string{advtCID("E", "E1", "jo")}})
	s := advtConverge(t, advtFacts(base, yp, rejE, st, cm), ext)
	for _, id := range []string{"X", "Y", "Z", "D", "E", "Yp"} {
		if advtApp(s, sp, id) == ApplicabilityCurrent {
			advtDefect(t, "pending/disputed rejection of E must keep affected subjects withheld (02 L388); %s is current", id)
		}
	}
}

func TestAdv_RootAssignments_CrossSpaceAssignmentCannotRegroupForeignRoot(t *testing.T) {
	ext := sharedExtrinsic(advtSp, "sam")
	ext.ReadableSpaces[advtSp2] = SpaceAccess{CanRead: true, CanWrite: true, Role: RoleOwner, IsShared: true, MemberCount: 2}
	g1 := advtGrant(advtSp)
	g2 := makeOwnershipGrant(advtSp2, "termB", "mallory", nil, true, 2, "mallory", "sam")
	X := makeDecisionMat(advtSp, "X", "x1", "sam", ActorHuman, nil, advtM("X", "keyless X", "", advtExport, nil, 10))
	Y := makeDecisionMat(advtSp, "Y", "y1", "sam", ActorHuman, nil, advtM("Y", "keyed Y", "K", advtExport, nil, 20))
	R := makeDecisionMat(advtSp2, "R", "r1", "mallory", ActorHuman, nil, advtM("R", "hijack", "", advtExport, nil, 30))
	subjKInA := SubjectSpec{SpaceID: advtSp, ProjectID: "p1", CanonicalRepoID: "repo1", CanonicalAreas: advtExport, Key: "K"}
	accR := advtAccept(advtSp2, "R", "r1", "mallory", ReviewBasis{RootAssignments: []RootAssignment{{SpaceID: advtSp, RootID: "X", SubjectKey: subjKInA}}})
	s := advtConverge(t, advtFacts(g1, g2, X, Y, R,
		advtAccept(advtSp, "X", "x1", "sam", ReviewBasis{}), advtAccept(advtSp, "Y", "y1", "sam", ReviewBasis{}), accR), ext)
	if advtApp(s, advtSp, "X") != ApplicabilityCurrent || advtApp(s, advtSp, "Y") != ApplicabilityCurrent {
		advtDefect(t, "a review in space %s assigned root %s/X to key K (02 L340-345: assignment only within the same verified scope; L358 claims indexed by (space, root)); X and Y must stay independent+current, got X=%s Y=%s (decisions.go:1934-1955 accepts ra.SpaceID from a foreign space)",
			advtSp2, advtSp, advtApp(s, advtSp, "X"), advtApp(s, advtSp, "Y"))
	}
}

// ---------------------------------------------------------------------------
// 5. Never-accepted self-link draft P naming itself & A (02 L620-630).
// ---------------------------------------------------------------------------

func TestAdv_SelfLinkDraftQuarantinedThenOfflineAcceptanceWithholds(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	for _, key := range []string{"sep", ""} {
		t.Run("key="+key, func(t *testing.T) {
			g := advtGrant(sp)
			A := makeDecisionMat(sp, "A", "a1", "sam", ActorHuman, nil, advtM("A", "tabs", key, advtExport, nil, 10))
			P := makeDecisionMat(sp, "P", "p1", "jo", ActorHuman, nil, advtM("P", "commas", key, advtExport, []string{"P", "A"}, 20))
			base := advtFacts(g, A, P, advtAccept(sp, "A", "a1", "sam", ReviewBasis{}))
			s1 := advtConverge(t, base, ext)
			pv := s1.Decisions[ObjectRef{SpaceID: sp, ObjectID: "P"}]
			if !pv.QuarantinedDraft || advtApp(s1, sp, "A") != ApplicabilityCurrent {
				advtDefect(t, "never-accepted self-link draft must be quarantined alone and leave A current; P quarantined=%v A=%s", pv.QuarantinedDraft, advtApp(s1, sp, "A"))
			}
			accP := advtAccept(sp, "P", "p1", "sam", ReviewBasis{Predecessors: []VersionRef{{SpaceID: sp, ObjectID: "A", Version: "a1"}}})
			for _, facts := range [][]SignedFact{advtFacts(base, accP), advtFacts(accP, base)} {
				s2 := advtConverge(t, facts, ext)
				if advtApp(s2, sp, "A") == ApplicabilityCurrent || advtApp(s2, sp, "P") == ApplicabilityCurrent {
					advtDefect(t, "offline acceptance of self-linking P must withhold the subject (02 L629); A=%s P=%s", advtApp(s2, sp, "A"), advtApp(s2, sp, "P"))
				}
				if len(advtPendingKind(s2, PendingMalformedLinkRecovery)) == 0 {
					advtDefect(t, "accepted self-link must raise malformed_link_recovery pending")
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// 6. Accepted mutual cycle A <-> B (+K), recovery via excludedEdges (02 L618-686).
// ---------------------------------------------------------------------------

func TestAdv_MutualCycleSameAreaRecoveryAndCompetingRecoveries(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	g := advtGrant(sp)
	K := makeDecisionMat(sp, "K", "k1", "sam", ActorHuman, nil, advtM("K", "k", "sep", advtExport, nil, 5))
	A := makeDecisionMat(sp, "A", "a1", "sam", ActorHuman, nil, advtM("A", "a", "sep", advtExport, []string{"B"}, 10))
	B := makeDecisionMat(sp, "B", "b1", "jo", ActorHuman, nil, advtM("B", "b", "sep", advtExport, []string{"A", "K"}, 20))
	base := advtFacts(g, K, A, B,
		advtAccept(sp, "K", "k1", "sam", ReviewBasis{}), advtAccept(sp, "A", "a1", "sam", ReviewBasis{}), advtAccept(sp, "B", "b1", "jo", ReviewBasis{}))
	s0 := advtConverge(t, base, ext)
	for _, id := range []string{"A", "B", "K"} {
		if advtApp(s0, sp, id) != ApplicabilityWithheld {
			advtDefect(t, "accepted A<->B cycle must withhold the whole subject incl. K; %s=%s", id, advtApp(s0, sp, id))
		}
	}
	exposedK := false
	for _, p := range advtPendingKind(s0, PendingMalformedLinkRecovery) {
		for _, h := range p.ExposedHeads {
			if h.ObjectID == "K" {
				exposedK = true
			}
		}
	}
	if !exposedK {
		advtDefect(t, "preview must expose K once both internal links are excluded (02 L669-671); pending=%+v", s0.Pending)
	}

	edges := []ExcludedEdge{
		{SourceObjectID: "A", SourceVersion: "a1", LinkChangeID: "a1", TargetObjectID: "B"},
		{SourceObjectID: "B", SourceVersion: "b1", LinkChangeID: "b1", TargetObjectID: "A"},
	}
	mkRec := func(id string, ex []ExcludedEdge) []SignedFact {
		m := makeDecisionMat(sp, id, id+"1", "sam", ActorHuman, nil, advtM(id, "recover", "sep", advtExport, []string{"A", "B", "K"}, 40))
		return advtFacts(m, advtAccept(sp, id, id+"1", "sam", ReviewBasis{ExcludedEdges: ex}))
	}
	s1 := advtConverge(t, advtFacts(base, mkRec("D", edges)), ext)
	if advtApp(s1, sp, "D") != ApplicabilityCurrent {
		advtDefect(t, "checked recovery D over A,B,K with both internal links excluded must be current; D=%s reason=%q", advtApp(s1, sp, "D"), s1.Decisions[ObjectRef{SpaceID: sp, ObjectID: "D"}].Reason)
	}
	for _, id := range []string{"A", "B", "K"} {
		if advtApp(s1, sp, id) != ApplicabilityHistorical {
			advtDefect(t, "after recovery %s must be historical, got %s", id, advtApp(s1, sp, id))
		}
	}
	// Competing identical recoveries compete as ordinary heads.
	s2 := advtConverge(t, advtFacts(base, mkRec("D", edges), mkRec("D2", edges)), ext)
	if advtApp(s2, sp, "D") == ApplicabilityCurrent || advtApp(s2, sp, "D2") == ApplicabilityCurrent {
		advtDefect(t, "identical concurrent recoveries must compete (02 L661-662); D=%s D2=%s", advtApp(s2, sp, "D"), advtApp(s2, sp, "D2"))
	}
	// Incompatible exclusions over the same source withhold all.
	s3 := advtConverge(t, advtFacts(base, mkRec("D", edges), mkRec("D3", edges[1:])), ext)
	if advtApp(s3, sp, "D") == ApplicabilityCurrent || advtApp(s3, sp, "D3") == ApplicabilityCurrent {
		advtDefect(t, "incompatible recoveries sharing source B must withhold all (02 L662-664); D=%s D3=%s", advtApp(s3, sp, "D"), advtApp(s3, sp, "D3"))
	}
	// A recovery that is finally rejected contributes no exclusions.
	rejD := advtReject(sp, "D", "D1", "owner", []string{advtCID("D", "D1", "sam")})
	s4 := advtConverge(t, advtFacts(base, mkRec("D", edges), rejD), ext)
	if advtApp(s4, sp, "A") == ApplicabilityCurrent || advtApp(s4, sp, "B") == ApplicabilityCurrent || advtApp(s4, sp, "K") == ApplicabilityCurrent {
		advtDefect(t, "rejected recovery must leave damage uncovered (02 L658-659); A=%s B=%s K=%s", advtApp(s4, sp, "A"), advtApp(s4, sp, "B"), advtApp(s4, sp, "K"))
	}
}

func TestAdv_MutualCycleDistinctAreasRecoverIndependently(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	g := advtGrant(sp)
	storage := []string{"storage"}
	K := makeDecisionMat(sp, "K", "k1", "sam", ActorHuman, nil, advtM("K", "k", "sep", storage, nil, 5))
	A := makeDecisionMat(sp, "A", "a1", "sam", ActorHuman, nil, advtM("A", "a", "sep", advtExport, []string{"B"}, 10))
	B := makeDecisionMat(sp, "B", "b1", "jo", ActorHuman, nil, advtM("B", "b", "sep", storage, []string{"A", "K"}, 20))
	base := advtFacts(g, K, A, B,
		advtAccept(sp, "K", "k1", "sam", ReviewBasis{}), advtAccept(sp, "A", "a1", "sam", ReviewBasis{}), advtAccept(sp, "B", "b1", "jo", ReviewBasis{}))
	s0 := advtConverge(t, base, ext)
	for _, id := range []string{"A", "B", "K"} {
		if advtApp(s0, sp, id) == ApplicabilityCurrent {
			advtDefect(t, "damaged cross-scope links must withhold each affected subject; %s current", id)
		}
	}
	D := makeDecisionMat(sp, "D", "d1", "sam", ActorHuman, nil, advtM("D", "exp", "sep", advtExport, []string{"A"}, 40))
	accD := advtAccept(sp, "D", "d1", "sam", ReviewBasis{ExcludedEdges: []ExcludedEdge{{SourceObjectID: "A", SourceVersion: "a1", LinkChangeID: "a1", TargetObjectID: "B"}}})
	E := makeDecisionMat(sp, "E", "e1", "sam", ActorHuman, nil, advtM("E", "sto", "sep", storage, []string{"B", "K"}, 41))
	accE := advtAccept(sp, "E", "e1", "sam", ReviewBasis{ExcludedEdges: []ExcludedEdge{{SourceObjectID: "B", SourceVersion: "b1", LinkChangeID: "b1", TargetObjectID: "A"}}})

	s1 := advtConverge(t, advtFacts(base, D, accD), ext)
	if advtApp(s1, sp, "D") != ApplicabilityCurrent || advtApp(s1, sp, "B") == ApplicabilityCurrent || advtApp(s1, sp, "K") == ApplicabilityCurrent {
		advtDefect(t, "device stops after Export recovery: D current, Storage still withheld; D=%s B=%s K=%s", advtApp(s1, sp, "D"), advtApp(s1, sp, "B"), advtApp(s1, sp, "K"))
	}
	s2 := advtConverge(t, advtFacts(base, D, accD, E, accE), ext)
	if advtApp(s2, sp, "D") != ApplicabilityCurrent || advtApp(s2, sp, "E") != ApplicabilityCurrent {
		advtDefect(t, "each scope recovers independently (02 L671-672); D=%s E=%s (E reason %q)", advtApp(s2, sp, "D"), advtApp(s2, sp, "E"), s2.Decisions[ObjectRef{SpaceID: sp, ObjectID: "E"}].Reason)
	}
}

// ---------------------------------------------------------------------------
// 7. Gardener merge contributor laundering & undo (01 §12 L1018-1048, 04 §6
//    L408-437, cases 24/25/30/31).
// ---------------------------------------------------------------------------

func advtLearn(sp, id, ver, signer string, parents []string, stale bool, contrib []string) SignedFact {
	return SignedFact{
		Key:            FactKey{Kind: FactLearningMaterial, SpaceID: sp, ObjectID: id, Version: ver},
		Signer:         signer,
		Actor:          ActorHuman,
		ParentVersions: parents,
		LearningMaterial: &LearningMaterialPayload{
			Title: "L " + id, Body: "body " + id, Kind: "pattern", Areas: advtExport, Repo: "repo1", ProjectID: "p1",
			Stale: stale, CreatedAt: 100, OriginContributors: contrib,
		},
	}
}

// ---------------------------------------------------------------------------
// Same-FactKey payload collisions (caller-ID split-brain).
// ---------------------------------------------------------------------------

func TestAdv_FactKeyCollisionsDisputeAndWithhold(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	g := advtGrant(sp)
	D := makeDecisionMat(sp, "D", "d1", "sam", ActorHuman, nil, advtM("D", "tabs", "sep", advtExport, nil, 10))
	inline := func(status DecisionStatus, action ReviewAction) SignedFact {
		return SignedFact{Key: FactKey{Kind: FactReviewCommit, SpaceID: sp, ObjectID: "D", Version: "rev-1"}, Signer: "sam", Actor: ActorHuman,
			ReviewCommit: &ReviewCommitPayload{Status: status, InlineAcceptedVersion: "d1", ConditionalVerified: true,
				InlineReviewBasis: &ReviewBasis{Action: action, TargetObjectID: "D", TargetVersion: "d1"}}}
	}
	s := advtConverge(t, advtFacts(g, D, inline(StatusAccepted, ReviewActionAccept), inline(StatusRejected, ReviewActionReject)), ext)
	if advtApp(s, sp, "D") != ApplicabilityWithheld || len(advtPendingKind(s, PendingDisputedFact)) == 0 {
		advtDefect(t, "connect-review/v1 caller-ID collision (accept vs reject) must dispute+withhold; D=%s", advtApp(s, sp, "D"))
	}

	// Identical payload with reordered ParentVersions deduplicates.
	a := makeDecisionMat(sp, "Q", "q1", "sam", ActorHuman, []string{"x", "y"}, advtM("Q", "q", "k", advtExport, nil, 1))
	b := makeDecisionMat(sp, "Q", "q1", "sam", ActorHuman, []string{"y", "x"}, advtM("Q", "q", "k", advtExport, nil, 1))
	if fs := NewFactSet(a, b); fs.Len() != 1 || len(fs.DisputedKeys()) != 0 {
		advtDefect(t, "ParentVersions order must not create a dispute (len=%d)", fs.Len())
	}

	// Ownership grant collision -> space withheld.
	g2 := makeOwnershipGrant(sp, "term1", "mallory", nil, true, 3, "mallory")
	s = advtConverge(t, advtFacts(g, g2, D, advtAccept(sp, "D", "d1", "sam", ReviewBasis{})), ext)
	if s.Spaces[sp].Status != ApplicabilityWithheld || advtApp(s, sp, "D") == ApplicabilityCurrent {
		advtDefect(t, "ownership grant collision must withhold space; status=%s D=%s", s.Spaces[sp].Status, advtApp(s, sp, "D"))
	}

	// Learning material collision -> withheld.
	l1 := advtLearn(sp, "L", "lv", "sam", nil, false, nil)
	l2 := advtLearn(sp, "L", "lv", "sam", nil, false, nil)
	l2.LearningMaterial.Body = "tampered"
	s = advtConverge(t, advtFacts(g, l1, l2), ext)
	if s.Learnings[ObjectRef{SpaceID: sp, ObjectID: "L"}].Applicability != ApplicabilityWithheld {
		advtDefect(t, "learning payload collision must withhold")
	}
}

// ---------------------------------------------------------------------------
// 10. Applicability order, access-first, no fallback (01 §7 L433-466).
// ---------------------------------------------------------------------------

func TestAdv_CombineApplicabilityTableOrder(t *testing.T) {
	all := []Applicability{ApplicabilityCurrent, ApplicabilityHistorical, ApplicabilityUnknown, ApplicabilityWithheld, ApplicabilityDenied}
	for i := range all {
		for j := range all {
			want := all[max(i, j)]
			if got := CombineApplicability(all[i], all[j]); got != want {
				advtDefect(t, "Combine(%s,%s)=%s want %s", all[i], all[j], got, want)
			}
			if CombineApplicability(all[i], all[j]) != CombineApplicability(all[j], all[i]) {
				advtDefect(t, "Combine not commutative for %s,%s", all[i], all[j])
			}
		}
	}
	if CombineApplicability(ApplicabilityCurrent, Applicability("bogus")) != ApplicabilityUnknown {
		advtDefect(t, "unrecognized label must not pass as current")
	}
}

func TestAdv_AccessDeniedZeroDisclosure(t *testing.T) {
	ext := sharedExtrinsic(advtSp, "sam")
	ext.TargetScope.RepoQuery = "repoSecret"
	ext.ReadableSpaces[advtSp2] = SpaceAccess{CanRead: true, GrantRevoked: true}
	ext.Queries = []ApplicabilityQuery{{QueryID: "q1", Ref: VersionRef{SpaceID: advtSp2, ObjectID: "S", Version: "s1"}, Kind: "decision", Use: UseSnapshot}}
	ext.Conversations = map[string]ConversationState{"c1": {ConversationID: "c1", VerifiedRoot: true,
		Shown: []ShownItem{{Ref: VersionRef{SpaceID: advtSp2, ObjectID: "S", Version: "s1"}, Kind: "decision"}}}}
	gB := makeOwnershipGrant(advtSp2, "tb", "boss", nil, true, 2, "boss")
	S := makeDecisionMat(advtSp2, "S", "s1", "boss", ActorHuman, nil, fullMaterial("SECRET-TITLE", "SECRET-SUMMARY", "SECRET-BODY", "pS", "repoSecret", "k", advtExport, nil, 1))
	ctl := SignedFact{Key: FactKey{Kind: FactOwnerControlsSigned, SpaceID: advtSp2, ObjectID: "pS", Version: "cb"}, Signer: "boss",
		OwnerControlsSigned: &OwnerControlsSignedPayload{ProjectID: "pS", OwnerTerm: "tb", DescendsFromOwnerTerm: true, HeldGrantAtSign: true,
			RepoBinding: &RepoBindingChoice{CanonicalRepoID: "repoSecret"}}}
	s, e := Project(NewFactSet(append([]SignedFact{advtGrant(advtSp), gB, S, ctl}, advtFacts(advtAccept(advtSp2, "S", "s1", "boss", ReviewBasis{}))...)...), ext)
	js := advtStateJSON(t, s, e)
	for _, secret := range []string{"SECRET-TITLE", "SECRET-SUMMARY", "SECRET-BODY", "repoSecret\",\"aliases", "pS"} {
		if strings.Contains(js, secret) {
			advtDefect(t, "revoked-space detail %q leaked into DerivedState/effects", secret)
		}
	}
	q := s.Queries["q1"]
	if !q.AccessDenied || q.Applicability != ApplicabilityDenied || q.StoredStatus != "" || q.WinnerRef != nil {
		advtDefect(t, "denied read must disclose nothing: %+v", q)
	}
	if s.Routing.Status != "no_verified_project" || len(s.Routing.Candidates) != 0 {
		advtDefect(t, "hidden candidate disclosed via routing: %+v", s.Routing)
	}
	if n := s.Conversations["c1"].WithdrawalNotice; strings.Contains(n, "S") && strings.Contains(n, "(S)") {
		advtDefect(t, "withdrawal after access loss identified the restricted item: %q", n)
	}
}

func TestAdv_NoFallbackAndExcludedSuccessorNotRevealed(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	ctl := advtControls(sp, "p1", "ctl1", "owner", "term1", nil, advtDefault(), advtList("owner", "sam"))
	A := makeDecisionMat(sp, "A", "a1", "sam", ActorHuman, nil, advtM("A", "tabs", "sep", advtExport, nil, 10))
	B := makeDecisionMat(sp, "B", "b1", "jo", ActorHuman, nil, advtM("B", "commas", "sep", advtExport, []string{"A"}, 20))
	ext.Queries = []ApplicabilityQuery{{QueryID: "qa", Ref: VersionRef{SpaceID: sp, ObjectID: "A", Version: "a1"}, Kind: "decision", Use: UseCurrent}}
	s := advtConverge(t, advtFacts(advtGrant(sp), ctl, A, B, advtAccept(sp, "A", "a1", "sam", ReviewBasis{}), advtAccept(sp, "B", "b1", "sam", ReviewBasis{})), ext)
	if advtDigestHas(s.DefaultDigest, "A") || advtDigestHas(s.DefaultDigest, "B") || advtApp(s, sp, "A") != ApplicabilityHistorical {
		advtDefect(t, "excluded successor must suppress A without fallback; A=%s digest=%+v", advtApp(s, sp, "A"), s.DefaultDigest.Items)
	}
	if s.Queries["qa"].WinnerRef != nil {
		advtDefect(t, "query on A revealed excluded replacement %+v (04 §6 control 3)", s.Queries["qa"].WinnerRef)
	}
}

func TestAdv_ExactRevisionRequiredAndNonOperativeVersion(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	m := advtM("D", "tabs", "sep", advtExport, nil, 10)
	nonop := advtClone(m)
	nonop.NonOperativeOnly = true
	ext.Queries = []ApplicabilityQuery{
		{QueryID: "noversion", Ref: VersionRef{SpaceID: sp, ObjectID: "D"}, Kind: "decision", Use: UseCurrent},
		{QueryID: "newerNonOp", Ref: VersionRef{SpaceID: sp, ObjectID: "D", Version: "d2"}, Kind: "decision", Use: UseCurrent},
	}
	s := advtConverge(t, advtFacts(advtGrant(sp), makeDecisionMat(sp, "D", "d1", "sam", ActorHuman, nil, m),
		makeDecisionMat(sp, "D", "d2", "sam", ActorHuman, []string{"d1"}, nonop), advtAccept(sp, "D", "d1", "sam", ReviewBasis{})), ext)
	if s.Queries["noversion"].Applicability == ApplicabilityCurrent {
		advtDefect(t, "a query without an exact @version must not be answered current (01 §7 step 1 'full space/object@version'; flow 'Exact revision available? No -> Unknown'); applicability.go:242 skips the check when Version==\"\"")
	}
	if s.Queries["newerNonOp"].Applicability != ApplicabilityCurrent {
		advtDefect(t, "a newer revision that only touched non-operative fields must stay current (01 §10 L813-816 non-operative invariance); got %s (%s) applicability.go:257-260",
			s.Queries["newerNonOp"].Applicability, s.Queries["newerNonOp"].Reason)
	}
}

// ---------------------------------------------------------------------------
// 11. Digests & one-time withdrawals (01 §10).
// ---------------------------------------------------------------------------

func TestAdv_DigestCacheStabilityTruncationAndUnverified(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	var facts []SignedFact
	facts = append(facts, advtGrant(sp))
	for i, id := range []string{"D1", "D2", "D3"} {
		facts = append(facts, makeDecisionMat(sp, id, id+"v", "sam", ActorHuman, nil, advtM(id, "s", "k"+id, advtExport, nil, int64(100-i))))
		facts = append(facts, advtAccept(sp, id, id+"v", "sam", ReviewBasis{})...)
	}
	s1 := advtConverge(t, facts, ext)
	// Non-operative churn on D1 must not change text or fingerprint.
	nonop := advtM("D1", "s", "kD1", advtExport, nil, 100)
	nonop.NonOperativeOnly = true
	s2 := advtConverge(t, append(slices.Clone(facts), makeDecisionMat(sp, "D1", "D1v-relations", "jo", ActorHuman, []string{"D1v"}, nonop)), ext)
	if s1.DefaultDigest.Fingerprint != s2.DefaultDigest.Fingerprint || s1.DefaultDigest.Text != s2.DefaultDigest.Text {
		advtDefect(t, "non-operative change busted the digest cache")
	}
	order := []string{}
	for _, it := range s1.DefaultDigest.Items {
		order = append(order, it.Ref.ObjectID)
	}
	if !slices.Equal(order, []string{"D3", "D2", "D1"}) {
		advtDefect(t, "digest must be (createdAt, objectId) ordered; got %v", order)
	}
	// Truncation line + unverified line.
	ext.Conversations = map[string]ConversationState{"c": {ConversationID: "c", VerifiedRoot: true, DigestMaxItems: 1}}
	ext.Verification.HistoryComplete = map[string]bool{sp + "/D2": false}
	s3 := advtConverge(t, facts, ext)
	d := s3.Conversations["c"].Digest
	if d.OmittedAcceptedDecisions != 1 || d.UnverifiedCount != 1 || !strings.Contains(d.Text, "omitted") || !strings.Contains(d.Text, "unverified") {
		advtDefect(t, "truncated digest must state omitted count and unverified count: %+v", d)
	}
}

func TestAdv_OneTimeWithdrawals(t *testing.T) {
	sp := advtSp
	m := advtM("D", "tabs", "sep", advtExport, nil, 10)
	base := advtFacts(advtGrant(sp), makeDecisionMat(sp, "D", "d1", "sam", ActorHuman, nil, m), advtAccept(sp, "D", "d1", "sam", ReviewBasis{}))
	edited := advtClone(m)
	edited.Summary = "commas"
	withEdit := append(slices.Clone(base), makeDecisionMat(sp, "D", "d2", "jo", ActorHuman, []string{"d1"}, edited))
	shown := []ShownItem{{Ref: VersionRef{SpaceID: sp, ObjectID: "D", Version: "d1"}, Kind: "decision"}}
	mkExt := func(sh []ShownItem) ExtrinsicInputs {
		e := sharedExtrinsic(sp, "sam")
		e.Conversations = map[string]ConversationState{"c": {ConversationID: "c", VerifiedRoot: true, Shown: sh, Seen: []VersionRef{sh[0].Ref}}}
		return e
	}
	s := advtConverge(t, withEdit, mkExt(shown))
	co := s.Conversations["c"]
	if co.WithdrawalNotice == "" || len(co.UpdatedShown) != 1 || !co.UpdatedShown[0].NoticeDelivered || len(co.UpdatedSeen) != 0 {
		advtDefect(t, "withheld shown rule must trigger one notice and leave seen set: %+v", co)
	}
	s = advtConverge(t, withEdit, mkExt(co.UpdatedShown))
	if s.Conversations["c"].WithdrawalNotice != "" {
		advtDefect(t, "notice repeated after delivery")
	}
	for name, mut := range map[string]func(*ExtrinsicInputs){
		"unknown":       func(e *ExtrinsicInputs) { e.Verification.HistoryComplete = map[string]bool{sp + "/D": false} },
		"timeout":       func(e *ExtrinsicInputs) { e.Verification.PromptTimedOut = true },
		"localDisabled": func(e *ExtrinsicInputs) { e.Verification.LocalStoreDisabled = true },
	} {
		e := mkExt(shown)
		mut(&e)
		s := advtConverge(t, withEdit, e)
		co := s.Conversations["c"]
		if co.WithdrawalNotice != "" || len(co.UpdatedShown) != 1 || co.UpdatedShown[0].NoticeDelivered {
			advtDefect(t, "%s must emit nothing and leave shown set unchanged: %+v", name, co)
		}
	}
}

// ---------------------------------------------------------------------------
// 12. Subject canonicalization (02 §5 Decision subjects L316-345).
// ---------------------------------------------------------------------------

func TestAdv_SubjectCanonicalization(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	g := advtGrant(sp)
	D1 := makeDecisionMat(sp, "D1", "v1", "sam", ActorHuman, nil, advtM("D1", "a", "sep", []string{"ui", "chat", "ui"}, nil, 1))
	D2 := makeDecisionMat(sp, "D2", "v2", "jo", ActorHuman, nil, advtM("D2", "b", "sep", []string{"chat", "ui"}, nil, 2))
	D3 := makeDecisionMat(sp, "D3", "v3", "jo", ActorHuman, nil, advtM("D3", "c", "sep", []string{"ui"}, nil, 3))
	s := advtConverge(t, advtFacts(g, D1, D2, D3, advtAccept(sp, "D1", "v1", "sam", ReviewBasis{}), advtAccept(sp, "D2", "v2", "jo", ReviewBasis{}), advtAccept(sp, "D3", "v3", "jo", ReviewBasis{})), ext)
	if advtApp(s, sp, "D1") != ApplicabilityWithheld || advtApp(s, sp, "D2") != ApplicabilityWithheld {
		advtDefect(t, "equivalent area sets must compete: D1=%s D2=%s", advtApp(s, sp, "D1"), advtApp(s, sp, "D2"))
	}
	if advtApp(s, sp, "D3") != ApplicabilityCurrent {
		advtDefect(t, "[ui] is a separate scope from [chat,ui] (no merge by overlap); D3=%s", advtApp(s, sp, "D3"))
	}
	// Partial metadata -> unknown, never a guessed subject.
	pm := advtM("P", "p", "sep", nil, nil, 4)
	pm.AreasPresent = false
	pm.MaterialFieldsComplete = false
	s = advtConverge(t, advtFacts(g, makeDecisionMat(sp, "P", "pv", "sam", ActorHuman, nil, pm), advtAccept(sp, "P", "pv", "sam", ReviewBasis{})), ext)
	if advtApp(s, sp, "P") != ApplicabilityUnknown {
		advtDefect(t, "partial area read must be unknown; got %s", advtApp(s, sp, "P"))
	}
	// CanonicalID injectivity spot checks.
	pairs := [][2]SubjectSpec{
		{{SpaceID: "s", ProjectID: "a|b", Key: "k"}, {SpaceID: "s", ProjectID: "a", CanonicalRepoID: "b", Key: "k"}},
		{{SpaceID: "s", RootID: "k"}, {SpaceID: "s", Key: "k"}},
		{{SpaceID: "s", Key: "k", CanonicalAreas: []string{"a,b"}}, {SpaceID: "s", Key: "k", CanonicalAreas: []string{"a", "b"}}},
		{{SpaceID: "s", Key: "k", CanonicalAreas: []string{""}}, {SpaceID: "s", Key: "k"}},
	}
	for _, p := range pairs {
		if p[0].CanonicalID() == p[1].CanonicalID() {
			advtDefect(t, "CanonicalID collision %+v vs %+v", p[0], p[1])
		}
	}
}

// ---------------------------------------------------------------------------
// 13. Stage/Commit verification & reviewer authority (02 L493-581, L423-432).
// ---------------------------------------------------------------------------

func TestAdv_StageCommitAndAuthority(t *testing.T) {
	sp := advtSp
	ext := sharedExtrinsic(sp, "sam")
	g := advtGrant(sp)
	D := makeDecisionMat(sp, "D", "d1", "jo", ActorHuman, nil, advtM("D", "tabs", "sep", advtExport, nil, 10))

	t.Run("stage_signer_mismatch", func(t *testing.T) {
		f := advtAccept(sp, "D", "d1", "jo", ReviewBasis{})
		f[1].Signer = "sam"
		if s := advtConverge(t, advtFacts(g, D, f), ext); advtApp(s, sp, "D") == ApplicabilityCurrent {
			advtDefect(t, "stage by jo consumed by sam's commit must not approve")
		}
	})
	t.Run("gardener_commit", func(t *testing.T) {
		f := advtAccept(sp, "D", "d1", "sam", ReviewBasis{})
		f[0].Actor, f[1].Actor = ActorGardener, ActorGardener
		if s := advtConverge(t, advtFacts(g, D, f), ext); advtApp(s, sp, "D") == ApplicabilityCurrent {
			advtDefect(t, "gardener acceptance must never count")
		}
	})
	t.Run("agent_accept_in_shared_space", func(t *testing.T) {
		f := advtAccept(sp, "D", "d1", "sam", ReviewBasis{})
		f[0].Actor, f[1].Actor = ActorAgent, ActorAgent
		if s := advtConverge(t, advtFacts(g, D, f), ext); advtApp(s, sp, "D") == ApplicabilityCurrent {
			advtDefect(t, "agent acceptance in a shared space must require human review (D5)")
		}
	})
	t.Run("repair_never_counts_as_review", func(t *testing.T) {
		st, cm := makeRepairStageAndCommit(sp, "D", "rs", "rc", "sam", []string{"d1"}, StatusAccepted, "", nil)
		if s := advtConverge(t, advtFacts(g, D, st, cm), ext); advtApp(s, sp, "D") == ApplicabilityCurrent {
			advtDefect(t, "a repair status write approved a never-accepted draft (02 L721-724)")
		}
	})
	t.Run("raw_accepted_status_without_review", func(t *testing.T) {
		m := advtM("D", "tabs", "sep", advtExport, nil, 10)
		m.StatusAtWrite = StatusAccepted
		if s := advtConverge(t, advtFacts(g, makeDecisionMat(sp, "D", "d1", "jo", ActorHuman, nil, m)), ext); advtApp(s, sp, "D") == ApplicabilityCurrent {
			advtDefect(t, "a raw accepted write without verified review must not be current (04 §6 control 4)")
		}
	})
	t.Run("commit_not_causally_after_stage", func(t *testing.T) {
		f := advtAccept(sp, "D", "d1", "sam", ReviewBasis{})
		f[1].ParentVersions = nil // commit history does not contain the stage it claims to consume
		if s := advtConverge(t, advtFacts(g, D, f), ext); advtApp(s, sp, "D") == ApplicabilityCurrent {
			advtDefect(t, "commit whose history lacks the consumed stage was accepted (02 L517-520 'recover the exact stage it consumed from verified history'); decisions.go:1052-1086 never checks ancestors[commit][stage]")
		}
	})
	t.Run("revoked_writer_without_causal_membership_proof", func(t *testing.T) {
		m1 := SignedFact{Key: FactKey{Kind: FactMemberRoleChange, SpaceID: sp, ObjectID: "acl", Version: "m1"}, Signer: "owner", ParentVersions: []string{"term1"},
			MemberRoleChange: &MemberRoleChangePayload{AccountID: "sam", Role: RoleWriter}}
		m2 := SignedFact{Key: FactKey{Kind: FactMemberRoleChange, SpaceID: sp, ObjectID: "acl", Version: "m2"}, Signer: "owner", ParentVersions: []string{"m1"},
			MemberRoleChange: &MemberRoleChangePayload{AccountID: "sam", Role: RoleReader}}
		s := advtConverge(t, advtFacts(g, m1, m2, D, advtAccept(sp, "D", "d1", "sam", ReviewBasis{})), ext)
		if advtApp(s, sp, "D") == ApplicabilityCurrent {
			advtDefect(t, "sam was demoted to reader (m2) and the review carries no causal membership proof; authority at review time is unverified -> must be unknown, not current (02 L425-427, L458 'never implicit trust'); ownership.go:728-731 knownWriters fallback ignores the revocation")
		}
	})
}

// ---------------------------------------------------------------------------
// 14. Purity: no input mutation, race-free concurrent use, byte-identical output.
// ---------------------------------------------------------------------------

func TestAdv_PurityNoMutationAndConcurrentUse(t *testing.T) {
	base, accC, rejB := advtChainFacts(advtSp, "sep", "jo")
	facts := advtFacts(base, accC, rejB)
	before, _ := json.Marshal(facts)
	fs := NewFactSet(facts...)
	ext := sharedExtrinsic(advtSp, "sam")
	ext.Queries = []ApplicabilityQuery{{QueryID: "q", Ref: VersionRef{SpaceID: advtSp, ObjectID: "A", Version: "a1"}}}
	s0, e0 := Project(fs, ext)
	want := advtStateJSON(t, s0, e0)
	var wg sync.WaitGroup
	errs := make(chan string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s, e := Project(fs, ext)
			b, _ := json.Marshal(struct {
				S DerivedState
				E []EffectRequest
			}{s, e})
			if string(b) != want {
				errs <- "concurrent Project output differs"
			}
		}()
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		advtDefect(t, "%s", e)
	}
	after, _ := json.Marshal(facts)
	if string(before) != string(after) {
		advtDefect(t, "Project mutated caller-owned fact slices")
	}
}

// ---------------------------------------------------------------------------
// Fuzz: lineage/subject invariant over random supersedes topologies.
// FuzzThreeDeviceSimulation never builds keyless chains through rejected or
// unaccepted intermediates; this target does.
//
// Invariant (01 §7 "Identify the question before following replacements",
// 02 §5 subject table): within one verified scope, every Decision connected to
// another through `supersedes` links (any status, excluding quarantined malformed
// drafts) shares the original root's subject, and two Decisions with the same
// nonempty key share a subject. A subject has at most one current Decision.
// ---------------------------------------------------------------------------

func FuzzAdv_LineageSubjectInvariant(f *testing.F) {
	f.Add([]byte{3, 0, 1, 1, 2, 2, 1, 3, 0, 0, 0})
	f.Add([]byte{4, 1, 0, 2, 1, 2, 3, 1, 0, 2, 2, 1, 7})
	f.Add([]byte{5, 255, 128, 64, 32, 16, 8, 4, 2, 1, 0, 9, 11})
	f.Add([]byte{3, 1, 1, 2, 2, 1, 3, 2, 0, 0, 0, 0}) // A<-B<-C keyless, B rejected
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 3 {
			return
		}
		rng := &byteStream{data: data}
		sp := advtSp
		n := 2 + rng.nextInt(4) // 2..5 decisions
		ids := []string{"A", "B", "C", "D", "E"}[:n]
		keyed := rng.nextBool()
		facts := []SignedFact{advtGrant(sp)}
		type node struct {
			sup      []string
			accepted bool
			rejected bool
		}
		nodes := make([]node, n)
		for i := 0; i < n; i++ {
			// Only link to strictly earlier decisions (no cycles, no self-links): pure lineage.
			if i > 0 && rng.nextInt(4) != 0 {
				nodes[i].sup = []string{ids[rng.nextInt(i)]}
				if i > 1 && rng.nextInt(3) == 0 {
					other := ids[rng.nextInt(i)]
					if other != nodes[i].sup[0] {
						nodes[i].sup = append(nodes[i].sup, other)
					}
				}
			}
			key := ""
			if keyed {
				key = "sep"
			}
			mv := ids[i] + "1"
			facts = append(facts, makeDecisionMat(sp, ids[i], mv, "sam", ActorHuman, nil, advtM(ids[i], "s"+ids[i], key, advtExport, nodes[i].sup, int64(i))))
			switch rng.nextInt(3) {
			case 0: // proposal
			case 1:
				nodes[i].accepted = true
				facts = append(facts, advtAccept(sp, ids[i], mv, "sam", ReviewBasis{})...)
			case 2:
				nodes[i].accepted = true
				nodes[i].rejected = true
				facts = append(facts, advtAccept(sp, ids[i], mv, "sam", ReviewBasis{})...)
				facts = append(facts, advtReject(sp, ids[i], mv, "owner", []string{advtCID(ids[i], mv, "sam")})...)
			}
		}
		ext := sharedExtrinsic(sp, "sam")
		s1, e1 := Project(NewFactSet(facts...), ext)
		rev := slices.Clone(facts)
		slices.Reverse(rev)
		s2, e2 := Project(NewFactSet(rev...), ext)
		if advtStateJSON(t, s1, e1) != advtStateJSON(t, s2, e2) {
			t.Fatalf("convergence failure")
		}
		// Union-find over lineage edges.
		parent := map[string]string{}
		var find func(string) string
		find = func(x string) string {
			if parent[x] == "" || parent[x] == x {
				return x
			}
			r := find(parent[x])
			parent[x] = r
			return r
		}
		union := func(a, b string) { parent[find(a)] = find(b) }
		for i, nd := range nodes {
			if s1.Decisions[ObjectRef{SpaceID: sp, ObjectID: ids[i]}].QuarantinedDraft {
				continue
			}
			for _, tgt := range nd.sup {
				union(ids[i], tgt)
			}
			if keyed && i > 0 {
				union(ids[i], ids[0])
			}
		}
		currentByComp := map[string][]string{}
		for _, id := range ids {
			dv := s1.Decisions[ObjectRef{SpaceID: sp, ObjectID: id}]
			if dv.Applicability == ApplicabilityCurrent {
				currentByComp[find(id)] = append(currentByComp[find(id)], id)
			}
		}
		for comp, cur := range currentByComp {
			if len(cur) > 1 {
				var desc []string
				for i, id := range ids {
					dv := s1.Decisions[ObjectRef{SpaceID: sp, ObjectID: id}]
					desc = append(desc, fmt.Sprintf("%s{sup=%v acc=%v rej=%v app=%s subj=%.40s}", id, nodes[i].sup, nodes[i].accepted, nodes[i].rejected, dv.Applicability, dv.SubjectID))
				}
				t.Log("DEFECT: two current Decisions in one lineage/subject (01 §7 L358-368)")
				t.Fatalf("lineage %s has %d current decisions %v (keyed=%v): %s", comp, len(cur), cur, keyed, strings.Join(desc, " "))
			}
		}
	})
}
