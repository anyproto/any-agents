package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/anyproto/any-agents/internal/pureengine"
)

// harnessSessionEnvVars are the command-scoped variables harnesses set on
// commands run for a model (01 D17, [G5], [CC2]).
// CRITICAL [CC2]: CLAUDECODE is intentionally NOT in this list — IDE integrated
// terminals set CLAUDECODE=1 even for a human typing in their own terminal!
var harnessSessionEnvVars = []string{
	"CLAUDE_CODE_SESSION_ID",
	"CLAUDE_CODE_CHILD_SESSION",
	"CODEX_THREAD_ID",
	"ANTIGRAVITY_CONVERSATION_ID",
}

// checkReviewEnv refuses `any-connect review` when invoked inside a harness
// command-scoped session env var (01 D17), while explicitly permitting mere CLAUDECODE=1.
func checkReviewEnv() error {
	for _, k := range harnessSessionEnvVars {
		if strings.TrimSpace(os.Getenv(k)) != "" {
			return fmt.Errorf("any-connect review refuses to run inside a harness session (%s is set); run this command in a human terminal (D17)", k)
		}
	}
	return nil
}

func cmdReview(args []string) {
	if err := checkReviewEnv(); err != nil {
		fatal(err)
	}
	if len(args) == 0 {
		fatal(fmt.Errorf("usage: review list [--json] [--space S] | show <ref> | accept <ref> [--note ...] | reject <ref> [--note ...] | adopt-legacy [--space S] [--repo R] [--limit N] [--dry-run] [--yes] | duplicates [--space S] [--repo R] [--limit N] [--json] | confirm-terms [--space S] [--reviewers ...] [--authors ...] [--repo-ids ...] [--confirm-local]"))
	}
	c := NewClient()
	st := mustSetup(c)
	sub := args[0]
	rest := args[1:]

	switch sub {
	case "list":
		if err := reviewList(c, st, rest); err != nil {
			fatal(err)
		}
	case "show":
		if err := reviewShow(c, st, rest); err != nil {
			fatal(err)
		}
	case "accept":
		if err := reviewCommit(c, st, pureengine.ReviewActionAccept, rest); err != nil {
			fatal(err)
		}
	case "reject":
		if err := reviewCommit(c, st, pureengine.ReviewActionReject, rest); err != nil {
			fatal(err)
		}
	case "adopt-legacy", "batch-accept":
		if err := reviewAdoptLegacy(c, st, rest); err != nil {
			fatal(err)
		}
	case "duplicates":
		if err := reviewDuplicates(c, st, rest); err != nil {
			fatal(err)
		}
	case "confirm-terms":
		if err := reviewConfirmTerms(c, st, rest); err != nil {
			fatal(err)
		}
	default:
		fatal(fmt.Errorf("unknown review subcommand %q", sub))
	}
}

type ReviewListItem struct {
	Kind          string   `json:"kind"`
	Ref           string   `json:"ref"`
	Space         string   `json:"space"`
	Title         string   `json:"title,omitempty"`
	StoredStatus  string   `json:"storedStatus,omitempty"`
	Applicability string   `json:"applicability,omitempty"`
	Summary       string   `json:"summary,omitempty"`
	CompetingRefs []string `json:"competingRefs,omitempty"`
}

func reviewTargetSpaces(st *State, spaceFlagVal string) ([]*Space, error) {
	if spaceFlagVal != "" {
		sp, err := st.pick(spaceFlagVal)
		if err != nil {
			return nil, err
		}
		return []*Space{sp}, nil
	}
	var spaces []*Space
	if priv := st.private(); priv != nil && priv.ready() {
		spaces = append(spaces, priv)
	}
	for _, cs := range st.collabs() {
		if cs.ready() {
			spaces = append(spaces, cs)
		}
	}
	return spaces, nil
}

func collectReviewItems(c *Client, st *State, spaces []*Space) ([]ReviewListItem, pureengine.DerivedState, []pureengine.EffectRequest, error) {
	derived, effects, err := ProjectSpaces(c, st, ProjectOptions{Spaces: spaces})
	if err != nil {
		return nil, derived, effects, err
	}

	var items []ReviewListItem
	seen := map[string]bool{}

	// 1. All PendingItems from pureengine.Project (conflicts, post-acceptance edits, legacy reviews, transfers, cycles).
	for _, p := range derived.Pending {
		spName := p.SpaceID
		if sp := st.space(p.SpaceID); sp != nil {
			spName = sp.Name
		}
		var comp []string
		for _, r := range p.CompetingRefs {
			comp = append(comp, r.String())
		}
		ref := p.ID
		var targetObjRef pureengine.ObjectRef
		switch {
		case len(p.AffectedRefs) > 0:
			ref = p.AffectedRefs[0].String()
			targetObjRef = p.AffectedRefs[0].ObjectRef()
		case len(p.CompetingRefs) > 0:
			ref = p.CompetingRefs[0].String()
			targetObjRef = p.CompetingRefs[0].ObjectRef()
		case len(p.ExposedHeads) > 0:
			ref = p.ExposedHeads[0].String()
			targetObjRef = p.ExposedHeads[0].ObjectRef()
		case len(p.ExcludedEdges) > 0 && p.ExcludedEdges[0].SourceObjectID != "":
			targetObjRef = pureengine.ObjectRef{SpaceID: p.SpaceID, ObjectID: p.ExcludedEdges[0].SourceObjectID}
			ref = targetObjRef.String()
		case len(p.AffectedRoots) > 0:
			targetObjRef = p.AffectedRoots[0]
			ref = targetObjRef.String()
		}
		var title, storedStatus, applicability string
		if targetObjRef.ObjectID != "" {
			if dv, ok := derived.Decisions[targetObjRef]; ok {
				title = dv.Title
				storedStatus = string(dv.StoredStatus)
				applicability = string(dv.Applicability)
			}
		}
		seen[ref] = true
		items = append(items, ReviewListItem{
			Kind:          string(p.Kind),
			Ref:           ref,
			Space:         spName,
			Title:         title,
			StoredStatus:  storedStatus,
			Applicability: applicability,
			Summary:       p.Summary,
			CompetingRefs: comp,
		})
	}

	// 2. All proposed Decisions awaiting human review (D5/D17).
	dRefs := make([]pureengine.ObjectRef, 0, len(derived.Decisions))
	for r := range derived.Decisions {
		dRefs = append(dRefs, r)
	}
	slices.SortFunc(dRefs, func(a, b pureengine.ObjectRef) int {
		if c := strings.Compare(a.SpaceID, b.SpaceID); c != 0 {
			return c
		}
		return strings.Compare(a.ObjectID, b.ObjectID)
	})
	for _, r := range dRefs {
		dv := derived.Decisions[r]
		if dv.StoredStatus == pureengine.StatusProposed && dv.DerivedStatus != pureengine.StatusAccepted && dv.DerivedStatus != pureengine.StatusRejected {
			refStr := dv.Ref.String()
			if seen[refStr] {
				continue
			}
			spName := r.SpaceID
			if sp := st.space(r.SpaceID); sp != nil {
				spName = sp.Name
			}
			items = append(items, ReviewListItem{
				Kind:          "decision_proposal",
				Ref:           refStr,
				Space:         spName,
				Title:         dv.Title,
				StoredStatus:  string(dv.StoredStatus),
				Applicability: string(dv.Applicability),
				Summary:       dv.Summary,
			})
		}
	}

	return items, derived, effects, nil
}

func reviewList(c *Client, st *State, args []string) error {
	fs, _ := parseArgs("review list", args, func(fs *flag.FlagSet) {
		fs.Bool("json", false, "output JSON")
		spaceFlag(fs)
	})
	spaces, err := reviewTargetSpaces(st, fs.Lookup("space").Value.String())
	if err != nil {
		return err
	}
	items, _, _, err := collectReviewItems(c, st, spaces)
	if err != nil {
		return err
	}
	if fs.Lookup("json").Value.String() == "true" {
		b, _ := json.MarshalIndent(items, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	if len(items) == 0 {
		fmt.Println("No pending review items.")
		return nil
	}
	for _, it := range items {
		var label string
		switch {
		case it.Title != "" && it.Summary != "" && it.Title != it.Summary:
			label = it.Title + " — " + it.Summary
		case it.Title != "":
			label = it.Title
		default:
			label = it.Summary
		}
		spaceLabel := it.Space
		if it.StoredStatus == string(pureengine.StatusSuperseded) {
			spaceLabel = it.Space + ", stored=superseded"
		}
		fmt.Printf("[%s] %s  (%s)  %s\n", it.Kind, it.Ref, spaceLabel, label)
		if len(it.CompetingRefs) > 0 {
			fmt.Printf("  competing heads: %s\n", strings.Join(it.CompetingRefs, ", "))
		}
	}
	return nil
}

type ReviewPreview struct {
	Space           *Space
	ObjectID        string
	ExactVersion    string
	Audience        string
	Title           string
	Summary         string
	Body            string
	CanonicalAreas  []string
	Repo            string
	Key             string
	Supersedes      []string
	StoredStatus    string
	Applicability   string
	Subject         pureengine.SubjectSpec
	CompetingHeads  []pureengine.VersionRef
	Predecessors    []pureengine.VersionRef
	SoloScope       bool
	PriorStatusChgs []string
}

func cmpVersionRef(a, b pureengine.VersionRef) int {
	if cmp := strings.Compare(a.SpaceID, b.SpaceID); cmp != 0 {
		return cmp
	}
	if cmp := strings.Compare(a.ObjectID, b.ObjectID); cmp != 0 {
		return cmp
	}
	return strings.Compare(a.Version, b.Version)
}

func loadSupersedesMap(c *Client, spaces []*Space) map[pureengine.ObjectRef][]string {
	supByRef := map[pureengine.ObjectRef][]string{}
	for _, sp := range spaces {
		if sp == nil {
			continue
		}
		decOwner := sp.owner("decision")
		supProp := sp.prop("decision", "supersedes")
		if decOwner == "" || supProp == "" {
			continue
		}
		rows, qerr := c.QueryObjectsAll(sp.Id, Query{
			Filter:     map[string]any{"any.collections": decOwner},
			Projection: map[string]any{decOwner + "." + supProp: 1},
		})
		if qerr != nil {
			continue
		}
		for _, r := range rows {
			if id, _ := r["id"].(string); id != "" {
				if links := linksOf(r, decOwner, supProp); len(links) > 0 {
					supByRef[pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: id}] = links
				}
			}
		}
	}
	return supByRef
}

func transitivePredecessors(start pureengine.ObjectRef, supByRef map[pureengine.ObjectRef][]string) map[pureengine.ObjectRef]bool {
	vis := map[pureengine.ObjectRef]bool{}
	queue := []pureengine.ObjectRef{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, sid := range supByRef[cur] {
			if sid == "" || sid == start.ObjectID {
				continue
			}
			next := pureengine.ObjectRef{SpaceID: cur.SpaceID, ObjectID: sid}
			if vis[next] {
				continue
			}
			vis[next] = true
			queue = append(queue, next)
		}
	}
	return vis
}

func buildReviewPreview(c *Client, st *State, spaceFlagVal, ref string) (*ReviewPreview, pureengine.DerivedState, error) {
	spaceID, objID, pinnedVer, err := parseReviewRefPinned(st, spaceFlagVal, ref)
	if err != nil {
		return nil, pureengine.DerivedState{}, err
	}
	sp := st.space(spaceID)
	if sp == nil || !sp.ready() {
		return nil, pureengine.DerivedState{}, fmt.Errorf("space %q not ready", spaceID)
	}
	derived, _, err := ProjectSpaces(c, st, ProjectOptions{Spaces: []*Space{sp}})
	if err != nil {
		return nil, derived, err
	}
	row, err := c.GetObject(sp.Id, objID)
	if err != nil {
		return nil, derived, err
	}
	body, _ := c.MarkdownGet(sp.Id, objID)
	hist, err := c.ObjectHistory(sp.Id, objID, 50)
	if err != nil {
		return nil, derived, err
	}
	latestVer := ""
	if len(hist.Changes) > 0 {
		latestVer = hist.Changes[0].Version
	}

	decOwner := sp.owner("decision")
	areas := pureengine.CanonicalizeAreas(toStringList(group(row, decOwner)[sp.prop("decision", "area")]))
	repo := strOf(row, decOwner, sp.prop("decision", "repo"))
	key := strOf(row, decOwner, sp.prop("decision", "key"))
	supIDs := linksOf(row, decOwner, sp.prop("decision", "supersedes"))
	storedStatus := choiceOf(row, decOwner, sp.prop("decision", "status"))

	oref := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: objID}
	dv := derived.Decisions[oref]
	subj := dv.Subject
	if subj.SpaceID == "" {
		subj = pureengine.SubjectSpec{
			SpaceID:         sp.Id,
			CanonicalRepoID: repo,
			CanonicalAreas:  areas,
			Key:             key,
		}
		if key == "" {
			subj.RootID = objID
		}
	}
	if dv.Ref.Version != "" {
		latestVer = dv.Ref.Version
	}
	// If caller pinned @<version>, verify it still
	// matches the Decision's current latest version; on mismatch abort & refresh preview!
	if pinnedVer != "" && pinnedVer != latestVer {
		return nil, derived, fmt.Errorf("stale revision: ref pinned @%s but current version is @%s; refresh preview with `any-connect review show %s/%s` before committing", pinnedVer, latestVer, sp.Id, objID)
	}

	compSet := map[pureengine.VersionRef]bool{}
	if sv, ok := derived.Subjects[subj.CanonicalID()]; ok {
		for _, h := range sv.Heads {
			compSet[h] = true
		}
	}
	supByRef := loadSupersedesMap(c, []*Space{sp})
	if len(supIDs) > 0 && len(supByRef[oref]) == 0 {
		supByRef[oref] = supIDs
	}
	for m := range transitivePredecessors(oref, supByRef) {
		pdv, ok := derived.Decisions[m]
		if !ok {
			continue
		}
		if len(pdv.PostApprovalEditedVers) > 0 {
			for _, ev := range pdv.PostApprovalEditedVers {
				compSet[pureengine.VersionRef{SpaceID: sp.Id, ObjectID: m.ObjectID, Version: ev}] = true
			}
		} else if pdv.Applicability == pureengine.ApplicabilityWithheld && pdv.Ref.Version != "" {
			compSet[pdv.Ref] = true
		}
	}
	competing := make([]pureengine.VersionRef, 0, len(compSet))
	for vr := range compSet {
		competing = append(competing, vr)
	}
	slices.SortFunc(competing, cmpVersionRef)

	var preds []pureengine.VersionRef
	for _, sid := range supIDs {
		pv := ""
		if pdv, ok := derived.Decisions[pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: sid}]; ok {
			pv = pdv.Ref.Version
		}
		preds = append(preds, pureengine.VersionRef{SpaceID: sp.Id, ObjectID: sid, Version: pv})
	}

	shared, memberCount := isSpaceShared(c, sp)
	return &ReviewPreview{
		Space:           sp,
		ObjectID:        objID,
		ExactVersion:    latestVer,
		Audience:        formatAudience(c, sp),
		Title:           nameOf(row),
		Summary:         strOf(row, "any", "description"),
		Body:            body,
		CanonicalAreas:  areas,
		Repo:            repo,
		Key:             key,
		Supersedes:      supIDs,
		StoredStatus:    storedStatus,
		Applicability:   string(dv.Applicability),
		Subject:         subj,
		CompetingHeads:  competing,
		Predecessors:    preds,
		SoloScope:       !shared && memberCount <= 1,
		PriorStatusChgs: append([]string(nil), dv.PriorReviewChanges...),
	}, derived, nil
}

func formatReviewPreview(p *ReviewPreview) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Review preview:\n")
	fmt.Fprintf(&b, "  ref:            %s/%s@%s\n", p.Space.Id, p.ObjectID, p.ExactVersion)
	fmt.Fprintf(&b, "  audience:       %s (solo=%v)\n", p.Audience, p.SoloScope)
	appLabel := p.Applicability
	if p.StoredStatus == string(pureengine.StatusProposed) && p.Applicability == string(pureengine.ApplicabilityHistorical) {
		appLabel = "not_in_force (proposed)"
	}
	fmt.Fprintf(&b, "  status:         %s · applicability: %s\n", p.StoredStatus, appLabel)
	fmt.Fprintf(&b, "  title:          %s\n", p.Title)
	fmt.Fprintf(&b, "  summary:        %s\n", p.Summary)
	fmt.Fprintf(&b, "  repo:           %s\n", p.Repo)
	fmt.Fprintf(&b, "  key:            %s\n", p.Key)
	fmt.Fprintf(&b, "  canonical area: [%s]\n", strings.Join(p.CanonicalAreas, ", "))
	fmt.Fprintf(&b, "  supersedes:     [%s]\n", strings.Join(p.Supersedes, ", "))
	if len(p.CompetingHeads) > 0 {
		var heads []string
		for _, h := range p.CompetingHeads {
			heads = append(heads, h.String())
		}
		fmt.Fprintf(&b, "  competing heads: %s\n", strings.Join(heads, ", "))
	}
	fmt.Fprintf(&b, "  body:\n%s\n", p.Body)
	return b.String()
}

func reviewShow(c *Client, st *State, args []string) error {
	fs, pos := parseArgs("review show", args, func(fs *flag.FlagSet) {
		spaceFlag(fs)
	})
	if len(pos) < 1 {
		return fmt.Errorf("review show <ref>")
	}
	prev, _, err := buildReviewPreview(c, st, fs.Lookup("space").Value.String(), pos[0])
	if err != nil {
		return err
	}
	fmt.Print(formatReviewPreview(prev))
	return nil
}

// CommitReview executes the immutable connect-review/v1 write, re-verifies via pureengine.Project,
// and performs best-effort derived legacy mp.decision/v1.status repair (SA5).
func CommitReview(c *Client, st *State, spaceFlagVal, ref string, action pureengine.ReviewAction, note string) (reviewRecordID string, preview *ReviewPreview, derived pureengine.DerivedState, err error) {
	if err := checkReviewEnv(); err != nil {
		return "", nil, derived, err
	}
	preview, _, err = buildReviewPreview(c, st, spaceFlagVal, ref)
	if err != nil {
		return "", nil, derived, err
	}
	if preview.ExactVersion == "" {
		return "", preview, derived, fmt.Errorf("cannot review %s: missing exact material version in /history", preview.ObjectID)
	}

	basis := pureengine.ReviewBasis{
		Action:             action,
		TargetObjectID:     preview.ObjectID,
		TargetVersion:      preview.ExactVersion,
		Subject:            preview.Subject,
		SoloScope:          preview.SoloScope,
		Predecessors:       preview.Predecessors,
		DisputedRevisions:  preview.CompetingHeads,
		PriorStatusChanges: preview.PriorStatusChgs,
	}

	// S3: lazily ensure hidden origin + review bundles on the target space before committing.
	if !preview.Space.has("origin") {
		if err := ensureSingleBundle(c, preview.Space, "origin"); err != nil {
			return "", preview, derived, err
		}
	}
	if !preview.Space.has("review") {
		if err := ensureSingleBundle(c, preview.Space, "review"); err != nil {
			return "", preview, derived, err
		}
	}

	// Write immutable connect-review/v1 record with idRule: "auto" (guaranteed-unique Any changeId, zero collision!).
	reviewRecordID, err = writeConnectReviewRecord(
		c, preview.Space, preview.ObjectID, action, preview.ExactVersion, basis, pureengine.ActorHuman, note,
	)
	if err != nil {
		return "", preview, derived, err
	}

	// Re-verify via pureengine.Project!
	derived, effects, err := ProjectSpaces(c, st, ProjectOptions{Spaces: []*Space{preview.Space}})
	if err != nil {
		return reviewRecordID, preview, derived, err
	}

	// Best-effort legacy compatibility status view update on mp.decision/v1.status (SA5: derived view only).
	decOwner := preview.Space.owner("decision")
	statusProp := preview.Space.prop("decision", "status")
	if decOwner != "" && statusProp != "" {
		desired := pureengine.StatusAccepted
		if action == pureengine.ReviewActionReject {
			desired = pureengine.StatusRejected
		}
		writeDerivedLegacyStatus(c, preview.Space, preview.ObjectID, revIDOrEmpty(reviewRecordID), desired)
		// Apply any derived status-repair effects (e.g. retiring superseded predecessors to "superseded").
		applyLegacyRepairEffects(c, preview.Space, effects, reviewRecordID)
	}

	// Re-project after legacy repair to return final verified state.
	derived, _, _ = ProjectSpaces(c, st, ProjectOptions{Spaces: []*Space{preview.Space}})
	return reviewRecordID, preview, derived, nil
}

func revIDOrEmpty(id string) string { return id }

// writeDerivedLegacyStatus updates mp.decision/v1.status as a best-effort legacy
// compatibility view (for older Multimem 0.3.0 clients) while tagging connect-origin/v1
// with action="repair" referencing the governing connect-review/v1 record ID so
// Connect never mistakes this derived mirror for a separate competing review!
func writeDerivedLegacyStatus(c *Client, sp *Space, objID, reviewRecordID string, desired pureengine.DecisionStatus) error {
	decOwner := sp.owner("decision")
	statusProp := sp.prop("decision", "status")
	if decOwner == "" || statusProp == "" || objID == "" || desired == "" {
		return nil
	}
	if sp.has("origin") && sp.prop("origin", "reviewBasis") != "" && reviewRecordID != "" {
		_ = c.SetProperties(sp.Id, objID, sp.owner("origin"), props(sp, "origin", map[string]any{
			"reviewBasis": map[string]any{
				"action":   "repair",
				"targetId": objID,
				"repairOf": map[string]any{
					"originalApprovalChangeId": reviewRecordID,
					"desiredStatus":            string(desired),
				},
			},
		}))
	}
	return c.SetProperties(sp.Id, objID, decOwner, map[string]any{
		statusProp: []string{string(desired)},
	})
}

func applyLegacyRepairEffects(c *Client, sp *Space, effects []pureengine.EffectRequest, triggerReviewID string) int {
	decOwner := sp.owner("decision")
	statusProp := sp.prop("decision", "status")
	if decOwner == "" || statusProp == "" {
		return 0
	}
	repaired := 0
	for _, eff := range effects {
		if eff.Kind != pureengine.EffectRepairStatus || eff.SpaceID != sp.Id || eff.ObjectID == "" || eff.DesiredStatus == "" {
			continue
		}
		refRevID := triggerReviewID
		if eff.RepairOf != nil && eff.RepairOf.OriginalApprovalChangeID != "" {
			refRevID = eff.RepairOf.OriginalApprovalChangeID
		}
		if err := writeDerivedLegacyStatus(c, sp, eff.ObjectID, refRevID, eff.DesiredStatus); err == nil {
			repaired++
		}
	}
	return repaired
}

func reviewCommit(c *Client, st *State, action pureengine.ReviewAction, args []string) error {
	fs, pos := parseArgs("review "+string(action), args, func(fs *flag.FlagSet) {
		fs.String("note", "", "optional human review note")
		spaceFlag(fs)
	})
	if len(pos) < 1 {
		return fmt.Errorf("review %s <ref> [--note ...]", action)
	}
	revID, prev, derived, err := CommitReview(c, st, fs.Lookup("space").Value.String(), pos[0], action, fs.Lookup("note").Value.String())
	if err != nil {
		return err
	}
	fmt.Print(formatReviewPreview(prev))
	dv := derived.Decisions[pureengine.ObjectRef{SpaceID: prev.Space.Id, ObjectID: prev.ObjectID}]
	fmt.Printf("committed %s review %s -> applicability=%s derivedStatus=%s\n", action, revID, dv.Applicability, dv.DerivedStatus)
	return nil
}

type LegacyAdoptionCandidate struct {
	SpaceID            string                    `json:"spaceId"`
	SpaceName          string                    `json:"spaceName"`
	ObjectID           string                    `json:"objectId"`
	ExactVersion       string                    `json:"exactVersion"`
	StoredStatus       pureengine.DecisionStatus `json:"storedStatus,omitempty"`
	Title              string                    `json:"title"`
	Summary            string                    `json:"summary,omitempty"`
	Repo               string                    `json:"repo,omitempty"`
	Areas              []string                  `json:"areas,omitempty"`
	Key                string                    `json:"key,omitempty"`
	Subject            pureengine.SubjectSpec    `json:"subject"`
	Predecessors       []pureengine.VersionRef   `json:"predecessors,omitempty"`
	PriorStatusChanges []string                  `json:"priorStatusChanges,omitempty"`
	DisputedRevisions  []pureengine.VersionRef   `json:"disputedRevisions,omitempty"`
}

type LegacyAdoptionSkipped struct {
	MalformedLinks          int `json:"malformed_links"`
	CompetingHeads          int `json:"competing_heads"`
	MaterialEditAfterReview int `json:"material_edit_after_review"`
	OwnershipChange         int `json:"ownership_change"`
	IncompleteMaterial      int `json:"incomplete_material"`
	RepoFiltered            int `json:"repo_filtered"`
	ProposalsLeftAlone      int `json:"proposals_left_alone"`
	SupersededLeftAlone     int `json:"superseded_left_alone"`
}

type LegacyAdoptionPlan struct {
	Candidates []LegacyAdoptionCandidate `json:"candidates"`
	Skipped    LegacyAdoptionSkipped     `json:"skipped"`
	Spaces     []string                  `json:"spaces"`
}

type LegacyAdoptionResult struct {
	Adopted         int `json:"adopted"`
	SkippedChanged  int `json:"skipped_changed"`
	Failed          int `json:"failed"`
	VerifiedCurrent int `json:"verified_current"`
}

// collectLegacyAdoptionPlan builds a read-only preview of unambiguous legacy 0.3.0
// status-first Decisions eligible for batch human review under 02-schema-and-versions.md §5.
func repoMatchesFilter(recordRepo, repoFilter string, ambiguous map[string]bool) bool {
	if repoFilter == "" {
		return true
	}
	return repoMatchesConfirmed(recordRepo, repoFilter, ambiguous) || repoMatchesConfirmed(repoFilter, recordRepo, ambiguous)
}

func collectLegacyAdoptionPlan(c *Client, st *State, spaces []*Space, repoFilter string, limit int) (*LegacyAdoptionPlan, error) {
	derived, _, err := ProjectSpaces(c, st, ProjectOptions{Spaces: spaces})
	if err != nil {
		return nil, err
	}
	plan := &LegacyAdoptionPlan{}
	for _, sp := range spaces {
		plan.Spaces = append(plan.Spaces, sp.Id)
	}

	// Index excluded pending item kinds by ObjectRef AND by SubjectID.
	excludedKinds := map[pureengine.ObjectRef]map[pureengine.PendingKind]bool{}
	excludedSubjects := map[string]map[pureengine.PendingKind]bool{}
	markExcludedRef := func(oref pureengine.ObjectRef, k pureengine.PendingKind) {
		if oref.ObjectID == "" {
			return
		}
		if excludedKinds[oref] == nil {
			excludedKinds[oref] = map[pureengine.PendingKind]bool{}
		}
		excludedKinds[oref][k] = true
	}
	legacyRefs := map[pureengine.ObjectRef]bool{}
	for _, p := range derived.Pending {
		if p.Kind == pureengine.PendingLegacyReview {
			for _, vr := range p.AffectedRefs {
				if vr.ObjectID != "" {
					legacyRefs[vr.ObjectRef()] = true
				}
			}
			continue
		}
		if p.SubjectID != "" {
			if excludedSubjects[p.SubjectID] == nil {
				excludedSubjects[p.SubjectID] = map[pureengine.PendingKind]bool{}
			}
			excludedSubjects[p.SubjectID][p.Kind] = true
		}
		for _, vr := range p.AffectedRefs {
			markExcludedRef(vr.ObjectRef(), p.Kind)
		}
		for _, vr := range p.CompetingRefs {
			markExcludedRef(vr.ObjectRef(), p.Kind)
		}
		for _, vr := range p.ExposedHeads {
			markExcludedRef(vr.ObjectRef(), p.Kind)
		}
		for _, r := range p.AffectedRoots {
			markExcludedRef(r, p.Kind)
		}
		for _, e := range p.ExcludedEdges {
			if e.SourceObjectID != "" {
				markExcludedRef(pureengine.ObjectRef{SpaceID: p.SpaceID, ObjectID: e.SourceObjectID}, p.Kind)
			}
			// Foreign target supplies evidence of the invalid link only:
			// its own approval, repair, and current head remain independent.
		}
	}

	// Count proposals and legacy superseded rows left alone, and index ambiguous owner/name labels.
	ambiguous := map[string]bool{}
	hostByOwnerName := map[string]string{}
	for _, dv := range derived.Decisions {
		if dv.Subject.CanonicalRepoID != "" {
			recordHostOwnerName(hostByOwnerName, ambiguous, dv.Subject.CanonicalRepoID)
		}
		if dv.StoredStatus == pureengine.StatusProposed && dv.DerivedStatus != pureengine.StatusAccepted && dv.DerivedStatus != pureengine.StatusRejected {
			plan.Skipped.ProposalsLeftAlone++
		}
		if dv.StoredStatus == pureengine.StatusSuperseded && dv.DerivedStatus != pureengine.StatusAccepted && dv.DerivedStatus != pureengine.StatusRejected {
			plan.Skipped.SupersededLeftAlone++
		}
	}

	// Load supersedes links via one projected query per space before evaluating candidates.
	supByRef := loadSupersedesMap(c, spaces)

	// Walk legacy review objects deterministically.
	ordered := make([]pureengine.ObjectRef, 0, len(legacyRefs))
	for oref := range legacyRefs {
		ordered = append(ordered, oref)
	}
	slices.SortFunc(ordered, func(a, b pureengine.ObjectRef) int {
		if cmp := strings.Compare(a.SpaceID, b.SpaceID); cmp != 0 {
			return cmp
		}
		return strings.Compare(a.ObjectID, b.ObjectID)
	})

	for _, oref := range ordered {
		dv, ok := derived.Decisions[oref]
		if !ok || dv.Reason != "legacy_status_first_body_later" || dv.StoredStatus != pureengine.StatusAccepted {
			continue
		}
		ex := map[pureengine.PendingKind]bool{}
		for k := range excludedKinds[oref] {
			ex[k] = true
		}
		if sid := dv.Subject.CanonicalID(); sid != "" {
			for k := range excludedSubjects[sid] {
				ex[k] = true
			}
		}
		if len(ex) > 0 {
			switch {
			case ex[pureengine.PendingMalformedLinkRecovery]:
				plan.Skipped.MalformedLinks++
			case ex[pureengine.PendingDecisionConflict], ex[pureengine.PendingRootAssignmentConflict], ex[pureengine.PendingReviewStatusConflict]:
				plan.Skipped.CompetingHeads++
			case ex[pureengine.PendingMaterialEditAfterReview]:
				plan.Skipped.MaterialEditAfterReview++
			case ex[pureengine.PendingOwnershipTransferReview], ex[pureengine.PendingOwnerControlsConflict]:
				plan.Skipped.OwnershipChange++
			default:
				continue
			}
			continue
		}
		reachablePreds := transitivePredecessors(oref, supByRef)
		if sv, ok := derived.Subjects[dv.Subject.CanonicalID()]; ok {
			if len(sv.Heads) > 1 {
				plan.Skipped.CompetingHeads++
				continue
			}
			unlinked := false
			for _, m := range sv.Members {
				if m == oref {
					continue
				}
				mdv, mok := derived.Decisions[m]
				if !mok || mdv.DerivedStatus == pureengine.StatusProposed || mdv.DerivedStatus == pureengine.StatusRejected {
					continue
				}
				if !reachablePreds[m] && !transitivePredecessors(m, supByRef)[oref] {
					unlinked = true
					break
				}
			}
			if unlinked {
				plan.Skipped.CompetingHeads++
				continue
			}
		}
		if dv.Ref.Version == "" || strings.TrimSpace(dv.Title) == "" || (strings.TrimSpace(dv.Body) == "" && strings.TrimSpace(dv.Summary) == "") {
			plan.Skipped.IncompleteMaterial++
			continue
		}
		if repoFilter != "" && !repoMatchesFilter(dv.Subject.CanonicalRepoID, repoFilter, ambiguous) {
			plan.Skipped.RepoFiltered++
			continue
		}
		spName := oref.SpaceID
		if sp := st.space(oref.SpaceID); sp != nil {
			spName = sp.Name
		}
		var preds []pureengine.VersionRef
		for _, sid := range supByRef[oref] {
			pv := ""
			if pdv, ok := derived.Decisions[pureengine.ObjectRef{SpaceID: oref.SpaceID, ObjectID: sid}]; ok {
				pv = pdv.Ref.Version
			}
			preds = append(preds, pureengine.VersionRef{SpaceID: oref.SpaceID, ObjectID: sid, Version: pv})
		}
		dispSet := map[pureengine.VersionRef]bool{}
		for m := range reachablePreds {
			if pdv, ok := derived.Decisions[m]; ok && pdv.Reason == "legacy_status_first_body_later" && pdv.Ref.Version != "" {
				dispSet[pdv.Ref] = true
			}
		}
		var dispRevs []pureengine.VersionRef
		if len(dispSet) > 0 {
			dispRevs = make([]pureengine.VersionRef, 0, len(dispSet))
			for vr := range dispSet {
				dispRevs = append(dispRevs, vr)
			}
			slices.SortFunc(dispRevs, cmpVersionRef)
		}
		plan.Candidates = append(plan.Candidates, LegacyAdoptionCandidate{
			SpaceID:            oref.SpaceID,
			SpaceName:          spName,
			ObjectID:           oref.ObjectID,
			ExactVersion:       dv.Ref.Version,
			StoredStatus:       dv.StoredStatus,
			Title:              dv.Title,
			Summary:            dv.Summary,
			Repo:               dv.Subject.CanonicalRepoID,
			Areas:              dv.Subject.CanonicalAreas,
			Key:                dv.Subject.Key,
			Subject:            dv.Subject,
			Predecessors:       preds,
			PriorStatusChanges: append([]string(nil), dv.PriorReviewChanges...),
			DisputedRevisions:  dispRevs,
		})
	}
	if limit > 0 && len(plan.Candidates) > limit {
		plan.Candidates = plan.Candidates[:limit]
	}
	return plan, nil
}

// verifyLiveDecisionMaterialVersion re-checks right before writing a legacy adoption review
// that the candidate's pinned operative material version is still unchanged. Empty CRDT merge
// commits ("datasets": []) or non-operative metadata touches (e.g. modifiedAt) above exactVer
// do NOT count as material changes.
func verifyLiveDecisionMaterialVersion(c *Client, sp *Space, objID, exactVer string) bool {
	if sp == nil || objID == "" || exactVer == "" {
		return false
	}
	hist, err := c.ObjectHistory(sp.Id, objID, 15)
	if err != nil || len(hist.Changes) == 0 {
		return false
	}
	if hist.Changes[0].Version == exactVer {
		return true
	}
	found := false
	for _, ch := range hist.Changes {
		if ch.Version == exactVer {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	wh, ferr := fetchObjectWireHistory(c, sp.Id, objID, true)
	if ferr != nil {
		return false
	}
	ws := pureengine.WireSpaceInput{
		SpaceID:   sp.Id,
		Schema:    BuildSchemaMap(sp),
		Decisions: []pureengine.WireObjectHistory{wh},
	}
	stripDerivedCompatibilityStatusWrites(&ws)
	facts := pureengine.ExtractFacts(ws)
	ext := pureengine.ExtrinsicInputs{
		ReadableSpaces: map[string]pureengine.SpaceAccess{
			sp.Id: {CanRead: true, CanWrite: true, Role: pureengine.RoleOwner},
		},
		Verification: pureengine.VerificationMeta{
			HistoryComplete: map[string]bool{
				sp.Id:               true,
				sp.Id + "/" + objID: true,
			},
		},
	}
	derived, _ := pureengine.Project(facts, ext)
	dv, ok := derived.Decisions[pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: objID}]
	return ok && dv.Ref.Version == exactVer
}

// CommitLegacyAdoptionBatch records individual connect-review/v1 records for each
// displayed candidate whose current latest version still matches ExactVersion.
func CommitLegacyAdoptionBatch(c *Client, st *State, plan *LegacyAdoptionPlan, note string) (LegacyAdoptionResult, error) {
	var res LegacyAdoptionResult
	if err := checkReviewEnv(); err != nil {
		return res, err
	}
	if plan == nil || len(plan.Candidates) == 0 {
		return res, nil
	}
	if note == "" {
		note = "adopted legacy 0.3.0 decision"
	}

	soloBySpace := map[string]bool{}
	ensuredSpace := map[string]bool{}
	var touchedSpaces []*Space
	touchedSeen := map[string]bool{}

	for _, cand := range plan.Candidates {
		sp := st.space(cand.SpaceID)
		if sp == nil || !sp.ready() {
			res.Failed++
			continue
		}
		if !ensuredSpace[sp.Id] {
			if !sp.has("origin") {
				if err := ensureSingleBundle(c, sp, "origin"); err != nil {
					return res, err
				}
			}
			if !sp.has("review") {
				if err := ensureSingleBundle(c, sp, "review"); err != nil {
					return res, err
				}
			}
			shared, memberCount := isSpaceShared(c, sp)
			soloBySpace[sp.Id] = !shared && memberCount <= 1
			ensuredSpace[sp.Id] = true
		}

		// Re-verify the exact pinned operative material revision immediately before recording review
		// (ignoring empty CRDT merge commits or non-operative metadata touches above it).
		if !verifyLiveDecisionMaterialVersion(c, sp, cand.ObjectID, cand.ExactVersion) {
			res.SkippedChanged++
			continue
		}

		basis := pureengine.ReviewBasis{
			Action:             pureengine.ReviewActionAccept,
			TargetObjectID:     cand.ObjectID,
			TargetVersion:      cand.ExactVersion,
			Subject:            cand.Subject,
			SoloScope:          soloBySpace[sp.Id],
			Predecessors:       cand.Predecessors,
			PriorStatusChanges: cand.PriorStatusChanges,
			DisputedRevisions:  cand.DisputedRevisions,
		}
		revID, werr := writeConnectReviewRecord(
			c, sp, cand.ObjectID, pureengine.ReviewActionAccept, cand.ExactVersion, basis, pureengine.ActorHuman, note,
		)
		if werr != nil {
			res.Failed++
			continue
		}
		res.Adopted++
		if cand.StoredStatus != pureengine.StatusAccepted {
			_ = writeDerivedLegacyStatus(c, sp, cand.ObjectID, revID, pureengine.StatusAccepted)
		}
		if !touchedSeen[sp.Id] {
			touchedSeen[sp.Id] = true
			touchedSpaces = append(touchedSpaces, sp)
		}
	}

	if len(touchedSpaces) > 0 {
		derived, effects, perr := ProjectSpaces(c, st, ProjectOptions{Spaces: touchedSpaces})
		if perr == nil {
			for _, sp := range touchedSpaces {
				applyLegacyRepairEffects(c, sp, effects, "")
			}
			for _, cand := range plan.Candidates {
				if dv, ok := derived.Decisions[pureengine.ObjectRef{SpaceID: cand.SpaceID, ObjectID: cand.ObjectID}]; ok && dv.Applicability == pureengine.ApplicabilityCurrent {
					res.VerifiedCurrent++
				}
			}
		}
	}
	return res, nil
}

func reviewAdoptLegacy(c *Client, st *State, args []string) error {
	fs, _ := parseArgs("review adopt-legacy", args, func(fs *flag.FlagSet) {
		spaceFlag(fs)
		fs.String("repo", "", "filter candidates by repo id")
		fs.Int("limit", 0, "maximum candidates to adopt (0 = all eligible)")
		fs.String("note", "adopted legacy 0.3.0 decision", "review note stored on each connect-review/v1 record")
		fs.Bool("dry-run", false, "preview eligible and skipped legacy Decisions without writing")
		fs.Bool("yes", false, "skip interactive confirmation prompt")
		fs.Bool("json", false, "output plan/result as JSON")
	})
	spaces, err := reviewTargetSpaces(st, fs.Lookup("space").Value.String())
	if err != nil {
		return err
	}
	repoFilter := strings.TrimSpace(fs.Lookup("repo").Value.String())
	limit := 0
	_, _ = fmt.Sscanf(fs.Lookup("limit").Value.String(), "%d", &limit)
	note := fs.Lookup("note").Value.String()
	dryRun := fs.Lookup("dry-run").Value.String() == "true"
	yes := fs.Lookup("yes").Value.String() == "true"
	asJSON := fs.Lookup("json").Value.String() == "true"

	plan, err := collectLegacyAdoptionPlan(c, st, spaces, repoFilter, limit)
	if err != nil {
		return err
	}
	if asJSON && dryRun {
		b, _ := json.MarshalIndent(plan, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	if !asJSON {
		fmt.Printf("Legacy 0.3.0 adoption preview (%d eligible):\n", len(plan.Candidates))
		for _, cand := range plan.Candidates {
			fmt.Printf("  %s/%s@%s  repo=%s  areas=[%s]  key=%s  %s\n",
				cand.SpaceID, cand.ObjectID, cand.ExactVersion, cand.Repo, strings.Join(cand.Areas, ","), cand.Key, cand.Title)
		}
		fmt.Printf("Skipped: malformed_links=%d competing_heads=%d material_edit_after_review=%d ownership_change=%d incomplete_material=%d repo_filtered=%d proposals_left_alone=%d superseded_left_alone=%d\n",
			plan.Skipped.MalformedLinks,
			plan.Skipped.CompetingHeads,
			plan.Skipped.MaterialEditAfterReview,
			plan.Skipped.OwnershipChange,
			plan.Skipped.IncompleteMaterial,
			plan.Skipped.RepoFiltered,
			plan.Skipped.ProposalsLeftAlone,
			plan.Skipped.SupersededLeftAlone,
		)
	}
	if dryRun || len(plan.Candidates) == 0 {
		return nil
	}
	if !yes {
		fi, serr := os.Stdin.Stat()
		if serr != nil || fi.Mode()&os.ModeCharDevice == 0 {
			return fmt.Errorf("refusing non-interactive batch adoption without --yes (or run with --dry-run to preview)")
		}
		fmt.Printf("Adopt %d legacy Decision revision(s) with individual connect-review/v1 records? [y/N]: ", len(plan.Candidates))
		reader := bufio.NewReader(os.Stdin)
		line, _ := reader.ReadString('\n')
		ans := strings.ToLower(strings.TrimSpace(line))
		if ans != "y" && ans != "yes" {
			fmt.Println("Aborted.")
			return nil
		}
	}
	res, err := CommitLegacyAdoptionBatch(c, st, plan, note)
	if err != nil {
		return err
	}
	if asJSON {
		b, _ := json.MarshalIndent(map[string]any{"plan": plan, "result": res}, "", "  ")
		fmt.Println(string(b))
		return nil
	}
	fmt.Printf("adopted %d, skipped_changed %d, failed %d, verified_current %d\n",
		res.Adopted, res.SkippedChanged, res.Failed, res.VerifiedCurrent)
	return nil
}

func reviewConfirmTerms(c *Client, st *State, args []string) error {
	fs, _ := parseArgs("review confirm-terms", args, func(fs *flag.FlagSet) {
		spaceFlag(fs)
		fs.String("project", "", "project scope key (default: current directory)")
		fs.String("reviewers", "", "comma-separated reviewer account IDs, or 'default'")
		fs.String("authors", "", "comma-separated author account IDs, or 'default'")
		fs.String("repo-ids", "", "comma-separated canonical repo IDs/aliases to confirm on agents-project/v1")
		fs.Bool("confirm-local", true, "also confirm this project route locally in /v1/local on this device")
	})
	spaceVal := strings.TrimSpace(fs.Lookup("space").Value.String())
	if spaceVal == "" {
		return fmt.Errorf("review confirm-terms requires --space <project-space> (refusing default private Agents space; D4)")
	}
	sp, err := st.pick(spaceVal)
	if err != nil {
		return err
	}
	if sp.Id == st.Private || sp.Kind == kindPrivate || sp.Id == st.OwnerArchive || sp.Kind == kindOwnerArchive {
		return fmt.Errorf("review confirm-terms refuses private/archive space %q; specify a project/collab space (D4)", sp.Name)
	}
	info, err := c.GetSpace(sp.Id)
	if err != nil {
		return err
	}
	members, _ := c.Members(sp.Id)
	ownerID, isOneToOne := resolveSpaceOwner(info, members)
	if isOneToOne {
		return fmt.Errorf("1-1 space %s is ownerless and uses default reviewers/authors", sp.Name)
	}
	if ownerID == "" {
		ownerID = st.Identity
	}
	term := spaceOwnerTermID(sp.Id, ownerID)

	cwd, _ := os.Getwd()
	projScope := strings.TrimSpace(fs.Lookup("project").Value.String())
	if projScope == "" {
		if ri, rerr := ResolveCanonicalRepo(cwd, false); rerr == nil && ri.DisplayName != "" {
			projScope = ri.DisplayName
		} else {
			projScope = resolveScope(cwd)
		}
	}
	projID, err := ensureProject(c, sp, projScope)
	if err != nil {
		return err
	}

	patchKV := map[string]any{"ownerTerm": term}
	if revStr := strings.TrimSpace(fs.Lookup("reviewers").Value.String()); revStr != "" {
		if revStr == "default" {
			patchKV["reviewers"] = []string{"default"}
		} else {
			patchKV["reviewers"] = splitCSV(revStr)
		}
	}
	if authStr := strings.TrimSpace(fs.Lookup("authors").Value.String()); authStr != "" {
		if authStr == "default" {
			patchKV["authors"] = []string{"default"}
		} else {
			patchKV["authors"] = splitCSV(authStr)
		}
	}
	var repoIds []string
	if repoStr := strings.TrimSpace(fs.Lookup("repo-ids").Value.String()); repoStr != "" {
		for _, raw := range splitCSV(repoStr) {
			if norm := normalizeRepoIDInput(raw); norm != "" && !slices.Contains(repoIds, norm) {
				repoIds = append(repoIds, norm)
			}
		}
		patchKV["repoIds"] = repoIds
	}

	if len(patchKV) == 1 {
		// Default confirmation: confirm default reviewers & authors for current ownerTerm.
		patchKV["reviewers"] = []string{"default"}
		patchKV["authors"] = []string{"default"}
	}

	res, err := c.SetPropertiesWithResult(sp.Id, projID, sp.owner("project"), props(sp, "project", patchKV))
	if err != nil {
		return err
	}
	bindRev := res.ChangeId
	if bindRev == "" {
		if hist, herr := c.ObjectHistory(sp.Id, projID, 5); herr == nil && len(hist.Changes) > 0 {
			bindRev = hist.Changes[0].Version
		}
	}
	if len(repoIds) > 0 && fs.Lookup("confirm-local").Value.String() == "true" {
		if err := saveLocalRoutingConfirmation(c, pureengine.LocalBindingConfirmation{
			SpaceID:         sp.Id,
			ProjectID:       projID,
			CanonicalRepoID: repoIds[0],
			OwnerTerm:       term,
			BindingRevision: bindRev,
			Confirmed:       true,
		}); err != nil {
			return err
		}
	}
	fmt.Printf("confirmed ownerTerm %s on project %s (%s/%s, rev %s)\n", term, projScope, sp.Id, projID, bindRev)
	return nil
}

type duplicateLearningRef struct {
	Ref       string `json:"ref"`
	Title     string `json:"title"`
	Repo      string `json:"repo,omitempty"`
	Kind      string `json:"kind,omitempty"`
	CreatedAt int64  `json:"createdAt,omitempty"`
}

type duplicateCluster struct {
	Keeper    duplicateLearningRef   `json:"keeper"`
	Redundant []duplicateLearningRef `json:"redundant"`
}

func reviewDuplicates(c *Client, st *State, args []string) error {
	fs := flag.NewFlagSet("review duplicates", flag.ContinueOnError)
	spFlag := fs.String("space", "", "limit scan to one space")
	repoFlag := fs.String("repo", "", "filter active Learnings by repo")
	limitFlag := fs.Int("limit", 20, "max clusters to print (0 = all)")
	jsonFlag := fs.Bool("json", false, "output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	spaces, err := reviewTargetSpaces(st, *spFlag)
	if err != nil {
		return err
	}
	derived, _, err := ProjectSpaces(c, st, ProjectOptions{Spaces: spaces})
	if err != nil {
		return err
	}

	ambiguous := map[string]bool{}
	hostByOwnerName := map[string]string{}
	if *repoFlag != "" {
		for _, lv := range derived.Learnings {
			if lv.Repo != "" {
				recordHostOwnerName(hostByOwnerName, ambiguous, lv.Repo)
			}
		}
	}

	type cand struct {
		lv  pureengine.LearningView
		sig pureengine.TopicSig
	}
	var cands []cand
	for _, lv := range derived.Learnings {
		if lv.AccessDenied || lv.AuthorExcluded || lv.Stale || lv.Applicability != pureengine.ApplicabilityCurrent {
			continue
		}
		if *repoFlag != "" && !repoMatchesConfirmed(lv.Repo, *repoFlag, ambiguous) {
			continue
		}
		cands = append(cands, cand{
			lv:  lv,
			sig: pureengine.PrecomputeTopicSig(lv.Key, lv.Title, lv.Summary),
		})
	}
	// Sort deterministically: (SpaceID, CreatedAt desc, ObjectID) so newest copy is keeper.
	slices.SortFunc(cands, func(a, b cand) int {
		if cmp := strings.Compare(a.lv.Ref.SpaceID, b.lv.Ref.SpaceID); cmp != 0 {
			return cmp
		}
		if a.lv.CreatedAt != b.lv.CreatedAt {
			if a.lv.CreatedAt > b.lv.CreatedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(a.lv.Ref.ObjectID, b.lv.Ref.ObjectID)
	})

	used := make([]bool, len(cands))
	var clusters []duplicateCluster
	redundantTotal := 0
	for i := range cands {
		if used[i] {
			continue
		}
		var red []duplicateLearningRef
		for j := i + 1; j < len(cands); j++ {
			if used[j] || cands[j].lv.Ref.SpaceID != cands[i].lv.Ref.SpaceID {
				continue
			}
			if pureengine.IsNearDuplicateTopic(cands[i].sig, cands[j].sig) {
				used[j] = true
				lv := cands[j].lv
				red = append(red, duplicateLearningRef{
					Ref:       lv.Ref.SpaceID + "/" + lv.Ref.ObjectID,
					Title:     lv.Title,
					Repo:      lv.Repo,
					Kind:      lv.Kind,
					CreatedAt: lv.CreatedAt,
				})
			}
		}
		if len(red) > 0 {
			used[i] = true
			klv := cands[i].lv
			clusters = append(clusters, duplicateCluster{
				Keeper: duplicateLearningRef{
					Ref:       klv.Ref.SpaceID + "/" + klv.Ref.ObjectID,
					Title:     klv.Title,
					Repo:      klv.Repo,
					Kind:      klv.Kind,
					CreatedAt: klv.CreatedAt,
				},
				Redundant: red,
			})
			redundantTotal += len(red)
		}
	}

	slices.SortFunc(clusters, func(a, b duplicateCluster) int {
		if len(a.Redundant) != len(b.Redundant) {
			return len(b.Redundant) - len(a.Redundant)
		}
		return strings.Compare(a.Keeper.Title, b.Keeper.Title)
	})

	shown := clusters
	if *limitFlag > 0 && len(shown) > *limitFlag {
		shown = shown[:*limitFlag]
	}

	if *jsonFlag {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"activeLearnings": len(cands),
			"clustersTotal":   len(clusters),
			"redundantTotal":  redundantTotal,
			"clusters":        shown,
		})
	}

	fmt.Printf("Found %d duplicate cluster(s) across %d active Learnings (%d redundant copies)\n", len(clusters), len(cands), redundantTotal)
	for idx, cl := range shown {
		fmt.Printf("\n[%d] (%d copies) keep: %s\n    %s\n", idx+1, len(cl.Redundant)+1, cl.Keeper.Ref, cl.Keeper.Title)
		for _, r := range cl.Redundant {
			fmt.Printf("    dup:  %s\n          %s\n", r.Ref, r.Title)
		}
	}
	if len(shown) < len(clusters) {
		fmt.Printf("\n(%d more cluster(s) omitted; pass --limit 0 to show all)\n", len(clusters)-len(shown))
	}
	return nil
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func parseReviewRefPinned(st *State, spaceFlagVal, ref string) (spaceID, objID, pinnedVersion string, err error) {
	ref = strings.TrimSpace(ref)
	if at := strings.IndexByte(ref, '@'); at >= 0 {
		pinnedVersion = strings.TrimSpace(ref[at+1:])
		ref = ref[:at]
	}
	if strings.HasPrefix(ref, "any://o/") {
		return parseSpaceId(ref), parseObjectId(ref), pinnedVersion, nil
	}
	if slash := strings.IndexByte(ref, '/'); slash > 0 && slash+1 < len(ref) {
		return ref[:slash], ref[slash+1:], pinnedVersion, nil
	}
	sp, err := st.pick(spaceFlagVal)
	if err != nil {
		return "", "", "", err
	}
	return sp.Id, parseObjectId(ref), pinnedVersion, nil
}
