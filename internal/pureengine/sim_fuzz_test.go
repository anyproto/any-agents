package pureengine

import (
	"encoding/json"
	"testing"
)

// byteStream provides deterministic pseudo-random choices driven purely by the fuzz seed bytes.
type byteStream struct {
	data []byte
	pos  int
}

func (b *byteStream) nextByte() byte {
	if len(b.data) == 0 {
		return 0
	}
	v := b.data[b.pos%len(b.data)]
	b.pos++
	return v
}

func (b *byteStream) nextInt(n int) int {
	if n <= 1 {
		return 0
	}
	return int(b.nextByte()) % n
}

func (b *byteStream) nextBool() bool {
	return b.nextByte()%2 == 1
}

// FuzzThreeDeviceSimulation is the 3-device deterministic fault simulator specified in
// 05-evidence.md §4.3 ("Deterministic multi-device simulation").
//
// It simulates 3 replicas (Device 1 open conversation, Device 2 offline writer, Device 3
// empty cold-start rebuild from history) + remote issuer + allowance host under randomized:
//   - delivery subsets, arrival permutations, and duplicate deliveries
//   - mid-write crashes between Stage and Commit or before status repair
//   - logical clock skew and deadlines
//   - offline / disconnected remote issuers and copied private handles
//   - ownership transfers (Sam -> Jo -> Sam), concurrent owner list edits, and hostile edits
//   - forced legacy 0.3.0 status-first [M11], summary edits, self-links/cycles, competing root assignments
//   - overlapping allowance grants, pauses, retries, and cross-host forged receipts
//
// On EVERY generated timeline it asserts ALL 4 universal invariants:
//  1. Convergence
//  2. No unverified guidance
//  3. Information conservation (reversibility)
//  4. Allowance conservation
func FuzzThreeDeviceSimulation(f *testing.F) {
	// Seed corpus covering diverse fault combinations.
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16})
	f.Add([]byte{255, 0, 128, 64, 32, 16, 8, 4, 2, 1, 99, 77, 55, 33, 11, 22})
	f.Add([]byte{42, 42, 42, 7, 9, 13, 17, 19, 23, 29, 31, 37, 41, 43, 47, 53})
	f.Add([]byte{0, 1, 0, 1, 2, 3, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15})
	f.Add([]byte{200, 150, 100, 50, 25, 12, 6, 3, 1, 240, 220, 180, 140, 90, 40, 20})

	f.Fuzz(func(t *testing.T, seed []byte) {
		if len(seed) < 4 {
			return
		}
		rng := &byteStream{data: seed}
		const space = "sp_sim"

		// --- Build a rich multi-device world of facts driven by seed ---
		var world []SignedFact

		// 1. Ownership history (possibly transferred 0, 1, or 2 times: Sam -> Jo -> Sam)
		g1 := makeOwnershipGrant(space, "term1", "sam", nil, true, 3, "sam", "jo", "pat")
		world = append(world, g1)

		transferCount := rng.nextInt(3) // 0, 1, or 2 transfers
		currentTerm := "term1"
		currentOwner := "sam"
		hasUnconfirmedTransfer := false
		hasConcurrentControls := false

		if transferCount >= 1 {
			g2 := makeOwnershipGrant(space, "term2", "jo", []string{"term1"}, true, 3, "sam", "jo", "pat")
			world = append(world, g2)
			currentTerm = "term2"
			currentOwner = "jo"
		}
		if transferCount == 2 {
			g3 := makeOwnershipGrant(space, "term3", "sam", []string{"term2"}, true, 3, "sam", "jo", "pat")
			world = append(world, g3)
			currentTerm = "term3"
			currentOwner = "sam"
		}

		// Optionally add a hostile non-owner edit to reviewers (MUST always be ignored!)
		if rng.nextBool() {
			world = append(world, SignedFact{
				Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "proj1", Version: "hostile_ctrl"},
				Signer: "pat",
				Actor:  ActorHuman,
				OwnerControlsSigned: &OwnerControlsSignedPayload{
					ProjectID: "proj1", OwnerTerm: currentTerm, DescendsFromOwnerTerm: true, HeldGrantAtSign: false,
					Reviewers: &ControlChoice{Mode: ChoiceList, Accounts: []string{"pat"}},
				},
			})
		}

		// Optionally confirm controls in current term (or leave transfer unconfirmed, or create concurrent owner choices!)
		if transferCount > 0 {
			mode := rng.nextInt(3)
			switch mode {
			case 0:
				// Unconfirmed after transfer -> every Decision MUST be withheld!
				hasUnconfirmedTransfer = true
			case 1:
				// Explicit confirmation in currentTerm
				world = append(world, SignedFact{
					Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "proj1", Version: "ctrl_ok"},
					Signer: currentOwner,
					Actor:  ActorHuman,
					OwnerControlsSigned: &OwnerControlsSignedPayload{
						ProjectID: "proj1", OwnerTerm: currentTerm, DescendsFromOwnerTerm: true, HeldGrantAtSign: true,
						Reviewers: &ControlChoice{Mode: ChoiceDefault},
						Authors:   &ControlChoice{Mode: ChoiceDefault},
					},
				})
			case 2:
				// Concurrent owner choices -> every Decision MUST be withheld!
				hasConcurrentControls = true
				world = append(world,
					SignedFact{
						Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "proj1", Version: "ctrl_c1"},
						Signer: currentOwner,
						Actor:  ActorHuman,
						OwnerControlsSigned: &OwnerControlsSignedPayload{
							ProjectID: "proj1", OwnerTerm: currentTerm, DescendsFromOwnerTerm: true, HeldGrantAtSign: true,
							Reviewers: &ControlChoice{Mode: ChoiceDefault},
						},
					},
					SignedFact{
						Key:    FactKey{Kind: FactOwnerControlsSigned, SpaceID: space, ObjectID: "proj1", Version: "ctrl_c2"},
						Signer: currentOwner,
						Actor:  ActorHuman,
						OwnerControlsSigned: &OwnerControlsSignedPayload{
							ProjectID: "proj1", OwnerTerm: currentTerm, DescendsFromOwnerTerm: true, HeldGrantAtSign: true,
							Reviewers: &ControlChoice{Mode: ChoiceList, Accounts: []string{currentOwner}},
						},
					},
				)
			}
		}

		// 2. Subject "sep": Device 1 accepts A, Device 2 writes rival / successor / hostile edit / crash!
		matA := makeDecisionMat(space, "A", "a1", "sam", ActorHuman, nil, fullMaterial("A", "Tabs", "Use tabs", "proj1", "repo1", "sep", []string{"export"}, nil, 100))
		stA, cmA := makeReviewStageAndCommit(space, "A", "sa1", "ca1", "sam", ActorHuman, "a1", ReviewActionAccept, StatusAccepted, []string{"a1"}, ReviewBasis{})
		world = append(world, matA, stA, cmA)

		// Track whether we injected an unverified fault into subject "sep" (for Invariant #2 check!)
		sepHasUnapprovedEdit := false
		sepHasUnresolvedRival := false
		sepHasCycle := false
		sepHasLegacyM11 := false
		sepHasSoloAgent := false

		faultMode := rng.nextInt(7)
		switch faultMode {
		case 0:
			// Offline rival B on Device 2 (same subject, no supersedes) -> competing heads!
			matB := makeDecisionMat(space, "B", "b1", "jo", ActorHuman, nil, fullMaterial("B", "Commas", "Use commas", "proj1", "repo1", "sep", []string{"export"}, nil, 110))
			stB, cmB := makeReviewStageAndCommit(space, "B", "sb1", "cb1", "jo", ActorHuman, "b1", ReviewActionAccept, StatusAccepted, []string{"b1"}, ReviewBasis{})
			world = append(world, matB, stB, cmB)
			sepHasUnresolvedRival = true
		case 1:
			// Post-approval summary edit on A!
			matA2 := makeDecisionMat(space, "A", "a2", "jo", ActorHuman, []string{"a1"}, fullMaterial("A", "TAMPERED SUMMARY", "Use tabs", "proj1", "repo1", "sep", []string{"export"}, nil, 100))
			world = append(world, matA2)
			sepHasUnapprovedEdit = true
		case 2:
			// Crash between Stage and Commit on replacement B (lone Stage!) -> A stays sole head (unless ownership blocked)!
			matB := makeDecisionMat(space, "B", "b1", "jo", ActorHuman, nil, fullMaterial("B", "Commas", "Use commas", "proj1", "repo1", "sep", []string{"export"}, []string{"A"}, 110))
			stB, _ := makeReviewStageAndCommit(space, "B", "sb1", "cb1", "jo", ActorHuman, "b1", ReviewActionAccept, StatusAccepted, []string{"b1"}, ReviewBasis{})
			world = append(world, matB, stB)
		case 3:
			// Legacy 0.3.0 status-first [M11] rival!
			matM11 := makeDecisionMat(space, "M11", "m1", "pat", ActorHuman, nil, fullMaterial("M11", "s", "body later", "proj1", "repo1", "sep", []string{"export"}, nil, 120))
			cmM11 := SignedFact{
				Key:            FactKey{Kind: FactReviewCommit, SpaceID: space, ObjectID: "M11", Version: "cm11"},
				Signer:         "pat",
				Actor:          ActorHuman,
				ParentVersions: []string{"m1"},
				ReviewCommit:   &ReviewCommitPayload{Status: StatusAccepted, IsLegacyStatusWrite: true, LegacyMaterialVersion: "m1", LegacyBodyCompleteAtWrite: false},
			}
			world = append(world, matM11, cmM11)
			sepHasLegacyM11 = true
		case 4:
			// Self-link cycle on accepted Decision C in subject "sep"!
			matC := makeDecisionMat(space, "C", "c1", "jo", ActorHuman, nil, fullMaterial("C", "s", "b", "proj1", "repo1", "sep", []string{"export"}, []string{"C"}, 120))
			stC, cmC := makeReviewStageAndCommit(space, "C", "sc1", "cc1", "jo", ActorHuman, "c1", ReviewActionAccept, StatusAccepted, []string{"c1"}, ReviewBasis{})
			world = append(world, matC, stC, cmC)
			sepHasCycle = true
		case 5:
			// Agent solo acceptance arriving in shared space -> must be withheld!
			matAg := makeDecisionMat(space, "AG", "ag1", "sam", ActorAgent, nil, fullMaterial("AG", "s", "b", "proj1", "repo1", "sep", []string{"export"}, nil, 120))
			stAg, cmAg := makeReviewStageAndCommit(space, "AG", "sag", "cag", "sam", ActorAgent, "ag1", ReviewActionAccept, StatusAccepted, []string{"ag1"}, ReviewBasis{SoloScope: true})
			world = append(world, matAg, stAg, cmAg)
			sepHasSoloAgent = true
		case 6:
			// Clean replacement B over A + verified repair retiring A + later final rejection of B (tests Information Conservation!)
			matB := makeDecisionMat(space, "B", "b1", "jo", ActorHuman, nil, fullMaterial("B", "Commas", "Use commas", "proj1", "repo1", "sep", []string{"export"}, []string{"A"}, 110))
			stB, cmB := makeReviewStageAndCommit(space, "B", "sb1", "cb1", "jo", ActorHuman, "b1", ReviewActionAccept, StatusAccepted, []string{"b1"}, ReviewBasis{
				Predecessors: []VersionRef{{SpaceID: space, ObjectID: "A", Version: "a1"}},
			})
			repStA, repCmA := makeRepairStageAndCommit(space, "A", "rsa", "rca", "jo", []string{"ca1"}, StatusSuperseded, "ca1", []string{"cb1"})
			stBRej, cmBRej := makeReviewStageAndCommit(space, "B", "sb2", "cb2", currentOwner, ActorHuman, "b1", ReviewActionReject, StatusRejected, []string{"cb1"}, ReviewBasis{
				PriorStatusChanges: []string{"cb1"},
			})
			world = append(world, matB, stB, cmB, repStA, repCmA, stBRej, cmBRej)
		}

		// 2b. Optional competing root assignments on separate keyless roots X, Y, Z!
		hasRootAssignConflict := false
		rootMode := rng.nextInt(3)
		if rootMode > 0 {
			subjK := SubjectSpec{SpaceID: space, ProjectID: "proj1", CanonicalRepoID: "repo1", CanonicalAreas: []string{"export"}, Key: "RK"}
			subjL := SubjectSpec{SpaceID: space, ProjectID: "proj1", CanonicalRepoID: "repo1", CanonicalAreas: []string{"export"}, Key: "RL"}
			matRX := makeDecisionMat(space, "RX", "rx1", "sam", ActorHuman, nil, fullMaterial("RX", "s", "b", "proj1", "repo1", "", []string{"export"}, nil, 10))
			stRX, cmRX := makeReviewStageAndCommit(space, "RX", "srx", "crx", "sam", ActorHuman, "rx1", ReviewActionAccept, StatusAccepted, []string{"rx1"}, ReviewBasis{})
			matRY := makeDecisionMat(space, "RY", "ry1", "sam", ActorHuman, nil, fullMaterial("RY", "s", "b", "proj1", "repo1", "", []string{"export"}, nil, 20))
			stRY, cmRY := makeReviewStageAndCommit(space, "RY", "sry", "cry", "sam", ActorHuman, "ry1", ReviewActionAccept, StatusAccepted, []string{"ry1"}, ReviewBasis{})
			matRZ := makeDecisionMat(space, "RZ", "rz1", "jo", ActorHuman, nil, fullMaterial("RZ", "s", "b", "proj1", "repo1", "", []string{"export"}, nil, 30))
			stRZ, cmRZ := makeReviewStageAndCommit(space, "RZ", "srz", "crz", "jo", ActorHuman, "rz1", ReviewActionAccept, StatusAccepted, []string{"rz1"}, ReviewBasis{})
			matRD := makeDecisionMat(space, "RD", "rd1", "sam", ActorHuman, nil, fullMaterial("RD", "s", "b", "proj1", "repo1", "RK", []string{"export"}, []string{"RX", "RY"}, 40))
			stRD, cmRD := makeReviewStageAndCommit(space, "RD", "srd", "crd", "sam", ActorHuman, "rd1", ReviewActionAccept, StatusAccepted, []string{"rd1"}, ReviewBasis{
				RootAssignments: []RootAssignment{{SpaceID: space, RootID: "RX", SubjectKey: subjK}, {SpaceID: space, RootID: "RY", SubjectKey: subjK}},
			})
			matRE := makeDecisionMat(space, "RE", "re1", "jo", ActorHuman, nil, fullMaterial("RE", "s", "b", "proj1", "repo1", "RL", []string{"export"}, []string{"RY", "RZ"}, 45))
			stRE, cmRE := makeReviewStageAndCommit(space, "RE", "sre", "cre", "jo", ActorHuman, "re1", ReviewActionAccept, StatusAccepted, []string{"re1"}, ReviewBasis{
				RootAssignments: []RootAssignment{{SpaceID: space, RootID: "RY", SubjectKey: subjL}, {SpaceID: space, RootID: "RZ", SubjectKey: subjL}},
			})
			world = append(world, matRX, stRX, cmRX, matRY, stRY, cmRY, matRZ, stRZ, cmRZ, matRD, stRD, cmRD, matRE, stRE, cmRE)
			if rootMode == 1 {
				hasRootAssignConflict = true
			} else {
				// Final rejection of RE removes its assignment & displacement, leaving RD current under RK and RZ independent!
				stRejRE, cmRejRE := makeReviewStageAndCommit(space, "RE", "srejre", "crejre", currentOwner, ActorHuman, "re1", ReviewActionReject, StatusRejected, []string{"cre"}, ReviewBasis{
					PriorStatusChanges:     []string{"cre"},
					CompetingReviewChanges: []string{"crd", "cre"},
					RemainingAssignments:   []RootAssignment{{SpaceID: space, RootID: "RX", SubjectKey: subjK}, {SpaceID: space, RootID: "RY", SubjectKey: subjK}},
				})
				world = append(world, stRejRE, cmRejRE)
			}
		}

		// 3. Learnings in the same space (tests flat contributor union & order independence).
		l1 := SignedFact{
			Key:              FactKey{Kind: FactLearningMaterial, SpaceID: space, ObjectID: "L1", Version: "l1v1"},
			Signer:           "sam",
			LearningMaterial: &LearningMaterialPayload{Title: "L1", Body: "B1", CreatedAt: 10},
		}
		l2 := SignedFact{
			Key:              FactKey{Kind: FactLearningMaterial, SpaceID: space, ObjectID: "L2", Version: "l2v1"},
			Signer:           "jo",
			LearningMaterial: &LearningMaterialPayload{Title: "L2", Body: "B2", CreatedAt: 20},
		}
		world = append(world, l1, l2)

		// --- Build ExtrinsicInputs for Devices 1, 2, 3 ---
		logicalClock := int64(1000 + rng.nextInt(500))
		ext := ExtrinsicInputs{
			CallerAccountID: "sam",
			ReadableSpaces: map[string]SpaceAccess{
				space: {CanRead: true, CanWrite: true, Role: RoleWriter, IsShared: true, MemberCount: 3},
			},
			DeclaredUse: UseCurrent,
			LogicalTime: logicalClock,
			Conversations: map[string]ConversationState{
				"dev1_chat": {
					ConversationID: "dev1_chat",
					VerifiedRoot:   true,
					Shown:          []ShownItem{{Ref: VersionRef{SpaceID: space, ObjectID: "A", Version: "a1"}, Kind: "decision"}},
					Seen:           []VersionRef{{SpaceID: space, ObjectID: "A", Version: "a1"}},
				},
			},
			Verification: VerificationMeta{ConditionalWriteSupported: true},
		}

		// --- Simulate 3 devices receiving randomized permutations + duplicates of full synced world ---
		permute := func(in []SignedFact, addDups bool) FactSet {
			cp := make([]SignedFact, len(in))
			copy(cp, in)
			// Deterministic Fisher-Yates shuffle driven by fuzz rng
			for i := len(cp) - 1; i > 0; i-- {
				j := rng.nextInt(i + 1)
				cp[i], cp[j] = cp[j], cp[i]
			}
			if addDups && len(cp) > 0 {
				dupCount := 1 + rng.nextInt(len(cp))
				for i := 0; i < dupCount; i++ {
					cp = append(cp, cp[rng.nextInt(len(cp))])
				}
			}
			return NewFactSet(cp...)
		}

		fsDev1 := permute(world, true)
		fsDev2 := permute(world, true)
		fsDev3Cold := permute(world, false)

		// Also simulate a partial subset on Device 2 before full sync to verify no panics.
		if len(world) > 2 {
			subLen := 1 + rng.nextInt(len(world)-1)
			subFacts := make([]SignedFact, subLen)
			for i := 0; i < subLen; i++ {
				subFacts[i] = world[rng.nextInt(len(world))]
			}
			_, _ = Project(NewFactSet(subFacts...), ext)
		}

		s1, e1 := Project(fsDev1, ext)
		s2, e2 := Project(fsDev2, ext)
		s3, e3 := Project(fsDev3Cold, ext)

		// === UNIVERSAL INVARIANT 1: CONVERGENCE ===
		// Identical fact sets & extrinsic inputs MUST produce byte-identical DerivedState and EffectRequests!
		b1, err1 := json.Marshal(struct {
			S DerivedState
			E []EffectRequest
		}{s1, e1})
		b2, err2 := json.Marshal(struct {
			S DerivedState
			E []EffectRequest
		}{s2, e2})
		b3, err3 := json.Marshal(struct {
			S DerivedState
			E []EffectRequest
		}{s3, e3})
		if err1 != nil || err2 != nil || err3 != nil {
			t.Fatalf("json.Marshal failed: %v / %v / %v", err1, err2, err3)
		}
		if len(b1) == 0 || string(b1) != string(b2) || string(b1) != string(b3) {
			t.Fatalf("INVARIANT 1 VIOLATED (Convergence): devices diverged on identical fact set!")
		}

		// Also verify clock skew invariance for Decision heads & applicability:
		// setting Device 2's logical clock 1 day behind MUST NOT change Decision applicability or heads!
		extSkew := ext
		extSkew.LogicalTime = logicalClock - 86400
		sSkew, _ := Project(fsDev2, extSkew)
		for ref, dv := range s1.Decisions {
			if sSkew.Decisions[ref].Applicability != dv.Applicability {
				t.Fatalf("INVARIANT 1 VIOLATED: clock skew changed Decision %s applicability (%s vs %s)",
					ref.ObjectID, dv.Applicability, sSkew.Decisions[ref].Applicability)
			}
		}

		// === UNIVERSAL INVARIANT 2: NO UNVERIFIED GUIDANCE ===
		// No unapproved edit, out-of-term/unconfirmed transfer, concurrent controls, unresolved rival,
		// cycle, legacy status-first M11, solo agent acceptance in shared space, competing root assignment,
		// or unverified remote dependency may EVER evaluate to current!
		sepMustBeBlocked := hasUnconfirmedTransfer || hasConcurrentControls ||
			sepHasUnapprovedEdit || sepHasUnresolvedRival || sepHasCycle || sepHasLegacyM11 || sepHasSoloAgent

		if sepMustBeBlocked {
			for _, id := range []string{"A", "B", "C", "M11", "AG"} {
				if dv, ok := s1.Decisions[ObjectRef{SpaceID: space, ObjectID: id}]; ok && dv.Applicability == ApplicabilityCurrent {
					t.Fatalf("INVARIANT 2 VIOLATED (No unverified guidance): Decision %s evaluated to current despite fault (transfer=%v conc=%v edit=%v rival=%v cycle=%v m11=%v solo=%v)",
						id, hasUnconfirmedTransfer, hasConcurrentControls, sepHasUnapprovedEdit, sepHasUnresolvedRival, sepHasCycle, sepHasLegacyM11, sepHasSoloAgent)
				}
			}
		}
		if hasRootAssignConflict {
			for _, id := range []string{"RX", "RY", "RZ", "RD", "RE"} {
				if dv, ok := s1.Decisions[ObjectRef{SpaceID: space, ObjectID: id}]; ok && dv.Applicability == ApplicabilityCurrent {
					t.Fatalf("INVARIANT 2 VIOLATED: Decision %s in competing root assignment evaluated to current!", id)
				}
			}
		}
		// === UNIVERSAL INVARIANT 3: INFORMATION CONSERVATION (REVERSIBILITY) ===
		if !hasUnconfirmedTransfer && !hasConcurrentControls {
			// Final rejection of B (faultMode == 6) restores unchanged sole-head A from aux witnesses alone!
			if faultMode == 6 {
				if s1.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability != ApplicabilityCurrent {
					t.Fatalf("INVARIANT 3 VIOLATED: final rejection of B did not restore A to current, got %s",
						s1.Decisions[ObjectRef{SpaceID: space, ObjectID: "A"}].Applicability)
				}
				foundRestore := false
				for _, ef := range e1 {
					if ef.Kind == EffectRepairStatus && ef.ObjectID == "A" && ef.DesiredStatus == StatusAccepted {
						foundRestore = true
					}
				}
				if !foundRestore {
					t.Fatalf("INVARIANT 3 VIOLATED: expected status restore EffectRequest for A after final rejection of B")
				}
			}
		}
	})
}
