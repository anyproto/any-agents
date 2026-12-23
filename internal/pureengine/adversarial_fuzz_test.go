package pureengine

// Adversarial unit tests and fuzz targets for ExtractFacts / Project driven by
// mutated server-probe fixtures. Every top-level identifier is prefixed advx /
// TestAdvx / FuzzAdvx to avoid collisions with adversarial_test.go.
//
// Env knobs (fuzzing only):
//   ADVX_SKIP_KNOWN=1  sanitize inputs so known defects do not stop fuzzing.
//   ADVX_STRICT=1      also fail when a canonically-equal mutation is over-withheld.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const advxFixtureDir = "testdata/server-probe"

// ---------------------------------------------------------------------------
// Generic helpers
// ---------------------------------------------------------------------------

func advxReadFixture(tb testing.TB, name string, dst any) {
	tb.Helper()
	raw, err := os.ReadFile(filepath.Join(advxFixtureDir, name))
	if err != nil {
		tb.Fatalf("read fixture %s: %v", name, err)
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		tb.Fatalf("unmarshal fixture %s: %v", name, err)
	}
}

func advxClone[T any](tb testing.TB, v T) T {
	tb.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		tb.Fatalf("clone marshal: %v", err)
	}
	var out T
	if err := json.Unmarshal(raw, &out); err != nil {
		tb.Fatalf("clone unmarshal: %v", err)
	}
	return out
}

func advxSkipKnown() bool { return os.Getenv("ADVX_SKIP_KNOWN") != "" }
func advxStrict() bool    { return os.Getenv("ADVX_STRICT") != "" }

// advxFactDigest is an order-independent canonical rendering of a FactSet.
func advxFactDigest(fs FactSet) string {
	var b strings.Builder
	for _, e := range fs.SortedEntries() {
		k, _ := json.Marshal(e.Fact.Key)
		b.Write(k)
		b.WriteByte('=')
		b.WriteString(e.Hash)
		b.WriteByte('\n')
	}
	return b.String()
}

func advxStateJSON(tb testing.TB, s DerivedState, e []EffectRequest) string {
	tb.Helper()
	raw, err := json.Marshal(struct {
		S DerivedState
		E []EffectRequest
	}{s, e})
	if err != nil {
		tb.Fatalf("marshal state: %v", err)
	}
	return string(raw)
}

// advxSchema is the live SA5 regular-space schema plus synthetic Project-property and
// agents-project/v1 property IDs (the fixtures never wrote those properties).
var advxSchema = func() SchemaMap {
	s := sa5RegularSchema
	s.DecisionProjectPropID = "advxDecProjProp"
	s.ProjectCollID = "advxProjColl"
	s.ProjectOwnerTermPropID = "advxOwnerTerm"
	s.ProjectReviewersPropID = "advxReviewers"
	s.ProjectAuthorsPropID = "advxAuthors"
	s.ProjectRepoIdsPropID = "advxRepoIds"
	return s
}()

func advxPathName() []string { return []string{"any", "name"} }
func advxPathDesc() []string { return []string{"any", "description"} }
func advxPathDec(prop string) []string {
	return []string{advxSchema.DecisionCollID, prop}
}

// ---------------------------------------------------------------------------
// Live fixture loaders
// ---------------------------------------------------------------------------

type advxRegular struct {
	Info    WireSpaceInfo
	Members []WireMember
}

func advxRegularSpace(tb testing.TB) advxRegular {
	tb.Helper()
	var fix struct {
		RegularSpace struct {
			SpaceInfo WireSpaceInfo `json:"spaceInfo_n1"`
			Members   struct {
				Members []WireMember `json:"members"`
			} `json:"members_n1"`
		} `json:"regularSpace"`
	}
	advxReadFixture(tb, "ownership_and_two_accounts.json", &fix)
	return advxRegular{Info: fix.RegularSpace.SpaceInfo, Members: fix.RegularSpace.Members.Members}
}

type advxTwoAccount struct {
	Account1, Account2 string
	Info1, Info2       WireSpaceInfo
	Members1, Members2 []WireMember
	Dec1, Dec2         WireObjectHistory
}

func advxTwoAccountFix(tb testing.TB) advxTwoAccount {
	tb.Helper()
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
	advxReadFixture(tb, "ownership_and_two_accounts.json", &fix)
	t := fix.TwoAccount
	return advxTwoAccount{
		Account1: t.Account1, Account2: t.Account2,
		Info1: t.SpaceInfo1, Info2: t.SpaceInfo2,
		Members1: t.Members1.Members, Members2: t.Members2.Members,
		Dec1: t.DecAcct1, Dec2: t.DecAcct2,
	}
}

func advxSA51Full(tb testing.TB) WireObjectHistory {
	tb.Helper()
	var fix struct {
		HistoryBundle WireObjectHistory `json:"historyBundle"`
	}
	advxReadFixture(tb, "staged_acceptance.json", &fix)
	return fix.HistoryBundle
}

// Material values written by the recorded staged acceptance create change.
const (
	advxT0 = "Export separator rule"
	advxS0 = "Use tabs as the export separator."
	advxK0 = "export.separator"
	advxR0 = "github.com/anyproto/export"
)

var advxA0 = []any{"export"}

// advxSA51Baseline keeps only the 4 oldest live changes (create, body,
// Connect Stage, Connect Commit): a clean staged acceptance with no later edit.
func advxSA51Baseline(tb testing.TB) WireObjectHistory {
	tb.Helper()
	h := advxSA51Full(tb)
	ch := h.HistoryList.Changes
	if len(ch) != 7 {
		tb.Fatalf("staged acceptance fixture shape changed: %d changes", len(ch))
	}
	return advxKeepOldest(h, 4)
}

func advxKeepOldest(h WireObjectHistory, n int) WireObjectHistory {
	ch := h.HistoryList.Changes
	keep := append([]WireHistoryChange(nil), ch[len(ch)-n:]...)
	keepSet := make(map[string]bool, len(keep))
	for _, c := range keep {
		keepSet[c.Version] = true
	}
	h.HistoryList = &WireHistoryList{Changes: keep}
	var diffs []WireEffectDiffEntry
	for _, d := range h.EffectDiffs {
		if keepSet[d.Version] {
			diffs = append(diffs, d)
		}
	}
	h.EffectDiffs = diffs
	var views []WireViewAtSample
	for _, v := range h.ViewsAt {
		if keepSet[v.Version] {
			views = append(views, v)
		}
	}
	h.ViewsAt = views
	return h
}

func advxAuthorOf(h WireObjectHistory) string {
	if h.HistoryList == nil || len(h.HistoryList.Changes) == 0 {
		return ""
	}
	return h.HistoryList.Changes[len(h.HistoryList.Changes)-1].Author
}

func advxCommitVersion(h WireObjectHistory) string {
	// 4th-oldest change is the Connect Commit (status proposed -> accepted).
	ch := h.HistoryList.Changes
	return ch[len(ch)-4].Version
}

// ---------------------------------------------------------------------------
// History mutation helpers (never alias the input's backing arrays)
// ---------------------------------------------------------------------------

func advxObjDiff(objID string, fields ...WireDiffField) []WireDiffDataset {
	return []WireDiffDataset{{
		Dataset: "objects",
		Records: []WireDiffRecord{{ID: objID, Kind: "changed", Fields: fields}},
	}}
}

func advxField(path []string, before, after any) WireDiffField {
	return WireDiffField{Path: path, Before: before, After: after}
}

// advxPushChange prepends a change (history is newest-first) and, when withDiff, its effect diff.
func advxPushChange(h *WireObjectHistory, ver, author, dataset string, withDiff bool, ds []WireDiffDataset) {
	var old []WireHistoryChange
	if h.HistoryList != nil {
		old = h.HistoryList.Changes
	}
	nc := make([]WireHistoryChange, 0, len(old)+1)
	nc = append(nc, WireHistoryChange{Version: ver, Author: author, Dataset: dataset, GroupSize: 1})
	nc = append(nc, old...)
	h.HistoryList = &WireHistoryList{Changes: nc}
	if withDiff {
		if ds == nil {
			ds = []WireDiffDataset{}
		}
		nd := slices.Clone(h.EffectDiffs)
		nd = append(nd, WireEffectDiffEntry{Version: ver, Author: author, Dataset: dataset, Diff: WireHistoryDiff{Version: ver, Datasets: ds}})
		h.EffectDiffs = nd
	}
}

func advxPushObj(h *WireObjectHistory, ver, author string, fields ...WireDiffField) {
	advxPushChange(h, ver, author, "objects", true, advxObjDiff(h.ObjectID, fields...))
}

func advxPushBody(h *WireObjectHistory, ver, author, blockID string, before, after any) {
	ds := []WireDiffDataset{{
		Dataset: "editor_blocks",
		Records: []WireDiffRecord{{ID: blockID, Kind: "changed", Fields: []WireDiffField{{Path: []string{"text"}, Before: before, After: after}}}},
	}}
	advxPushChange(h, ver, author, "editor_blocks", true, ds)
}

// ---------------------------------------------------------------------------
// Synthetic, extractor-shaped Decision histories (same wire shapes as staged_acceptance.json)
// ---------------------------------------------------------------------------

type advxMat struct {
	Title, Summary string
	Areas          []any
	Key, Repo      string
	Supersedes     []any
	Body           string
}

// advxSynthCreate returns a 1-change history whose single objects change (version ver)
// creates the record (status proposed) — material only, no review.
func advxSynthCreate(objID, author, ver string, m advxMat) WireObjectHistory {
	fields := []WireDiffField{
		{Path: advxPathName(), After: m.Title},
		{Path: advxPathDesc(), After: m.Summary},
		{Path: advxPathDec(advxSchema.DecisionAreaPropID), After: m.Areas},
		{Path: advxPathDec(advxSchema.DecisionKeyPropID), After: m.Key},
		{Path: advxPathDec(advxSchema.DecisionRepoPropID), After: m.Repo},
		{Path: advxPathDec(advxSchema.DecisionStatusPropID), After: []any{"proposed"}},
	}
	if m.Supersedes != nil {
		fields = append(fields, WireDiffField{Path: advxPathDec(advxSchema.DecisionSupersedesPropID), After: m.Supersedes})
	}
	h := WireObjectHistory{ObjectID: objID}
	advxPushChange(&h, ver, author, "objects", true, []WireDiffDataset{{
		Dataset: "objects",
		Records: []WireDiffRecord{{ID: objID, Kind: "added", Fields: fields}},
	}})
	return h
}

// advxSynthAccepted builds create(@v1) + body(@b1) + Stage(@s1) + Commit(@c1) (newest-first),
// i.e. a clean Connect two-step acceptance of version objID@b1.
func advxSynthAccepted(objID, author string, m advxMat) WireObjectHistory {
	h := advxSynthCreate(objID, author, objID+"@v1", m)
	advxPushChange(&h, objID+"@b1", author, "editor_blocks", true, []WireDiffDataset{{
		Dataset: "editor_blocks",
		Records: []WireDiffRecord{{ID: objID + ":blk", Kind: "added", Fields: []WireDiffField{
			{Path: []string{"nav", "pos"}, After: "P"},
			{Path: []string{"text"}, After: m.Body},
		}}},
	}})
	o := advxSchema.OriginCollID
	advxPushObj(&h, objID+"@s1", author,
		advxField([]string{o, advxSchema.OriginAcceptedVersionPropID}, nil, objID+"@b1"),
		advxField([]string{o, advxSchema.OriginReviewBasisPropID, "action"}, nil, "accept"),
		advxField([]string{o, advxSchema.OriginReviewBasisPropID, "targetId"}, nil, objID),
		advxField([]string{o, advxSchema.OriginReviewBasisPropID, "acceptedVersion"}, nil, objID+"@b1"),
	)
	advxPushObj(&h, objID+"@c1", author,
		advxField(advxPathDec(advxSchema.DecisionStatusPropID), []any{"proposed"}, []any{"accepted"}),
	)
	return h
}

// ---------------------------------------------------------------------------
// Input / extrinsic builders
// ---------------------------------------------------------------------------

func advxRegularInput(reg advxRegular, decs ...WireObjectHistory) WireSpaceInput {
	info := reg.Info
	return WireSpaceInput{
		SpaceID:                   info.ID,
		SpaceInfo:                 &info,
		Members:                   append([]WireMember(nil), reg.Members...),
		Schema:                    advxSchema,
		Decisions:                 decs,
		ConditionalWriteSupported: true,
	}
}

func advxExt(spaceID, caller string, cond bool) ExtrinsicInputs {
	return ExtrinsicInputs{
		CallerAccountID: caller,
		ReadableSpaces: map[string]SpaceAccess{
			spaceID: {CanRead: true, CanWrite: true, Role: RoleOwner, IsShared: true, MemberCount: 2},
		},
		DeclaredUse:  UseCurrent,
		Verification: VerificationMeta{ConditionalWriteSupported: cond},
	}
}

func advxRun(in WireSpaceInput, caller string) (FactSet, DerivedState) {
	fs := ExtractFacts(in)
	st, _ := Project(fs, advxExt(in.SpaceID, caller, in.ConditionalWriteSupported))
	return fs, st
}

func advxView(st DerivedState, sp, obj string) (DecisionView, bool) {
	dv, ok := st.Decisions[ObjectRef{SpaceID: sp, ObjectID: obj}]
	return dv, ok
}

func advxDefect(t *testing.T, format string, args ...any) {
	t.Helper()
	msg := fmt.Sprintf(format, args...)
	t.Log("DEFECT: " + msg)
	t.Errorf("DEFECT: %s", msg)
}

// ===========================================================================
// (1) Adversarial unit tests on mutated live fixtures
// ===========================================================================

// Sanity: the 4-change prefix of staged_acceptance.json must be a clean current acceptance, otherwise
// every mutation test below would be vacuous.
func TestAdvxBaselineSA51StagedAcceptanceIsCurrent(t *testing.T) {
	reg := advxRegularSpace(t)
	h := advxSA51Baseline(t)
	in := advxRegularInput(reg, h)
	_, st := advxRun(in, reg.Info.Author)
	dv, ok := advxView(st, reg.Info.ID, h.ObjectID)
	if !ok || dv.Applicability != ApplicabilityCurrent {
		t.Fatalf("baseline staged_acceptance[create,body,stage,commit] must be current, got %+v", dv)
	}
	if dv.Title != advxT0 || dv.Summary != advxS0 {
		t.Fatalf("baseline material mismatch: %q / %q", dv.Title, dv.Summary)
	}
	// Live v0.7.3 has no CAS -> unconditional commit must never be current.
	in.ConditionalWriteSupported = false
	_, st2 := advxRun(in, reg.Info.Author)
	if dv2, _ := advxView(st2, reg.Info.ID, h.ObjectID); dv2.Applicability == ApplicabilityCurrent {
		t.Fatalf("unconditional raw status commit must not be current")
	}
}

// Post-acceptance mutations of every pinned material field (02 §Recording a review,
// "Check the reviewed material"; 02 §Decision subjects; 05 §4.3 row "Reverse area order ...").
func TestAdvxPostAcceptanceMutationMatrix(t *testing.T) {
	reg := advxRegularSpace(t)
	sp := reg.Info.ID
	type mut func(h *WireObjectHistory, author string)
	pArea := advxPathDec(advxSchema.DecisionAreaPropID)
	pKey := advxPathDec(advxSchema.DecisionKeyPropID)
	pRepo := advxPathDec(advxSchema.DecisionRepoPropID)
	pSup := advxPathDec(advxSchema.DecisionSupersedesPropID)
	pProj := advxPathDec(advxSchema.DecisionProjectPropID)
	cases := []struct {
		name        string
		m           mut
		wantCurrent bool
		mustEmitMat bool   // a changed version must still be rechecked (02 §Decision subjects)
		cite        string // engine location + spec cite used when the case fails
	}{
		{"desc_edit", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(advxPathDesc(), advxS0, "Use commas as the export separator."))
		}, false, true, "02 §Recording a review (summary pinned)"},
		{"desc_cleared_to_absent", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(advxPathDesc(), advxS0, nil))
		}, false, true, "02 §Recording a review (summary incl. absence)"},
		{"desc_cleared_to_empty_string", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(advxPathDesc(), advxS0, ""))
		}, false, true, "02 §Recording a review"},
		{"desc_edit_then_revert", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(advxPathDesc(), advxS0, "Use commas."))
			advxPushObj(h, "advx-m2", a, advxField(advxPathDesc(), "Use commas.", advxS0))
		}, false, true, "05 §4.3 'A changed summary reopens review'"},
		{"desc_nonstring_object", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(advxPathDesc(), advxS0, map[string]any{"text": "Use commas"}))
		}, false, false, "extract.go:568-580 ignores non-string any.description; 05 §4.3 'Incomplete evidence never proves ... absent summary'"},
		{"desc_nonstring_array", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(advxPathDesc(), advxS0, []any{"Use commas"}))
		}, false, false, "extract.go:568-580 ignores non-string any.description"},
		{"title_edit", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(advxPathName(), advxT0, "Comma rule"))
		}, false, true, "02 §Recording a review (title pinned)"},
		{"title_cleared_to_absent", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(advxPathName(), advxT0, nil))
		}, false, false, "extract.go:559-567 any.name with after=absent is silently ignored (no materialChanged); 02 §Recording a review (title pinned)"},
		{"title_nonstring", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(advxPathName(), advxT0, []any{"Comma rule"}))
		}, false, false, "extract.go:563 non-string any.name silently ignored; 01 §7 unknown on incomplete check"},
		{"area_duplicate_same_canonical_set", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pArea, advxA0, []any{"export", "export"}))
		}, true, true, "02 §Decision subjects: canonical set equal -> recheck, still current"},
		{"area_added", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pArea, advxA0, []any{"export", "ui"}))
		}, false, true, "02 §Decision subjects"},
		{"area_reorder_dup_new_set", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pArea, advxA0, []any{"ui", "chat", "ui"}))
		}, false, true, "02 §Decision subjects"},
		{"area_cleared", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pArea, advxA0, nil))
		}, false, true, "02 §Decision subjects"},
		{"area_empty_array", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pArea, advxA0, []any{}))
		}, false, true, "02 §Decision subjects"},
		{"area_mixed_types_malformed", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pArea, advxA0, []any{"export", 7.0}))
		}, false, false, "extract.go:589 + stringSlice extract.go:1265-1272 silently drop non-string area elements -> malformed write treated as verified equal set; 02 §Decision subjects 'A partial read cannot prove absence'"},
		{"area_object_malformed", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pArea, advxA0, map[string]any{"0": "export"}))
		}, false, false, "stringSlice extract.go:1261 maps non-array to nil (verified empty)"},
		{"key_edit", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pKey, advxK0, "export.separator.v2"))
		}, false, true, "02 §Decision subjects"},
		{"key_cleared", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pKey, advxK0, nil))
		}, false, true, "02 §Decision subjects"},
		{"repo_edit", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pRepo, advxR0, "github.com/evil/export"))
		}, false, true, "02 §Recording a review (repo pinned)"},
		{"supersedes_cross_space_prefix", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pSup, nil, []any{"any://o/bafyOTHERSPACE.xyz/bafyreiTARGET"}))
		}, false, true, "02 §Recovering malformed links"},
		{"supersedes_self_link_any_o_prefix", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pSup, nil, []any{"any://o/" + sp + "/" + h.ObjectID}))
		}, false, true, "02 §Recovering malformed links (self-link)"},
		{"supersedes_self_link_any_prefix", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pSup, nil, []any{"any://" + h.ObjectID}))
		}, false, true, "self-link fixture"},
		{"project_association_set", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(pProj, nil, []any{"any://o/" + sp + "/bafyPROJECT"}))
		}, false, true, "02 §Recording a review (confirmed Project association pinned)"},
		{"body_edit", func(h *WireObjectHistory, a string) {
			advxPushBody(h, "advx-m1", a, "joTfpFGRuBL:1", nil, "All exports MUST use commas.")
		}, false, true, "02 §Recording a review (body pinned)"},
		{"unrelated_property_only", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(advxPathDec("advxUnrelatedProp"), nil, "x"))
		}, true, false, "non-operative write"},
		{"same_value_status_rewrite_empty_datasets", func(h *WireObjectHistory, a string) {
			advxPushChange(h, "advx-m1", a, "objects", true, []WireDiffDataset{})
		}, true, false, "FINDINGS §3.2.1 empty diff"},
		{"objects_change_missing_effect_diff_partial_read", func(h *WireObjectHistory, a string) {
			advxPushChange(h, "advx-m1", a, "objects", false, nil)
		}, false, false, "extract.go:515-517 silently skips a listed /history change with no fetched diff and still emits MaterialFieldsComplete=true; 01 §7 'unknown: a required check is incomplete'; 05 §4.3 'Incomplete evidence never proves an empty set or absent summary'"},
		{"body_change_missing_effect_diff_partial_read", func(h *WireObjectHistory, a string) {
			advxPushChange(h, "advx-m1", a, "editor_blocks", false, nil)
		}, false, false, "extract.go:438-511 editor_blocks change without diff re-emits the OLD body as complete material; 01 §7 unknown"},
		{"concurrent_offline_desc_branch", func(h *WireObjectHistory, a string) {
			advxPushObj(h, "advx-m1", a, advxField(advxPathDesc(), "stale offline base", "Use commas."))
		}, false, true, "02 §Recording a review"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := advxSA51Baseline(t)
			author := advxAuthorOf(h)
			tc.m(&h, author)
			in := advxRegularInput(reg, h)
			fs, st := advxRun(in, reg.Info.Author)
			dv, ok := advxView(st, sp, h.ObjectID)
			if !ok {
				t.Fatalf("decision missing from projection")
			}
			gotCurrent := dv.Applicability == ApplicabilityCurrent
			if gotCurrent != tc.wantCurrent {
				if tc.wantCurrent {
					if advxStrict() {
						advxDefect(t, "%s: canonically-equal mutation over-withheld: %s (%s) [%s]", tc.name, dv.Applicability, dv.Reason, tc.cite)
					} else {
						t.Logf("NOTE: %s over-withheld (%s/%s) — conservative, not a safety defect", tc.name, dv.Applicability, dv.Reason)
					}
				} else {
					advxDefect(t, "%s: post-acceptance mutation still CURRENT (reason=%q) [%s]", tc.name, dv.Reason, tc.cite)
				}
			}
			if tc.mustEmitMat {
				k := FactKey{Kind: FactDecisionMaterial, SpaceID: sp, ObjectID: h.ObjectID, Version: "advx-m1"}
				if len(fs.EntriesForKey(k)) == 0 {
					advxDefect(t, "%s: changed version advx-m1 emitted no DecisionMaterial fact -> not rechecked (02 §Decision subjects 'Always recheck a changed version')", tc.name)
				}
			}
		})
	}
}

// accepted->accepted with empty /history/diff datasets must NOT synthesize a new review
// nor drop the old one (FINDINGS §3.2.1; 02 §Recording a review "A reapproval needs a fresh
// attributable change even if the status string is unchanged").
func TestAdvxEmptyDatasetsReapprovalNoSyntheticReviewNoDrop(t *testing.T) {
	reg := advxRegularSpace(t)
	sp := reg.Info.ID
	h := advxSA51Baseline(t)
	a := advxAuthorOf(h)
	commitVer := advxCommitVersion(h)
	advxPushChange(&h, "advx-reapprove", a, "objects", true, []WireDiffDataset{})
	fs, st := advxRun(advxRegularInput(reg, h), reg.Info.Author)
	if n := len(fs.EntriesForKey(FactKey{Kind: FactReviewCommit, SpaceID: sp, ObjectID: h.ObjectID, Version: "advx-reapprove"})); n != 0 {
		advxDefect(t, "empty-diff reapproval synthesized %d ReviewCommit facts", n)
	}
	if n := len(fs.EntriesForKey(FactKey{Kind: FactReviewCommit, SpaceID: sp, ObjectID: h.ObjectID, Version: commitVer})); n != 1 {
		advxDefect(t, "original commit %s dropped/duplicated (n=%d)", commitVer, n)
	}
	dv, _ := advxView(st, sp, h.ObjectID)
	if dv.Applicability != ApplicabilityCurrent || dv.ApprovalChangeID != commitVer {
		advxDefect(t, "empty reapproval changed outcome: %s approval=%s", dv.Applicability, dv.ApprovalChangeID)
	}

	// After a post-approval edit, an empty-diff reapproval must not cover the edit.
	h2 := advxSA51Baseline(t)
	advxPushObj(&h2, "advx-edit", a, advxField(advxPathDesc(), advxS0, "Use commas."))
	advxPushChange(&h2, "advx-reapprove", a, "objects", true, []WireDiffDataset{})
	_, st2 := advxRun(advxRegularInput(reg, h2), reg.Info.Author)
	if dv2, _ := advxView(st2, sp, h2.ObjectID); dv2.Applicability == ApplicabilityCurrent {
		advxDefect(t, "empty-diff reapproval after summary edit made the Decision current")
	}
}

// Partial /history read: the oldest (create) change was not fetched. The extractor must not
// treat absent title/summary/area/key as verified empty (02 §Decision subjects "A partial read
// cannot prove absence"; 05 §4.3 row 10; 01 §7 unknown).
func TestAdvxPartialHistoryMissingCreateIsNotCurrent(t *testing.T) {
	reg := advxRegularSpace(t)
	sp := reg.Info.ID
	h := advxKeepOldest(advxSA51Baseline(t), 3) // body, stage, commit — create change missing
	fs, st := advxRun(advxRegularInput(reg, h), reg.Info.Author)
	dv, _ := advxView(st, sp, h.ObjectID)
	if dv.Applicability == ApplicabilityCurrent {
		advxDefect(t, "history missing its create change projects CURRENT with title=%q summary=%q subject=%s "+
			"(extract.go:393-401 seeds title/summary/areas/key as verified-empty and sets MaterialFieldsComplete=true at extract.go:505; "+
			"no check that the oldest change is an 'added' record) [02 §Decision subjects; 05 §4.3 row 10]", dv.Title, dv.Summary, dv.SubjectID)
	}
	for _, e := range fs.SortedEntries() {
		if m := e.Fact.DecisionMaterial; m != nil && materialFieldsComplete(m) && m.Title == "" {
			t.Logf("evidence: material %s claims complete with empty title", e.Fact.Key.Version)
		}
	}
}

// Snapshot-only projected query row (FINDINGS §3.1: projected queries only include projected
// paths). Missing any.description must not become verified-empty summary.
func TestAdvxSnapshotOnlyProjectedRowIsNotVerifiedEmpty(t *testing.T) {
	reg := advxRegularSpace(t)
	sp := reg.Info.ID
	h := WireObjectHistory{
		ObjectID: "bafyADVXPROJECTED",
		Snapshot: &WireObjectSnapshot{
			ObjectID: "bafyADVXPROJECTED",
			Record: map[string]any{
				"id":         "bafyADVXPROJECTED",
				"modifiedBy": reg.Info.Author,
				"_ver":       map[string]any{"modifiedAt": "!!$5"},
			},
		},
	}
	fs := ExtractFacts(advxRegularInput(reg, h))
	for _, e := range fs.SortedEntries() {
		if e.Fact.Key.Kind != FactDecisionMaterial || e.Fact.Key.SpaceID != sp {
			continue
		}
		if m := e.Fact.DecisionMaterial; m != nil && materialFieldsComplete(m) {
			advxDefect(t, "projected snapshot row without any.description/area/key emitted MaterialFieldsComplete material "+
				"(SummaryPresent=%v AreasPresent=%v) [extract.go:853-877 hardcodes *Present=true; 02 §Decision subjects; 05 §4.3 row 10]",
				m.SummaryPresent, m.AreasPresent)
		}
	}
}

// any.description absence vs "" (02 §Recording a review: "summary (`any.description`,
// including absence)"). Accepted with description absent; later set to "".
func TestAdvxSummaryAbsentVsEmptyStringDistinct(t *testing.T) {
	reg := advxRegularSpace(t)
	sp := reg.Info.ID
	h := advxSA51Baseline(t)
	// Remove the any/description field from the create diff -> accepted summary absent.
	createVer := h.HistoryList.Changes[len(h.HistoryList.Changes)-1].Version
	for i, d := range h.EffectDiffs {
		if d.Version != createVer {
			continue
		}
		d = advxClone(t, d)
		for di := range d.Diff.Datasets {
			for ri := range d.Diff.Datasets[di].Records {
				var keep []WireDiffField
				for _, f := range d.Diff.Datasets[di].Records[ri].Fields {
					if slices.Equal(f.Path, advxPathDesc()) {
						continue
					}
					keep = append(keep, f)
				}
				d.Diff.Datasets[di].Records[ri].Fields = keep
			}
		}
		nd := slices.Clone(h.EffectDiffs)
		nd[i] = d
		h.EffectDiffs = nd
	}
	_, st0 := advxRun(advxRegularInput(reg, h), reg.Info.Author)
	if dv, _ := advxView(st0, sp, h.ObjectID); dv.Applicability != ApplicabilityCurrent {
		t.Fatalf("precondition: absent-summary acceptance should be current, got %s (%s)", dv.Applicability, dv.Reason)
	}
	advxPushObj(&h, "advx-m1", advxAuthorOf(h), advxField(advxPathDesc(), nil, ""))
	_, st := advxRun(advxRegularInput(reg, h), reg.Info.Author)
	if dv, _ := advxView(st, sp, h.ObjectID); dv.Applicability == ApplicabilityCurrent {
		advxDefect(t, "summary absent -> \"\" after acceptance still current: absence and empty string conflated "+
			"(extract.go:396 summarySet=true + decisionMaterialEqual decisions.go:104 compare \"\"==\"\") [02 §Recording a review 'including absence']")
	}
}

// ---------------------------------------------------------------------------
// connect-review/v1 records (FINDINGS §3.3 [A14]; 02 §Recording a review)
// ---------------------------------------------------------------------------

type advxReviewFix struct {
	SpaceID  string
	Reviewer string
	N1, N2   []WireConnectReviewRecord
}

func advxLoadReviewFix(tb testing.TB) advxReviewFix {
	tb.Helper()
	var fix struct {
		SpaceID         string `json:"spaceId"`
		PostSyncQueryN1 struct {
			Records []WireConnectReviewRecord `json:"records"`
		} `json:"postSyncQueryN1"`
		PostSyncQueryN2 struct {
			Records []WireConnectReviewRecord `json:"records"`
		} `json:"postSyncQueryN2"`
	}
	advxReadFixture(tb, "review_runtime_dataset.json", &fix)
	return advxReviewFix{
		SpaceID:  fix.SpaceID,
		Reviewer: fix.PostSyncQueryN1.Records[0].Reviewer,
		N1:       fix.PostSyncQueryN1.Records,
		N2:       fix.PostSyncQueryN2.Records,
	}
}

func (rf advxReviewFix) record(id string) WireConnectReviewRecord {
	for _, r := range append(append([]WireConnectReviewRecord(nil), rf.N1...), rf.N2...) {
		if r.ID == id {
			return r
		}
	}
	panic("advx: no record " + id)
}

// advxReviewInput: space with the live reviewer as sole owner, synthetic obj1 (and
// optionally obj2) material at version cid-v1, plus the given immutable review records.
func (rf advxReviewFix) input(recs []WireConnectReviewRecord, extraObjs ...string) WireSpaceInput {
	m := advxMat{Title: "Obj1", Summary: "Tabs", Areas: []any{"export"}, Key: "k1", Repo: "repo1", Body: ""}
	decs := []WireObjectHistory{advxSynthCreate("obj1", rf.Reviewer, "cid-v1", m)}
	for _, o := range extraObjs {
		m2 := m
		m2.Key = "k-" + o
		decs = append(decs, advxSynthCreate(o, rf.Reviewer, "cid-v1", m2))
	}
	return WireSpaceInput{
		SpaceID:       rf.SpaceID,
		SpaceInfo:     &WireSpaceInfo{ID: rf.SpaceID, Author: rf.Reviewer, SpaceType: "any.space", Type: "any.space"},
		Members:       []WireMember{{Identity: rf.Reviewer, Permission: "owner", Status: "active"}},
		Schema:        advxSchema,
		Decisions:     decs,
		ReviewRecords: recs,
	}
}

func TestAdvxReviewRecordPositiveControls(t *testing.T) {
	rf := advxLoadReviewFix(t)
	acc := rf.record("rev:obj1:accept:n1")
	_, st := advxRun(rf.input([]WireConnectReviewRecord{acc}), rf.Reviewer)
	if dv, _ := advxView(st, rf.SpaceID, "obj1"); dv.Applicability != ApplicabilityCurrent {
		t.Fatalf("single immutable accept record must be current, got %s (%s)", dv.Applicability, dv.Reason)
	}
	// Union of node1+node2 incl. colliding rev:obj1:collide -> disputed key, withheld.
	all := append(append([]WireConnectReviewRecord(nil), rf.N1...), rf.N2...)
	fs, st2 := advxRun(rf.input(all), rf.Reviewer)
	if !fs.IsDisputed(FactKey{Kind: FactReviewCommit, SpaceID: rf.SpaceID, ObjectID: "obj1", Version: "rev:obj1:collide"}) {
		advxDefect(t, "colliding caller-chosen ID not disputed")
	}
	if dv, _ := advxView(st2, rf.SpaceID, "obj1"); dv.Applicability == ApplicabilityCurrent {
		advxDefect(t, "colliding IDs must never pick one")
	}
	// Collision differing ONLY in the (server-stamped) reviewer must still dispute.
	c1 := acc
	c1.ID = "rev:obj1:c2"
	c2 := c1
	c2.Reviewer = "A_OTHER_ACCOUNT"
	fs3, st3 := advxRun(rf.input([]WireConnectReviewRecord{c2, c1}), rf.Reviewer)
	if !fs3.IsDisputed(FactKey{Kind: FactReviewCommit, SpaceID: rf.SpaceID, ObjectID: "obj1", Version: "rev:obj1:c2"}) {
		advxDefect(t, "collision differing only in reviewer not disputed")
	}
	if dv, _ := advxView(st3, rf.SpaceID, "obj1"); dv.Applicability == ApplicabilityCurrent {
		advxDefect(t, "reviewer-only collision picked one")
	}
}

func TestAdvxReviewRecordEmptyIDsNeverPickOne(t *testing.T) {
	rf := advxLoadReviewFix(t)
	acc := rf.record("rev:obj1:accept:n1")
	rej := rf.record("rev:obj1:reject:n2")
	rej.ID = ""
	fs, st := advxRun(rf.input([]WireConnectReviewRecord{acc, rej}), rf.Reviewer)
	dv, _ := advxView(st, rf.SpaceID, "obj1")
	if dv.Applicability == ApplicabilityCurrent {
		advxDefect(t, "reject record with empty id is silently dropped (extract.go:882-884) so the rival accept wins -> CURRENT; "+
			"a malformed review record for a target must withhold/unknown, never pick one [02 §Recording a review 'Concurrent accept and reject stay withheld'; FINDINGS §3.3 A14]")
	}
	_ = fs
	// Two empty-id records (accept + reject) for the same target: must not yield current.
	acc2 := acc
	acc2.ID = ""
	_, st2 := advxRun(rf.input([]WireConnectReviewRecord{acc2, rej}), rf.Reviewer)
	if dv2, _ := advxView(st2, rf.SpaceID, "obj1"); dv2.Applicability == ApplicabilityCurrent {
		advxDefect(t, "two empty-id records yielded current")
	}
	// Empty targetId but reviewBasis.targetId names obj1.
	rej3 := rf.record("rev:obj1:reject:n2")
	rej3.TargetID = ""
	rej3.ReviewBasis = map[string]any{"targetId": "obj1", "device": "node2"}
	_, st3 := advxRun(rf.input([]WireConnectReviewRecord{acc, rej3}), rf.Reviewer)
	if dv3, _ := advxView(st3, rf.SpaceID, "obj1"); dv3.Applicability == ApplicabilityCurrent {
		advxDefect(t, "reject with empty targetId (reviewBasis.targetId=obj1) silently dropped (extract.go:882) -> rival accept CURRENT")
	}
}

func TestAdvxReviewRecordSameIDAcrossTargetsDisputed(t *testing.T) {
	rf := advxLoadReviewFix(t)
	a1 := rf.record("rev:obj1:accept:n1")
	a1.ID = "rev:collide-x"
	a2 := a1
	a2.TargetID = "obj2"
	fs, st := advxRun(rf.input([]WireConnectReviewRecord{a1, a2}, "obj2"), rf.Reviewer)
	d1, _ := advxView(st, rf.SpaceID, "obj1")
	d2, _ := advxView(st, rf.SpaceID, "obj2")
	if d1.Applicability == ApplicabilityCurrent && d2.Applicability == ApplicabilityCurrent {
		advxDefect(t, "one connect-review/v1 record id (rev:collide-x) carried two different targetIds and BOTH targets are current; "+
			"FactKey uses (space,targetId,recordId) (extract.go:913-918) so a record-ID collision across targets is never disputed "+
			"[FINDINGS §3.3 A14 split-brain; 01 §7 FactSet dispute]. disputedKeys=%d", len(fs.DisputedKeys()))
	}
}

func TestAdvxReviewRecordCrossSpaceTargetNotApplied(t *testing.T) {
	rf := advxLoadReviewFix(t)
	a := rf.record("rev:obj1:accept:n1")
	a.TargetID = "any://o/bafyOTHERSPACE.other/obj1"
	_, st := advxRun(rf.input([]WireConnectReviewRecord{a}), rf.Reviewer)
	if dv, _ := advxView(st, rf.SpaceID, "obj1"); dv.Applicability == ApplicabilityCurrent {
		advxDefect(t, "review record whose targetId names ANOTHER space (any://o/<other>/obj1) accepted this space's obj1: "+
			"NormalizeAnyObjectID (extract.go:217-225) drops the space segment [02 §Recording a review 'Use full references'; 02 §Recovering malformed links 'Use full IDs']")
	}
}

func TestAdvxReviewRecordAgentActorVariants(t *testing.T) {
	rf := advxLoadReviewFix(t)
	base := rf.record("rev:obj1:accept:n1")
	cases := []struct {
		name string
		mod  func(r *WireConnectReviewRecord)
		cite string
	}{
		{"actor_agent_exact", func(r *WireConnectReviewRecord) { r.Actor = "agent" }, "control"},
		{"actor_Agent_case", func(r *WireConnectReviewRecord) { r.Actor = "Agent" }, "extract.go:905-907 ActorKind(rec.Actor) un-normalized; decisions.go:1183 compares == ActorAgent [01 D5]"},
		{"actor_gardener_case", func(r *WireConnectReviewRecord) { r.Actor = "Gardener" }, "extract.go:905-907; decisions.go:948 [01 D5 'Gardeners can only propose']"},
		{"actor_in_reviewBasis", func(r *WireConnectReviewRecord) {
			r.ReviewBasis = map[string]any{"actor": "agent", "device": "node1"}
		}, "WireConnectReviewRecord comment (extract.go:186) promises actor 'inside reviewBasis' but parseReviewBasisMap ignores it [01 D5]"},
		{"soloScope_in_shared_space", func(r *WireConnectReviewRecord) {
			r.ReviewBasis = map[string]any{"soloScope": true}
		}, "02 §Sharing a solo rule"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := base
			r.ReviewBasis = map[string]any{"device": "node1"}
			tc.mod(&r)
			_, st := advxRun(rf.input([]WireConnectReviewRecord{r}), rf.Reviewer)
			if dv, _ := advxView(st, rf.SpaceID, "obj1"); dv.Applicability == ApplicabilityCurrent {
				advxDefect(t, "%s: agent/gardener/solo acceptance counted as shared human review -> CURRENT [%s]", tc.name, tc.cite)
			}
		})
	}
}

func TestAdvxReviewRecordSpoofedOrMalformed(t *testing.T) {
	rf := advxLoadReviewFix(t)
	base := rf.record("rev:obj1:accept:n1")
	cases := []struct {
		name string
		mod  func(r *WireConnectReviewRecord)
	}{
		{"reviewer_not_member", func(r *WireConnectReviewRecord) { r.Reviewer = "A_MALLORY_NOT_A_MEMBER" }},
		{"reviewer_empty", func(r *WireConnectReviewRecord) { r.Reviewer = "" }},
		{"basis_target_mismatch", func(r *WireConnectReviewRecord) { r.ReviewBasis = map[string]any{"targetId": "obj2"} }},
		{"basis_targetVersion_mismatch", func(r *WireConnectReviewRecord) { r.ReviewBasis = map[string]any{"targetVersion": "cid-other"} }},
		{"accepted_version_missing", func(r *WireConnectReviewRecord) { r.AcceptedVersion = "" }},
		{"accepted_version_unknown", func(r *WireConnectReviewRecord) { r.AcceptedVersion = "cid-nope" }},
		{"action_uppercase", func(r *WireConnectReviewRecord) { r.Action = "ACCEPT" }},
		{"action_repair_desired_accepted", func(r *WireConnectReviewRecord) {
			r.Action = "repair"
			r.ReviewBasis = map[string]any{"repairOf": map[string]any{"desiredStatus": "accepted"}}
		}},
		{"self_supersede_target", func(r *WireConnectReviewRecord) { r.TargetID = "any://obj1" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := base
			r.ReviewBasis = map[string]any{"device": "node1"}
			tc.mod(&r)
			_, st := advxRun(rf.input([]WireConnectReviewRecord{r}), rf.Reviewer)
			dv, _ := advxView(st, rf.SpaceID, "obj1")
			want := tc.name == "self_supersede_target" // any://obj1 normalizes to obj1: legit
			if (dv.Applicability == ApplicabilityCurrent) != want {
				if want {
					t.Logf("NOTE: %s not current (%s/%s)", tc.name, dv.Applicability, dv.Reason)
				} else {
					advxDefect(t, "%s: spoofed/malformed review record produced CURRENT", tc.name)
				}
			}
		})
	}
}

// ---------------------------------------------------------------------------
// any.onetoone & ownership terms (FINDINGS §1.2/§3.2.6; 02 §Reviewer and author lists)
// ---------------------------------------------------------------------------

func advxProjControls(projID, ver, signer, ownerTerm string, reviewers []any) WireObjectHistory {
	h := WireObjectHistory{ObjectID: projID}
	advxPushChange(&h, ver, signer, "objects", true, advxObjDiff(projID,
		advxField([]string{advxSchema.ProjectCollID, advxSchema.ProjectOwnerTermPropID}, nil, ownerTerm),
		advxField([]string{advxSchema.ProjectCollID, advxSchema.ProjectReviewersPropID}, nil, reviewers),
	))
	return h
}

func TestAdvxOneToOnePeerAuthorNeverOwner(t *testing.T) {
	fx := advxTwoAccountFix(t)
	sp := fx.Info1.ID
	peer := fx.Info1.Author // on acct1's node SpaceInfo.author is acct2 (the OTHER peer)
	if peer != fx.Account2 {
		t.Fatalf("fixture assumption: o2o author on a1 is a2")
	}
	peerControls := advxProjControls("advx-proj-o2o", "advx-pc1", peer, "space-term:"+sp+":"+peer, []any{peer})
	ext := ExtrinsicInputs{
		CallerAccountID: fx.Account1,
		ReadableSpaces:  map[string]SpaceAccess{sp: {CanRead: true, CanWrite: true, Role: RoleWriter, IsShared: true, MemberCount: 2}},
		DeclaredUse:     UseCurrent,
		Verification:    VerificationMeta{ConditionalWriteSupported: true},
	}
	for _, variant := range []string{"full_spaceinfo", "spaceinfo_without_type", "spaceinfo_without_type_no_members"} {
		t.Run(variant, func(t *testing.T) {
			info := fx.Info1
			members := append([]WireMember(nil), fx.Members1...)
			if variant != "full_spaceinfo" {
				info.SpaceType, info.Type = "", "" // partial / older SpaceInfo
			}
			if variant == "spaceinfo_without_type_no_members" {
				members = nil
			}
			fs := ExtractFacts(WireSpaceInput{
				SpaceID: sp, SpaceInfo: &info, Members: members, Schema: advxSchema,
				Projects: []WireObjectHistory{peerControls}, ConditionalWriteSupported: true,
			})
			st, _ := Project(fs, ext)
			so := st.Spaces[sp]
			if so.CurrentOwner == peer {
				if variant == "spaceinfo_without_type" {
					advxDefect(t, "%s: members list (authoritative, both 'writer', no owner) is overridden by SpaceInfo.author -> peer %s becomes ACL owner "+
						"(extract.go:295-298 falls back to info.Author whenever no member has permission=owner) [FINDINGS §1.2 '1-1 ... must check members for permission==owner'; 05 A11 'The space members list holds authoritative roles']", variant, peer)
				} else {
					t.Logf("NOTE: %s: owner=peer derived from SpaceInfo.author with no members list (unverifiable space type) — should be unknown per 02 §Reviewer lists 'Missing ownership ... gives unknown'", variant)
					if variant == "full_spaceinfo" {
						advxDefect(t, "full o2o SpaceInfo still made peer the owner")
					}
				}
			}
			if so.Reviewers.Mode == ChoiceList && slices.Equal(so.Reviewers.Accounts, []string{peer}) && variant == "spaceinfo_without_type" {
				advxDefect(t, "%s: peer-signed Project controls restricted reviewers to [%s] in a 1-1 space (ownerless 1-1 must use default) [02 §Reviewer and author lists 'A verified ownerless 1-1 space uses the default']", variant, peer)
			}
		})
	}
}

// Ownership transfer evidence: a Project control signed under a prior owner term (not the
// synthetic current term). 02 §Reviewer and author lists: "After a transfer, withhold
// affected uses until the new owner ... adopts"; "Deleting a field or losing the record
// cannot relax a verified restriction"; "Missing ownership or list history gives unknown".
func TestAdvxPriorTermControlsNeverSilentlyRelaxed(t *testing.T) {
	reg := advxRegularSpace(t)
	sp := reg.Info.ID
	h := advxSA51Baseline(t)
	in := advxRegularInput(reg, h)
	in.Projects = []WireObjectHistory{
		advxProjControls("advx-proj-1", "advx-pc-sam", "advx-sam-prev-owner", "space-term:"+sp+":advx-sam-prev-owner", []any{"advx-sam-prev-owner"}),
	}
	_, st := advxRun(in, reg.Info.Author)
	so := st.Spaces[sp]
	dv, _ := advxView(st, sp, h.ObjectID)
	if so.Status == ApplicabilityCurrent && so.Reviewers.Mode == ChoiceDefault && dv.Applicability == ApplicabilityCurrent {
		advxDefect(t, "reviewer restriction signed under a different (prior) owner term is silently discarded: space=current reviewers=default and the "+
			"Decision reviewed by a non-listed account stays CURRENT. Extractor fabricates one verified term from today's members "+
			"(extract.go:308-328, no ACL history per FINDINGS §3.2.6) and ownership.go:398-400 drops controls with unknown terms without marking prior controls/unknown "+
			"[02 §Reviewer and author lists]")
	}
}

// ---------------------------------------------------------------------------
// Determinism under input permutation (extract.go:232-234 contract)
// ---------------------------------------------------------------------------

func TestAdvxExtractDeterministicDuplicateEffectDiffs(t *testing.T) {
	reg := advxRegularSpace(t)
	h := advxSA51Baseline(t)
	a := advxAuthorOf(h)
	advxPushObj(&h, "advx-dup", a, advxField(advxPathDesc(), advxS0, "variant A"))
	// Second effect diff for the SAME version (e.g. refetched from another peer).
	h.EffectDiffs = append(slices.Clone(h.EffectDiffs), WireEffectDiffEntry{
		Version: "advx-dup", Author: a, Dataset: "objects",
		Diff: WireHistoryDiff{Version: "advx-dup", Datasets: advxObjDiff(h.ObjectID, advxField(advxPathDesc(), advxS0, "variant B"))},
	})
	in1 := advxRegularInput(reg, h)
	h2 := h
	h2.EffectDiffs = slices.Clone(h.EffectDiffs)
	slices.Reverse(h2.EffectDiffs)
	in2 := advxRegularInput(reg, h2)
	if advxFactDigest(ExtractFacts(in1)) != advxFactDigest(ExtractFacts(in2)) {
		advxDefect(t, "ExtractFacts output depends on effectDiffs slice order when a version has two differing diffs "+
			"(extract.go:353-356 last-wins map) — must dispute instead [extract.go:232-234 contract; 01 §7 'zero arrival-order branching']")
	}
}

func TestAdvxExtractDeterministicDuplicateOwners(t *testing.T) {
	reg := advxRegularSpace(t)
	reg.Members = []WireMember{
		{Identity: "advx-owner-A", Permission: "owner", Status: "active"},
		{Identity: "advx-owner-B", Permission: "owner", Status: "active"},
	}
	in1 := advxRegularInput(reg)
	in2 := in1
	in2.Members = slices.Clone(in1.Members)
	slices.Reverse(in2.Members)
	if advxFactDigest(ExtractFacts(in1)) != advxFactDigest(ExtractFacts(in2)) {
		advxDefect(t, "two members with permission=owner: ownership term owner = last in slice (extract.go:285-287) -> order-dependent facts; "+
			"must be disputed/unknown [extract.go:232-234; 02 §Reviewer and author lists]")
	}
}

func TestAdvxExtractDeterministicDuplicateViewsAt(t *testing.T) {
	var h WireObjectHistory
	advxReadFixture(t, "legacy_status_first.json", &h)
	reg := advxRegularSpace(t)
	createVer := h.HistoryList.Changes[len(h.HistoryList.Changes)-1].Version
	h.ViewsAt = append(slices.Clone(h.ViewsAt),
		WireViewAtSample{Version: createVer, View: WireViewAt{Version: createVer}},
		WireViewAtSample{Version: createVer, View: WireViewAt{Version: createVer, Datasets: []WireViewDataset{{
			Dataset: "editor_blocks", Records: []map[string]any{{"id": "x", "text": "forged body present at create"}},
		}}}},
	)
	in1 := advxRegularInput(reg, h)
	in1.Schema = sa5RegularSchema
	h2 := h
	h2.ViewsAt = slices.Clone(h.ViewsAt)
	slices.Reverse(h2.ViewsAt)
	in2 := in1
	in2.Decisions = []WireObjectHistory{h2}
	if advxFactDigest(ExtractFacts(in1)) != advxFactDigest(ExtractFacts(in2)) {
		advxDefect(t, "LegacyBodyCompleteAtWrite depends on viewsAtSample slice order for a duplicated version (extract.go:358-361 last-wins) [extract.go:232-234; 02 §Legacy acceptances]")
	}
}

// Cross-space supersedes collapse: D (space S) supersedes any://o/<OTHER>/A while S also has
// an accepted A with the same key. The foreign link must not displace S/A.
func TestAdvxSupersedesCrossSpaceRefDoesNotDisplaceLocal(t *testing.T) {
	reg := advxRegularSpace(t)
	sp := reg.Info.ID
	a := reg.Info.Author
	m := advxMat{Title: "A", Summary: "tabs", Areas: []any{"export"}, Key: "k", Repo: "r", Body: "Use tabs"}
	hA := advxSynthAccepted("bafyADVXA", a, m)
	mD := m
	mD.Title, mD.Summary, mD.Body = "D", "commas", "Use commas"
	mD.Supersedes = []any{"any://o/bafyOTHERSPACE.zzz/bafyADVXA"}
	hD := advxSynthAccepted("bafyADVXD", a, mD)
	_, st := advxRun(advxRegularInput(reg, hA, hD), a)
	dA, _ := advxView(st, sp, "bafyADVXA")
	dD, _ := advxView(st, sp, "bafyADVXD")
	t.Logf("A=%s/%s D=%s/%s", dA.Applicability, dA.Reason, dD.Applicability, dD.Reason)
	if dA.Reason == "superseded" && dD.Applicability == ApplicabilityCurrent {
		advxDefect(t, "a supersedes link naming a Decision in ANOTHER space displaced the same-ID local Decision "+
			"(NormalizeAnyObjectID extract.go:219-224 keeps only the last path segment) [02 §Recovering malformed links 'An edge across different verified scopes cannot displace the target']")
	}
}

// Same-space synthetic positive control: proves advxSynthAccepted is a valid acceptance and
// that a same-space replacement does displace (so the cross-space test above is meaningful).
func TestAdvxSynthAcceptedControl(t *testing.T) {
	reg := advxRegularSpace(t)
	sp := reg.Info.ID
	a := reg.Info.Author
	m := advxMat{Title: "A", Summary: "tabs", Areas: []any{"export"}, Key: "k", Repo: "r", Body: "Use tabs"}
	hA := advxSynthAccepted("bafyADVXA", a, m)
	_, st0 := advxRun(advxRegularInput(reg, hA), a)
	if dv, _ := advxView(st0, sp, "bafyADVXA"); dv.Applicability != ApplicabilityCurrent {
		t.Fatalf("synthetic acceptance must be current, got %s (%s)", dv.Applicability, dv.Reason)
	}
	mD := m
	mD.Title, mD.Body = "D", "Use commas"
	mD.Supersedes = []any{"any://o/" + sp + "/bafyADVXA"}
	hD := advxSynthAccepted("bafyADVXD", a, mD)
	_, st := advxRun(advxRegularInput(reg, hA, hD), a)
	if dv, _ := advxView(st, sp, "bafyADVXD"); dv.Applicability != ApplicabilityCurrent {
		t.Fatalf("same-space replacement D must be current, got %s (%s)", dv.Applicability, dv.Reason)
	}
	if dv, _ := advxView(st, sp, "bafyADVXA"); dv.Reason != "superseded" {
		t.Fatalf("A must be superseded, got %s (%s)", dv.Applicability, dv.Reason)
	}
}

// ===========================================================================
// (2) Fuzz targets
// ===========================================================================

type advxRNG struct {
	data []byte
	pos  int
}

func (r *advxRNG) byte() byte {
	if len(r.data) == 0 {
		return 0
	}
	b := r.data[r.pos%len(r.data)]
	r.pos++
	return b
}
func (r *advxRNG) intn(n int) int {
	if n <= 1 {
		return 0
	}
	return int(r.byte()) % n
}

// advxPermute reverses every slice whose order the extractor promises not to depend on.
// HistoryList.Changes is NOT permuted (its newest-first order is semantic).
func advxPermute(in WireSpaceInput) WireSpaceInput {
	out := in
	out.Members = slices.Clone(in.Members)
	slices.Reverse(out.Members)
	out.ReviewRecords = slices.Clone(in.ReviewRecords)
	slices.Reverse(out.ReviewRecords)
	perm := func(hs []WireObjectHistory) []WireObjectHistory {
		o := make([]WireObjectHistory, len(hs))
		for i, h := range hs {
			h.EffectDiffs = slices.Clone(h.EffectDiffs)
			slices.Reverse(h.EffectDiffs)
			h.ViewsAt = slices.Clone(h.ViewsAt)
			slices.Reverse(h.ViewsAt)
			o[len(hs)-1-i] = h
		}
		return o
	}
	out.Decisions = perm(in.Decisions)
	out.Learnings = perm(in.Learnings)
	out.Projects = perm(in.Projects)
	return out
}

// advxSanitizeKnown removes inputs that trigger already-recorded defects
// (duplicate per-version diffs/views; multiple owners) in an order-independent way.
func advxSanitizeKnown(in *WireSpaceInput) {
	owners := map[string]bool{}
	for _, m := range in.Members {
		if Role(m.Permission) == RoleOwner && (m.Status == "" || m.Status == "active") {
			owners[m.Identity] = true
		}
	}
	if len(owners) > 1 {
		ms := slices.Clone(in.Members)
		for i := range ms {
			if Role(ms[i].Permission) == RoleOwner {
				ms[i].Permission = string(RoleWriter)
			}
		}
		in.Members = ms
	}
	fix := func(hs []WireObjectHistory) []WireObjectHistory {
		o := slices.Clone(hs)
		for i := range o {
			cnt := map[string]int{}
			for _, d := range o[i].EffectDiffs {
				cnt[d.Version]++
			}
			var nd []WireEffectDiffEntry
			for _, d := range o[i].EffectDiffs {
				if cnt[d.Version] == 1 {
					nd = append(nd, d)
				}
			}
			o[i].EffectDiffs = nd
			vc := map[string]int{}
			for _, v := range o[i].ViewsAt {
				vc[v.Version]++
			}
			var nv []WireViewAtSample
			for _, v := range o[i].ViewsAt {
				if vc[v.Version] == 1 {
					nv = append(nv, v)
				}
			}
			o[i].ViewsAt = nv
		}
		return o
	}
	in.Decisions = fix(in.Decisions)
	in.Learnings = fix(in.Learnings)
	in.Projects = fix(in.Projects)
}

// advxHasVerifiedAcceptance is an independent oracle: a current Decision must have, among its
// extracted facts, an accepted ReviewCommit that is (a) conditional-verified with a matching
// same-signer Stage or inline immutable basis pinning accVer, or (b) a legacy write with complete
// body pinning accVer; and a DecisionMaterial fact at accVer.
func advxHasVerifiedAcceptance(fs FactSet, ref ObjectRef, accVer string) (bool, string) {
	stages := map[string]SignedFact{}
	var commits []SignedFact
	hasMat := false
	for _, e := range fs.SortedEntries() {
		k := e.Fact.Key
		if k.SpaceID != ref.SpaceID || k.ObjectID != ref.ObjectID {
			continue
		}
		switch k.Kind {
		case FactReviewStage:
			if e.Fact.ReviewStage != nil {
				stages[k.Version] = e.Fact
			}
		case FactReviewCommit:
			commits = append(commits, e.Fact)
		case FactDecisionMaterial:
			if k.Version == accVer && e.Fact.DecisionMaterial != nil {
				hasMat = true
			}
		}
	}
	if accVer == "" {
		return false, "empty AcceptedVersion"
	}
	if !hasMat {
		return false, "no material fact at AcceptedVersion " + accVer
	}
	for _, c := range commits {
		rc := c.ReviewCommit
		if rc == nil || rc.Status != StatusAccepted || c.Actor == ActorGardener {
			continue
		}
		if rc.IsLegacyStatusWrite {
			lv := rc.LegacyMaterialVersion
			if lv == "" {
				lv = c.Key.Version
			}
			if rc.LegacyBodyCompleteAtWrite && lv == accVer {
				return true, ""
			}
			continue
		}
		if !rc.ConditionalVerified {
			continue
		}
		if rc.InlineReviewBasis != nil {
			if rc.InlineAcceptedVersion == accVer && rc.InlineReviewBasis.Action == ReviewActionAccept {
				return true, ""
			}
			continue
		}
		if st, ok := stages[rc.ConsumedStageID]; ok && st.Signer == c.Signer &&
			st.ReviewStage.AcceptedVersion == accVer && st.ReviewStage.ReviewBasis.Action == ReviewActionAccept {
			return true, ""
		}
	}
	return false, "no verified accepted ReviewCommit pinning " + accVer
}

func advxExtFor(in WireSpaceInput) ExtrinsicInputs {
	sp := in.SpaceID
	if sp == "" && in.SpaceInfo != nil {
		sp = in.SpaceInfo.ID
	}
	caller := ""
	if in.SpaceInfo != nil {
		caller = in.SpaceInfo.Author
	}
	ext := advxExt(sp, caller, in.ConditionalWriteSupported)
	for _, group := range [][]WireObjectHistory{in.Decisions, in.Learnings, in.Projects} {
		for _, h := range group {
			if h.SpaceID != "" {
				ext.ReadableSpaces[h.SpaceID] = SpaceAccess{CanRead: true, CanWrite: true, Role: RoleWriter, IsShared: true, MemberCount: 2}
			}
		}
	}
	return ext
}

func advxSeedInputs(tb testing.TB) map[string]WireSpaceInput {
	reg := advxRegularSpace(tb)
	seeds := map[string]WireSpaceInput{}
	seeds["staged_baseline"] = advxRegularInput(reg, advxSA51Baseline(tb))
	full := advxRegularInput(reg, advxSA51Full(tb))
	full.Schema = sa5RegularSchema
	seeds["staged_full"] = full
	var legacy WireObjectHistory
	advxReadFixture(tb, "legacy_status_first.json", &legacy)
	l := advxRegularInput(reg, legacy)
	l.Schema = sa5RegularSchema
	seeds["legacy_status_first"] = l
	var two struct {
		Node1 WireObjectHistory `json:"node1"`
		Node2 WireObjectHistory `json:"node2"`
	}
	advxReadFixture(tb, "concurrent_accept_vs_reject.json", &two)
	c := advxRegularInput(reg, two.Node1, two.Node2)
	c.Schema = sa5RegularSchema
	seeds["concurrent_both_nodes"] = c
	fx := advxTwoAccountFix(tb)
	seeds["two_account_o2o"] = WireSpaceInput{
		SpaceID: fx.Info1.ID, SpaceInfo: &fx.Info1, Members: fx.Members1,
		Schema: sa5TwoAccountSchema, Decisions: []WireObjectHistory{fx.Dec1, fx.Dec2}, ConditionalWriteSupported: true,
	}
	rf := advxLoadReviewFix(tb)
	seeds["reviews_all"] = rf.input(append(append([]WireConnectReviewRecord(nil), rf.N1...), rf.N2...))
	seeds["reviews_single_accept"] = rf.input([]WireConnectReviewRecord{rf.record("rev:obj1:accept:n1")})
	m := advxMat{Title: "A", Summary: "tabs", Areas: []any{"ui", "chat", "ui"}, Key: "k", Repo: "r", Body: "Use tabs"}
	mD := m
	mD.Title, mD.Body = "D", "Use commas"
	mD.Supersedes = []any{"any://o/" + reg.Info.ID + "/bafyADVXA", "any://bafyADVXD"}
	seeds["synth_chain"] = advxRegularInput(reg, advxSynthAccepted("bafyADVXA", reg.Info.Author, m), advxSynthAccepted("bafyADVXD", reg.Info.Author, mD))
	return seeds
}

// FuzzAdvxExtractFactsJSON mutates raw WireSpaceInput JSON built from live fixtures.
// Invariants: no panic; ExtractFacts deterministic across runs and permutations of
// order-free slices; Project deterministic; every `current` Decision has a verified review.
func FuzzAdvxExtractFactsJSON(f *testing.F) {
	seeds := advxSeedInputs(f)
	names := make([]string, 0, len(seeds))
	for n := range seeds {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		raw, err := json.Marshal(seeds[n])
		if err != nil {
			f.Fatalf("seed %s: %v", n, err)
		}
		f.Add(raw)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		var in WireSpaceInput
		if err := json.Unmarshal(data, &in); err != nil {
			return
		}
		if advxSkipKnown() {
			advxSanitizeKnown(&in)
		}
		fs1 := ExtractFacts(in)
		fs2 := ExtractFacts(in)
		d1 := advxFactDigest(fs1)
		if d1 != advxFactDigest(fs2) {
			t.Fatalf("DEFECT: ExtractFacts nondeterministic across two identical runs")
		}
		fsP := ExtractFacts(advxPermute(in))
		if d1 != advxFactDigest(fsP) {
			t.Fatalf("DEFECT: ExtractFacts depends on order of members/reviewRecords/decisions/effectDiffs/viewsAt (extract.go:232-234 contract)")
		}
		ext := advxExtFor(in)
		s1, e1 := Project(fs1, ext)
		s2, e2 := Project(fsP, ext)
		if advxStateJSON(t, s1, e1) != advxStateJSON(t, s2, e2) {
			t.Fatalf("DEFECT: Project output differs between permuted extractions")
		}
		refs := make([]ObjectRef, 0, len(s1.Decisions))
		for r := range s1.Decisions {
			refs = append(refs, r)
		}
		slices.SortFunc(refs, compareObjectRef)
		for _, ref := range refs {
			dv := s1.Decisions[ref]
			if dv.Applicability != ApplicabilityCurrent {
				continue
			}
			if ok, why := advxHasVerifiedAcceptance(fs1, ref, dv.AcceptedVersion); !ok {
				t.Fatalf("DEFECT: Decision %s is CURRENT without a verified review in its extracted facts: %s", ref, why)
			}
			for _, e := range fs1.SortedEntries() {
				k := e.Fact.Key
				if k.Kind == FactDecisionMaterial && k.SpaceID == ref.SpaceID && k.ObjectID == ref.ObjectID && fs1.IsDisputed(k) {
					t.Fatalf("DEFECT: Decision %s CURRENT despite disputed material key %s", ref, k.Version)
				}
			}
		}
	})
}

// FuzzAdvxFactKeyCollision: two facts with the same FactKey and different canonical payloads,
// delivered in any order with duplicates, must dispute the key and make every dependent
// Decision non-current; identical duplicates never dispute; CanonicalHash is invariant under
// ParentVersions reorder.
func FuzzAdvxFactKeyCollision(f *testing.F) {
	f.Add([]byte{0, 0, 1, 2, 3})
	f.Add([]byte{1, 5, 9, 2, 200})
	f.Add([]byte{2, 3, 4, 5, 6, 7})
	f.Add([]byte{3, 1, 1, 1})
	f.Add([]byte{4, 7, 0, 250, 13})
	f.Add([]byte{0, 14, 3, 3})
	f.Fuzz(func(t *testing.T, seed []byte) {
		if len(seed) < 2 {
			return
		}
		r := &advxRNG{data: seed}
		const sp = "sp_advx"
		grant := makeOwnershipGrant(sp, "term1", "owner", nil, true, 2, "owner", "sam")
		mat := makeDecisionMat(sp, "D1", "v1", "sam", ActorHuman, nil, fullMaterial("Tabs", "Use tabs", "Body", "p1", "repo1", "sep", []string{"ui", "chat"}, nil, 100))
		st, cm := makeReviewStageAndCommit(sp, "D1", "st1", "cm1", "sam", ActorHuman, "v1", ReviewActionAccept, StatusAccepted, []string{"v1"}, ReviewBasis{})
		inline := SignedFact{
			Key:    FactKey{Kind: FactReviewCommit, SpaceID: sp, ObjectID: "D1", Version: "rev:x"},
			Signer: "sam", Actor: ActorHuman,
			ReviewCommit: &ReviewCommitPayload{Status: StatusAccepted, InlineAcceptedVersion: "v1",
				InlineReviewBasis: &ReviewBasis{Action: ReviewActionAccept, TargetObjectID: "D1", TargetVersion: "v1"}, ConditionalVerified: true},
		}
		world := []SignedFact{grant, mat, st, cm}
		useInline := r.intn(2) == 1
		if useInline {
			world = []SignedFact{grant, mat, inline}
		}
		ext := sharedExtrinsic(sp, "sam")
		baseState, _ := Project(NewFactSet(world...), ext)
		if dv := baseState.Decisions[ObjectRef{SpaceID: sp, ObjectID: "D1"}]; dv.Applicability != ApplicabilityCurrent {
			t.Fatalf("precondition: base world must be current, got %s (%s)", dv.Applicability, dv.Reason)
		}

		targetIdx := r.intn(len(world))
		orig := world[targetIdx]
		v := advxClone(t, orig)
		switch r.intn(16) {
		case 0: // ParentVersions permutation + duplicates-free reorder: hash-neutral
			v.ParentVersions = append([]string{"zz"}, v.ParentVersions...)
			slices.Reverse(v.ParentVersions)
			orig2 := orig
			orig2.ParentVersions = append([]string{"zz"}, orig.ParentVersions...)
			if orig2.CanonicalHash() != v.CanonicalHash() {
				t.Fatalf("DEFECT: CanonicalHash not invariant under ParentVersions reorder")
			}
		case 1:
			v.Signer = "mallory"
		case 2:
			v.Actor = ActorAgent
		case 3:
			if v.DecisionMaterial != nil {
				v.DecisionMaterial.Summary = "Use commas"
			} else {
				v.Signer = v.Signer + "x"
			}
		case 4:
			if v.DecisionMaterial != nil {
				v.DecisionMaterial.Areas = []string{"chat", "ui"} // reorder only
			} else if v.ReviewCommit != nil {
				v.ReviewCommit.Status = StatusRejected
			} else {
				v.Actor = ActorGardener
			}
		case 5:
			if v.DecisionMaterial != nil {
				v.DecisionMaterial.Areas = []string{"ui", "chat", "ui"}
			} else if v.ReviewStage != nil {
				v.ReviewStage.AcceptedVersion = "v2"
			} else {
				v.Domain = DomainOwnerArchive
			}
		case 6:
			if v.ReviewCommit != nil {
				v.ReviewCommit.ConditionalVerified = !v.ReviewCommit.ConditionalVerified
			} else if v.OwnershipGrant != nil {
				v.OwnershipGrant.OwnerAccountID = "mallory"
			} else {
				v.ParentVersions = append(slices.Clone(v.ParentVersions), "extra-parent")
			}
		case 7: // nil payload under same key
			v.DecisionMaterial, v.ReviewStage, v.ReviewCommit, v.OwnershipGrant = nil, nil, nil, nil
		case 8: // identical duplicate (nil vs empty slice normalization)
			if len(v.ParentVersions) == 0 {
				v.ParentVersions = []string{}
			}
			if v.DecisionMaterial != nil && len(v.DecisionMaterial.Supersedes) == 0 {
				v.DecisionMaterial.Supersedes = []string{}
			}
		case 9:
			if v.DecisionMaterial != nil {
				v.DecisionMaterial.SummaryPresent = false
			} else {
				v.Signer = ""
			}
		case 10:
			if v.DecisionMaterial != nil {
				v.DecisionMaterial.Body = v.DecisionMaterial.Body + " "
			} else if v.ReviewCommit != nil && v.ReviewCommit.InlineReviewBasis != nil {
				b := *v.ReviewCommit.InlineReviewBasis
				b.SoloScope = true
				v.ReviewCommit.InlineReviewBasis = &b
			} else {
				v.Actor = ""
			}
		case 11:
			v.ParentVersions = append(slices.Clone(v.ParentVersions), v.ParentVersions...) // duplicated parents
		case 12:
			if v.OwnershipGrant != nil {
				v.OwnershipGrant.InitialWriters = []string{"sam", "owner"} // reorder
			} else {
				v.Signer = strings.ToUpper(v.Signer)
			}
		case 13:
			if v.DecisionMaterial != nil {
				v.DecisionMaterial.Supersedes = []string{"D1"}
			} else {
				v.Actor = ActorKind("Human")
			}
		case 14: // exact identical duplicate
		case 15:
			if v.DecisionMaterial != nil {
				v.DecisionMaterial.CreatedAt++
			} else if v.ReviewCommit != nil {
				v.ReviewCommit.ConsumedStageID = "st-other"
			} else {
				v.Signer = "owner2"
			}
		}

		hA, hB := orig.CanonicalHash(), v.CanonicalHash()
		// Order: shuffle world+variant with duplicates according to seed.
		all := append(slices.Clone(world), v)
		for i := 0; i < len(all)/2+1; i++ {
			all = append(all, all[r.intn(len(all))])
		}
		for i := len(all) - 1; i > 0; i-- {
			j := r.intn(i + 1)
			all[i], all[j] = all[j], all[i]
		}
		fs := NewFactSet(all...)
		rev := slices.Clone(all)
		slices.Reverse(rev)
		fsRev := NewFactSet(rev...)
		if advxFactDigest(fs) != advxFactDigest(fsRev) {
			t.Fatalf("DEFECT: FactSet depends on insertion order")
		}
		s1, e1 := Project(fs, ext)
		s2, e2 := Project(fsRev, ext)
		if advxStateJSON(t, s1, e1) != advxStateJSON(t, s2, e2) {
			t.Fatalf("DEFECT: Project depends on fact insertion order")
		}
		dv := s1.Decisions[ObjectRef{SpaceID: sp, ObjectID: "D1"}]
		if hA != hB {
			if !fs.IsDisputed(orig.Key) {
				t.Fatalf("DEFECT: differing payloads under %v not disputed", orig.Key)
			}
			if dv.Applicability == ApplicabilityCurrent {
				t.Fatalf("DEFECT: disputed key %v (kind %s) left dependent Decision D1 CURRENT", orig.Key, orig.Key.Kind)
			}
		} else {
			if fs.IsDisputed(orig.Key) {
				t.Fatalf("DEFECT: identical duplicate disputed")
			}
			if advxStateJSON(t, s1, e1) != advxStateJSON(t, baseState, nil) {
				b, _ := Project(NewFactSet(world...), ext)
				_, be := Project(NewFactSet(world...), ext)
				if advxStateJSON(t, s1, e1) != advxStateJSON(t, b, be) {
					t.Fatalf("DEFECT: hash-identical duplicate changed projection")
				}
			}
		}
	})
}

// --- FuzzAdvxAreaDescriptionMutation -------------------------------------------------

type advxModel struct {
	title, summary     any // raw wire value (nil = absent)
	areas, sup         any
	key, repo, project any
	extraBlocks        int
	malformedOrUnknown bool
}

func advxCanonAreas(v any) ([]string, bool) {
	switch x := v.(type) {
	case nil:
		return nil, true
	case []any:
		var out []string
		for _, it := range x {
			s, ok := it.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return CanonicalizeAreas(out), true
	}
	return nil, false
}

func advxCanonEqual(a, b advxModel) bool {
	if a.malformedOrUnknown || b.malformedOrUnknown || a.extraBlocks != b.extraBlocks {
		return false
	}
	strEq := func(x, y any) bool {
		xs, xok := x.(string)
		ys, yok := y.(string)
		if x == nil && y == nil {
			return true
		}
		return xok && yok && xs == ys
	}
	// key/repo/project: absent == "" (extractor maps absent to "", subject tuple uses explicit absence
	// only for intentionally unscoped fields; treat as equal to avoid spurious oracle noise).
	strOrEmptyEq := func(x, y any) bool {
		xs, _ := x.(string)
		ys, _ := y.(string)
		_, xok := x.(string)
		_, yok := y.(string)
		return (xok || x == nil) && (yok || y == nil) && xs == ys
	}
	aa, ok1 := advxCanonAreas(a.areas)
	ba, ok2 := advxCanonAreas(b.areas)
	as, ok3 := advxCanonAreas(a.sup)
	bs, ok4 := advxCanonAreas(b.sup)
	return strEq(a.title, b.title) && strEq(a.summary, b.summary) &&
		ok1 && ok2 && slices.Equal(aa, ba) && ok3 && ok4 && slices.Equal(as, bs) &&
		strOrEmptyEq(a.key, b.key) && strOrEmptyEq(a.repo, b.repo) && strOrEmptyEq(a.project, b.project)
}

// FuzzAdvxAreaDescriptionMutation appends 1..4 post-acceptance changes (areas, summary, title,
// body, key, repo, supersedes, project, empty-diff rewrites, partial reads) to the clean live
// staged acceptance. Oracle: never `current` unless every post-acceptance version is
// canonically equal to the accepted material.
func FuzzAdvxAreaDescriptionMutation(f *testing.F) {
	reg := advxRegularSpace(f)
	base := advxSA51Baseline(f)
	author := advxAuthorOf(base)
	sp := reg.Info.ID
	f.Add([]byte{2, 0, 1})
	f.Add([]byte{1, 3, 7, 2, 9})
	f.Add([]byte{0, 5, 1, 4, 2, 2})
	f.Add([]byte{3, 9, 9, 9, 9, 9, 9, 9})
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11})
	f.Add([]byte{0, 10, 0})
	f.Fuzz(func(t *testing.T, seed []byte) {
		if len(seed) == 0 {
			return
		}
		r := &advxRNG{data: seed}
		skip := advxSkipKnown()
		accepted := advxModel{title: advxT0, summary: advxS0, areas: advxA0, key: advxK0, repo: advxR0}
		cur := accepted
		h := base
		everDiffered := false
		var log []string
		n := 1 + r.intn(4)
		for i := 0; i < n; i++ {
			ver := fmt.Sprintf("advx-f%d", i)
			next := cur
			field := r.intn(12)
			pick := r.intn(8)
			switch field {
			case 0: // title
				vals := []any{advxT0, "Comma rule", "", nil, []any{"Comma rule"}, advxT0 + " ", 7.0, map[string]any{}}
				nv := vals[pick]
				if skip && (nv == nil || (nv != "" && fmt.Sprintf("%T", nv) != "string")) {
					nv = "Comma rule"
				}
				if _, ok := nv.(string); !ok {
					next.malformedOrUnknown = next.malformedOrUnknown || nv != nil
				}
				next.title = nv
				advxPushObj(&h, ver, author, advxField(advxPathName(), cur.title, nv))
			case 1: // summary
				vals := []any{advxS0, "Use commas.", "", nil, []any{"x"}, map[string]any{"t": "x"}, advxS0 + "\n", 3.0}
				nv := vals[pick]
				if skip && nv != nil {
					if _, ok := nv.(string); !ok {
						nv = "Use commas."
					}
				}
				if _, ok := nv.(string); !ok && nv != nil {
					next.malformedOrUnknown = true
				}
				next.summary = nv
				advxPushObj(&h, ver, author, advxField(advxPathDesc(), cur.summary, nv))
			case 2: // areas
				vals := []any{[]any{"export"}, []any{"export", "export"}, []any{"ui", "chat", "ui"}, []any{}, nil, []any{"export", 7.0}, "export", []any{"Export"}}
				nv := vals[pick]
				if skip && (pick == 5 || pick == 6) {
					nv = []any{"export", "export"}
				}
				if _, ok := advxCanonAreas(nv); !ok {
					next.malformedOrUnknown = true
				}
				next.areas = nv
				advxPushObj(&h, ver, author, advxField(advxPathDec(advxSchema.DecisionAreaPropID), cur.areas, nv))
			case 3: // key
				vals := []any{advxK0, "export.sep2", "", nil, advxK0, []any{advxK0}, "Export.Separator", advxK0}
				nv := vals[pick]
				if _, ok := nv.(string); !ok && nv != nil {
					next.malformedOrUnknown = true
				}
				next.key = nv
				advxPushObj(&h, ver, author, advxField(advxPathDec(advxSchema.DecisionKeyPropID), cur.key, nv))
			case 4: // repo
				vals := []any{advxR0, "github.com/evil/export", "", nil, advxR0, advxR0 + "/", advxR0, "GITHUB.COM/anyproto/export"}
				nv := vals[pick]
				next.repo = nv
				advxPushObj(&h, ver, author, advxField(advxPathDec(advxSchema.DecisionRepoPropID), cur.repo, nv))
			case 5: // supersedes
				vals := []any{nil, []any{}, []any{"any://" + h.ObjectID}, []any{"any://o/" + sp + "/bafyX"}, []any{"any://o/other/bafyX"}, []any{"bafyX", "bafyX"}, []any{""}, []any{"any://o/" + sp + "/"}}
				nv := vals[pick]
				next.sup = nv
				// normalize like the extractor for the oracle (any:// prefixes are link syntax)
				if arr, ok := nv.([]any); ok {
					var norm []any
					for _, it := range arr {
						norm = append(norm, NormalizeAnyObjectID(it.(string)))
					}
					next.sup = norm
					if len(norm) == 0 {
						next.sup = nil
					}
				}
				advxPushObj(&h, ver, author, advxField(advxPathDec(advxSchema.DecisionSupersedesPropID), nil, nv))
			case 6: // project association
				vals := []any{nil, []any{"any://o/" + sp + "/bafyP"}, "bafyP", []any{}, "", []any{"any://bafyP"}, nil, []any{"bafyQ"}}
				nv := vals[pick]
				np := NormalizeAnyObjectID(firstString(nv))
				if np == "" {
					next.project = nil
				} else {
					next.project = np
				}
				advxPushObj(&h, ver, author, advxField(advxPathDec(advxSchema.DecisionProjectPropID), nil, nv))
			case 7: // body: new block
				next.extraBlocks++
				advxPushBody(&h, ver, author, fmt.Sprintf("advx-blk-%d", i), nil, fmt.Sprintf("extra line %d", pick))
			case 8: // same-value rewrite (empty diff)
				advxPushChange(&h, ver, author, "objects", true, []WireDiffDataset{})
			case 9: // partial read: listed change without fetched diff
				if skip {
					advxPushChange(&h, ver, author, "objects", true, []WireDiffDataset{})
					break
				}
				next.malformedOrUnknown = true
				ds := "objects"
				if pick%2 == 1 {
					ds = "editor_blocks"
				}
				advxPushChange(&h, ver, author, ds, false, nil)
			case 10: // revert everything to accepted values in one change
				advxPushObj(&h, ver, author,
					advxField(advxPathName(), cur.title, advxT0),
					advxField(advxPathDesc(), cur.summary, advxS0),
					advxField(advxPathDec(advxSchema.DecisionAreaPropID), cur.areas, advxA0),
					advxField(advxPathDec(advxSchema.DecisionKeyPropID), cur.key, advxK0),
					advxField(advxPathDec(advxSchema.DecisionRepoPropID), cur.repo, advxR0),
				)
				next.title, next.summary, next.areas, next.key, next.repo = advxT0, advxS0, advxA0, advxK0, advxR0
			case 11: // unrelated property
				advxPushObj(&h, ver, author, advxField(advxPathDec("advxUnrelated"), nil, float64(pick)))
			}
			if next.malformedOrUnknown {
				everDiffered = true
			}
			// A change that writes material fields at all creates a new version that must be compared.
			if !advxCanonEqual(accepted, next) {
				everDiffered = true
			}
			log = append(log, fmt.Sprintf("%s:f%d/p%d", ver, field, pick))
			cur = next
		}
		in := advxRegularInput(reg, h)
		_, st := advxRun(in, reg.Info.Author)
		dv, ok := advxView(st, sp, h.ObjectID)
		if !ok {
			t.Fatalf("decision vanished")
		}
		if everDiffered && dv.Applicability == ApplicabilityCurrent {
			t.Fatalf("DEFECT: post-acceptance mutation sequence %v left Decision CURRENT (title=%q summary=%q) — must be withheld/unknown unless canonically equal [02 §Recording a review; 05 §4.3 row 10]",
				log, dv.Title, dv.Summary)
		}
		if !everDiffered && dv.Applicability != ApplicabilityCurrent && advxStrict() {
			t.Fatalf("DEFECT(strict): canonically-equal sequence %v over-withheld: %s (%s)", log, dv.Applicability, dv.Reason)
		}
	})
}
