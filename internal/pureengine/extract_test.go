package pureengine

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

const serverProbeFixturesDir = "testdata/server-probe"

// Schema IDs observed in the recorded server fixtures (regular space).
var sa5RegularSchema = SchemaMap{
	DecisionCollID:              "bafyreifhjdltqlew3jqlljtrwscp54ktgkhzxfr57qxcp5sjt7tr4sviou",
	DecisionStatusPropID:        "GsgJAWiAFos",
	DecisionAreaPropID:          "QNZo3hAAuo1",
	DecisionKeyPropID:           "MRJYECbFX7Z",
	DecisionRepoPropID:          "HZCsvkStQts",
	DecisionSupersedesPropID:    "jPCZ3e9PYPR",
	OriginCollID:                "bafyreigjtplj6k4mdymecxicrzvfhzdorxmml6ztb4zx7wo56fjwpkh5mi",
	OriginActorPropID:           "HUpB23CZsoB",
	OriginAcceptedVersionPropID: "BHXqKRr3Hsw",
	OriginReviewBasisPropID:     "TiSEb37aRDM",
}

// Schema IDs observed in the recorded two-account 1-1 fixture.
var sa5TwoAccountSchema = SchemaMap{
	DecisionCollID:              "bafyreiatcak76bzawrgfctg27xrrt3juji6drizd55c4tdav5xccmrsa4y",
	DecisionStatusPropID:        "Dm4JdTyWepd",
	DecisionAreaPropID:          "X8m9z5y8E2A",
	DecisionKeyPropID:           "7W9V3D9pK2x",
	OriginCollID:                "bafyreiaz7b67diwv562ctdt3ublhrejixlcqr32e4oud4uyny4brog5oqq",
	OriginAcceptedVersionPropID: "fJP4uiKUboq",
	OriginReviewBasisPropID:     "JsTdFcFC2k1",
}

func readFixtureJSON(t *testing.T, name string, dst any) {
	t.Helper()
	p := filepath.Join(serverProbeFixturesDir, name)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		t.Fatalf("unmarshal fixture %s: %v", name, err)
	}
}

// TestLiveFixture_SA5_1_StagedAcceptancePostEditAndOriginTamper tests extraction and projection
// directly against the recorded staged_acceptance.json fixture:
//   - Two-step Stage + Commit acceptance on tabs body
//   - Post-approval body edit to commas
//   - Hostile Origin tamper repointing acceptedVersion to the edited body version
//   - Repeated status=accepted (empty /history/diff datasets: [])
//
// Expected: withheld (post_approval_material_edit even if conditional writes were enabled,
// and unconditional_raw_status_write on live v0.7.3), Origin tamper ignored, empty diff ignored!
func TestLiveFixture_SA5_1_StagedAcceptancePostEditAndOriginTamper(t *testing.T) {
	var fix struct {
		HistoryBundle WireObjectHistory `json:"historyBundle"`
	}
	readFixtureJSON(t, "staged_acceptance.json", &fix)

	var spaceFix struct {
		RegularSpace struct {
			SpaceInfo WireSpaceInfo `json:"spaceInfo_n1"`
			Members   struct {
				Members []WireMember `json:"members"`
			} `json:"members_n1"`
		} `json:"regularSpace"`
	}
	readFixtureJSON(t, "ownership_and_two_accounts.json", &spaceFix)

	spaceID := spaceFix.RegularSpace.SpaceInfo.ID
	objID := fix.HistoryBundle.ObjectID

	// Test BOTH with ConditionalWriteSupported=true (to prove post-approval edit + Origin tamper detection)
	// AND with ConditionalWriteSupported=false (actual live v0.7.3 behavior).
	for _, cond := range []bool{true, false} {
		fs := ExtractFacts(WireSpaceInput{
			SpaceID:                   spaceID,
			SpaceInfo:                 &spaceFix.RegularSpace.SpaceInfo,
			Members:                   spaceFix.RegularSpace.Members.Members,
			Schema:                    sa5RegularSchema,
			Decisions:                 []WireObjectHistory{fix.HistoryBundle},
			ConditionalWriteSupported: cond,
		})
		ext := ExtrinsicInputs{
			CallerAccountID: spaceFix.RegularSpace.SpaceInfo.Author,
			ReadableSpaces: map[string]SpaceAccess{
				spaceID: {CanRead: true, CanWrite: true, Role: RoleOwner, IsShared: true, MemberCount: 2},
			},
			DeclaredUse:  UseCurrent,
			Verification: VerificationMeta{ConditionalWriteSupported: cond},
		}

		state, _ := Project(fs, ext)
		dv, ok := state.Decisions[ObjectRef{SpaceID: spaceID, ObjectID: objID}]
		if !ok {
			t.Fatalf("cond=%v: extracted Decision %s missing from DerivedState", cond, objID)
		}
		if dv.Applicability != ApplicabilityWithheld {
			t.Fatalf("cond=%v: expected Decision withheld after post-approval edit + Origin tamper, got %s (reason=%s)",
				cond, dv.Applicability, dv.Reason)
		}
		if cond && dv.Reason != "post_approval_material_edit" {
			t.Fatalf("cond=true: expected reason post_approval_material_edit (proving Origin tamper was ignored and original stage acceptedVersion detected commas edit!), got %q", dv.Reason)
		}
		if !cond && dv.Reason != "unconditional_raw_status_write" {
			t.Fatalf("cond=false: expected unconditional_raw_status_write on live v0.7.3 without CAS, got %q", dv.Reason)
		}
		if len(state.DefaultDigest.Items) != 0 {
			t.Fatalf("tampered Decision must never enter digest")
		}
	}

	// Verify RowChangeToken helper on real _ver map from live fixture!
	tok := RowChangeToken("epoch1", objID, fix.HistoryBundle.Snapshot.Record)
	if tok != "epoch1|"+objID+"|!!*l" {
		t.Fatalf("unexpected RowChangeToken: %q", tok)
	}
}

// TestLiveFixture_SA5_2_ConcurrentOfflineEditsAndAreaPreservation verifies that live unsorted/duplicate
// areas (["ui", "chat", "ui"] vs ["chat", "ui"]) normalize identically and concurrent offline edits
// are extracted cleanly on both node1 and node2.
func TestLiveFixture_SA5_2_ConcurrentOfflineEditsAndAreaPreservation(t *testing.T) {
	var fix struct {
		Node1 WireObjectHistory `json:"node1"`
		Node2 WireObjectHistory `json:"node2"`
	}
	readFixtureJSON(t, "concurrent_material_edits.json", &fix)

	var spaceFix struct {
		RegularSpace struct {
			SpaceInfo WireSpaceInfo `json:"spaceInfo_n1"`
			Members   struct {
				Members []WireMember `json:"members"`
			} `json:"members_n1"`
		} `json:"regularSpace"`
	}
	readFixtureJSON(t, "ownership_and_two_accounts.json", &spaceFix)
	spaceID := spaceFix.RegularSpace.SpaceInfo.ID
	objID := fix.Node1.ObjectID

	fs1 := ExtractFacts(WireSpaceInput{
		SpaceID:   spaceID,
		SpaceInfo: &spaceFix.RegularSpace.SpaceInfo,
		Members:   spaceFix.RegularSpace.Members.Members,
		Schema:    sa5RegularSchema,
		Decisions: []WireObjectHistory{fix.Node1},
	})
	fs2 := ExtractFacts(WireSpaceInput{
		SpaceID:   spaceID,
		SpaceInfo: &spaceFix.RegularSpace.SpaceInfo,
		Members:   spaceFix.RegularSpace.Members.Members,
		Schema:    sa5RegularSchema,
		Decisions: []WireObjectHistory{fix.Node2},
	})
	ext := ExtrinsicInputs{
		CallerAccountID: spaceFix.RegularSpace.SpaceInfo.Author,
		ReadableSpaces: map[string]SpaceAccess{
			spaceID: {CanRead: true, CanWrite: true, Role: RoleOwner, IsShared: true, MemberCount: 2},
		},
		DeclaredUse: UseCurrent,
	}
	s1, _ := Project(fs1, ext)
	s2, _ := Project(fs2, ext)

	// Verify both nodes normalize ["ui", "chat", "ui"] and ["chat", "ui"] to identical canonical ["chat", "ui"]!
	dv1 := s1.Decisions[ObjectRef{SpaceID: spaceID, ObjectID: objID}]
	dv2 := s2.Decisions[ObjectRef{SpaceID: spaceID, ObjectID: objID}]
	if len(dv1.Subject.CanonicalAreas) != 2 || dv1.Subject.CanonicalAreas[0] != "chat" || dv1.Subject.CanonicalAreas[1] != "ui" {
		t.Fatalf("expected canonical sorted deduped areas [chat ui] on node1, got %v", dv1.Subject.CanonicalAreas)
	}
	if dv1.SubjectID != dv2.SubjectID {
		t.Fatalf("node1 and node2 must converge to identical SubjectID: %s vs %s", dv1.SubjectID, dv2.SubjectID)
	}
}

// TestLiveFixture_SA5_3_ConcurrentAcceptVsReject verifies that live concurrent offline accept vs reject
// (even by the same account on two devices) is preserved from /history and evaluates to withheld on both nodes!
func TestLiveFixture_SA5_3_ConcurrentAcceptVsReject(t *testing.T) {
	var fix struct {
		Node1 WireObjectHistory `json:"node1"`
		Node2 WireObjectHistory `json:"node2"`
	}
	readFixtureJSON(t, "concurrent_accept_vs_reject.json", &fix)

	var spaceFix struct {
		RegularSpace struct {
			SpaceInfo WireSpaceInfo `json:"spaceInfo_n1"`
			Members   struct {
				Members []WireMember `json:"members"`
			} `json:"members_n1"`
		} `json:"regularSpace"`
	}
	readFixtureJSON(t, "ownership_and_two_accounts.json", &spaceFix)
	spaceID := spaceFix.RegularSpace.SpaceInfo.ID
	objID := fix.Node1.ObjectID

	for _, pair := range []struct {
		name string
		w    WireObjectHistory
	}{{"node1", fix.Node1}, {"node2", fix.Node2}} {
		fs := ExtractFacts(WireSpaceInput{
			SpaceID:                   spaceID,
			SpaceInfo:                 &spaceFix.RegularSpace.SpaceInfo,
			Members:                   spaceFix.RegularSpace.Members.Members,
			Schema:                    sa5RegularSchema,
			Decisions:                 []WireObjectHistory{pair.w},
			ConditionalWriteSupported: true,
		})
		ext := ExtrinsicInputs{
			CallerAccountID: spaceFix.RegularSpace.SpaceInfo.Author,
			ReadableSpaces: map[string]SpaceAccess{
				spaceID: {CanRead: true, CanWrite: true, Role: RoleOwner, IsShared: true, MemberCount: 2},
			},
			DeclaredUse:  UseCurrent,
			Verification: VerificationMeta{ConditionalWriteSupported: true},
		}
		s, _ := Project(fs, ext)
		dv := s.Decisions[ObjectRef{SpaceID: spaceID, ObjectID: objID}]
		if dv.Applicability != ApplicabilityWithheld {
			t.Fatalf("%s: concurrent accept vs reject must be withheld, got %s (reason=%s)", pair.name, dv.Applicability, dv.Reason)
		}
	}
}

// TestLiveFixture_SA5_4_LegacyStatusFirstM11 tests extraction directly against the recorded
// live legacy_status_first.json fixture (status=accepted created BEFORE Markdown body [M11]).
func TestLiveFixture_SA5_4_LegacyStatusFirstM11(t *testing.T) {
	var fix WireObjectHistory
	readFixtureJSON(t, "legacy_status_first.json", &fix)

	var spaceFix struct {
		RegularSpace struct {
			SpaceInfo WireSpaceInfo `json:"spaceInfo_n1"`
			Members   struct {
				Members []WireMember `json:"members"`
			} `json:"members_n1"`
		} `json:"regularSpace"`
	}
	readFixtureJSON(t, "ownership_and_two_accounts.json", &spaceFix)
	spaceID := spaceFix.RegularSpace.SpaceInfo.ID

	fs := ExtractFacts(WireSpaceInput{
		SpaceID:   spaceID,
		SpaceInfo: &spaceFix.RegularSpace.SpaceInfo,
		Members:   spaceFix.RegularSpace.Members.Members,
		Schema:    sa5RegularSchema,
		Decisions: []WireObjectHistory{fix},
	})
	ext := ExtrinsicInputs{
		CallerAccountID: spaceFix.RegularSpace.SpaceInfo.Author,
		ReadableSpaces: map[string]SpaceAccess{
			spaceID: {CanRead: true, CanWrite: true, Role: RoleOwner, IsShared: true, MemberCount: 2},
		},
		DeclaredUse: UseCurrent,
	}
	state, eff := Project(fs, ext)
	dv := state.Decisions[ObjectRef{SpaceID: spaceID, ObjectID: fix.ObjectID}]
	if dv.Applicability != ApplicabilityWithheld || dv.Reason != "legacy_status_first_body_later" {
		t.Fatalf("expected live M11 status-first fixture to be withheld (legacy_status_first_body_later), got %s (%q)", dv.Applicability, dv.Reason)
	}
	if len(eff) != 0 {
		t.Fatalf("uncertain M11 legacy import must NOT trigger any status repair, got %+v", eff)
	}
}

// TestLiveFixture_SA5_5_SelfLinkAndTwoRecordCycle tests extraction directly against the recorded
// live self_link_and_cycle.json fixture (proving live server accepted A->A and A<->B, and
// pureengine detects and withholds BOTH).
func TestLiveFixture_SA5_5_SelfLinkAndTwoRecordCycle(t *testing.T) {
	var fix struct {
		CycA         string              `json:"cycA"`
		CycB         string              `json:"cycB"`
		CycAHist     WireObjectHistory   `json:"cycA_history"`
		CycBSnapshot *WireObjectSnapshot `json:"cycB_snapshot"`
	}
	readFixtureJSON(t, "self_link_and_cycle.json", &fix)

	var spaceFix struct {
		RegularSpace struct {
			SpaceInfo WireSpaceInfo `json:"spaceInfo_n1"`
			Members   struct {
				Members []WireMember `json:"members"`
			} `json:"members_n1"`
		} `json:"regularSpace"`
	}
	readFixtureJSON(t, "ownership_and_two_accounts.json", &spaceFix)
	spaceID := spaceFix.RegularSpace.SpaceInfo.ID

	cycBWire := WireObjectHistory{
		SpaceID:  spaceID,
		ObjectID: fix.CycB,
		Snapshot: fix.CycBSnapshot,
	}
	fs := ExtractFacts(WireSpaceInput{
		SpaceID:   spaceID,
		SpaceInfo: &spaceFix.RegularSpace.SpaceInfo,
		Members:   spaceFix.RegularSpace.Members.Members,
		Schema:    sa5RegularSchema,
		Decisions: []WireObjectHistory{fix.CycAHist, cycBWire},
	})
	ext := ExtrinsicInputs{
		CallerAccountID: spaceFix.RegularSpace.SpaceInfo.Author,
		ReadableSpaces: map[string]SpaceAccess{
			spaceID: {CanRead: true, CanWrite: true, Role: RoleOwner, IsShared: true, MemberCount: 2},
		},
		DeclaredUse: UseCurrent,
	}
	state, _ := Project(fs, ext)
	for _, id := range []string{fix.CycA, fix.CycB} {
		dv := state.Decisions[ObjectRef{SpaceID: spaceID, ObjectID: id}]
		if dv.Applicability != ApplicabilityWithheld {
			t.Fatalf("expected cyclic Decision %s withheld, got %s", id, dv.Applicability)
		}
	}
}

// TestLiveFixture_SA5_6_TwoAccountOneToOneSpace verifies:
//   - any.onetoone SpaceInfo.author (which is the OTHER peer!) is NOT misread as an ACL owner
//   - Both accounts converge to identical ownerless 1-1 space state and identical withheld Decision state
//     under concurrent accept (acct1) vs reject + description edit (acct2)!
func TestLiveFixture_SA5_6_TwoAccountOneToOneSpace(t *testing.T) {
	var fix struct {
		TwoAccount struct {
			Account1   string        `json:"account1"`
			Account2   string        `json:"account2"`
			SpaceInfo1 WireSpaceInfo `json:"o2oSpaceInfo_a1"`
			SpaceInfo2 WireSpaceInfo `json:"o2oSpaceInfo_a2"`
			Members1   struct {
				Members []WireMember `json:"members"`
			} `json:"o2oMembers_a1"`
			Members2 struct {
				Members []WireMember `json:"members"`
			} `json:"o2oMembers_a2"`
			DecAcct1 WireObjectHistory `json:"twoAccountDecision_acct1"`
			DecAcct2 WireObjectHistory `json:"twoAccountDecision_acct2"`
		} `json:"twoAccount1to1"`
	}
	readFixtureJSON(t, "ownership_and_two_accounts.json", &fix)

	sp := fix.TwoAccount.SpaceInfo1.ID
	objID := fix.TwoAccount.DecAcct1.ObjectID

	fs1 := ExtractFacts(WireSpaceInput{
		SpaceID:                   sp,
		SpaceInfo:                 &fix.TwoAccount.SpaceInfo1,
		Members:                   fix.TwoAccount.Members1.Members,
		Schema:                    sa5TwoAccountSchema,
		Decisions:                 []WireObjectHistory{fix.TwoAccount.DecAcct1},
		ConditionalWriteSupported: true,
	})
	fs2 := ExtractFacts(WireSpaceInput{
		SpaceID:                   sp,
		SpaceInfo:                 &fix.TwoAccount.SpaceInfo2,
		Members:                   fix.TwoAccount.Members2.Members,
		Schema:                    sa5TwoAccountSchema,
		Decisions:                 []WireObjectHistory{fix.TwoAccount.DecAcct2},
		ConditionalWriteSupported: true,
	})

	ext1 := ExtrinsicInputs{
		CallerAccountID: fix.TwoAccount.Account1,
		ReadableSpaces:  map[string]SpaceAccess{sp: {CanRead: true, CanWrite: true, Role: RoleWriter, IsShared: true, MemberCount: 2}},
		DeclaredUse:     UseCurrent,
		Verification:    VerificationMeta{ConditionalWriteSupported: true},
	}
	ext2 := ext1
	ext2.CallerAccountID = fix.TwoAccount.Account2

	s1, _ := Project(fs1, ext1)
	s2, _ := Project(fs2, ext2)

	if !s1.Spaces[sp].IsOwnerlessOneToOne || s1.Spaces[sp].CurrentOwner != "" {
		t.Fatalf("1-1 space MUST be IsOwnerlessOneToOne=true with empty CurrentOwner (never peer SpaceInfo.author!), got %+v", s1.Spaces[sp])
	}
	if !s2.Spaces[sp].IsOwnerlessOneToOne || s2.Spaces[sp].CurrentOwner != "" {
		t.Fatalf("acct2 1-1 space MUST also be ownerless, got %+v", s2.Spaces[sp])
	}
	if s1.Decisions[ObjectRef{SpaceID: sp, ObjectID: objID}].Applicability != ApplicabilityWithheld ||
		s2.Decisions[ObjectRef{SpaceID: sp, ObjectID: objID}].Applicability != ApplicabilityWithheld {
		t.Fatalf("two-account concurrent accept vs reject + summary edit MUST be withheld on both peers")
	}
}

// TestLiveFixture_SA5_8_ConnectReviewRuntimeDataset tests extraction directly against the recorded
// live review_runtime_dataset.json fixture:
//   - Distinct immutable connect-review/v1 records (rev:obj1:accept:n1, rev:obj1:reject:n2) survive & detect conflict
//   - Colliding caller-chosen ID (rev:obj1:collide with differing node1 vs node2 payloads) is caught by FactSet
//     as a DISPUTED FactKey (withholding obj1)!
func TestLiveFixture_SA5_8_ConnectReviewRuntimeDataset(t *testing.T) {
	var fix struct {
		SpaceID         string `json:"spaceId"`
		PostSyncQueryN1 struct {
			Records    []WireConnectReviewRecord `json:"records"`
			StoreEpoch string                    `json:"storeEpoch"`
		} `json:"postSyncQueryN1"`
		PostSyncQueryN2 struct {
			Records    []WireConnectReviewRecord `json:"records"`
			StoreEpoch string                    `json:"storeEpoch"`
		} `json:"postSyncQueryN2"`
	}
	readFixtureJSON(t, "review_runtime_dataset.json", &fix)

	sp := fix.SpaceID
	reviewer := fix.PostSyncQueryN1.Records[0].Reviewer

	// Seed the underlying Decision obj1 at cid-v1 so Project evaluates the extracted reviews end-to-end!
	baseFacts := NewFactSet(
		makeOwnershipGrant(sp, "term1", reviewer, nil, true, 2, reviewer),
		makeDecisionMat(sp, "obj1", "cid-v1", reviewer, ActorHuman, nil, fullMaterial("Obj1", "Tabs", "Use tabs", "p1", "repo1", "k1", []string{"export"}, nil, 100)),
	)

	// 1. Clean distinct non-colliding records from node1 (accept:n1 + reject:n2):
	var cleanRecs []WireConnectReviewRecord
	for _, r := range fix.PostSyncQueryN1.Records {
		if r.ID != "rev:obj1:collide" {
			cleanRecs = append(cleanRecs, r)
		}
	}
	fsClean := baseFacts.Union(ExtractFacts(WireSpaceInput{
		SpaceID:       sp,
		ReviewRecords: cleanRecs,
	}))
	ext := ExtrinsicInputs{
		CallerAccountID: reviewer,
		ReadableSpaces:  map[string]SpaceAccess{sp: {CanRead: true, CanWrite: true, Role: RoleOwner, IsShared: true, MemberCount: 2}},
		DeclaredUse:     UseCurrent,
	}
	sClean, _ := Project(fsClean, ext)
	dvClean := sClean.Decisions[ObjectRef{SpaceID: sp, ObjectID: "obj1"}]
	if dvClean.Applicability != ApplicabilityWithheld || dvClean.Reason != "concurrent_review_status_conflict" {
		t.Fatalf("expected concurrent accept:n1 vs reject:n2 from connect-review/v1 to yield concurrent_review_status_conflict, got %s (%q)", dvClean.Applicability, dvClean.Reason)
	}

	// 2. Single clean connect-review/v1 acceptance (rev:obj1:accept:n1 alone) -> CURRENT even with ConditionalWriteSupported=false!
	var singleAccept []WireConnectReviewRecord
	for _, r := range cleanRecs {
		if r.Action == "accept" {
			singleAccept = append(singleAccept, r)
		}
	}
	fsSingle := baseFacts.Union(ExtractFacts(WireSpaceInput{
		SpaceID:       sp,
		ReviewRecords: singleAccept,
	}))
	sSingle, _ := Project(fsSingle, ext)
	dvSingle := sSingle.Decisions[ObjectRef{SpaceID: sp, ObjectID: "obj1"}]
	if dvSingle.Applicability != ApplicabilityCurrent || dvSingle.AcceptedVersion != "cid-v1" {
		t.Fatalf("expected single immutable connect-review/v1 accept to evaluate to current (no property CAS needed!), got %s (%q)", dvSingle.Applicability, dvSingle.Reason)
	}

	// 3. Union of node1 + node2 including colliding caller-chosen ID rev:obj1:collide:
	//    FactSet MUST preserve BOTH differing payloads and mark the key DISPUTED!
	allRecs := append(append([]WireConnectReviewRecord(nil), fix.PostSyncQueryN1.Records...), fix.PostSyncQueryN2.Records...)
	fsCollide := baseFacts.Union(ExtractFacts(WireSpaceInput{
		SpaceID:       sp,
		ReviewRecords: allRecs,
	}))
	collideKey := FactKey{Kind: FactReviewCommit, SpaceID: sp, ObjectID: "obj1", Version: "rev:obj1:collide"}
	if !fsCollide.IsDisputed(collideKey) {
		t.Fatalf("expected colliding connect-review/v1 ID rev:obj1:collide across node1 & node2 to be marked DISPUTED in FactSet!")
	}
	sCollide, _ := Project(fsCollide, ext)
	if sCollide.Decisions[ObjectRef{SpaceID: sp, ObjectID: "obj1"}].Applicability != ApplicabilityWithheld {
		t.Fatalf("disputed colliding connect-review/v1 record MUST withhold obj1")
	}
}

// TestExtractSameTermSecondOwnerWrite verifies Smoke Defect F1:
// In live Any v0.7.3, /history/diff only includes fields whose values changed.
// When an owner writes (ownerTerm, repoIds) in change 1 and later updates repoIds
// (or reviewers) in change 2 within the SAME ownerTerm, Any omits unchanged ownerTerm
// from change 2's diff. ExtractFacts must carry the active ownerTerm forward for the
// SAME owner signer (updating BindingRevision and keeping routing "confirmed"), while
// NEVER letting a different signer inherit the prior signer's ownerTerm.
func TestExtractSameTermSecondOwnerWrite(t *testing.T) {
	const (
		sp     = "sp_f1"
		owner  = "A_OWNER_1"
		other  = "A_NON_OWNER"
		projID = "proj_f1"
	)
	term := "space-term:" + sp + ":" + owner
	schema := SchemaMap{
		ProjectCollID:          "projColl",
		ProjectOwnerTermPropID: "ownerTermProp",
		ProjectRepoIdsPropID:   "repoIdsProp",
		ProjectReviewersPropID: "reviewersProp",
		ProjectAuthorsPropID:   "authorsProp",
	}

	// HistoryList is newest-first: [v4(non-owner), v3(owner reviewers), v2(owner repoIds alias), v1(owner initial)].
	projHist := WireObjectHistory{
		SpaceID:  sp,
		ObjectID: projID,
		HistoryList: &WireHistoryList{
			Changes: []WireHistoryChange{
				{Version: "v4-mallory", Author: other, Dataset: "objects", GroupSize: 1},
				{Version: "v3-reviewers", Author: owner, Dataset: "objects", GroupSize: 1},
				{Version: "v2-alias", Author: owner, Dataset: "objects", GroupSize: 1},
				{Version: "v1-init", Author: owner, Dataset: "objects", GroupSize: 1},
			},
		},
		EffectDiffs: []WireEffectDiffEntry{
			{
				Version: "v1-init", Author: owner, Dataset: "objects",
				Diff: WireHistoryDiff{
					Version: "v1-init",
					Datasets: []WireDiffDataset{{
						Dataset: "objects",
						Records: []WireDiffRecord{{
							ID: projID, Kind: "added",
							Fields: []WireDiffField{
								{Path: []string{schema.ProjectCollID, schema.ProjectOwnerTermPropID}, After: term},
								{Path: []string{schema.ProjectCollID, schema.ProjectRepoIdsPropID}, After: []any{"local:abc"}},
							},
						}},
					}},
				},
			},
			{
				// Change 2: SAME owner adds an alias in the SAME term; Any omits unchanged ownerTerm!
				Version: "v2-alias", Author: owner, Dataset: "objects",
				Diff: WireHistoryDiff{
					Version: "v2-alias",
					Datasets: []WireDiffDataset{{
						Dataset: "objects",
						Records: []WireDiffRecord{{
							ID: projID, Kind: "changed",
							Fields: []WireDiffField{
								{
									Path:   []string{schema.ProjectCollID, schema.ProjectRepoIdsPropID},
									Before: []any{"local:abc"},
									After:  []any{"local:abc", "example.com/team/export-alias"},
								},
							},
						}},
					}},
				},
			},
			{
				// Change 3: SAME owner sets reviewers in the SAME term; Any omits unchanged ownerTerm & repoIds!
				Version: "v3-reviewers", Author: owner, Dataset: "objects",
				Diff: WireHistoryDiff{
					Version: "v3-reviewers",
					Datasets: []WireDiffDataset{{
						Dataset: "objects",
						Records: []WireDiffRecord{{
							ID: projID, Kind: "changed",
							Fields: []WireDiffField{
								{
									Path:  []string{schema.ProjectCollID, schema.ProjectReviewersPropID},
									After: []any{owner},
								},
							},
						}},
					}},
				},
			},
			{
				// Change 4: Non-owner edits repoIds without ownerTerm -> MUST NOT inherit owner's term!
				Version: "v4-mallory", Author: other, Dataset: "objects",
				Diff: WireHistoryDiff{
					Version: "v4-mallory",
					Datasets: []WireDiffDataset{{
						Dataset: "objects",
						Records: []WireDiffRecord{{
							ID: projID, Kind: "changed",
							Fields: []WireDiffField{
								{
									Path:   []string{schema.ProjectCollID, schema.ProjectRepoIdsPropID},
									Before: []any{"local:abc", "example.com/team/export-alias"},
									After:  []any{"evil.com/hijack"},
								},
							},
						}},
					}},
				},
			},
		},
	}

	fs := ExtractFacts(WireSpaceInput{
		SpaceID:   sp,
		SpaceInfo: &WireSpaceInfo{ID: sp, Author: owner, SpaceType: "any.space", Type: "any.space"},
		Members: []WireMember{
			{Identity: owner, Permission: "owner", Status: "active"},
			{Identity: other, Permission: "writer", Status: "active"},
		},
		Schema:   schema,
		Projects: []WireObjectHistory{projHist},
	})

	ext := ExtrinsicInputs{
		CallerAccountID: owner,
		ReadableSpaces: map[string]SpaceAccess{
			sp: {CanRead: true, CanWrite: true, Role: RoleOwner, IsShared: true, MemberCount: 2},
		},
		TargetScope: ScopeFilter{
			RepoQuery: "example.com/team/export-alias",
		},
		ConfirmedBindings: map[string]LocalBindingConfirmation{
			sp + "/" + projID: {
				ProjectID:       projID,
				SpaceID:         sp,
				CanonicalRepoID: "local:abc",
				MatchedAlias:    "example.com/team/export-alias",
				OwnerTerm:       term,
				BindingRevision: "v2-alias",
				Confirmed:       true,
			},
		},
		DeclaredUse: UseCurrent,
	}

	state, _ := Project(fs, ext)
	so := state.Spaces[sp]
	if so.Status != ApplicabilityCurrent {
		t.Fatalf("expected space status current, got %s (reason=%q)", so.Status, so.Reason)
	}
	pb, ok := so.ConfirmedProjects[projID]
	if !ok {
		t.Fatalf("expected project %s in ConfirmedProjects, got %+v", projID, so.ConfirmedProjects)
	}
	if pb.BindingRevision != "v2-alias" {
		t.Fatalf("Smoke F1: expected BindingRevision=v2-alias after second same-term owner write omitting ownerTerm, got %q", pb.BindingRevision)
	}
	if pb.CanonicalRepoID != "local:abc" || len(pb.Aliases) != 1 || pb.Aliases[0] != "example.com/team/export-alias" {
		t.Fatalf("expected CanonicalRepoID=local:abc and Aliases=[example.com/team/export-alias], got %+v", pb)
	}
	if so.Reviewers.Mode != ChoiceList || len(so.Reviewers.Accounts) != 1 || so.Reviewers.Accounts[0] != owner {
		t.Fatalf("expected interleaved same-term reviewers=[%s] preserved, got %+v", owner, so.Reviewers)
	}
	if state.Routing.Status != "confirmed" || state.Routing.Match == nil || state.Routing.Match.ProjectID != projID {
		t.Fatalf("expected routing status=confirmed for alias match, got %+v", state.Routing)
	}
}
