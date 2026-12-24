package pureengine

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// --- Test Helpers ---

func fullMaterial(title, summary, body, proj, repo, key string, areas, supersedes []string, createdAt int64) *DecisionMaterialPayload {
	return &DecisionMaterialPayload{
		Title:                  title,
		TitlePresent:           true,
		Summary:                summary,
		SummaryPresent:         true,
		Body:                   body,
		BodyPresent:            true,
		Areas:                  areas,
		AreasPresent:           true,
		Repo:                   repo,
		RepoPresent:            true,
		Key:                    key,
		KeyPresent:             true,
		Supersedes:             supersedes,
		SupersedesPresent:      true,
		ProjectID:              proj,
		ProjectPresent:         true,
		CreatedAt:              createdAt,
		MaterialFieldsComplete: true,
	}
}

func makeOwnershipGrant(space, termID, owner string, parents []string, shared bool, memberCount int, writers ...string) SignedFact {
	return SignedFact{
		Key:            FactKey{Kind: FactOwnershipGrant, SpaceID: space, ObjectID: "acl", Version: termID},
		Signer:         owner,
		Actor:          ActorHuman,
		ParentVersions: parents,
		OwnershipGrant: &OwnershipGrantPayload{
			OwnerAccountID: owner,
			IsShared:       shared,
			MemberCount:    memberCount,
			InitialWriters: writers,
		},
	}
}

func makeDecisionMat(space, obj, ver, signer string, actor ActorKind, parents []string, mat *DecisionMaterialPayload) SignedFact {
	return SignedFact{
		Key:              FactKey{Kind: FactDecisionMaterial, SpaceID: space, ObjectID: obj, Version: ver},
		Signer:           signer,
		Actor:            actor,
		ParentVersions:   parents,
		DecisionMaterial: mat,
	}
}

func makeReviewStageAndCommit(
	space, obj, stageVer, commitVer, signer string,
	actor ActorKind,
	matVer string,
	action ReviewAction,
	status DecisionStatus,
	parents []string,
	basis ReviewBasis,
) (SignedFact, SignedFact) {
	basis.Action = action
	basis.TargetObjectID = obj
	if action == ReviewActionAccept && basis.TargetVersion == "" {
		basis.TargetVersion = matVer
	}
	accVer := ""
	if action == ReviewActionAccept {
		accVer = matVer
	}
	st := SignedFact{
		Key:            FactKey{Kind: FactReviewStage, SpaceID: space, ObjectID: obj, Version: stageVer},
		Signer:         signer,
		Actor:          actor,
		ParentVersions: parents,
		ReviewStage: &ReviewStagePayload{
			AcceptedVersion: accVer,
			ReviewBasis:     basis,
		},
	}
	cm := SignedFact{
		Key:            FactKey{Kind: FactReviewCommit, SpaceID: space, ObjectID: obj, Version: commitVer},
		Signer:         signer,
		Actor:          actor,
		ParentVersions: []string{stageVer},
		ReviewCommit: &ReviewCommitPayload{
			Status:              status,
			ConsumedStageID:     stageVer,
			ConditionalVerified: true,
		},
	}
	return st, cm
}

func makeRepairStageAndCommit(
	space, obj, stageVer, commitVer, signer string,
	parents []string,
	desired DecisionStatus,
	origApproval string,
	determining []string,
) (SignedFact, SignedFact) {
	basis := ReviewBasis{
		Action:         ReviewActionRepair,
		TargetObjectID: obj,
		RepairOf: &RepairBasis{
			OriginalApprovalChangeID: origApproval,
			DeterminingReviewChanges: determining,
			DesiredStatus:            desired,
		},
	}
	st := SignedFact{
		Key:            FactKey{Kind: FactReviewStage, SpaceID: space, ObjectID: obj, Version: stageVer},
		Signer:         signer,
		Actor:          ActorHuman,
		ParentVersions: parents,
		ReviewStage:    &ReviewStagePayload{ReviewBasis: basis},
	}
	cm := SignedFact{
		Key:            FactKey{Kind: FactReviewCommit, SpaceID: space, ObjectID: obj, Version: commitVer},
		Signer:         signer,
		Actor:          ActorHuman,
		ParentVersions: []string{stageVer},
		ReviewCommit: &ReviewCommitPayload{
			Status:              desired,
			ConsumedStageID:     stageVer,
			ConditionalVerified: true,
		},
	}
	return st, cm
}

func sharedExtrinsic(space, caller string) ExtrinsicInputs {
	return ExtrinsicInputs{
		CallerAccountID: caller,
		ReadableSpaces: map[string]SpaceAccess{
			space: {CanRead: true, CanWrite: true, Role: RoleWriter, IsShared: true, MemberCount: 3},
		},
		DeclaredUse: UseCurrent,
		Verification: VerificationMeta{
			ConditionalWriteSupported: true,
		},
	}
}

func assertOrderIndependentConvergence(t *testing.T, facts []SignedFact, ext ExtrinsicInputs) (DerivedState, []EffectRequest) {
	t.Helper()
	fsFwd := NewFactSet(facts...)
	rev := make([]SignedFact, len(facts))
	for i := range facts {
		rev[len(facts)-1-i] = facts[i]
	}
	// Duplicate every fact in reversed order too!
	dup := append(append([]SignedFact(nil), rev...), facts...)
	fsRevDup := NewFactSet(dup...)

	s1, e1 := Project(fsFwd, ext)
	s2, e2 := Project(fsRevDup, ext)

	b1, err := json.Marshal(struct {
		S DerivedState
		E []EffectRequest
	}{s1, e1})
	if err != nil {
		t.Fatalf("marshal forward: %v", err)
	}
	b2, err := json.Marshal(struct {
		S DerivedState
		E []EffectRequest
	}{s2, e2})
	if err != nil {
		t.Fatalf("marshal rev+dup: %v", err)
	}
	if string(b1) != string(b2) {
		t.Fatalf("CONVERGENCE FAILURE between forward and reversed+duplicated fact delivery!\nfwd: %s\nrev: %s", b1, b2)
	}
	return s1, e1
}

// --- FactSet Deduplication & Dispute Preservation ---

func TestFactSetDedupAndDisputePreservation(t *testing.T) {
	space := "sp1"
	f1 := makeDecisionMat(space, "D1", "v1", "sam", ActorHuman, nil, fullMaterial("Tabs", "Use tabs", "Body tabs", "p1", "repo1", "sep", []string{"export"}, nil, 100))
	f1Dup := makeDecisionMat(space, "D1", "v1", "sam", ActorHuman, nil, fullMaterial("Tabs", "Use tabs", "Body tabs", "p1", "repo1", "sep", []string{"export"}, nil, 100))
	f1Conflict := makeDecisionMat(space, "D1", "v1", "sam", ActorHuman, nil, fullMaterial("Commas", "Use commas", "Tampered", "p1", "repo1", "sep", []string{"export"}, nil, 100))

	fs := NewFactSet(f1, f1Dup)
	if fs.Len() != 1 {
		t.Fatalf("expected identical duplicate deduplicated to len 1, got %d", fs.Len())
	}
	if len(fs.DisputedKeys()) != 0 {
		t.Fatalf("expected zero disputed keys for identical duplicate")
	}

	fs.Add(f1Conflict)
	if fs.Len() != 2 {
		t.Fatalf("expected conflicting payload under same FactKey to preserve BOTH entries (len 2), got %d", fs.Len())
	}
	if !fs.IsDisputed(f1.Key) {
		t.Fatalf("expected FactKey to be marked disputed")
	}

	// Verify conflicting payload blocks Decision as withheld regardless of insertion order!
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 2, "owner", "sam")
	st, cm := makeReviewStageAndCommit(space, "D1", "st1", "cm1", "sam", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{})
	ext := sharedExtrinsic(space, "sam")
	state, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, f1, f1Conflict, st, cm}, ext)
	dv := state.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}]
	if dv.Applicability != ApplicabilityWithheld {
		t.Fatalf("expected disputed FactKey to withhold Decision, got %s", dv.Applicability)
	}
}

// --- 05-evidence.md §4.3 "Three devices and one subject" (All 12 Rows) ---

// Row 1: Remove Sam from Project reviewer list without editing Sam's rule. Repeat with only an author change.
func TestThreeDevicesRow01_ReviewerAndAuthorRemovalWithdrawsOnce(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 3, "owner", "sam", "jo")
	mat := makeDecisionMat(space, "D1", "v1", "sam", ActorHuman, nil, fullMaterial("Tabs", "Use tabs", "Body", "p1", "repo1", "sep", []string{"export"}, nil, 100))
	st, cm := makeReviewStageAndCommit(space, "D1", "st1", "cm1", "sam", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{})

	// Initially Sam's rule is current and shown in conv1 (NOT in conv2).
	ext := sharedExtrinsic(space, "jo")
	ext.Conversations = map[string]ConversationState{
		"conv1": {
			ConversationID: "conv1",
			VerifiedRoot:   true,
			Shown:          []ShownItem{{Ref: VersionRef{SpaceID: space, ObjectID: "D1", Version: "v1"}, Kind: "decision"}},
			Seen:           []VersionRef{{SpaceID: space, ObjectID: "D1", Version: "v1"}},
		},
		"conv2": {
			ConversationID: "conv2",
			VerifiedRoot:   true,
		},
	}

	s0, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, mat, st, cm}, ext)
	if s0.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("expected D1 current initially, got %s", s0.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].Applicability)
	}
	if s0.Conversations["conv1"].WithdrawalNotice != "" {
		t.Fatalf("expected no withdrawal initially, got %q", s0.Conversations["conv1"].WithdrawalNotice)
	}

	// Owner narrows reviewers to ["owner", "jo"] (removing Sam) WITHOUT editing D1!
	removeSamRev := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "ctrl1"},
		Signer: "owner",
		Actor:  ActorHuman,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID:             "p1",
			OwnerTerm:             "term1",
			DescendsFromOwnerTerm: true,
			HeldGrantAtSign:       true,
			Reviewers:             &ControlChoice{Mode: ChoiceList, Accounts: []string{"owner", "jo"}},
		},
	}
	s1, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, mat, st, cm, removeSamRev}, ext)
	if s1.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("expected D1 withheld after reviewer removed, got %s", s1.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].Applicability)
	}
	if s1.Conversations["conv1"].WithdrawalNotice == "" {
		t.Fatalf("expected withdrawal notice in conv1")
	}
	if len(s1.Conversations["conv1"].UpdatedSeen) != 0 {
		t.Fatalf("expected D1 removed from conv1 Seen set")
	}
	if s1.Conversations["conv2"].WithdrawalNotice != "" {
		t.Fatalf("separate conv2 must NOT receive withdrawal notice")
	}

	// On the next prompt with UpdatedShown (NoticeDelivered=true), notice must NOT repeat!
	extNext := ext
	extNext.Conversations = map[string]ConversationState{
		"conv1": {
			ConversationID: "conv1",
			VerifiedRoot:   true,
			Shown:          s1.Conversations["conv1"].UpdatedShown,
			Seen:           s1.Conversations["conv1"].UpdatedSeen,
		},
	}
	s2, _ := Project(NewFactSet(grant, mat, st, cm, removeSamRev), extNext)
	if s2.Conversations["conv1"].WithdrawalNotice != "" {
		t.Fatalf("expected one-time withdrawal notice not to repeat, got %q", s2.Conversations["conv1"].WithdrawalNotice)
	}

	// Repeat with ONLY an author list change (Sam stays reviewer, excluded from authors)!
	removeSamAuthor := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "ctrl2"},
		Signer: "owner",
		Actor:  ActorHuman,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID:             "p1",
			OwnerTerm:             "term1",
			DescendsFromOwnerTerm: true,
			HeldGrantAtSign:       true,
			Authors:               &ControlChoice{Mode: ChoiceList, Accounts: []string{"owner", "jo"}},
		},
	}
	sAuth, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, mat, st, cm, removeSamAuthor}, ext)
	if !sAuth.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].AuthorExcluded {
		t.Fatalf("expected D1 AuthorExcluded=true after author policy excluded Sam")
	}
	if sAuth.Conversations["conv1"].WithdrawalNotice == "" {
		t.Fatalf("expected withdrawal notice on author exclusion")
	}
	if len(sAuth.DefaultDigest.Items) != 0 {
		t.Fatalf("author-excluded rule must not appear in digest")
	}
}

// Row 2: Change project binding, move Y out of disputed subject, or edit body of retired C after resolving B and C.
func TestThreeDevicesRow02_BindingChangeMoveYAndEditRetiredC(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 3, "owner", "sam", "jo")
	ext := sharedExtrinsic(space, "sam")

	// Part A: X and Y compete in key "k1". Offline edit moves Y to key "k2" (where W already lives).
	// X MUST NOT win merely because Y moved, and BOTH k1 and k2 must be withheld!
	matX := makeDecisionMat(space, "X", "x1", "sam", ActorHuman, nil, fullMaterial("X", "Tabs", "Use tabs", "p1", "repo1", "k1", []string{"export"}, nil, 10))
	stX, cmX := makeReviewStageAndCommit(space, "X", "sx1", "cx1", "sam", ActorHuman, "x1", ReviewActionAccept, StatusAccepted, []string{"x1"}, ReviewBasis{})

	matY1 := makeDecisionMat(space, "Y", "y1", "jo", ActorHuman, nil, fullMaterial("Y", "Commas", "Use commas", "p1", "repo1", "k1", []string{"export"}, nil, 20))
	stY, cmY := makeReviewStageAndCommit(space, "Y", "sy1", "cy1", "jo", ActorHuman, "y1", ReviewActionAccept, StatusAccepted, []string{"y1"}, ReviewBasis{})
	// Offline edit moves Y from k1 -> k2!
	matY2 := makeDecisionMat(space, "Y", "y2", "jo", ActorHuman, []string{"y1"}, fullMaterial("Y", "Commas", "Use commas", "p1", "repo1", "k2", []string{"export"}, nil, 20))

	matW := makeDecisionMat(space, "W", "w1", "sam", ActorHuman, nil, fullMaterial("W", "UTF8", "Use utf8", "p1", "repo1", "k2", []string{"export"}, nil, 30))
	stW, cmW := makeReviewStageAndCommit(space, "W", "sw1", "cw1", "sam", ActorHuman, "w1", ReviewActionAccept, StatusAccepted, []string{"w1"}, ReviewBasis{})

	sMove, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, matX, stX, cmX, matY1, stY, cmY, matY2, matW, stW, cmW}, ext)
	if sMove.Decisions[ObjectRef{SpaceID: space, ObjectID: "X"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("X MUST NOT win merely because Y moved out of k1; got %s", sMove.Decisions[ObjectRef{SpaceID: space, ObjectID: "X"}].Applicability)
	}
	if sMove.Decisions[ObjectRef{SpaceID: space, ObjectID: "W"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("destination subject k2 (W) MUST ALSO be withheld when Y moved into k2; got %s", sMove.Decisions[ObjectRef{SpaceID: space, ObjectID: "W"}].Applicability)
	}

	// Part B: D supersedes [B, C], E supersedes [D]; pure status repair on B/C leaves E current,
	// whereas offline material edit to retired C's body reopens review (withholds D and E)!
	matB := makeDecisionMat(space, "B", "b1", "sam", ActorHuman, nil, fullMaterial("B", "sB", "bodyB", "p1", "repo1", "sep", []string{"export"}, nil, 10))
	stB, cmB := makeReviewStageAndCommit(space, "B", "sb1", "cb1", "sam", ActorHuman, "b1", ReviewActionAccept, StatusAccepted, []string{"b1"}, ReviewBasis{})
	matC := makeDecisionMat(space, "C", "c1", "jo", ActorHuman, nil, fullMaterial("C", "sC", "bodyC", "p1", "repo1", "sep", []string{"export"}, nil, 20))
	stC, cmC := makeReviewStageAndCommit(space, "C", "sc1", "cc1", "jo", ActorHuman, "c1", ReviewActionAccept, StatusAccepted, []string{"c1"}, ReviewBasis{})
	matD := makeDecisionMat(space, "D", "d1", "sam", ActorHuman, nil, fullMaterial("D", "sD", "bodyD", "p1", "repo1", "sep", []string{"export"}, []string{"B", "C"}, 30))
	stD, cmD := makeReviewStageAndCommit(space, "D", "sd1", "cd1", "sam", ActorHuman, "d1", ReviewActionAccept, StatusAccepted, []string{"d1"}, ReviewBasis{
		Predecessors: []VersionRef{
			{SpaceID: space, ObjectID: "B", Version: "b1"},
			{SpaceID: space, ObjectID: "C", Version: "c1"},
		},
	})
	matE := makeDecisionMat(space, "E", "e1", "sam", ActorHuman, nil, fullMaterial("E", "sE", "bodyE", "p1", "repo1", "sep", []string{"export"}, []string{"D"}, 40))
	stE, cmE := makeReviewStageAndCommit(space, "E", "se1", "ce1", "sam", ActorHuman, "e1", ReviewActionAccept, StatusAccepted, []string{"e1"}, ReviewBasis{
		Predecessors: []VersionRef{{SpaceID: space, ObjectID: "D", Version: "d1"}},
	})
	// Pure status repair retiring B and C:
	repStB, repCmB := makeRepairStageAndCommit(space, "B", "rsb", "rcb", "sam", []string{"cb1"}, StatusSuperseded, "cb1", []string{"cd1"})
	repStC, repCmC := makeRepairStageAndCommit(space, "C", "rsc", "rcc", "sam", []string{"cc1"}, StatusSuperseded, "cc1", []string{"cd1"})

	baseFacts := []SignedFact{grant, matB, stB, cmB, matC, stC, cmC, matD, stD, cmD, matE, stE, cmE, repStB, repCmB, repStC, repCmC}
	sClean, _ := assertOrderIndependentConvergence(t, baseFacts, ext)
	if sClean.Decisions[ObjectRef{SpaceID: space, ObjectID: "E"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("pure status repair on B and C must leave E current, got %s", sClean.Decisions[ObjectRef{SpaceID: space, ObjectID: "E"}].Applicability)
	}

	// Now offline material edit to retired C's body!
	matC2 := makeDecisionMat(space, "C", "c2", "jo", ActorHuman, []string{"c1"}, fullMaterial("C", "sC", "EDITED bodyC", "p1", "repo1", "sep", []string{"export"}, nil, 20))
	sEdited, _ := assertOrderIndependentConvergence(t, append(baseFacts, matC2), ext)
	if sEdited.Decisions[ObjectRef{SpaceID: space, ObjectID: "E"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("offline edit to retired C must withhold E, got %s", sEdited.Decisions[ObjectRef{SpaceID: space, ObjectID: "E"}].Applicability)
	}

	// Part C: Owner changes Project repo binding revision after review -> withholds old & new subjects!
	bind1 := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "bind1"},
		Signer: "owner",
		Actor:  ActorHuman,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID:             "p1",
			OwnerTerm:             "term1",
			DescendsFromOwnerTerm: true,
			HeldGrantAtSign:       true,
			RepoBinding:           &RepoBindingChoice{CanonicalRepoID: "repo1"},
		},
	}
	bind2 := SignedFact{
		Key:            FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "bind2"},
		Signer:         "owner",
		Actor:          ActorHuman,
		ParentVersions: []string{"bind1"},
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID:             "p1",
			OwnerTerm:             "term1",
			DescendsFromOwnerTerm: true,
			HeldGrantAtSign:       true,
			RepoBinding:           &RepoBindingChoice{CanonicalRepoID: "repo2"},
		},
	}
	matBind := makeDecisionMat(space, "DB", "db1", "sam", ActorHuman, nil, fullMaterial("DB", "s", "b", "p1", "repo1", "kb", []string{"export"}, nil, 10))
	stBind, cmBind := makeReviewStageAndCommit(space, "DB", "sdb", "cdb", "sam", ActorHuman, "db1", ReviewActionAccept, StatusAccepted, []string{"db1"}, ReviewBasis{
		ProjectID:       "p1",
		BindingRevision: "bind1",
	})
	sBind, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, bind1, bind2, matBind, stBind, cmBind}, ext)
	if sBind.Decisions[ObjectRef{SpaceID: space, ObjectID: "DB"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("changing Project binding revision must withhold DB, got %s", sBind.Decisions[ObjectRef{SpaceID: space, ObjectID: "DB"}].Applicability)
	}
}

// Row 3: Sync a rival beyond history budget, truncate snapshot, or timeout -> old head unknown, NO withdrawal on timeout!
func TestThreeDevicesRow03_BudgetExhaustedTruncatedSnapshotNoFalseWithdrawal(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 2, "owner", "sam")
	matX := makeDecisionMat(space, "X", "x1", "sam", ActorHuman, nil, fullMaterial("X", "Tabs", "Body", "p1", "repo1", "sep", []string{"export"}, nil, 10))
	stX, cmX := makeReviewStageAndCommit(space, "X", "sx1", "cx1", "sam", ActorHuman, "x1", ReviewActionAccept, StatusAccepted, []string{"x1"}, ReviewBasis{})
	// Rival Y arrives just beyond budget!
	matY := makeDecisionMat(space, "Y", "y1", "owner", ActorHuman, nil, fullMaterial("Y", "Commas", "Body", "p1", "repo1", "sep", []string{"export"}, nil, 20))
	stY, cmY := makeReviewStageAndCommit(space, "Y", "sy1", "cy1", "owner", ActorHuman, "y1", ReviewActionAccept, StatusAccepted, []string{"y1"}, ReviewBasis{})

	ext := sharedExtrinsic(space, "sam")
	ext.Verification.BudgetExhaustedObjects = map[string]bool{space + "/Y": true}
	ext.Conversations = map[string]ConversationState{
		"conv1": {
			ConversationID: "conv1",
			VerifiedRoot:   true,
			Shown:          []ShownItem{{Ref: VersionRef{SpaceID: space, ObjectID: "X", Version: "x1"}, Kind: "decision"}},
			Seen:           []VersionRef{{SpaceID: space, ObjectID: "X", Version: "x1"}},
		},
	}

	state, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, matX, stX, cmX, matY, stY, cmY}, ext)
	if state.Decisions[ObjectRef{SpaceID: space, ObjectID: "X"}].Applicability != ApplicabilityUnknown {
		t.Fatalf("old head X must be unknown when rival Y exceeded budget, got %s", state.Decisions[ObjectRef{SpaceID: space, ObjectID: "X"}].Applicability)
	}
	if len(state.DefaultDigest.Items) != 0 {
		t.Fatalf("unknown head X must NOT enter recall/digest")
	}
	if state.DefaultDigest.UnverifiedCount == 0 || !strings.Contains(state.DefaultDigest.Text, "still unverified") {
		t.Fatalf("digest must report unverified count line, got count=%d text=%q", state.DefaultDigest.UnverifiedCount, state.DefaultDigest.Text)
	}
	// CRITICAL: NO withdrawal notice on unknown, and Shown/Seen preserved intact!
	if state.Conversations["conv1"].WithdrawalNotice != "" {
		t.Fatalf("must NOT emit withdrawal notice on unknown/budget exhaustion, got %q", state.Conversations["conv1"].WithdrawalNotice)
	}
	if len(state.Conversations["conv1"].UpdatedSeen) != 1 {
		t.Fatalf("must preserve Seen set unchanged on unknown")
	}

	// Truncated snapshot also yields unknown and no recall.
	extTrunc := sharedExtrinsic(space, "sam")
	extTrunc.Verification.SnapshotTruncated = map[string]bool{space: true}
	sTrunc, _ := Project(NewFactSet(grant, matX, stX, cmX), extTrunc)
	if sTrunc.Decisions[ObjectRef{SpaceID: space, ObjectID: "X"}].Applicability != ApplicabilityUnknown {
		t.Fatalf("truncated snapshot must yield unknown, got %s", sTrunc.Decisions[ObjectRef{SpaceID: space, ObjectID: "X"}].Applicability)
	}

	// Prompt timeout (D11): even if X is actually historical, timeout emits NOTHING and preserves Shown!
	extTimeout := sharedExtrinsic(space, "sam")
	extTimeout.Verification.PromptTimedOut = true
	extTimeout.Conversations = ext.Conversations
	sTimeout, effTimeout := Project(NewFactSet(grant, matX, stX, cmX, matY, stY, cmY), extTimeout)
	if sTimeout.Conversations["conv1"].WithdrawalNotice != "" || len(sTimeout.Conversations["conv1"].UpdatedSeen) != 1 {
		t.Fatalf("timeout must emit zero withdrawal and preserve Shown/Seen intact")
	}
	for _, ef := range effTimeout {
		if ef.Kind == EffectEmitWithdrawal {
			t.Fatalf("timeout must emit no withdrawal effect")
		}
	}
}

// Row 4: Accept E over B and C. Interrupt after every stage, status, and predecessor write.
func TestThreeDevicesRow04_InterruptAfterEveryWriteDevice3FinishesRepairs(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 2, "owner", "sam")
	matB := makeDecisionMat(space, "B", "b1", "sam", ActorHuman, nil, fullMaterial("B", "sB", "bB", "p1", "repo1", "sep", []string{"export"}, nil, 10))
	stB, cmB := makeReviewStageAndCommit(space, "B", "sb1", "cb1", "sam", ActorHuman, "b1", ReviewActionAccept, StatusAccepted, []string{"b1"}, ReviewBasis{})
	matC := makeDecisionMat(space, "C", "c1", "owner", ActorHuman, nil, fullMaterial("C", "sC", "bC", "p1", "repo1", "sep", []string{"export"}, nil, 20))
	stC, cmC := makeReviewStageAndCommit(space, "C", "sc1", "cc1", "owner", ActorHuman, "c1", ReviewActionAccept, StatusAccepted, []string{"c1"}, ReviewBasis{})
	matE := makeDecisionMat(space, "E", "e1", "sam", ActorHuman, nil, fullMaterial("E", "sE", "bE", "p1", "repo1", "sep", []string{"export"}, []string{"B", "C"}, 30))
	stE, cmE := makeReviewStageAndCommit(space, "E", "se1", "ce1", "sam", ActorHuman, "e1", ReviewActionAccept, StatusAccepted, []string{"e1"}, ReviewBasis{
		Predecessors: []VersionRef{
			{SpaceID: space, ObjectID: "B", Version: "b1"},
			{SpaceID: space, ObjectID: "C", Version: "c1"},
		},
	})
	ext := sharedExtrinsic(space, "owner")

	// Crash 1: stopped right after lone Stage on E (no Commit on E)!
	// Lone stage has ZERO effect: E is still proposed, B and C remain competing heads (withheld), zero repairs!
	sStageOnly, effStageOnly := assertOrderIndependentConvergence(t, []SignedFact{grant, matB, stB, cmB, matC, stC, cmC, matE, stE}, ext)
	if sStageOnly.Decisions[ObjectRef{SpaceID: space, ObjectID: "E"}].StoredStatus != StatusProposed {
		t.Fatalf("lone stage must leave E proposed, got %s", sStageOnly.Decisions[ObjectRef{SpaceID: space, ObjectID: "E"}].StoredStatus)
	}
	if len(effStageOnly) != 0 {
		t.Fatalf("lone stage must emit zero repair effects, got %d", len(effStageOnly))
	}

	// Crash 2: Commit on E succeeded, stopped BEFORE retiring B and C!
	// Device 3 rebuilds from history: E is current, emits repair effects for BOTH B and C!
	sAfterCommit, effAfterCommit := assertOrderIndependentConvergence(t, []SignedFact{grant, matB, stB, cmB, matC, stC, cmC, matE, stE, cmE}, ext)
	if sAfterCommit.Decisions[ObjectRef{SpaceID: space, ObjectID: "E"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("expected E current after commit, got %s", sAfterCommit.Decisions[ObjectRef{SpaceID: space, ObjectID: "E"}].Applicability)
	}
	if len(effAfterCommit) != 2 {
		t.Fatalf("expected 2 repair effects (for B and C), got %d: %+v", len(effAfterCommit), effAfterCommit)
	}

	// Crash 3: Retired B, crashed BEFORE retiring C! Device 3 emits ONLY repair for C!
	repStB, repCmB := makeRepairStageAndCommit(space, "B", "rsb", "rcb", "owner", []string{"cb1"}, StatusSuperseded, "cb1", []string{"ce1"})
	sPartial, effPartial := assertOrderIndependentConvergence(t, []SignedFact{grant, matB, stB, cmB, matC, stC, cmC, matE, stE, cmE, repStB, repCmB}, ext)
	if sPartial.Decisions[ObjectRef{SpaceID: space, ObjectID: "E"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("expected E still current")
	}
	if len(effPartial) != 1 || effPartial[0].ObjectID != "C" || effPartial[0].DesiredStatus != StatusSuperseded {
		t.Fatalf("expected exactly 1 remaining repair for C, got %+v", effPartial)
	}

	// Done: Both B and C retired -> zero pending repairs!
	repStC, repCmC := makeRepairStageAndCommit(space, "C", "rsc", "rcc", "owner", []string{"cc1"}, StatusSuperseded, "cc1", []string{"ce1"})
	_, effDone := assertOrderIndependentConvergence(t, []SignedFact{grant, matB, stB, cmB, matC, stC, cmC, matE, stE, cmE, repStB, repCmB, repStC, repCmC}, ext)
	if len(effDone) != 0 {
		t.Fatalf("expected zero repair effects once settled, got %+v", effDone)
	}
}

// Row 5: Accept B over A, retire A, sync offline rejection of B. Final rejection restores unchanged eligible A
// ONLY when alone, repair-retired, and unchanged (NOT with another successor, manual retirement, or changed A).
func TestThreeDevicesRow05_DisputedBAndConditionalRestorationOfA(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 3, "owner", "sam", "jo")
	ext := sharedExtrinsic(space, "sam")

	matA := makeDecisionMat(space, "A", "a1", "sam", ActorHuman, nil, fullMaterial("A", "Tabs", "Use tabs", "p1", "repo1", "sep", []string{"export"}, nil, 10))
	stA, cmA := makeReviewStageAndCommit(space, "A", "sa1", "ca1", "sam", ActorHuman, "a1", ReviewActionAccept, StatusAccepted, []string{"a1"}, ReviewBasis{})
	matB := makeDecisionMat(space, "B", "b1", "sam", ActorHuman, nil, fullMaterial("B", "Commas", "Use commas", "p1", "repo1", "sep", []string{"export"}, []string{"A"}, 20))
	stBAcc, cmBAcc := makeReviewStageAndCommit(space, "B", "sb1", "cb1", "sam", ActorHuman, "b1", ReviewActionAccept, StatusAccepted, []string{"b1"}, ReviewBasis{
		Predecessors: []VersionRef{{SpaceID: space, ObjectID: "A", Version: "a1"}},
	})
	repStA, repCmA := makeRepairStageAndCommit(space, "A", "rsa", "rca", "sam", []string{"ca1"}, StatusSuperseded, "ca1", []string{"cb1"})

	// Concurrent offline rejection of B by Jo (does NOT descend from cb1)!
	stBRej, cmBRej := makeReviewStageAndCommit(space, "B", "sb2", "cb2", "jo", ActorHuman, "b1", ReviewActionReject, StatusRejected, []string{"b1"}, ReviewBasis{})

	// 1. During dispute: BOTH A and B withheld, NO restoration repair!
	sDispute, effDispute := assertOrderIndependentConvergence(t, []SignedFact{grant, matA, stA, cmA, matB, stBAcc, cmBAcc, repStA, repCmA, stBRej, cmBRej}, ext)
	if sDispute.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability != ApplicabilityWithheld ||
		sDispute.Decisions[ObjectRef{SpaceID: space, ObjectID: "B"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("both A and B must be withheld during accept/reject dispute")
	}
	if len(effDispute) != 0 {
		t.Fatalf("must NOT restore A while B is disputed, got %+v", effDispute)
	}

	// 2. Final acceptance covering both cb1 and cb2 -> B stays current, A stays superseded!
	stBFinalAcc, cmBFinalAcc := makeReviewStageAndCommit(space, "B", "sb3", "cb3", "owner", ActorHuman, "b1", ReviewActionAccept, StatusAccepted, []string{"cb1", "cb2"}, ReviewBasis{
		PriorStatusChanges: []string{"cb1", "cb2"},
		Predecessors:       []VersionRef{{SpaceID: space, ObjectID: "A", Version: "a1"}},
	})
	sKeepB, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, matA, stA, cmA, matB, stBAcc, cmBAcc, repStA, repCmA, stBRej, cmBRej, stBFinalAcc, cmBFinalAcc}, ext)
	if sKeepB.Decisions[ObjectRef{SpaceID: space, ObjectID: "B"}].Applicability != ApplicabilityCurrent ||
		sKeepB.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability != ApplicabilityHistorical {
		t.Fatalf("final acceptance of B must keep B current and A historical")
	}

	// 3. Final rejection covering both cb1 and cb2 -> unchanged repair-retired A returns to current AND emits restore repair!
	stBFinalRej, cmBFinalRej := makeReviewStageAndCommit(space, "B", "sb4", "cb4", "owner", ActorHuman, "b1", ReviewActionReject, StatusRejected, []string{"cb1", "cb2"}, ReviewBasis{
		PriorStatusChanges: []string{"cb1", "cb2"},
	})
	factsRestoreA := []SignedFact{grant, matA, stA, cmA, matB, stBAcc, cmBAcc, repStA, repCmA, stBRej, cmBRej, stBFinalRej, cmBFinalRej}
	sRestoreA, effRestoreA := assertOrderIndependentConvergence(t, factsRestoreA, ext)
	if sRestoreA.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("final rejection of B must restore unchanged sole-head A to current, got %s", sRestoreA.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability)
	}
	if len(effRestoreA) != 1 || effRestoreA[0].ObjectID != "A" || effRestoreA[0].DesiredStatus != StatusAccepted {
		t.Fatalf("expected 1 repair effect restoring A to accepted, got %+v", effRestoreA)
	}

	// 4. Repeat with changed A -> NO automatic revival!
	matA2 := makeDecisionMat(space, "A", "a2", "jo", ActorHuman, []string{"a1"}, fullMaterial("A", "EDITED", "Use tabs", "p1", "repo1", "sep", []string{"export"}, nil, 10))
	sChangedA, effChangedA := assertOrderIndependentConvergence(t, append(factsRestoreA, matA2), ext)
	if sChangedA.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability != ApplicabilityWithheld || len(effChangedA) != 0 {
		t.Fatalf("changed A must be withheld with zero automatic revival")
	}

	// 5. Repeat with independent (non-repair) retirement of A -> NO automatic revival!
	manualRetireA := SignedFact{
		Key:            FactKey{Kind: FactReviewCommit, SpaceID: space, ObjectID: "A", Version: "manualRetire"},
		Signer:         "owner",
		Actor:          ActorHuman,
		ParentVersions: []string{"ca1"},
		ReviewCommit: &ReviewCommitPayload{
			Status:              StatusSuperseded,
			IsLegacyStatusWrite: true,
		},
	}
	_, effManual := assertOrderIndependentConvergence(t, []SignedFact{grant, matA, stA, cmA, manualRetireA, matB, stBAcc, cmBAcc, stBRej, cmBRej, stBFinalRej, cmBFinalRej}, ext)
	if len(effManual) != 0 {
		t.Fatalf("must NEVER auto-restore an independently retired A, got %+v", effManual)
	}
}

// Row 6: Change staged review before status, retry lost receipt, reapprove accepted record; no blind write / legacy fallback.
func TestThreeDevicesRow06_OverwrittenStageNoLegacyFallbackAndReapproval(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 2, "owner", "sam")
	ext := sharedExtrinsic(space, "sam")
	mat := makeDecisionMat(space, "D1", "v1", "sam", ActorHuman, nil, fullMaterial("D1", "Tabs", "Body", "p1", "repo1", "sep", []string{"export"}, nil, 10))

	// Sam stages st1, then stages st2 (overwriting st1), then commits against stale st1 -> WITHHELD!
	st1, _ := makeReviewStageAndCommit(space, "D1", "st1", "cm_unused", "sam", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{})
	st2, _ := makeReviewStageAndCommit(space, "D1", "st2", "cm_unused2", "sam", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"st1"}, ReviewBasis{})
	staleCommit := SignedFact{
		Key:            FactKey{Kind: FactReviewCommit, SpaceID: space, ObjectID: "D1", Version: "cm1"},
		Signer:         "sam",
		Actor:          ActorHuman,
		ParentVersions: []string{"st2"},
		ReviewCommit: &ReviewCommitPayload{
			Status:              StatusAccepted,
			ConsumedStageID:     "st1",
			ConditionalVerified: true,
		},
	}
	sOverwritten, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, mat, st1, st2, staleCommit}, ext)
	if sOverwritten.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("overwritten stage commit must be withheld, got %s", sOverwritten.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].Applicability)
	}

	// Blind unconditional status write -> WITHHELD!
	blindCommit := SignedFact{
		Key:            FactKey{Kind: FactReviewCommit, SpaceID: space, ObjectID: "D1", Version: "cmBlind"},
		Signer:         "sam",
		Actor:          ActorHuman,
		ParentVersions: []string{"st1"},
		ReviewCommit: &ReviewCommitPayload{
			Status:              StatusAccepted,
			ConsumedStageID:     "st1",
			ConditionalVerified: false,
		},
	}
	sBlind, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, mat, st1, blindCommit}, ext)
	if sBlind.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("blind status write must be withheld")
	}

	// Legacy fallback after a stage existed -> WITHHELD!
	legacyAfterStage := SignedFact{
		Key:            FactKey{Kind: FactReviewCommit, SpaceID: space, ObjectID: "D1", Version: "cmLeg"},
		Signer:         "sam",
		Actor:          ActorHuman,
		ParentVersions: []string{"st1"},
		ReviewCommit: &ReviewCommitPayload{
			Status:                    StatusAccepted,
			IsLegacyStatusWrite:       true,
			LegacyMaterialVersion:     "v1",
			LegacyBodyCompleteAtWrite: true,
		},
	}
	sNoFallback, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, mat, st1, legacyAfterStage}, ext)
	if sNoFallback.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("must never fall back to legacy after stage existed")
	}

	// Fresh reapproval of already accepted record (fresh stage + fresh commit covering cmA) -> CURRENT!
	stA, cmA := makeReviewStageAndCommit(space, "D1", "stA", "cmA", "sam", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{})
	stRe, cmRe := makeReviewStageAndCommit(space, "D1", "stRe", "cmRe", "owner", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"cmA"}, ReviewBasis{
		PriorStatusChanges: []string{"cmA"},
	})
	sReapprove, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, mat, stA, cmA, stRe, cmRe}, ext)
	dv := sReapprove.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}]
	if dv.Applicability != ApplicabilityCurrent || dv.ApprovalChangeID != "cmRe" || dv.ReviewerAccount != "owner" {
		t.Fatalf("expected fresh reapproval current with cmRe/owner, got %+v", dv)
	}
}

// Row 7: Ownership terms Sam -> Jo -> Sam (3 distinct terms), promote writer after ignored list edit, concurrent choices.
func TestThreeDevicesRow07_OwnershipTermsAndConcurrentControls(t *testing.T) {
	space := "sp1"
	ext := sharedExtrinsic(space, "sam")

	// Term 1: Sam is owner. Sam narrows reviewers to ["sam"].
	// Meanwhile non-owner Jo writes a list naming ["jo"] (MUST BE IGNORED even after Jo becomes owner!).
	g1 := makeOwnershipGrant(space, "term1", "sam", nil, true, 2, "sam", "jo")
	samListT1 := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "c_sam_t1"},
		Signer: "sam",
		Actor:  ActorHuman,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID:             "p1",
			OwnerTerm:             "term1",
			DescendsFromOwnerTerm: true,
			HeldGrantAtSign:       true,
			Reviewers:             &ControlChoice{Mode: ChoiceList, Accounts: []string{"sam"}},
		},
	}
	joForgedT1 := SignedFact{
		Key:            FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "c_jo_forged"},
		Signer:         "jo",
		Actor:          ActorHuman,
		ParentVersions: []string{"c_sam_t1"},
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID:             "p1",
			OwnerTerm:             "term1",
			DescendsFromOwnerTerm: true,
			HeldGrantAtSign:       false,
			Reviewers:             &ControlChoice{Mode: ChoiceList, Accounts: []string{"jo"}},
		},
	}
	matJo := makeDecisionMat(space, "DJ", "dj1", "jo", ActorHuman, nil, fullMaterial("DJ", "s", "b", "p1", "repo1", "k", []string{"export"}, nil, 10))
	stJo, cmJo := makeReviewStageAndCommit(space, "DJ", "sdj", "cdj", "jo", ActorHuman, "dj1", ReviewActionAccept, StatusAccepted, []string{"dj1"}, ReviewBasis{})

	// Under Term 1: Jo's forged list is ignored; DJ accepted by Jo is withheld!
	sT1, _ := assertOrderIndependentConvergence(t, []SignedFact{g1, samListT1, joForgedT1, matJo, stJo, cmJo}, ext)
	if sT1.Decisions[ObjectRef{SpaceID: space, ObjectID: "DJ"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("case 28: non-owner list edit must be ignored and DJ withheld")
	}

	// Term 2: Sam transfers ownership to Jo! Jo's old T1 edit does NOT validate; space is WITHHELD until Jo confirms in term2!
	g2 := makeOwnershipGrant(space, "term2", "jo", []string{"term1"}, true, 2, "sam", "jo")
	sT2Unconfirmed, _ := assertOrderIndependentConvergence(t, []SignedFact{g1, g2, samListT1, joForgedT1, matJo, stJo, cmJo}, ext)
	if sT2Unconfirmed.Spaces[space].Status != ApplicabilityWithheld {
		t.Fatalf("after transfer to Jo, space controls must be withheld until explicit confirmation in term2, got %s", sT2Unconfirmed.Spaces[space].Status)
	}

	// Term 3: Jo transfers ownership BACK to Sam! (Sam -> Jo -> Sam = 3 distinct terms).
	// Sam's old term1 list MUST NOT revive! Space is WITHHELD until Sam explicitly chooses in term3!
	g3 := makeOwnershipGrant(space, "term3", "sam", []string{"term2"}, true, 2, "sam", "jo")
	sT3Unconfirmed, _ := assertOrderIndependentConvergence(t, []SignedFact{g1, g2, g3, samListT1, joForgedT1, matJo, stJo, cmJo}, ext)
	if sT3Unconfirmed.Spaces[space].Status != ApplicabilityWithheld || sT3Unconfirmed.Spaces[space].CurrentTerm != "term3" {
		t.Fatalf("term1 list must NEVER revive in term3; got status=%s term=%s", sT3Unconfirmed.Spaces[space].Status, sT3Unconfirmed.Spaces[space].CurrentTerm)
	}

	// Concurrent owner choices on two of Sam's devices in term3 -> WITHHELD!
	samChoiceA := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "c_t3_a"},
		Signer: "sam",
		Actor:  ActorHuman,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID:             "p1",
			OwnerTerm:             "term3",
			DescendsFromOwnerTerm: true,
			HeldGrantAtSign:       true,
			Reviewers:             &ControlChoice{Mode: ChoiceDefault},
		},
	}
	samChoiceB := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "c_t3_b"},
		Signer: "sam",
		Actor:  ActorHuman,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID:             "p1",
			OwnerTerm:             "term3",
			DescendsFromOwnerTerm: true,
			HeldGrantAtSign:       true,
			Reviewers:             &ControlChoice{Mode: ChoiceList, Accounts: []string{"sam", "jo"}},
		},
	}
	sConc, _ := assertOrderIndependentConvergence(t, []SignedFact{g1, g2, g3, samListT1, samChoiceA, samChoiceB}, ext)
	if sConc.Spaces[space].Status != ApplicabilityWithheld {
		t.Fatalf("concurrent owner choices must withhold space controls")
	}

	// Reconciling choice descending from BOTH -> CURRENT!
	samReconcile := SignedFact{
		Key:            FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "c_t3_final"},
		Signer:         "sam",
		Actor:          ActorHuman,
		ParentVersions: []string{"c_t3_a", "c_t3_b"},
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID:             "p1",
			OwnerTerm:             "term3",
			DescendsFromOwnerTerm: true,
			HeldGrantAtSign:       true,
			Reviewers:             &ControlChoice{Mode: ChoiceList, Accounts: []string{"sam", "jo"}},
		},
	}
	sOK, _ := assertOrderIndependentConvergence(t, []SignedFact{g1, g2, g3, samListT1, samChoiceA, samChoiceB, samReconcile, matJo, stJo, cmJo}, ext)
	if sOK.Spaces[space].Status != ApplicabilityCurrent || sOK.Decisions[ObjectRef{SpaceID: space, ObjectID: "DJ"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("reconciled term3 choice must make space and DJ current, got space=%s dj=%s", sOK.Spaces[space].Status, sOK.Decisions[ObjectRef{SpaceID: space, ObjectID: "DJ"}].Applicability)
	}
}

// Row 8: Share a solo space, then receive an earlier agent acceptance late -> human review required for both!
func TestThreeDevicesRow08_SoloToSharedLateAgentAcceptance(t *testing.T) {
	space := "spSolo"
	// While solo (memberCount=1, IsShared=false): agent acceptance with SoloScope=true IS current!
	gSolo := makeOwnershipGrant(space, "term1", "sam", nil, false, 1, "sam")
	mat := makeDecisionMat(space, "D1", "v1", "sam", ActorAgent, nil, fullMaterial("Solo rule", "Tabs", "Body", "p1", "repo1", "sep", []string{"export"}, nil, 10))
	st, cm := makeReviewStageAndCommit(space, "D1", "st1", "cm1", "sam", ActorAgent, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{
		SoloScope: true,
	})

	extSolo := ExtrinsicInputs{
		CallerAccountID: "sam",
		ReadableSpaces:  map[string]SpaceAccess{space: {CanRead: true, CanWrite: true, Role: RoleOwner, IsShared: false, MemberCount: 1}},
		DeclaredUse:     UseCurrent,
		Verification:    VerificationMeta{ConditionalWriteSupported: true},
	}
	sSolo, _ := assertOrderIndependentConvergence(t, []SignedFact{gSolo, mat, st, cm}, extSolo)
	if sSolo.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("agent acceptance in solo space must be current, got %s", sSolo.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].Applicability)
	}

	// Space is now shared (and another earlier solo agent acceptance D2 arrives late)!
	matLate := makeDecisionMat(space, "D2", "v1", "sam", ActorAgent, nil, fullMaterial("Late solo rule", "UTF8", "Body", "p1", "repo1", "enc", []string{"export"}, nil, 5))
	stLate, cmLate := makeReviewStageAndCommit(space, "D2", "st2", "cm2", "sam", ActorAgent, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{
		SoloScope: true,
	})
	extShared := sharedExtrinsic(space, "sam")
	sShared, _ := assertOrderIndependentConvergence(t, []SignedFact{gSolo, mat, st, cm, matLate, stLate, cmLate}, extShared)
	for _, id := range []string{"D1", "D2"} {
		dv := sShared.Decisions[ObjectRef{SpaceID: space, ObjectID: id}]
		if dv.Applicability != ApplicabilityWithheld {
			t.Fatalf("after sharing, solo/late agent rule %s MUST be withheld for human review, got %s", id, dv.Applicability)
		}
	}

	// Gardener can NEVER accept even in a solo space!
	stGard, cmGard := makeReviewStageAndCommit(space, "DG", "stg", "cmg", "sam", ActorGardener, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{SoloScope: true})
	matGard := makeDecisionMat(space, "DG", "v1", "sam", ActorGardener, nil, fullMaterial("Gardener", "s", "b", "p1", "repo1", "kg", []string{"export"}, nil, 15))
	sGard, _ := Project(NewFactSet(gSolo, matGard, stGard, cmGard), extSolo)
	if sGard.Decisions[ObjectRef{SpaceID: space, ObjectID: "DG"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("gardener must NEVER be able to accept a Decision")
	}
}

// Row 9: Access revocation & narrowing (zero disclosure on denied space; hidden project never leaks).
func TestThreeDevicesRow09_AccessRevocationZeroDisclosureAndRouting(t *testing.T) {
	spExport := "spExport"
	spStorage := "spStorage"
	gE := makeOwnershipGrant(spExport, "tE", "owner", nil, true, 2, "owner", "sam")
	gS := makeOwnershipGrant(spStorage, "tS", "owner", nil, true, 2, "owner", "sam")
	bindE := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: spExport, ObjectID: "pE", Version: "bE1"},
		Signer: "owner",
		Actor:  ActorHuman,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID: "pE", OwnerTerm: "tE", DescendsFromOwnerTerm: true, HeldGrantAtSign: true,
			RepoBinding: &RepoBindingChoice{CanonicalRepoID: "git.example:8443/team/export"},
		},
	}
	bindS := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: spStorage, ObjectID: "pS", Version: "bS1"},
		Signer: "owner",
		Actor:  ActorHuman,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID: "pS", OwnerTerm: "tS", DescendsFromOwnerTerm: true, HeldGrantAtSign: true,
			RepoBinding: &RepoBindingChoice{CanonicalRepoID: "git.example:9443/team/export"},
		},
	}
	matS := makeDecisionMat(spStorage, "DS", "ds1", "owner", ActorHuman, nil, fullMaterial("Secret Storage Rule", "Secret", "Body", "pS", "git.example:9443/team/export", "k", []string{"storage"}, nil, 10))
	stS, cmS := makeReviewStageAndCommit(spStorage, "DS", "sts", "cms", "owner", ActorHuman, "ds1", ReviewActionAccept, StatusAccepted, []string{"ds1"}, ReviewBasis{})

	// Seat has access ONLY to spExport (spStorage revoked / absent), querying Storage repo & Storage decision!
	ext := ExtrinsicInputs{
		CallerAccountID: "sam",
		ReadableSpaces: map[string]SpaceAccess{
			spExport:  {CanRead: true, CanWrite: true, Role: RoleWriter, IsShared: true, MemberCount: 2},
			spStorage: {CanRead: true, GrantRevoked: true},
		},
		TargetScope: ScopeFilter{RepoQuery: "git.example:9443/team/export"},
		Queries: []ApplicabilityQuery{
			{QueryID: "qSecret", Ref: VersionRef{SpaceID: spStorage, ObjectID: "DS", Version: "ds1"}, Kind: "decision", Use: UseSnapshot},
		},
	}
	state, _ := assertOrderIndependentConvergence(t, []SignedFact{gE, gS, bindE, bindS, matS, stS, cmS}, ext)
	if state.Routing.Status != "no_verified_project" || len(state.Routing.Candidates) != 0 {
		t.Fatalf("hidden/revoked space must return no_verified_project with zero candidates, got %+v", state.Routing)
	}
	qRes := state.Queries["qSecret"]
	if !qRes.AccessDenied || qRes.Applicability != ApplicabilityDenied || qRes.StoredStatus != "" || qRes.WinnerRef != nil || qRes.SnapshotPermitted {
		t.Fatalf("denied read must disclose ZERO details, got %+v", qRes)
	}
	if _, leaked := state.Decisions[ObjectRef{SpaceID: spStorage, ObjectID: "DS"}]; leaked {
		t.Fatalf("revoked space decision must not appear in DerivedState.Decisions")
	}
}

// Row 10: Reverse area order, duplicate keys, change only summary, or omit property page [M12].
func TestThreeDevicesRow10_CanonicalAreasSummaryEditAndIncompleteProjection(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 2, "owner", "sam")
	ext := sharedExtrinsic(space, "sam")

	// Equivalent area sets [ui, chat, ui] and [chat, ui] MUST compete!
	mat1 := makeDecisionMat(space, "D1", "v1", "sam", ActorHuman, nil, fullMaterial("Rule1", "Use tabs", "Body", "p1", "repo1", "sep", []string{"ui", "chat", "ui"}, nil, 10))
	st1, cm1 := makeReviewStageAndCommit(space, "D1", "s1", "c1", "sam", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{})
	mat2 := makeDecisionMat(space, "D2", "v1", "owner", ActorHuman, nil, fullMaterial("Rule2", "Use commas", "Body", "p1", "repo1", "sep", []string{"chat", "ui"}, nil, 20))
	st2, cm2 := makeReviewStageAndCommit(space, "D2", "s2", "c2", "owner", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{})
	// Partial overlap [ui] MUST stay a separate subject (current)!
	mat3 := makeDecisionMat(space, "D3", "v1", "owner", ActorHuman, nil, fullMaterial("Rule3", "Separate", "Body", "p1", "repo1", "sep", []string{"ui"}, nil, 30))
	st3, cm3 := makeReviewStageAndCommit(space, "D3", "s3", "c3", "owner", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{})

	s1, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, mat1, st1, cm1, mat2, st2, cm2, mat3, st3, cm3}, ext)
	if s1.Decisions[ObjectRef{SpaceID: space, ObjectID: "D1"}].Applicability != ApplicabilityWithheld ||
		s1.Decisions[ObjectRef{SpaceID: space, ObjectID: "D2"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("canonical equivalent area sets must compete (withheld)")
	}
	if s1.Decisions[ObjectRef{SpaceID: space, ObjectID: "D3"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("partial overlap [ui] must remain independent and current, got %s", s1.Decisions[ObjectRef{SpaceID: space, ObjectID: "D3"}].Applicability)
	}

	// Changing ONLY any.description (summary) while body stays identical -> WITHHELD!
	mat3EditSummary := makeDecisionMat(space, "D3", "v2", "sam", ActorHuman, []string{"v1"}, fullMaterial("Rule3", "CHANGED SUMMARY", "Body", "p1", "repo1", "sep", []string{"ui"}, nil, 30))
	sSum, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, mat3, st3, cm3, mat3EditSummary}, ext)
	if sSum.Decisions[ObjectRef{SpaceID: space, ObjectID: "D3"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("editing only summary (any.description) must withhold D3, got %s", sSum.Decisions[ObjectRef{SpaceID: space, ObjectID: "D3"}].Applicability)
	}

	// Missing property page (AreasPresent=false or SummaryPresent=false) -> UNKNOWN, NEVER empty set!
	partial := fullMaterial("RuleP", "", "Body", "p1", "repo1", "kp", nil, nil, 40)
	partial.AreasPresent = false
	matPartial := makeDecisionMat(space, "DP", "v1", "sam", ActorHuman, nil, partial)
	stP, cmP := makeReviewStageAndCommit(space, "DP", "sp", "cp", "sam", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{})
	sPartial, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, matPartial, stP, cmP}, ext)
	if sPartial.Decisions[ObjectRef{SpaceID: space, ObjectID: "DP"}].Applicability != ApplicabilityUnknown {
		t.Fatalf("missing property projection must yield unknown, never empty set; got %s", sPartial.Decisions[ObjectRef{SpaceID: space, ObjectID: "DP"}].Applicability)
	}
}

// Row 11: Self-link, two-record cycle A <-> B with exposed K, cross-scope mutual links, and never-accepted draft P.
func TestThreeDevicesRow11_MalformedLinksCyclesRecoveryAndDraftQuarantine(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 2, "owner", "sam")
	ext := sharedExtrinsic(space, "sam")

	// Part A: Never-accepted draft P naming itself and A -> ONLY P quarantined; valid A stays CURRENT!
	matA := makeDecisionMat(space, "A", "a1", "sam", ActorHuman, nil, fullMaterial("A", "Tabs", "Body", "p1", "repo1", "sep", []string{"export"}, nil, 10))
	stA, cmA := makeReviewStageAndCommit(space, "A", "sa1", "ca1", "sam", ActorHuman, "a1", ReviewActionAccept, StatusAccepted, []string{"a1"}, ReviewBasis{})
	matP := makeDecisionMat(space, "P", "p1v", "owner", ActorHuman, nil, fullMaterial("P", "Bad draft", "Body", "p1", "repo1", "sep", []string{"export"}, []string{"P", "A"}, 20))

	sDraft, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, matA, stA, cmA, matP}, ext)
	if sDraft.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("never-accepted malformed draft P must NOT block valid A, got %s", sDraft.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability)
	}
	if !sDraft.Decisions[ObjectRef{SpaceID: space, ObjectID: "P"}].QuarantinedDraft {
		t.Fatalf("expected P quarantined alone")
	}

	// Deliver offline acceptance of P -> forces reclassification, now A's subject is WITHHELD!
	stP, cmP := makeReviewStageAndCommit(space, "P", "sp1", "cp1", "owner", ActorHuman, "p1v", ReviewActionAccept, StatusAccepted, []string{"p1v"}, ReviewBasis{})
	sDraftAcc, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, matA, stA, cmA, matP, stP, cmP}, ext)
	if sDraftAcc.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("once P receives offline acceptance, subject must be withheld, got %s", sDraftAcc.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability)
	}

	// Part B: Same-scope cycle A <-> B and B -> K (with K eligible in Export)!
	// Withheld even with zero heads! Recovery excluding A->B and B->A exposes K so D MUST supersede [A, B, K]!
	matK := makeDecisionMat(space, "K", "k1", "sam", ActorHuman, nil, fullMaterial("K", "Orig", "Body", "p1", "repo1", "cyc", []string{"export"}, nil, 5))
	stK, cmK := makeReviewStageAndCommit(space, "K", "sk1", "ck1", "sam", ActorHuman, "k1", ReviewActionAccept, StatusAccepted, []string{"k1"}, ReviewBasis{})
	matCA := makeDecisionMat(space, "CA", "ca_v1", "sam", ActorHuman, nil, fullMaterial("CA", "A", "Body", "p1", "repo1", "cyc", []string{"export"}, []string{"CB"}, 10))
	stCA, cmCA := makeReviewStageAndCommit(space, "CA", "sca1", "cca1", "sam", ActorHuman, "ca_v1", ReviewActionAccept, StatusAccepted, []string{"ca_v1"}, ReviewBasis{})
	matCB := makeDecisionMat(space, "CB", "cb_v1", "owner", ActorHuman, nil, fullMaterial("CB", "B", "Body", "p1", "repo1", "cyc", []string{"export"}, []string{"CA", "K"}, 15))
	stCB, cmCB := makeReviewStageAndCommit(space, "CB", "scb1", "ccb1", "owner", ActorHuman, "cb_v1", ReviewActionAccept, StatusAccepted, []string{"cb_v1"}, ReviewBasis{})

	cycleBase := []SignedFact{grant, matK, stK, cmK, matCA, stCA, cmCA, matCB, stCB, cmCB}
	sCyc, _ := assertOrderIndependentConvergence(t, cycleBase, ext)
	for _, id := range []string{"K", "CA", "CB"} {
		if sCyc.Decisions[ObjectRef{SpaceID: space, ObjectID: id}].Applicability != ApplicabilityWithheld {
			t.Fatalf("cycle must withhold %s even with zero heads, got %s", id, sCyc.Decisions[ObjectRef{SpaceID: space, ObjectID: id}].Applicability)
		}
	}

	// Incomplete recovery R_bad forgets exposed K (supersedes only [CA, CB]) -> R_bad and K COMPETE (withheld)!
	exclusions := []ExcludedEdge{
		{SourceObjectID: "CA", SourceVersion: "ca_v1", LinkChangeID: "ca_v1", TargetObjectID: "CB"},
		{SourceObjectID: "CB", SourceVersion: "cb_v1", LinkChangeID: "cb_v1", TargetObjectID: "CA"},
	}
	matRBad := makeDecisionMat(space, "RBad", "rb1", "owner", ActorHuman, nil, fullMaterial("RBad", "Rec", "Body", "p1", "repo1", "cyc", []string{"export"}, []string{"CA", "CB"}, 25))
	stRBad, cmRBad := makeReviewStageAndCommit(space, "RBad", "srb", "crb", "owner", ActorHuman, "rb1", ReviewActionAccept, StatusAccepted, []string{"rb1"}, ReviewBasis{
		ExcludedEdges: exclusions,
	})
	sRBad, _ := assertOrderIndependentConvergence(t, append(append([]SignedFact(nil), cycleBase...), matRBad, stRBad, cmRBad), ext)
	if sRBad.Decisions[ObjectRef{SpaceID: space, ObjectID: "RBad"}].Applicability != ApplicabilityWithheld ||
		sRBad.Decisions[ObjectRef{SpaceID: space, ObjectID: "K"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("recovery forgetting exposed K must leave RBad and K competing (withheld)")
	}

	// Complete recovery RGood supersedes [CA, CB, K] with exact ExcludedEdges -> RGood CURRENT!
	matRGood := makeDecisionMat(space, "RGood", "rg1", "owner", ActorHuman, nil, fullMaterial("RGood", "Fixed", "Body", "p1", "repo1", "cyc", []string{"export"}, []string{"CA", "CB", "K"}, 25))
	stRGood, cmRGood := makeReviewStageAndCommit(space, "RGood", "srg", "crg", "owner", ActorHuman, "rg1", ReviewActionAccept, StatusAccepted, []string{"rg1"}, ReviewBasis{
		ExcludedEdges: exclusions,
	})
	sRGood, effRGood := assertOrderIndependentConvergence(t, append(append([]SignedFact(nil), cycleBase...), matRGood, stRGood, cmRGood), ext)
	if sRGood.Decisions[ObjectRef{SpaceID: space, ObjectID: "RGood"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("complete recovery RGood must be current, got %s", sRGood.Decisions[ObjectRef{SpaceID: space, ObjectID: "RGood"}].Applicability)
	}
	if len(effRGood) != 3 {
		t.Fatalf("expected 3 retirement repairs for CA, CB, K; got %d", len(effRGood))
	}

	// Part C: Cross-scope mutual links (XA in Export, XB & XK in Storage).
	// Recovering Export alone makes Export current while Storage stays withheld independently!
	matXA := makeDecisionMat(space, "XA", "xa1", "sam", ActorHuman, nil, fullMaterial("XA", "s", "b", "p1", "repo1", "k", []string{"export"}, []string{"XB"}, 10))
	stXA, cmXA := makeReviewStageAndCommit(space, "XA", "sxa", "cxa", "sam", ActorHuman, "xa1", ReviewActionAccept, StatusAccepted, []string{"xa1"}, ReviewBasis{})
	matXK := makeDecisionMat(space, "XK", "xk1", "sam", ActorHuman, nil, fullMaterial("XK", "s", "b", "p1", "repo1", "k", []string{"storage"}, nil, 5))
	stXK, cmXK := makeReviewStageAndCommit(space, "XK", "sxk", "cxk", "sam", ActorHuman, "xk1", ReviewActionAccept, StatusAccepted, []string{"xk1"}, ReviewBasis{})
	matXB := makeDecisionMat(space, "XB", "xb1", "owner", ActorHuman, nil, fullMaterial("XB", "s", "b", "p1", "repo1", "k", []string{"storage"}, []string{"XA", "XK"}, 15))
	stXB, cmXB := makeReviewStageAndCommit(space, "XB", "sxb", "cxb", "owner", ActorHuman, "xb1", ReviewActionAccept, StatusAccepted, []string{"xb1"}, ReviewBasis{})

	// Recover ONLY Export (DExp over XA excluding XA->XB):
	matDExp := makeDecisionMat(space, "DExp", "de1", "sam", ActorHuman, nil, fullMaterial("DExp", "Export fixed", "Body", "p1", "repo1", "k", []string{"export"}, []string{"XA"}, 30))
	stDExp, cmDExp := makeReviewStageAndCommit(space, "DExp", "sde", "cde", "sam", ActorHuman, "de1", ReviewActionAccept, StatusAccepted, []string{"de1"}, ReviewBasis{
		ExcludedEdges: []ExcludedEdge{{SourceObjectID: "XA", SourceVersion: "xa1", LinkChangeID: "xa1", TargetObjectID: "XB"}},
	})
	sCross, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, matXA, stXA, cmXA, matXK, stXK, cmXK, matXB, stXB, cmXB, matDExp, stDExp, cmDExp}, ext)
	if sCross.Decisions[ObjectRef{SpaceID: space, ObjectID: "DExp"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("Export recovery DExp must be current independently, got %s", sCross.Decisions[ObjectRef{SpaceID: space, ObjectID: "DExp"}].Applicability)
	}
	if sCross.Decisions[ObjectRef{SpaceID: space, ObjectID: "XB"}].Applicability != ApplicabilityWithheld ||
		sCross.Decisions[ObjectRef{SpaceID: space, ObjectID: "XK"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("Storage must remain withheld independently until its own recovery")
	}
}

// Row 12: Accept B over A, then C over B before confirming late rejection of B -> A and C compete!
func TestThreeDevicesRow12_ChainABCFinalRejectionOfBMakesAAndCCompete(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 3, "owner", "sam", "jo")
	ext := sharedExtrinsic(space, "sam")

	matA := makeDecisionMat(space, "A", "a1", "sam", ActorHuman, nil, fullMaterial("A", "Tabs", "Use tabs", "p1", "repo1", "sep", []string{"export"}, nil, 10))
	stA, cmA := makeReviewStageAndCommit(space, "A", "sa1", "ca1", "sam", ActorHuman, "a1", ReviewActionAccept, StatusAccepted, []string{"a1"}, ReviewBasis{})

	matB := makeDecisionMat(space, "B", "b1", "sam", ActorHuman, nil, fullMaterial("B", "Commas", "Use commas", "p1", "repo1", "sep", []string{"export"}, []string{"A"}, 20))
	stBAcc, cmBAcc := makeReviewStageAndCommit(space, "B", "sb1", "cb1", "sam", ActorHuman, "b1", ReviewActionAccept, StatusAccepted, []string{"b1"}, ReviewBasis{
		Predecessors: []VersionRef{{SpaceID: space, ObjectID: "A", Version: "a1"}},
	})

	matC := makeDecisionMat(space, "C", "c1", "jo", ActorHuman, nil, fullMaterial("C", "Pipes", "Use pipes", "p1", "repo1", "sep", []string{"export"}, []string{"B"}, 30))
	stC, cmC := makeReviewStageAndCommit(space, "C", "sc1", "cc1", "jo", ActorHuman, "c1", ReviewActionAccept, StatusAccepted, []string{"c1"}, ReviewBasis{
		Predecessors: []VersionRef{{SpaceID: space, ObjectID: "B", Version: "b1"}},
	})

	// Confirm final rejection of B (covering cb1)!
	stBRej, cmBRej := makeReviewStageAndCommit(space, "B", "sb2", "cb2", "owner", ActorHuman, "b1", ReviewActionReject, StatusRejected, []string{"cb1"}, ReviewBasis{
		PriorStatusChanges: []string{"cb1"},
	})

	sBroken, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, matA, stA, cmA, matB, stBAcc, cmBAcc, matC, stC, cmC, stBRej, cmBRej}, ext)
	if sBroken.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability != ApplicabilityWithheld ||
		sBroken.Decisions[ObjectRef{SpaceID: space, ObjectID: "C"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("final rejection of B in A<-B<-C must make A and C compete (both withheld), got A=%s C=%s",
			sBroken.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability,
			sBroken.Decisions[ObjectRef{SpaceID: space, ObjectID: "C"}].Applicability)
	}
	if sBroken.Decisions[ObjectRef{SpaceID: space, ObjectID: "B"}].Applicability != ApplicabilityHistorical {
		t.Fatalf("rejected B must be historical")
	}
	// Verify ONE conflict Pending item naming BOTH A and C!
	foundConflict := false
	for _, p := range sBroken.Pending {
		if p.Kind == PendingDecisionConflict && len(p.CompetingRefs) == 2 {
			ids := []string{p.CompetingRefs[0].ObjectID, p.CompetingRefs[1].ObjectID}
			if slices.Equal(ids, []string{"A", "C"}) {
				foundConflict = true
			}
		}
	}
	if !foundConflict {
		t.Fatalf("expected single D17 conflict Pending item naming [A, C], got %+v", sBroken.Pending)
	}
}

// --- Competing Root Assignments & Concurrent Opposite Rejections ---

func TestCompetingRootAssignmentsWithLateSiblingAndOppositeRejections(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 3, "owner", "sam", "jo")
	ext := sharedExtrinsic(space, "sam")

	subjK := SubjectSpec{SpaceID: space, ProjectID: "p1", CanonicalRepoID: "repo1", CanonicalAreas: []string{"export"}, Key: "K"}
	subjL := SubjectSpec{SpaceID: space, ProjectID: "p1", CanonicalRepoID: "repo1", CanonicalAreas: []string{"export"}, Key: "L"}

	// Keyless roots X, Y, Z and late sibling Y' superseding Y.
	matX := makeDecisionMat(space, "X", "x1", "sam", ActorHuman, nil, fullMaterial("X", "sX", "bX", "p1", "repo1", "", []string{"export"}, nil, 10))
	stX, cmX := makeReviewStageAndCommit(space, "X", "sx", "cx", "sam", ActorHuman, "x1", ReviewActionAccept, StatusAccepted, []string{"x1"}, ReviewBasis{})
	matY := makeDecisionMat(space, "Y", "y1", "sam", ActorHuman, nil, fullMaterial("Y", "sY", "bY", "p1", "repo1", "", []string{"export"}, nil, 20))
	stY, cmY := makeReviewStageAndCommit(space, "Y", "sy", "cy", "sam", ActorHuman, "y1", ReviewActionAccept, StatusAccepted, []string{"y1"}, ReviewBasis{})
	matZ := makeDecisionMat(space, "Z", "z1", "jo", ActorHuman, nil, fullMaterial("Z", "sZ", "bZ", "p1", "repo1", "", []string{"export"}, nil, 30))
	stZ, cmZ := makeReviewStageAndCommit(space, "Z", "sz", "cz", "jo", ActorHuman, "z1", ReviewActionAccept, StatusAccepted, []string{"z1"}, ReviewBasis{})
	matYp := makeDecisionMat(space, "Yp", "yp1", "sam", ActorHuman, nil, fullMaterial("Yp", "sYp", "bYp", "p1", "repo1", "", []string{"export"}, []string{"Y"}, 35))
	stYp, cmYp := makeReviewStageAndCommit(space, "Yp", "syp", "cyp", "sam", ActorHuman, "yp1", ReviewActionAccept, StatusAccepted, []string{"yp1"}, ReviewBasis{})

	// D links X and Y -> K. E links Y and Z -> L.
	matD := makeDecisionMat(space, "D", "d1", "sam", ActorHuman, nil, fullMaterial("D", "sD", "bD", "p1", "repo1", "K", []string{"export"}, []string{"X", "Y"}, 40))
	stD, cmD := makeReviewStageAndCommit(space, "D", "sd", "cd", "sam", ActorHuman, "d1", ReviewActionAccept, StatusAccepted, []string{"d1"}, ReviewBasis{
		RootAssignments: []RootAssignment{
			{SpaceID: space, RootID: "X", SubjectKey: subjK},
			{SpaceID: space, RootID: "Y", SubjectKey: subjK},
		},
	})
	matE := makeDecisionMat(space, "E", "e1", "jo", ActorHuman, nil, fullMaterial("E", "sE", "bE", "p1", "repo1", "L", []string{"export"}, []string{"Y", "Z"}, 45))
	stE, cmE := makeReviewStageAndCommit(space, "E", "se", "ce", "jo", ActorHuman, "e1", ReviewActionAccept, StatusAccepted, []string{"e1"}, ReviewBasis{
		RootAssignments: []RootAssignment{
			{SpaceID: space, RootID: "Y", SubjectKey: subjL},
			{SpaceID: space, RootID: "Z", SubjectKey: subjL},
		},
	})

	base := []SignedFact{grant, matX, stX, cmX, matY, stY, cmY, matZ, stZ, cmZ, matYp, stYp, cmYp, matD, stD, cmD, matE, stE, cmE}

	// 1. Before rejecting E: transitive closure withholds X, Y, Yp, Z, D, E!
	sConflict, _ := assertOrderIndependentConvergence(t, base, ext)
	for _, id := range []string{"X", "Y", "Yp", "Z", "D", "E"} {
		if sConflict.Decisions[ObjectRef{SpaceID: space, ObjectID: id}].Applicability != ApplicabilityWithheld {
			t.Fatalf("competing root assignments must withhold %s, got %s", id, sConflict.Decisions[ObjectRef{SpaceID: space, ObjectID: id}].Applicability)
		}
	}

	// 2. Final rejection of E ONLY: removes E's assignment & displacement together!
	// Z stays independent (current!), while under K, D and late sibling Yp COMPETE (withheld)!
	stRejE, cmRejE := makeReviewStageAndCommit(space, "E", "sre", "cre", "owner", ActorHuman, "e1", ReviewActionReject, StatusRejected, []string{"ce"}, ReviewBasis{
		PriorStatusChanges:     []string{"ce"},
		CompetingReviewChanges: []string{"cd", "ce"},
		RemainingAssignments: []RootAssignment{
			{SpaceID: space, RootID: "X", SubjectKey: subjK},
			{SpaceID: space, RootID: "Y", SubjectKey: subjK},
		},
	})
	sAfterRejE, _ := assertOrderIndependentConvergence(t, append(append([]SignedFact(nil), base...), stRejE, cmRejE), ext)
	if sAfterRejE.Decisions[ObjectRef{SpaceID: space, ObjectID: "Z"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("after rejecting E, Z must be independent and current, got %s", sAfterRejE.Decisions[ObjectRef{SpaceID: space, ObjectID: "Z"}].Applicability)
	}
	if sAfterRejE.Decisions[ObjectRef{SpaceID: space, ObjectID: "D"}].Applicability != ApplicabilityWithheld ||
		sAfterRejE.Decisions[ObjectRef{SpaceID: space, ObjectID: "Yp"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("after rejecting E, D and late sibling Yp must compete under K (both withheld)")
	}

	// 3. Concurrent opposite rejections (one rejects E, another rejects D concurrently without citing each other) -> WITHHELD!
	stRejD, cmRejD := makeReviewStageAndCommit(space, "D", "srd", "crd", "jo", ActorHuman, "d1", ReviewActionReject, StatusRejected, []string{"cd"}, ReviewBasis{
		PriorStatusChanges:     []string{"cd"},
		CompetingReviewChanges: []string{"cd", "ce"},
		RemainingAssignments: []RootAssignment{
			{SpaceID: space, RootID: "Y", SubjectKey: subjL},
			{SpaceID: space, RootID: "Z", SubjectKey: subjL},
		},
	})
	sOppRej, _ := assertOrderIndependentConvergence(t, append(append([]SignedFact(nil), base...), stRejE, cmRejE, stRejD, cmRejD), ext)
	if sOppRej.Decisions[ObjectRef{SpaceID: space, ObjectID: "Z"}].Applicability != ApplicabilityWithheld ||
		sOppRej.Decisions[ObjectRef{SpaceID: space, ObjectID: "X"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("concurrent opposite rejections across root Y must withhold all involved lineages")
	}
}

// --- Multi-target Supersedes & Late Rival Z + Legacy 0.3.0 [M11] ---

func TestMultiTargetSupersedesLateRivalAndLegacyM11(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 3, "owner", "sam", "jo")
	ext := sharedExtrinsic(space, "sam")

	matX := makeDecisionMat(space, "X", "x1", "sam", ActorHuman, nil, fullMaterial("X", "sX", "bX", "p1", "repo1", "sep", []string{"export"}, nil, 10))
	stX, cmX := makeReviewStageAndCommit(space, "X", "sx", "cx", "sam", ActorHuman, "x1", ReviewActionAccept, StatusAccepted, []string{"x1"}, ReviewBasis{})
	matY := makeDecisionMat(space, "Y", "y1", "jo", ActorHuman, nil, fullMaterial("Y", "sY", "bY", "p1", "repo1", "sep", []string{"export"}, nil, 20))
	stY, cmY := makeReviewStageAndCommit(space, "Y", "sy", "cy", "jo", ActorHuman, "y1", ReviewActionAccept, StatusAccepted, []string{"y1"}, ReviewBasis{})
	matR := makeDecisionMat(space, "R", "r1", "owner", ActorHuman, nil, fullMaterial("R", "sR", "bR", "p1", "repo1", "sep", []string{"export"}, []string{"X", "Y"}, 30))
	stR, cmR := makeReviewStageAndCommit(space, "R", "sr", "cr", "owner", ActorHuman, "r1", ReviewActionAccept, StatusAccepted, []string{"r1"}, ReviewBasis{})
	matZ := makeDecisionMat(space, "Z", "z1", "sam", ActorHuman, nil, fullMaterial("Z", "sZ", "bZ", "p1", "repo1", "sep", []string{"export"}, nil, 25))
	stZ, cmZ := makeReviewStageAndCommit(space, "Z", "sz", "cz", "sam", ActorHuman, "z1", ReviewActionAccept, StatusAccepted, []string{"z1"}, ReviewBasis{})

	// R resolves X and Y -> R is current!
	sR, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, matX, stX, cmX, matY, stY, cmY, matR, stR, cmR}, ext)
	if sR.Decisions[ObjectRef{SpaceID: space, ObjectID: "R"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("expected R current over X and Y")
	}

	// Late rival Z arrives after R superseded {X, Y} -> reopens {R, Z} (X and Y stay historical)!
	sLateZ, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, matX, stX, cmX, matY, stY, cmY, matR, stR, cmR, matZ, stZ, cmZ}, ext)
	if sLateZ.Decisions[ObjectRef{SpaceID: space, ObjectID: "R"}].Applicability != ApplicabilityWithheld ||
		sLateZ.Decisions[ObjectRef{SpaceID: space, ObjectID: "Z"}].Applicability != ApplicabilityWithheld ||
		sLateZ.Decisions[ObjectRef{SpaceID: space, ObjectID: "X"}].Applicability != ApplicabilityHistorical {
		t.Fatalf("late rival Z must reopen {R, Z} while keeping X, Y historical")
	}

	// Legacy 0.3.0 [M11]: status-first-body-later -> WITHHELD, cannot trigger retirement!
	matLegBad := makeDecisionMat(space, "LegBad", "lb1", "sam", ActorHuman, nil, fullMaterial("LegBad", "s", "Body written later", "p1", "repo1", "leg1", []string{"export"}, nil, 10))
	cmLegBad := SignedFact{
		Key:            FactKey{Kind: FactReviewCommit, SpaceID: space, ObjectID: "LegBad", Version: "clb"},
		Signer:         "sam",
		Actor:          ActorHuman,
		ParentVersions: []string{"lb1"},
		ReviewCommit: &ReviewCommitPayload{
			Status:                    StatusAccepted,
			IsLegacyStatusWrite:       true,
			LegacyMaterialVersion:     "lb1",
			LegacyBodyCompleteAtWrite: false, // M11 status-first!
		},
	}
	// Complete-material-before-acceptance legacy 0.3.0 -> CURRENT!
	matLegOK := makeDecisionMat(space, "LegOK", "lo1", "sam", ActorHuman, nil, fullMaterial("LegOK", "s", "Complete body before accept", "p1", "repo1", "leg2", []string{"export"}, nil, 10))
	cmLegOK := SignedFact{
		Key:            FactKey{Kind: FactReviewCommit, SpaceID: space, ObjectID: "LegOK", Version: "clo"},
		Signer:         "sam",
		Actor:          ActorHuman,
		ParentVersions: []string{"lo1"},
		ReviewCommit: &ReviewCommitPayload{
			Status:                    StatusAccepted,
			IsLegacyStatusWrite:       true,
			LegacyMaterialVersion:     "lo1",
			LegacyBodyCompleteAtWrite: true,
		},
	}
	sLeg, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, matLegBad, cmLegBad, matLegOK, cmLegOK}, ext)
	if sLeg.Decisions[ObjectRef{SpaceID: space, ObjectID: "LegBad"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("legacy status-first [M11] must be withheld")
	}
	if sLeg.Decisions[ObjectRef{SpaceID: space, ObjectID: "LegOK"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("legacy complete-material acceptance must be current, got %s", sLeg.Decisions[ObjectRef{SpaceID: space, ObjectID: "LegOK"}].Applicability)
	}
}

// --- Learnings and Flat Contributors ---

func TestLearningsFlatContributors(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 3, "owner", "trusted", "excluded")
	// Owner restricts authors to ["owner", "trusted"].
	authCtrl := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "ctrl1"},
		Signer: "owner",
		Actor:  ActorHuman,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID: "p1", OwnerTerm: "term1", DescendsFromOwnerTerm: true, HeldGrantAtSign: true,
			Authors: &ControlChoice{Mode: ChoiceList, Accounts: []string{"owner", "trusted"}},
		},
	}
	ext := sharedExtrinsic(space, "owner")

	// Excluded edits trusted Learning L_ed, then trusted edits only its title -> STILL excluded!
	lEd1 := SignedFact{
		Key:              FactKey{Kind: FactLearningMaterial, SpaceID: space, ObjectID: "L_ed", Version: "v1"},
		Signer:           "trusted",
		LearningMaterial: &LearningMaterialPayload{Title: "T1", Body: "B1", CreatedAt: 10},
	}
	lEd2 := SignedFact{
		Key:              FactKey{Kind: FactLearningMaterial, SpaceID: space, ObjectID: "L_ed", Version: "v2"},
		Signer:           "excluded",
		ParentVersions:   []string{"v1"},
		LearningMaterial: &LearningMaterialPayload{Title: "T1", Body: "Hostile", CreatedAt: 10},
	}
	lEd3 := SignedFact{
		Key:              FactKey{Kind: FactLearningMaterial, SpaceID: space, ObjectID: "L_ed", Version: "v3"},
		Signer:           "trusted",
		ParentVersions:   []string{"v2"},
		LearningMaterial: &LearningMaterialPayload{Title: "Clean Title", Body: "Hostile", CreatedAt: 10},
	}
	// Later trusted editor shortens OriginContributors -> CANNOT shed earlier excluded contributor!
	l1 := SignedFact{
		Key:              FactKey{Kind: FactLearningMaterial, SpaceID: space, ObjectID: "L1", Version: "l1v1"},
		Signer:           "trusted",
		LearningMaterial: &LearningMaterialPayload{Title: "L1", Body: "Note 1", CreatedAt: 10, OriginContributors: []string{"owner", "trusted", "excluded"}},
	}
	l2 := SignedFact{
		Key:              FactKey{Kind: FactLearningMaterial, SpaceID: space, ObjectID: "L1", Version: "l1v2"},
		Signer:           "trusted",
		ParentVersions:   []string{"l1v1"},
		LearningMaterial: &LearningMaterialPayload{Title: "L1 Edited", Body: "Note 1", CreatedAt: 10, OriginContributors: []string{"owner", "trusted"}},
	}

	s, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, authCtrl, lEd1, lEd2, lEd3, l1, l2}, ext)
	if !s.Learnings[ObjectRef{SpaceID: space, ObjectID: "L_ed"}].AuthorExcluded {
		t.Fatalf("L_ed must remain AuthorExcluded after trusted title edit")
	}
	if !s.Learnings[ObjectRef{SpaceID: space, ObjectID: "L1"}].AuthorExcluded {
		t.Fatalf("L1 must remain AuthorExcluded even after trusted editor shortened OriginContributors")
	}
	if len(s.DefaultDigest.Items) != 0 {
		t.Fatalf("all Learnings are excluded; digest must be empty, got %+v", s.DefaultDigest.Items)
	}
}

// --- Cache-Stable Digests: Ordering, Non-Operative Invariance, & Truncation Line ---

func TestCacheStableDigestOrderingNonOperativeAndTruncation(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 2, "owner", "sam")
	ext := sharedExtrinsic(space, "sam")

	mB := makeDecisionMat(space, "D_B", "b1", "sam", ActorHuman, nil, fullMaterial("Rule B", "sB", "bodyB", "p1", "repo1", "kB", []string{"export"}, nil, 200))
	sB, cB := makeReviewStageAndCommit(space, "D_B", "sb", "cb", "sam", ActorHuman, "b1", ReviewActionAccept, StatusAccepted, []string{"b1"}, ReviewBasis{})
	mA := makeDecisionMat(space, "D_A", "a1", "sam", ActorHuman, nil, fullMaterial("Rule A", "sA", "bodyA", "p1", "repo1", "kA", []string{"export"}, nil, 100))
	sA, cA := makeReviewStageAndCommit(space, "D_A", "sa", "ca", "sam", ActorHuman, "a1", ReviewActionAccept, StatusAccepted, []string{"a1"}, ReviewBasis{})
	mC := makeDecisionMat(space, "D_C", "c1", "sam", ActorHuman, nil, fullMaterial("Rule C", "sC", "bodyC", "p1", "repo1", "kC", []string{"export"}, nil, 100))
	sC, cC := makeReviewStageAndCommit(space, "D_C", "sc", "cc", "sam", ActorHuman, "c1", ReviewActionAccept, StatusAccepted, []string{"c1"}, ReviewBasis{})

	// Non-operative organizational edit on D_A (relations/counters) must NOT change rendered text or fingerprint!
	nonOp := SignedFact{
		Key:            FactKey{Kind: FactDecisionMaterial, SpaceID: space, ObjectID: "D_A", Version: "a_nonop"},
		Signer:         "owner",
		Actor:          ActorGardener,
		ParentVersions: []string{"a1"},
		DecisionMaterial: &DecisionMaterialPayload{
			NonOperativeOnly: true,
		},
	}

	s1, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, mB, sB, cB, mA, sA, cA, mC, sC, cC}, ext)
	s2, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, mB, sB, cB, mA, sA, cA, mC, sC, cC, nonOp}, ext)

	if len(s1.DefaultDigest.Items) != 3 {
		t.Fatalf("expected 3 digest items, got %d", len(s1.DefaultDigest.Items))
	}
	// Fixed (CreatedAt, ObjectID) order: D_A (100), D_C (100), D_B (200)!
	gotOrder := []string{s1.DefaultDigest.Items[0].Ref.ObjectID, s1.DefaultDigest.Items[1].Ref.ObjectID, s1.DefaultDigest.Items[2].Ref.ObjectID}
	if !slices.Equal(gotOrder, []string{"D_A", "D_C", "D_B"}) {
		t.Fatalf("expected (CreatedAt, ObjectID) order [D_A D_C D_B], got %v", gotOrder)
	}
	if s1.DefaultDigest.Text != s2.DefaultDigest.Text || s1.DefaultDigest.Fingerprint != s2.DefaultDigest.Fingerprint {
		t.Fatalf("non-operative edit busted prompt cache digest!\nbefore: %s\nafter: %s", s1.DefaultDigest.Fingerprint, s2.DefaultDigest.Fingerprint)
	}

	// Truncated child digest (DigestMaxItems=1) must report 2 omitted accepted Decisions!
	extChild := ext
	extChild.Conversations = map[string]ConversationState{
		"child1": {ConversationID: "child1", IsChild: true, ChildID: "sub-1", DigestMaxItems: 1},
	}
	sChild, _ := Project(NewFactSet(grant, mB, sB, cB, mA, sA, cA, mC, sC, cC), extChild)
	cd := sChild.Conversations["child1"].Digest
	if cd.OmittedAcceptedDecisions != 2 || !strings.Contains(cd.Text, "2 accepted Decision(s) omitted") {
		t.Fatalf("expected truncation line for 2 omitted Decisions, got omitted=%d text=%q", cd.OmittedAcceptedDecisions, cd.Text)
	}
}

// TestMultiProjectControlIntersectionAndInterleavedRepoBindings verifies:
//   - Intersecting reviewer/author restrictions across multiple Projects in one space (empty set allows nobody)
//   - Interleaving repoIds binding changes and reviewer/author changes preserves both independently
//   - Departure of a listed reviewer preserves valid acceptances (case 29)
func TestMultiProjectControlIntersectionAndInterleavedRepoBindings(t *testing.T) {
	space := "sp1"
	grant := makeOwnershipGrant(space, "term1", "owner", nil, true, 4, "owner", "sam", "jo", "pat")
	// Project 1 restricts reviewers to ["owner", "sam", "jo"]
	p1Rev := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "p1v1"},
		Signer: "owner", Actor: ActorHuman,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID: "p1", OwnerTerm: "term1", DescendsFromOwnerTerm: true, HeldGrantAtSign: true,
			Reviewers: &ControlChoice{Mode: ChoiceList, Accounts: []string{"owner", "sam", "jo"}},
		},
	}
	// Project 1 ALSO writes repoIds separately in p1v2 -> MUST NOT overwrite p1Rev!
	p1Bind := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p1", Version: "p1v2"},
		Signer: "owner", Actor: ActorHuman,
		ParentVersions: []string{"p1v1"},
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID: "p1", OwnerTerm: "term1", DescendsFromOwnerTerm: true, HeldGrantAtSign: true,
			RepoBinding: &RepoBindingChoice{CanonicalRepoID: "github.com/anyproto/export", Aliases: []string{"export-legacy"}},
		},
	}
	// Project 2 restricts reviewers to ["owner", "sam"] -> intersection across space is ["owner", "sam"]!
	p2Rev := SignedFact{
		Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "p2", Version: "p2v1"},
		Signer: "owner", Actor: ActorHuman,
		OwnerControlsSigned: &OwnerControlsSignedPayload{
			ProjectID: "p2", OwnerTerm: "term1", DescendsFromOwnerTerm: true, HeldGrantAtSign: true,
			Reviewers: &ControlChoice{Mode: ChoiceList, Accounts: []string{"owner", "sam"}},
		},
	}
	// Sam leaves the space AFTER accepting D_sam (causal revocation does NOT precede cmSam)!
	samLeaves := SignedFact{
		Key:    FactKey{Kind: FactMemberRoleChange, SpaceID: space, ObjectID: "acl", Version: "sam_left"},
		Signer: "owner", Actor: ActorHuman,
		ParentVersions:   []string{"term1"},
		MemberRoleChange: &MemberRoleChangePayload{AccountID: "sam", Role: RoleNone},
	}
	matSam := makeDecisionMat(space, "DSam", "v1", "sam", ActorHuman, nil, fullMaterial("Sam rule", "s", "b", "p1", "github.com/anyproto/export", "k1", []string{"export"}, nil, 10))
	stSam, cmSam := makeReviewStageAndCommit(space, "DSam", "ssam", "csam", "sam", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{MembershipRevision: "term1"})
	matJo := makeDecisionMat(space, "DJo", "v1", "jo", ActorHuman, nil, fullMaterial("Jo rule", "s", "b", "p1", "github.com/anyproto/export", "k2", []string{"export"}, nil, 20))
	stJo, cmJo := makeReviewStageAndCommit(space, "DJo", "sjo", "cjo", "jo", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{})

	ext := sharedExtrinsic(space, "owner")
	ext.TargetScope.RepoQuery = "export-legacy"
	ext.ConfirmedBindings = map[string]LocalBindingConfirmation{
		space + "/p1": {
			SpaceID: space, ProjectID: "p1", CanonicalRepoID: "github.com/anyproto/export",
			MatchedAlias: "export-legacy", OwnerTerm: "term1", BindingRevision: "p1v2", Confirmed: true,
		},
	}
	s, _ := assertOrderIndependentConvergence(t, []SignedFact{grant, p1Rev, p1Bind, p2Rev, samLeaves, matSam, stSam, cmSam, matJo, stJo, cmJo}, ext)

	if !slices.Equal(s.Spaces[space].Reviewers.Accounts, []string{"owner", "sam"}) {
		t.Fatalf("expected intersected reviewers [owner sam], got %v", s.Spaces[space].Reviewers.Accounts)
	}
	if s.Routing.Status != "confirmed" || s.Routing.Match == nil || s.Routing.Match.BindingRevision != "p1v2" {
		t.Fatalf("interleaved repoIds binding must remain confirmed, got %+v", s.Routing)
	}
	// Sam departed later, but Sam is still on reviewers list -> DSam stays CURRENT!
	if s.Decisions[ObjectRef{SpaceID: space, ObjectID: "DSam"}].Applicability != ApplicabilityCurrent {
		t.Fatalf("departed reviewer still on list must keep DSam current, got %s", s.Decisions[ObjectRef{SpaceID: space, ObjectID: "DSam"}].Applicability)
	}
	// Jo was excluded by intersection with p2Rev -> DJo MUST be WITHHELD!
	if s.Decisions[ObjectRef{SpaceID: space, ObjectID: "DJo"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("reviewer excluded by multi-project intersection must withhold DJo, got %s", s.Decisions[ObjectRef{SpaceID: space, ObjectID: "DJo"}].Applicability)
	}
}

// TestPurityGuaranteesNoWallClockOrIO parses the AST of every non-test source file
// to prove zero wall-clock calls (time.Now/Since/Until) and zero I/O imports.
func TestPurityGuaranteesNoWallClockOrIO(t *testing.T) {
	matches, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var coreFiles []string
	for _, fn := range matches {
		if !strings.HasSuffix(fn, "_test.go") {
			coreFiles = append(coreFiles, fn)
		}
	}
	if len(coreFiles) == 0 {
		t.Fatal("no non-test Go files found")
	}
	forbiddenImports := map[string]bool{
		`"os"`: true, `"io"`: true, `"net"`: true, `"net/http"`: true, `"path/filepath"`: true,
	}
	fset := token.NewFileSet()
	for _, fn := range coreFiles {
		file, err := parser.ParseFile(fset, fn, nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", fn, err)
		}
		for _, imp := range file.Imports {
			if forbiddenImports[imp.Path.Value] {
				t.Fatalf("PURITY VIOLATION: %s imports forbidden package %s", fn, imp.Path.Value)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "time" && (sel.Sel.Name == "Now" || sel.Sel.Name == "Since" || sel.Sel.Name == "Until") {
				t.Fatalf("PURITY VIOLATION: %s calls time.%s", fn, sel.Sel.Name)
			}
			return true
		})
	}
}
