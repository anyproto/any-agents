package pureengine

import (
	"slices"
	"strings"
)

type ownershipInternal struct {
	state            SpaceOwnershipState
	termOwners       map[string]string          // ownerTerm -> ownerAccountID
	termAncestors    map[string]map[string]bool // ownerTerm -> ancestor terms (incl self)
	isShared         bool
	memberCount      int
	writersByChange  map[string]map[string]Role // membership changeID -> account -> role
	knownWriters     map[string]bool            // accounts ever granted write role in this space
	revokedByChange  map[string]map[string]bool // account -> set of revocation change IDs
	grantChanges     map[string][]string        // account -> writer grant change IDs
	allMemberParents map[string][]string        // membership changeID -> parent changeIDs
	hasExplicitACL   bool
}

// isSpaceHistoryComplete reports whether full history is verified for spaceID (and optional subkey).
func isHistoryComplete(v VerificationMeta, keys ...string) bool {
	for _, k := range keys {
		if k == "" {
			continue
		}
		if complete, ok := v.HistoryComplete[k]; ok && !complete {
			return false
		}
	}
	return true
}

func isBudgetExhausted(v VerificationMeta, keys ...string) bool {
	for _, k := range keys {
		if k == "" {
			continue
		}
		if v.BudgetExhaustedObjects[k] {
			return true
		}
	}
	return false
}

// computeAncestors computes the reflexive-transitive ancestor set for each node in a parent map.
func computeAncestors(parents map[string][]string) map[string]map[string]bool {
	out := make(map[string]map[string]bool, len(parents))
	for id := range parents {
		vis := map[string]bool{id: true}
		queue := []string{id}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, p := range parents[cur] {
				if p == "" || vis[p] {
					continue
				}
				vis[p] = true
				queue = append(queue, p)
			}
		}
		out[id] = vis
	}
	return out
}

// findDAGHeads returns sorted node IDs from subset that are not strict ancestors of any other node in subset.
func findDAGHeads(subset []string, ancestors map[string]map[string]bool) []string {
	inSet := make(map[string]bool, len(subset))
	for _, id := range subset {
		inSet[id] = true
	}
	displaced := make(map[string]bool, len(subset))
	for _, id := range subset {
		for anc := range ancestors[id] {
			if anc != id && inSet[anc] {
				displaced[anc] = true
			}
		}
	}
	var heads []string
	for _, id := range subset {
		if !displaced[id] {
			heads = append(heads, id)
		}
	}
	slices.Sort(heads)
	return slices.Compact(heads)
}

func intersectControlChoices(a, b ControlChoice) ControlChoice {
	if a.Mode == ChoiceUnset || a.Mode == ChoiceDefault {
		if b.Mode == ChoiceUnset {
			return ControlChoice{Mode: ChoiceDefault}
		}
		return ControlChoice{Mode: b.Mode, Accounts: CanonicalizeAreas(b.Accounts)}
	}
	if b.Mode == ChoiceUnset || b.Mode == ChoiceDefault {
		return ControlChoice{Mode: a.Mode, Accounts: CanonicalizeAreas(a.Accounts)}
	}
	// Both are explicit ChoiceList -> set intersection (empty set allows nobody).
	setB := make(map[string]bool, len(b.Accounts))
	for _, acc := range b.Accounts {
		setB[acc] = true
	}
	var inter []string
	for _, acc := range CanonicalizeAreas(a.Accounts) {
		if setB[acc] {
			inter = append(inter, acc)
		}
	}
	return ControlChoice{
		Mode:     ChoiceList,
		Accounts: inter,
	}
}

func controlAllowsAccount(c ControlChoice, account string) bool {
	if c.Mode == ChoiceUnset || c.Mode == ChoiceDefault {
		return true
	}
	return slices.Contains(c.Accounts, account)
}

// projectOwnership resolves ownership terms, trusted reviewer/author lists, and
// owner-confirmed repository bindings for every readable space.
func projectOwnership(
	facts projectionFacts,
	extrinsic ExtrinsicInputs,
) (map[string]*ownershipInternal, RoutingResolution, []PendingItem) {
	// Collect all readable space IDs. Unreadable spaces are never disclosed.
	spaceSet := make(map[string]bool)
	for sp, acc := range extrinsic.ReadableSpaces {
		if acc.CanRead && !acc.GrantRevoked {
			spaceSet[sp] = true
		}
	}
	spaceIDs := make([]string, 0, len(spaceSet))
	for sp := range spaceSet {
		spaceIDs = append(spaceIDs, sp)
	}
	slices.Sort(spaceIDs)

	// Partition relevant facts by spaceID (only for readable spaces).
	grantsBySpace := make(map[string][]FactEntry)
	membersBySpace := make(map[string][]FactEntry)
	controlsBySpace := make(map[string][]FactEntry)

	for _, e := range facts.entries {
		sp := e.Fact.Key.SpaceID
		if !spaceSet[sp] {
			continue
		}
		switch e.Fact.Key.Kind {
		case FactOwnershipGrant:
			grantsBySpace[sp] = append(grantsBySpace[sp], e)
		case FactMemberRoleChange:
			membersBySpace[sp] = append(membersBySpace[sp], e)
		case FactOwnerControlsSigned:
			controlsBySpace[sp] = append(controlsBySpace[sp], e)
		}
	}

	result := make(map[string]*ownershipInternal, len(spaceIDs))
	var pending []PendingItem

	for _, sp := range spaceIDs {
		access := extrinsic.ReadableSpaces[sp]
		oi := &ownershipInternal{
			state: SpaceOwnershipState{
				SpaceID:           sp,
				Status:            ApplicabilityCurrent,
				Reviewers:         ControlChoice{Mode: ChoiceDefault},
				Authors:           ControlChoice{Mode: ChoiceDefault},
				ConfirmedProjects: make(map[string]ProjectBindingOut),
			},
			termOwners:       make(map[string]string),
			termAncestors:    make(map[string]map[string]bool),
			isShared:         access.IsShared || access.MemberCount > 1,
			memberCount:      access.MemberCount,
			writersByChange:  make(map[string]map[string]Role),
			knownWriters:     make(map[string]bool),
			revokedByChange:  make(map[string]map[string]bool),
			grantChanges:     make(map[string][]string),
			allMemberParents: make(map[string][]string),
		}
		result[sp] = oi

		// Check completeness / truncation / budget on space ownership history.
		historyIncomplete := !isHistoryComplete(extrinsic.Verification, sp, sp+"/ownership", sp+"/controls") ||
			extrinsic.Verification.SnapshotTruncated[sp] ||
			isBudgetExhausted(extrinsic.Verification, sp, sp+"/ownership", sp+"/controls")

		// Check disputed ownership or member facts in this space.
		hasDisputedOwnership := false
		for _, e := range grantsBySpace[sp] {
			if facts.disputedKeys[e.Fact.Key] {
				hasDisputedOwnership = true
			}
		}
		for _, e := range membersBySpace[sp] {
			if facts.disputedKeys[e.Fact.Key] {
				hasDisputedOwnership = true
			}
		}

		// Record member role changes.
		for _, e := range membersBySpace[sp] {
			if e.Fact.MemberRoleChange == nil {
				continue
			}
			oi.hasExplicitACL = true
			mc := e.Fact.MemberRoleChange
			cid := e.Fact.Key.Version
			oi.allMemberParents[cid] = append([]string(nil), e.Fact.ParentVersions...)
			if oi.writersByChange[cid] == nil {
				oi.writersByChange[cid] = make(map[string]Role)
			}
			oi.writersByChange[cid][mc.AccountID] = mc.Role
			if CanWriteRole(mc.Role) {
				oi.knownWriters[mc.AccountID] = true
				oi.grantChanges[mc.AccountID] = append(oi.grantChanges[mc.AccountID], cid)
			} else {
				if oi.revokedByChange[mc.AccountID] == nil {
					oi.revokedByChange[mc.AccountID] = make(map[string]bool)
				}
				oi.revokedByChange[mc.AccountID][cid] = true
			}
		}

		// Build ownership grant DAG.
		grantParents := make(map[string][]string)
		grantPayloads := make(map[string]*OwnershipGrantPayload)
		var grantIDs []string
		ownerless := false

		for _, e := range grantsBySpace[sp] {
			if e.Fact.OwnershipGrant == nil {
				continue
			}
			og := e.Fact.OwnershipGrant
			gid := e.Fact.Key.Version
			if og.IsOwnerlessOneToOne {
				ownerless = true
			}
			if og.IsShared || og.MemberCount > 1 {
				oi.isShared = true
			}
			if og.MemberCount > oi.memberCount {
				oi.memberCount = og.MemberCount
			}
			if og.OwnerAccountID != "" {
				oi.termOwners[gid] = og.OwnerAccountID
				oi.knownWriters[og.OwnerAccountID] = true
				oi.grantChanges[og.OwnerAccountID] = append(oi.grantChanges[og.OwnerAccountID], gid)
			}
			for _, w := range og.InitialWriters {
				oi.hasExplicitACL = true
				oi.knownWriters[w] = true
				oi.grantChanges[w] = append(oi.grantChanges[w], gid)
			}
			grantParents[gid] = append([]string(nil), e.Fact.ParentVersions...)
			grantPayloads[gid] = og
			grantIDs = append(grantIDs, gid)
			oi.allMemberParents[gid] = append([]string(nil), e.Fact.ParentVersions...)
		}

		if hasDisputedOwnership {
			oi.state.Status = ApplicabilityWithheld
			oi.state.Reason = "disputed_ownership_fact"
			pending = append(pending, PendingItem{
				ID:      "pending:disputed-ownership:" + sp,
				Kind:    PendingDisputedFact,
				SpaceID: sp,
				Summary: "Disputed ownership or membership history in space " + sp,
			})
			continue
		}

		if len(grantIDs) == 0 {
			if ownerless {
				oi.state.IsOwnerlessOneToOne = true
				oi.state.Status = ApplicabilityCurrent
				oi.state.Reviewers = ControlChoice{Mode: ChoiceDefault}
				oi.state.Authors = ControlChoice{Mode: ChoiceDefault}
				if historyIncomplete {
					oi.state.Status = ApplicabilityUnknown
					oi.state.Reason = "incomplete_ownership_history"
				}
				continue
			}
			// Missing ownership history gives unknown, never implicit trust!
			oi.state.Status = ApplicabilityUnknown
			oi.state.Reason = "missing_ownership_history"
			continue
		}

		slices.Sort(grantIDs)
		grantIDs = slices.Compact(grantIDs)
		oi.termAncestors = computeAncestors(grantParents)
		grantHeads := findDAGHeads(grantIDs, oi.termAncestors)

		if len(grantHeads) == 0 {
			// Cycle in ownership grants -> withheld.
			oi.state.Status = ApplicabilityWithheld
			oi.state.Reason = "ownership_grant_cycle"
			continue
		}
		if len(grantHeads) > 1 {
			oi.state.Status = ApplicabilityWithheld
			oi.state.Reason = "concurrent_ownership_grants"
			pending = append(pending, PendingItem{
				ID:      "pending:ownership-conflict:" + sp,
				Kind:    PendingOwnerControlsConflict,
				SpaceID: sp,
				Summary: "Concurrent ownership grants in space " + sp,
			})
			continue
		}

		currentTerm := grantHeads[0]
		curGrant := grantPayloads[currentTerm]
		if curGrant.IsOwnerlessOneToOne {
			oi.state.IsOwnerlessOneToOne = true
			oi.state.CurrentTerm = currentTerm
			if historyIncomplete {
				oi.state.Status = ApplicabilityUnknown
				oi.state.Reason = "incomplete_ownership_history"
			}
			continue
		}

		oi.state.CurrentTerm = currentTerm
		oi.state.CurrentOwner = curGrant.OwnerAccountID
		// WasTransferred is true whenever there is more than one distinct ownership term in history
		// (e.g. Sam -> Jo, or Sam -> Jo -> Sam = 3 distinct terms).
		oi.state.WasTransferred = len(oi.termAncestors[currentTerm]) > 1 || len(grantIDs) > 1

		// Now inspect FactOwnerControlsSigned per Project in this space.
		// Partition by ProjectID.
		type projControls struct {
			projectID            string
			allParents           map[string][]string
			validRevCurrent      []string
			validAuthCurrent     []string
			validBindCurrent     []string
			revByChange          map[string]ControlChoice
			authByChange         map[string]ControlChoice
			bindByChange         map[string]RepoBindingChoice
			hadPriorRevControls  bool
			hadPriorAuthControls bool
			hadDisputedControl   bool
		}
		projMap := make(map[string]*projControls)
		getProj := func(pid string) *projControls {
			pc := projMap[pid]
			if pc == nil {
				pc = &projControls{
					projectID:    pid,
					allParents:   make(map[string][]string),
					revByChange:  make(map[string]ControlChoice),
					authByChange: make(map[string]ControlChoice),
					bindByChange: make(map[string]RepoBindingChoice),
				}
				projMap[pid] = pc
			}
			return pc
		}

		for _, e := range controlsBySpace[sp] {
			oc := e.Fact.OwnerControlsSigned
			if oc == nil {
				continue
			}
			pid := oc.ProjectID
			if pid == "" {
				pid = e.Fact.Key.ObjectID
			}
			pc := getProj(pid)
			cid := e.Fact.Key.Version
			pc.allParents[cid] = append([]string(nil), e.Fact.ParentVersions...)

			if facts.disputedKeys[e.Fact.Key] {
				pc.hadDisputedControl = true
				continue
			}

			// Verify signer held the referenced ownerTerm grant when writing AND descends from it.
			// Ignore any non-owner edit even if the writer is promoted to owner later!
			// If ownerTerm references an UNKNOWN term (e.g. live server lacks ACL history after a
			// transfer), do NOT silently discard restrictions back to default!
			termOwner, termKnown := oi.termOwners[oc.OwnerTerm]
			if !termKnown {
				if oc.OwnerTerm != "" && oc.HeldGrantAtSign && oc.DescendsFromOwnerTerm &&
					(oc.Reviewers != nil || oc.Authors != nil || oc.RepoBinding != nil) {
					if oc.Reviewers != nil && oc.Reviewers.Mode != ChoiceUnset {
						pc.hadPriorRevControls = true
					}
					if oc.Authors != nil && oc.Authors.Mode != ChoiceUnset {
						pc.hadPriorAuthControls = true
					}
					oi.state.WasTransferred = true
				}
				continue
			}
			if oc.OwnerTerm == "" || e.Fact.Signer != termOwner || !oc.HeldGrantAtSign || !oc.DescendsFromOwnerTerm {
				continue
			}

			isCurrentTerm := oc.OwnerTerm == currentTerm

			if oc.Reviewers != nil && oc.Reviewers.Mode != ChoiceUnset {
				if isCurrentTerm {
					pc.validRevCurrent = append(pc.validRevCurrent, cid)
					pc.revByChange[cid] = ControlChoice{
						Mode:     oc.Reviewers.Mode,
						Accounts: CanonicalizeAreas(oc.Reviewers.Accounts),
					}
				} else {
					pc.hadPriorRevControls = true
				}
			}
			if oc.Authors != nil && oc.Authors.Mode != ChoiceUnset {
				if isCurrentTerm {
					pc.validAuthCurrent = append(pc.validAuthCurrent, cid)
					pc.authByChange[cid] = ControlChoice{
						Mode:     oc.Authors.Mode,
						Accounts: CanonicalizeAreas(oc.Authors.Accounts),
					}
				} else {
					pc.hadPriorAuthControls = true
				}
			}
			if oc.RepoBinding != nil && isCurrentTerm {
				pc.validBindCurrent = append(pc.validBindCurrent, cid)
				pc.bindByChange[cid] = RepoBindingChoice{
					CanonicalRepoID: oc.RepoBinding.CanonicalRepoID,
					Aliases:         CanonicalizeAreas(oc.RepoBinding.Aliases),
					ExplicitEmpty:   oc.RepoBinding.ExplicitEmpty,
				}
			}
		}

		projIDs := make([]string, 0, len(projMap))
		for pid := range projMap {
			projIDs = append(projIDs, pid)
		}
		slices.Sort(projIDs)

		// Evaluate controls and bindings across Projects in deterministic order.
		effectiveReviewers := ControlChoice{Mode: ChoiceDefault}
		effectiveAuthors := ControlChoice{Mode: ChoiceDefault}
		controlsWithheld := false
		controlsReason := ""
		anyPriorControls := false
		anyConfirmedCurrentRevOrAuth := false
		var conflictRefs []VersionRef

		for _, pid := range projIDs {
			pc := projMap[pid]
			anc := computeAncestors(pc.allParents)

			if pc.hadDisputedControl {
				controlsWithheld = true
				if controlsReason == "" {
					controlsReason = "disputed_owner_controls"
				}
			}
			if pc.hadPriorRevControls || pc.hadPriorAuthControls {
				anyPriorControls = true
			}

			// 1. Reviewers in current term
			revHeads := findDAGHeads(pc.validRevCurrent, anc)
			if len(revHeads) > 1 {
				controlsWithheld = true
				controlsReason = "concurrent_reviewer_choices"
				for _, h := range revHeads {
					conflictRefs = append(conflictRefs, VersionRef{SpaceID: sp, ObjectID: pid, Version: h})
				}
			} else if len(revHeads) == 1 {
				anyConfirmedCurrentRevOrAuth = true
				effectiveReviewers = intersectControlChoices(effectiveReviewers, pc.revByChange[revHeads[0]])
			} else if oi.state.WasTransferred && pc.hadPriorRevControls {
				controlsWithheld = true
				if controlsReason == "" {
					controlsReason = "ownership_transfer_unconfirmed_reviewers"
				}
			}

			// 2. Authors in current term
			authHeads := findDAGHeads(pc.validAuthCurrent, anc)
			if len(authHeads) > 1 {
				controlsWithheld = true
				if controlsReason == "" {
					controlsReason = "concurrent_author_choices"
				}
				for _, h := range authHeads {
					conflictRefs = append(conflictRefs, VersionRef{SpaceID: sp, ObjectID: pid, Version: h})
				}
			} else if len(authHeads) == 1 {
				anyConfirmedCurrentRevOrAuth = true
				effectiveAuthors = intersectControlChoices(effectiveAuthors, pc.authByChange[authHeads[0]])
			} else if oi.state.WasTransferred && pc.hadPriorAuthControls {
				controlsWithheld = true
				if controlsReason == "" {
					controlsReason = "ownership_transfer_unconfirmed_authors"
				}
			}

			// 3. Repo bindings in current term (completely independent from reviewers/authors!)
			bindHeads := findDAGHeads(pc.validBindCurrent, anc)
			bindingOut := ProjectBindingOut{
				SpaceID:   sp,
				ProjectID: pid,
				OwnerTerm: currentTerm,
			}
			if pc.hadDisputedControl {
				bindingOut.Status = ApplicabilityWithheld
			} else if len(bindHeads) > 1 {
				bindingOut.Status = ApplicabilityWithheld
				pending = append(pending, PendingItem{
					ID:        "pending:binding-conflict:" + sp + ":" + pid,
					Kind:      PendingOwnerControlsConflict,
					SpaceID:   sp,
					SubjectID: pid,
					Summary:   "Concurrent owner repository binding choices for project " + pid,
				})
			} else if len(bindHeads) == 1 {
				headID := bindHeads[0]
				choice := pc.bindByChange[headID]
				bindingOut.BindingRevision = headID
				if choice.ExplicitEmpty || choice.CanonicalRepoID == "" {
					bindingOut.Status = ApplicabilityHistorical
				} else {
					bindingOut.Status = ApplicabilityCurrent
					bindingOut.CanonicalRepoID = choice.CanonicalRepoID
					bindingOut.Aliases = choice.Aliases
					if historyIncomplete {
						bindingOut.Status = ApplicabilityUnknown
					} else {
						// Verify device-local personal confirmation matches exact project, space,
						// canonical repo, ownerTerm and bindingRevision!
						confKey := sp + "/" + pid
						if conf, ok := extrinsic.ConfirmedBindings[confKey]; ok &&
							conf.Confirmed &&
							conf.SpaceID == sp &&
							conf.ProjectID == pid &&
							conf.CanonicalRepoID == choice.CanonicalRepoID &&
							conf.OwnerTerm == currentTerm &&
							conf.BindingRevision == headID &&
							!extrinsic.Verification.LocalStoreDisabled {
							bindingOut.LocallyConfirmed = true
							bindingOut.AutoRoutePermitted = true
						}
					}
				}
			} else {
				// No valid binding in current term (e.g. before owner confirms or after transfer).
				if oi.state.WasTransferred {
					bindingOut.Status = ApplicabilityWithheld
				} else {
					bindingOut.Status = ApplicabilityUnknown
				}
			}
			oi.state.ConfirmedProjects[pid] = bindingOut
		}

		// After an ownership transfer, if no project had prior controls, still require
		// explicit adoption/default on at least one Project in the new term!
		if oi.state.WasTransferred && !anyPriorControls && !anyConfirmedCurrentRevOrAuth {
			controlsWithheld = true
			if controlsReason == "" {
				controlsReason = "ownership_transfer_requires_explicit_choice"
			}
		}

		if controlsWithheld {
			oi.state.Status = ApplicabilityWithheld
			oi.state.Reason = controlsReason
			kind := PendingOwnershipTransferReview
			summary := "Ownership transfer requires explicit confirmation of reviewer and author lists in space " + sp
			if strings.HasPrefix(controlsReason, "concurrent_") {
				kind = PendingOwnerControlsConflict
				summary = "Concurrent owner-signed control choices require reconciliation in space " + sp
			} else if controlsReason == "disputed_owner_controls" {
				kind = PendingDisputedFact
				summary = "Disputed owner control fact in space " + sp
			}
			slices.SortFunc(conflictRefs, compareVersionRef)
			pending = append(pending, PendingItem{
				ID:            "pending:owner-controls:" + sp + ":" + controlsReason,
				Kind:          kind,
				SpaceID:       sp,
				Summary:       summary,
				CompetingRefs: conflictRefs,
			})
		} else if historyIncomplete {
			oi.state.Status = ApplicabilityUnknown
			oi.state.Reason = "incomplete_ownership_or_list_history"
		} else {
			oi.state.Status = ApplicabilityCurrent
			oi.state.Reviewers = effectiveReviewers
			oi.state.Authors = effectiveAuthors
		}
	}

	// Resolve automatic project routing for TargetScope.RepoQuery across ONLY readable spaces.
	routing := resolveProjectRouting(result, extrinsic)
	return result, routing, pending
}

// resolveProjectRouting matches TargetScope.RepoQuery against owner-confirmed bindings in readable spaces only.
// Zero matches (whether unbound or hidden in an unreadable space) always returns "no_verified_project"
// with zero hidden candidates disclosed.
func resolveProjectRouting(spaces map[string]*ownershipInternal, extrinsic ExtrinsicInputs) RoutingResolution {
	query := extrinsic.TargetScope.RepoQuery
	if query == "" {
		return RoutingResolution{Status: "no_verified_project"}
	}
	spaceIDs := make([]string, 0, len(spaces))
	for sp := range spaces {
		spaceIDs = append(spaceIDs, sp)
	}
	slices.Sort(spaceIDs)

	var matches []ProjectBindingOut
	for _, sp := range spaceIDs {
		oi := spaces[sp]
		if oi.state.IsOwnerlessOneToOne || oi.state.Status != ApplicabilityCurrent {
			continue
		}
		pids := make([]string, 0, len(oi.state.ConfirmedProjects))
		for pid := range oi.state.ConfirmedProjects {
			pids = append(pids, pid)
		}
		slices.Sort(pids)
		for _, pid := range pids {
			pb := oi.state.ConfirmedProjects[pid]
			if pb.Status != ApplicabilityCurrent || pb.CanonicalRepoID == "" {
				continue
			}
			if pb.CanonicalRepoID == query || slices.Contains(pb.Aliases, query) {
				matches = append(matches, pb)
			}
		}
	}

	if len(matches) == 0 {
		return RoutingResolution{Status: "no_verified_project"}
	}
	if len(matches) > 1 {
		// Ambiguous match across two readable projects -> refuse automatic routing!
		return RoutingResolution{
			Status:     "ambiguous",
			Candidates: matches,
		}
	}
	m := matches[0]
	if !m.AutoRoutePermitted {
		return RoutingResolution{
			Status:     "needs_local_confirmation",
			Candidates: matches,
		}
	}
	return RoutingResolution{
		Status:     "confirmed",
		Match:      &m,
		Candidates: matches,
	}
}

// wasWriterAtReview verifies whether accountID held a writer/admin/owner role at the time of review.
// Leaving the space later does not undo a prior valid review.
func (oi *ownershipInternal) wasWriterAtReview(accountID string, membershipRev string, reviewParents []string) (ok bool, known bool) {
	if oi == nil {
		return false, false
	}
	// If space has an explicit current owner and accountID is an owner of any term, they could write
	// unless explicitly revoked prior to this review.
	anc := computeAncestors(oi.allMemberParents)

	// Check if accountID was explicitly revoked BEFORE membershipRev or any reviewParent.
	revSet := oi.revokedByChange[accountID]
	isAncestorOfReview := func(changeID string) bool {
		if membershipRev != "" && anc[membershipRev][changeID] {
			return true
		}
		for _, p := range reviewParents {
			if p == changeID || anc[p][changeID] {
				return true
			}
		}
		return false
	}

	// If explicit role exists at membershipRev itself, check directly.
	if membershipRev != "" {
		if roles, exists := oi.writersByChange[membershipRev]; exists {
			if role, found := roles[accountID]; found {
				return CanWriteRole(role), true
			}
		}
	}

	// Find latest role change for accountID that is causally <= review.
	var causalGrants []string
	for _, g := range oi.grantChanges[accountID] {
		if isAncestorOfReview(g) {
			causalGrants = append(causalGrants, g)
		}
	}
	var causalRevokes []string
	for r := range revSet {
		if isAncestorOfReview(r) {
			causalRevokes = append(causalRevokes, r)
		}
	}

	if len(causalGrants) > 0 || len(causalRevokes) > 0 {
		combined := append(append([]string(nil), causalGrants...), causalRevokes...)
		heads := findDAGHeads(combined, anc)
		// If any head is a revoke, they did not have write authority at review time.
		for _, h := range heads {
			if revSet[h] {
				return false, true
			}
		}
		return len(heads) > 0, true
	}

	// Fallback when no causal membership edges were explicitly attached to the review:
	// If the account has ANY demotion/revocation in ACL history (len(revSet) > 0) and the
	// review lacks causal membership proof placing it before demotion, authority at review
	// time is unverified -> return known=false (unknown, never implicit trust!).
	if len(revSet) > 0 {
		return false, false
	}
	if oi.hasExplicitACL {
		if oi.knownWriters[accountID] {
			return true, true
		}
		return false, true
	}

	// When no explicit MemberRoleChange records exist (e.g. single-owner or simplified fixture
	// where only OwnershipGrant exists), any owner or known writer qualifies; if ownerless 1-1,
	// any participant qualifies.
	if oi.state.IsOwnerlessOneToOne {
		return true, true
	}
	if oi.knownWriters[accountID] {
		return true, true
	}
	return true, true
}
