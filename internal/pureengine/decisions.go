package pureengine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

type decisionClass int

const (
	classNeverAcceptedDraft decisionClass = iota
	classFinallyRejected
	classValidAccepted
	classDisputedReview
	classUnknownHistory
)

type genuineReview struct {
	CommitVersion       string
	Action              ReviewAction
	Signer              string
	Actor               ActorKind
	AcceptedVersion     string
	Basis               ReviewBasis
	Parents             []string
	IsLegacy            bool
	Valid               bool
	InvalidReason       string
	NeedsSoloToShared   bool
	IsLegacyStatusFirst bool
	ReviewerListAtTime  *ControlChoice
}

type decisionInternal struct {
	ref                             ObjectRef
	spaceID                         string
	objectID                        string
	hasDisputedFact                 bool
	historyIncomplete               bool
	budgetExhausted                 bool
	incompleteProjection            bool
	allParents                      map[string][]string
	ancestors                       map[string]map[string]bool
	materialByVer                   map[string]*DecisionMaterialPayload
	operativeMaterialVers           []string
	latestMaterialVer               string
	latestMaterial                  *DecisionMaterialPayload
	materialSignersUpTo             map[string][]string // version -> sorted signers up to version
	allMaterialSigners              []string
	storedStatus                    DecisionStatus
	hasConcurrentStoredStatus       bool
	lastRetirementWasVerifiedRepair bool
	lastRetirementChangeID          string
	hasAnyConnectStageOrCommit      bool
	hasUnauthorizedAcceptedWrite    bool

	class                  decisionClass
	winningReview          *genuineReview
	allGenuineReviews      []*genuineReview
	rejectedLinkingReviews []*genuineReview // for checking concurrent opposite rejections
	disputeReason          string
	pendingKind            PendingKind
	competingReviewRefs    []VersionRef
	postApprovalEditedVers []string
	extraEditedSubjects    []SubjectSpec
	quarantinedDraft       bool
	malformedOutgoingEdges []ExcludedEdge
	crossScopeTargets      map[string]bool
	crossSubjectTargets    map[string]bool
	isDamagedSource        bool
	subject                SubjectSpec
	subjectID              string
	scopeTuple             string
	scopeKnown             bool
	displacedBy            []ObjectRef // ValidAccepted replacements displacing this Decision
	view                   DecisionView
}

func materialFieldsComplete(m *DecisionMaterialPayload) bool {
	if m == nil {
		return false
	}
	return m.MaterialFieldsComplete &&
		m.TitlePresent &&
		m.SummaryPresent &&
		m.BodyPresent &&
		m.AreasPresent &&
		m.RepoPresent &&
		m.KeyPresent &&
		m.SupersedesPresent &&
		m.ProjectPresent
}

func decisionMaterialEqual(a, b *DecisionMaterialPayload) bool {
	if a == nil || b == nil {
		return false
	}
	if a.TitleAbsent != b.TitleAbsent || a.Title != b.Title {
		return false
	}
	if a.SummaryPresent != b.SummaryPresent || a.SummaryAbsent != b.SummaryAbsent || a.Summary != b.Summary {
		return false
	}
	if a.Body != b.Body {
		return false
	}
	if !slices.Equal(CanonicalizeAreas(a.Areas), CanonicalizeAreas(b.Areas)) {
		return false
	}
	if a.Repo != b.Repo {
		return false
	}
	if a.Key != b.Key {
		return false
	}
	if !slices.Equal(CanonicalizeAreas(a.Supersedes), CanonicalizeAreas(b.Supersedes)) {
		return false
	}
	if a.ProjectID != b.ProjectID {
		return false
	}
	return true
}

func subjectFromMaterial(spaceID, objectID string, m *DecisionMaterialPayload) (SubjectSpec, bool) {
	if m == nil || !m.AreasPresent || !m.RepoPresent || !m.KeyPresent || !m.ProjectPresent || !m.MaterialFieldsComplete {
		return SubjectSpec{SpaceID: spaceID, RootID: objectID}, false
	}
	if m.Key == "" {
		return SubjectSpec{
			SpaceID:         spaceID,
			ProjectID:       m.ProjectID,
			CanonicalRepoID: m.Repo,
			CanonicalAreas:  CanonicalizeAreas(m.Areas),
			RootID:          objectID,
		}, true
	}
	return SubjectSpec{
		SpaceID:         spaceID,
		ProjectID:       m.ProjectID,
		CanonicalRepoID: m.Repo,
		CanonicalAreas:  CanonicalizeAreas(m.Areas),
		Key:             m.Key,
	}, true
}

func scopeTupleFromMaterial(spaceID string, m *DecisionMaterialPayload) (string, bool) {
	if m == nil || !m.AreasPresent || !m.RepoPresent || !m.ProjectPresent || !m.MaterialFieldsComplete {
		return "", false
	}
	s := SubjectSpec{
		SpaceID:         spaceID,
		ProjectID:       m.ProjectID,
		CanonicalRepoID: m.Repo,
		CanonicalAreas:  CanonicalizeAreas(m.Areas),
	}
	return s.ScopeTuple(), true
}

func computeDecisionSemanticRevision(ref VersionRef, m *DecisionMaterialPayload, reviewer string, status DecisionStatus) string {
	type operative struct {
		SpaceID   string         `json:"spaceId"`
		ObjectID  string         `json:"objectId"`
		Version   string         `json:"version"`
		Title     string         `json:"title"`
		Summary   string         `json:"summary"`
		Body      string         `json:"body"`
		Areas     []string       `json:"areas,omitempty"`
		Repo      string         `json:"repo,omitempty"`
		Key       string         `json:"key,omitempty"`
		ProjectID string         `json:"projectId,omitempty"`
		Reviewer  string         `json:"reviewer,omitempty"`
		Status    DecisionStatus `json:"status"`
	}
	op := operative{
		SpaceID:  ref.SpaceID,
		ObjectID: ref.ObjectID,
		Version:  ref.Version,
		Reviewer: reviewer,
		Status:   status,
	}
	if m != nil {
		op.Title = m.Title
		op.Summary = m.Summary
		op.Body = m.Body
		op.Areas = CanonicalizeAreas(m.Areas)
		op.Repo = m.Repo
		op.Key = m.Key
		op.ProjectID = m.ProjectID
	}
	raw, _ := json.Marshal(op)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:16])
}

type decisionProjection struct {
	byRef    map[ObjectRef]*decisionInternal
	views    map[ObjectRef]DecisionView
	subjects map[string]SubjectView
	pending  []PendingItem
	effects  []EffectRequest
	warnings []string
}

func projectDecisions(
	facts projectionFacts,
	extrinsic ExtrinsicInputs,
	ownership map[string]*ownershipInternal,
) decisionProjection {
	out := decisionProjection{
		byRef:    make(map[ObjectRef]*decisionInternal),
		views:    make(map[ObjectRef]DecisionView),
		subjects: make(map[string]SubjectView),
	}

	// Collect Decision facts for readable spaces only.
	matEntries := make(map[ObjectRef][]FactEntry)
	stageEntries := make(map[ObjectRef][]FactEntry)
	commitEntries := make(map[ObjectRef][]FactEntry)
	refSet := make(map[ObjectRef]bool)

	for _, e := range facts.entries {
		sp := e.Fact.Key.SpaceID
		acc, readable := extrinsic.ReadableSpaces[sp]
		if !readable || !acc.CanRead || acc.GrantRevoked {
			continue
		}
		ref := ObjectRef{SpaceID: sp, ObjectID: e.Fact.Key.ObjectID}
		switch e.Fact.Key.Kind {
		case FactDecisionMaterial:
			refSet[ref] = true
			matEntries[ref] = append(matEntries[ref], e)
		case FactReviewStage:
			refSet[ref] = true
			stageEntries[ref] = append(stageEntries[ref], e)
		case FactReviewCommit:
			refSet[ref] = true
			commitEntries[ref] = append(commitEntries[ref], e)
		}
	}

	refs := make([]ObjectRef, 0, len(refSet))
	for r := range refSet {
		refs = append(refs, r)
	}
	slices.SortFunc(refs, compareObjectRef)

	// Phase 1: Build per-Decision history & verify individual review commits.
	for _, ref := range refs {
		oi := ownership[ref.SpaceID]
		di := analyzeSingleDecision(ref, matEntries[ref], stageEntries[ref], commitEntries[ref], facts.disputedKeys, extrinsic, oi)
		out.byRef[ref] = di
	}

	// Phase 2: Check malformed links & scope BEFORE following any supersedes edge or grouping.
	classifyMalformedAndCrossScope(refs, out.byRef, extrinsic)

	// Phase 3: Validate exclusions & resolve competing rootAssignments BEFORE grouping by key.
	excludedEdgeSet, excludedByRecovery, recoveryDamagedSources, conflictRoots, conflictSubjects, conflictDecisions, rootAssignMap, assignPending :=
		resolveExclusionsAndRootAssignments(refs, out.byRef)
	out.pending = append(out.pending, assignPending...)

	// Phase 4: Assign canonical subjects & detect cross-subject links and accepted/disputed cycles.
	cycleBlockedSubjects, cyclePending := assignSubjectsAndDetectCycles(
		refs, out.byRef, excludedEdgeSet, rootAssignMap, conflictDecisions,
	)
	out.pending = append(out.pending, cyclePending...)

	// Phase 5: Propagate predecessor material edits through replacement chains.
	checkPredecessorMaterialEdits(refs, out.byRef, excludedEdgeSet)

	// Phase 6: Group by subject, compute heads BEFORE author filtering, derive applicability & repairs.
	// Note: a Decision whose material edit moved its subject affects BOTH old and new subjects!
	subjectMembers := make(map[string][]ObjectRef)
	subjectSpecMap := make(map[string]SubjectSpec)
	addToSubject := func(sid string, spec SubjectSpec, ref ObjectRef) {
		if sid == "" {
			return
		}
		if !slices.Contains(subjectMembers[sid], ref) {
			subjectMembers[sid] = append(subjectMembers[sid], ref)
		}
		if _, ok := subjectSpecMap[sid]; !ok {
			subjectSpecMap[sid] = spec
		}
	}

	for _, ref := range refs {
		di := out.byRef[ref]
		if di.quarantinedDraft {
			// Proven never-accepted malformed draft is quarantined alone; NEVER joins or blocks subject!
			di.view = buildDecisionView(di, ApplicabilityWithheld, di.disputeReason, nil, false)
			out.views[ref] = di.view
			out.pending = append(out.pending, PendingItem{
				ID:           "pending:quarantined-draft:" + ref.SpaceID + ":" + ref.ObjectID,
				Kind:         PendingMalformedLinkRecovery,
				SpaceID:      ref.SpaceID,
				Summary:      "Quarantined never-accepted malformed Decision draft " + ref.ObjectID,
				AffectedRefs: []VersionRef{{SpaceID: ref.SpaceID, ObjectID: ref.ObjectID, Version: di.latestMaterialVer}},
			})
			continue
		}
		addToSubject(di.subjectID, di.subject, ref)
		for _, extraSubj := range di.extraEditedSubjects {
			addToSubject(extraSubj.CanonicalID(), extraSubj, ref)
		}
	}

	subjectIDs := make([]string, 0, len(subjectMembers))
	for sid := range subjectMembers {
		slices.SortFunc(subjectMembers[sid], compareObjectRef)
		subjectIDs = append(subjectIDs, sid)
	}
	slices.Sort(subjectIDs)

	for _, sid := range subjectIDs {
		members := subjectMembers[sid]
		spec := subjectSpecMap[sid]
		sp := spec.SpaceID
		oi := ownership[sp]

		// Determine subject-level blockers in strict table order (withheld > unknown > historical > current).
		subjBlockedApp := ApplicabilityCurrent
		subjReason := ""

		// 1. Space ownership / reviewers policy
		if oi == nil || oi.state.Status == ApplicabilityUnknown {
			subjBlockedApp = CombineApplicability(subjBlockedApp, ApplicabilityUnknown)
			if subjReason == "" {
				subjReason = "space_ownership_unknown"
			}
		} else if oi.state.Status == ApplicabilityWithheld {
			subjBlockedApp = CombineApplicability(subjBlockedApp, ApplicabilityWithheld)
			subjReason = oi.state.Reason
		}

		// 2. Competing root assignment conflict affecting this subject
		if conflictSubjects[sid] {
			subjBlockedApp = CombineApplicability(subjBlockedApp, ApplicabilityWithheld)
			subjReason = "competing_root_assignment"
		}

		// 3. Uncovered cycle or malformed link affecting this subject
		if cycleBlockedSubjects[sid] {
			subjBlockedApp = CombineApplicability(subjBlockedApp, ApplicabilityWithheld)
			if subjReason == "" {
				subjReason = "malformed_link_or_cycle"
			}
		}

		// Determine which DisputedReview members are explicitly resolved/covered by a ValidAccepted
		// replacement R (via transitive Supersedes + R.ReviewBasis.DisputedRevisions, or valid recovery exclusion).
		coveredDisputed := make(map[ObjectRef]bool)
		// Helper: does ValidAccepted `r` transitively supersede `target` within `members`?
		transitivelySupersedes := func(start, target ObjectRef) bool {
			vis := map[ObjectRef]bool{start: true}
			q := []ObjectRef{start}
			for len(q) > 0 {
				cur := q[0]
				q = q[1:]
				cdi := out.byRef[cur]
				if cdi == nil || cdi.quarantinedDraft || cdi.class == classFinallyRejected {
					continue
				}
				cm := cdi.materialForReview()
				if cm == nil {
					continue
				}
				for _, tid := range CanonicalizeAreas(cm.Supersedes) {
					ek := edgeKey{spaceID: cur.SpaceID, sourceID: cur.ObjectID, targetID: tid}
					if excludedEdgeSet[ek] || cdi.crossScopeTargets[tid] || cdi.crossSubjectTargets[tid] {
						continue
					}
					next := ObjectRef{SpaceID: cur.SpaceID, ObjectID: tid}
					if next == target {
						return true
					}
					if !vis[next] {
						vis[next] = true
						q = append(q, next)
					}
				}
			}
			return false
		}
		for _, ref := range members {
			di := out.byRef[ref]
			if di.class != classDisputedReview {
				continue
			}
			for _, otherRef := range members {
				odi := out.byRef[otherRef]
				if odi.class != classValidAccepted || odi.winningReview == nil || odi.isDamagedSource {
					continue
				}
				if !transitivelySupersedes(otherRef, ref) {
					continue
				}
				covered := false
				if len(di.postApprovalEditedVers) > 0 {
					covered = true
					for _, ev := range di.postApprovalEditedVers {
						if !slices.Contains(odi.winningReview.Basis.DisputedRevisions, VersionRef{
							SpaceID:  di.spaceID,
							ObjectID: di.objectID,
							Version:  ev,
						}) {
							covered = false
							break
						}
					}
				} else if di.disputeReason == "predecessor_material_edited" {
					// If odi explicitly covered the root edited predecessor revisions (which is why odi itself
					// stayed classValidAccepted after checkPredecessorMaterialEdits), intermediate di is covered too!
					covered = true
				} else {
					checkRef := VersionRef{SpaceID: di.spaceID, ObjectID: di.objectID, Version: di.latestMaterialVer}
					if slices.Contains(odi.winningReview.Basis.DisputedRevisions, checkRef) || excludedByRecovery[otherRef] {
						covered = true
					}
				}
				if covered {
					coveredDisputed[ref] = true
					break
				}
			}
		}

		// 4. Inspect members for disputed reviews, unknown history, root conflicts, and ValidAccepted set
		var validAccepted []*decisionInternal
		validAcceptedSet := make(map[ObjectRef]bool)
		hasDisputedMember := false
		hasUnknownMember := false

		for _, ref := range members {
			di := out.byRef[ref]
			if conflictDecisions[ref] || conflictRoots[ref] {
				hasDisputedMember = true
				subjBlockedApp = CombineApplicability(subjBlockedApp, ApplicabilityWithheld)
				if subjReason == "" {
					subjReason = "competing_root_assignment"
				}
			}
			switch di.class {
			case classDisputedReview:
				if coveredDisputed[ref] {
					continue
				}
				hasDisputedMember = true
				subjBlockedApp = CombineApplicability(subjBlockedApp, ApplicabilityWithheld)
				if subjReason == "" {
					subjReason = di.disputeReason
				}
				emitMemberPending(&out.pending, di, sid)
			case classUnknownHistory:
				hasUnknownMember = true
				subjBlockedApp = CombineApplicability(subjBlockedApp, ApplicabilityUnknown)
				if subjReason == "" {
					subjReason = di.disputeReason
				}
			case classValidAccepted:
				validAccepted = append(validAccepted, di)
				validAcceptedSet[ref] = true
			}
		}

		// Compute displacement edges among ValidAccepted members BEFORE author filtering or ranking.
		// Follow displacement ONLY through ValidAccepted non-damaged sources and non-excluded same-subject edges!
		displacedMap := make(map[ObjectRef]bool)
		for _, y := range validAccepted {
			if y.isDamagedSource || recoveryDamagedSources[y.ref] {
				// Damaged sources have NO power to retire earlier answers!
				continue
			}
			mat := y.materialForReview()
			if mat == nil {
				continue
			}
			for _, targetID := range CanonicalizeAreas(mat.Supersedes) {
				if targetID == y.objectID {
					continue
				}
				ek := edgeKey{spaceID: y.spaceID, sourceID: y.objectID, targetID: targetID}
				if excludedEdgeSet[ek] {
					continue
				}
				if y.crossScopeTargets[targetID] || y.crossSubjectTargets[targetID] {
					continue
				}
				tRef := ObjectRef{SpaceID: y.spaceID, ObjectID: targetID}
				if tdi, ok := out.byRef[tRef]; ok {
					// Record displacement on valid accepted targets OR covered disputed/recovery targets!
					if validAcceptedSet[tRef] || coveredDisputed[tRef] || (excludedByRecovery[y.ref] && slices.Contains(members, tRef)) {
						displacedMap[tRef] = true
						tdi.displacedBy = append(tdi.displacedBy, y.ref)
					}
				}
			}
		}

		// Compute heads = ValidAccepted members NOT displaced by any ValidAccepted member in this subject.
		var heads []*decisionInternal
		var headRefs []VersionRef
		for _, x := range validAccepted {
			if !displacedMap[x.ref] {
				heads = append(heads, x)
				headRefs = append(headRefs, VersionRef{
					SpaceID:  x.spaceID,
					ObjectID: x.objectID,
					Version:  x.winningReview.AcceptedVersion,
				})
			}
		}
		slices.SortFunc(headRefs, compareVersionRef)

		// Determine final subject view and per-member views.
		sv := SubjectView{
			SubjectID: sid,
			Subject:   spec,
			Heads:     headRefs,
			Members:   members,
		}

		if subjBlockedApp == ApplicabilityWithheld {
			sv.Applicability = ApplicabilityWithheld
			sv.Reason = subjReason
			for _, ref := range members {
				di := out.byRef[ref]
				// Displaced validly-accepted rules remain historical unless directly disputed;
				// all heads, disputed, or cycle-affected members are withheld!
				app := ApplicabilityWithheld
				reason := subjReason
				if di.disputeReason != "" {
					reason = di.disputeReason
				}
				if di.class == classFinallyRejected || (di.class == classNeverAcceptedDraft && !di.hasDisputedFact) {
					app = ApplicabilityHistorical
					if di.class == classFinallyRejected {
						reason = "rejected"
					} else {
						reason = "proposed"
					}
				} else if (di.class == classValidAccepted || coveredDisputed[ref]) && displacedMap[ref] && !hasDisputedMember && !cycleBlockedSubjects[sid] && !conflictSubjects[sid] {
					app = ApplicabilityHistorical
					reason = "superseded"
				}
				setDecisionViewIfHigher(out.views, di, app, reason, nil, false)
			}
		} else if subjBlockedApp == ApplicabilityUnknown {
			sv.Applicability = ApplicabilityUnknown
			sv.Reason = subjReason
			for _, ref := range members {
				di := out.byRef[ref]
				app := ApplicabilityUnknown
				reason := subjReason
				if di.disputeReason != "" {
					reason = di.disputeReason
				}
				if di.class == classFinallyRejected {
					app = ApplicabilityHistorical
					reason = "rejected"
				}
				setDecisionViewIfHigher(out.views, di, app, reason, nil, false)
			}
		} else if len(heads) > 1 {
			// Multiple competing heads -> all heads withheld and a single conflict Pending item.
			sv.Applicability = ApplicabilityWithheld
			sv.Reason = "competing_heads"
			out.pending = append(out.pending, PendingItem{
				ID:            "pending:conflict:" + sid,
				Kind:          PendingDecisionConflict,
				SpaceID:       sp,
				SubjectID:     sid,
				Summary:       "Competing accepted Decision heads for subject",
				CompetingRefs: headRefs,
			})
			headSet := make(map[ObjectRef]bool, len(heads))
			for _, h := range heads {
				headSet[h.ref] = true
			}
			for _, ref := range members {
				di := out.byRef[ref]
				if headSet[ref] {
					setDecisionViewIfHigher(out.views, di, ApplicabilityWithheld, "competing_heads", nil, false)
				} else if (di.class == classValidAccepted || coveredDisputed[ref]) && displacedMap[ref] {
					setDecisionViewIfHigher(out.views, di, ApplicabilityHistorical, "superseded", nil, false)
				} else if di.class == classFinallyRejected {
					setDecisionViewIfHigher(out.views, di, ApplicabilityHistorical, "rejected", nil, false)
				} else {
					setDecisionViewIfHigher(out.views, di, ApplicabilityHistorical, "proposed", nil, false)
				}
			}
		} else if len(heads) == 1 {
			winner := heads[0]
			winnerRef := VersionRef{
				SpaceID:  winner.spaceID,
				ObjectID: winner.objectID,
				Version:  winner.winningReview.AcceptedVersion,
			}

			// Apply author policy AFTER computing heads! Never fall back to older displaced rules.
			authorExcluded := false
			if oi != nil && oi.state.Authors.Mode == ChoiceList {
				signers := winner.materialSignersUpTo[winner.winningReview.AcceptedVersion]
				if len(signers) == 0 {
					signers = winner.allMaterialSigners
				}
				for _, s := range signers {
					if !controlAllowsAccount(oi.state.Authors, s) {
						authorExcluded = true
						break
					}
				}
				// Also check reviewer account if author list is restricted?
				// Apply the same author policy to all automatic context; require every relevant contributor to pass.
				// Keep material editors checked against authors; reviewer is checked against reviewers!
			}

			sv.CurrentWinner = &winnerRef
			if authorExcluded {
				sv.Applicability = ApplicabilityCurrent // winner is still the sole head (blocks fallback!)
				sv.Reason = "winner_author_excluded"
			} else {
				sv.Applicability = ApplicabilityCurrent
			}

			for _, ref := range members {
				di := out.byRef[ref]
				if ref == winner.ref {
					reason := ""
					if authorExcluded {
						reason = "author_excluded"
					}
					setDecisionViewIfHigher(out.views, di, ApplicabilityCurrent, reason, &winnerRef, authorExcluded)
				} else if (di.class == classValidAccepted || coveredDisputed[ref]) && displacedMap[ref] {
					setDecisionViewIfHigher(out.views, di, ApplicabilityHistorical, "superseded", &winnerRef, false)
				} else if di.class == classFinallyRejected {
					setDecisionViewIfHigher(out.views, di, ApplicabilityHistorical, "rejected", &winnerRef, false)
				} else {
					setDecisionViewIfHigher(out.views, di, ApplicabilityHistorical, "proposed", &winnerRef, false)
				}
			}
		} else {
			// Zero accepted heads (only proposals and/or final rejections).
			sv.Applicability = ApplicabilityHistorical
			sv.Reason = "no_accepted_head"
			for _, ref := range members {
				di := out.byRef[ref]
				if di.class == classFinallyRejected {
					setDecisionViewIfHigher(out.views, di, ApplicabilityHistorical, "rejected", nil, false)
				} else {
					setDecisionViewIfHigher(out.views, di, ApplicabilityHistorical, "proposed", nil, false)
				}
			}
		}

		out.subjects[sid] = sv

		// Phase 7: Derive legacy status repair EffectRequests for this subject!
		emitSubjectRepairs(
			&out.effects, &out.warnings, sid, sp, members, out.byRef, heads, displacedMap,
			hasDisputedMember, hasUnknownMember, subjBlockedApp, excludedByRecovery, extrinsic,
		)
	}

	// Sort pending and effects deterministically.
	slices.SortFunc(out.pending, func(a, b PendingItem) int {
		if c := strings.Compare(a.ID, b.ID); c != 0 {
			return c
		}
		return strings.Compare(string(a.Kind), string(b.Kind))
	})
	out.pending = dedupPending(out.pending)

	slices.SortFunc(out.effects, func(a, b EffectRequest) int {
		return strings.Compare(a.ID, b.ID)
	})
	slices.Sort(out.warnings)
	out.warnings = slices.Compact(out.warnings)

	return out
}

func dedupPending(in []PendingItem) []PendingItem {
	if len(in) <= 1 {
		return in
	}
	out := make([]PendingItem, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, p := range in {
		if seen[p.ID] {
			continue
		}
		seen[p.ID] = true
		out = append(out, p)
	}
	return out
}

func (di *decisionInternal) materialForReview() *DecisionMaterialPayload {
	if di.winningReview != nil && di.winningReview.AcceptedVersion != "" {
		if m, ok := di.materialByVer[di.winningReview.AcceptedVersion]; ok {
			return m
		}
	}
	return di.latestMaterial
}

func analyzeSingleDecision(
	ref ObjectRef,
	mats []FactEntry,
	stages []FactEntry,
	commits []FactEntry,
	disputedKeys map[FactKey]bool,
	extrinsic ExtrinsicInputs,
	oi *ownershipInternal,
) *decisionInternal {
	di := &decisionInternal{
		ref:                 ref,
		spaceID:             ref.SpaceID,
		objectID:            ref.ObjectID,
		allParents:          make(map[string][]string),
		materialByVer:       make(map[string]*DecisionMaterialPayload),
		materialSignersUpTo: make(map[string][]string),
		crossScopeTargets:   make(map[string]bool),
		crossSubjectTargets: make(map[string]bool),
		storedStatus:        StatusProposed,
	}

	objKey := ref.SpaceID + "/" + ref.ObjectID
	di.historyIncomplete = !isHistoryComplete(extrinsic.Verification, ref.SpaceID, objKey) ||
		extrinsic.Verification.SnapshotTruncated[ref.SpaceID]
	di.budgetExhausted = isBudgetExhausted(extrinsic.Verification, ref.SpaceID, objKey)

	// Record material versions and signers.
	signerByVer := make(map[string]string)
	var allMatVers []string
	var statusWrites []struct {
		ver      string
		status   DecisionStatus
		isRepair bool
	}

	for _, e := range mats {
		if disputedKeys[e.Fact.Key] {
			di.hasDisputedFact = true
		}
		if e.Fact.DecisionMaterial == nil {
			continue
		}
		ver := e.Fact.Key.Version
		m := e.Fact.DecisionMaterial
		di.allParents[ver] = append([]string(nil), e.Fact.ParentVersions...)
		di.materialByVer[ver] = m
		signerByVer[ver] = e.Fact.Signer
		allMatVers = append(allMatVers, ver)
		if !m.NonOperativeOnly {
			di.operativeMaterialVers = append(di.operativeMaterialVers, ver)
			if !materialFieldsComplete(m) {
				di.incompleteProjection = true
			}
			if e.Fact.Signer != "" {
				di.allMaterialSigners = append(di.allMaterialSigners, e.Fact.Signer)
			}
		}
		if m.StatusAtWrite != "" {
			statusWrites = append(statusWrites, struct {
				ver      string
				status   DecisionStatus
				isRepair bool
			}{ver: ver, status: m.StatusAtWrite})
		}
	}
	di.allMaterialSigners = CanonicalizeAreas(di.allMaterialSigners)

	// Index stages.
	stageByID := make(map[string]FactEntry)
	for _, e := range stages {
		if disputedKeys[e.Fact.Key] {
			di.hasDisputedFact = true
		}
		di.hasAnyConnectStageOrCommit = true
		ver := e.Fact.Key.Version
		di.allParents[ver] = append([]string(nil), e.Fact.ParentVersions...)
		if e.Fact.ReviewStage != nil {
			stageByID[ver] = e
		}
	}

	// Count stage consumption & register commit parents.
	stageUseCount := make(map[string]int)
	commitAtVer := make(map[string]bool)
	for _, e := range commits {
		if disputedKeys[e.Fact.Key] {
			di.hasDisputedFact = true
		}
		ver := e.Fact.Key.Version
		di.allParents[ver] = append([]string(nil), e.Fact.ParentVersions...)
		if e.Fact.ReviewCommit == nil {
			continue
		}
		commitAtVer[ver] = true
		rc := e.Fact.ReviewCommit
		if !rc.IsLegacyStatusWrite {
			di.hasAnyConnectStageOrCommit = true
		}
		if rc.ConsumedStageID != "" {
			stageUseCount[rc.ConsumedStageID]++
		}
	}

	di.ancestors = computeAncestors(di.allParents)

	// Compute material signers causally up to each material version.
	for _, ver := range di.operativeMaterialVers {
		var sigs []string
		for anc := range di.ancestors[ver] {
			if m, ok := di.materialByVer[anc]; ok && !m.NonOperativeOnly {
				if s := signerByVer[anc]; s != "" {
					sigs = append(sigs, s)
				}
			}
		}
		di.materialSignersUpTo[ver] = CanonicalizeAreas(sigs)
	}

	// Find latest operative material head (deterministic tie-break if concurrent edits exist).
	opHeads := findDAGHeads(di.operativeMaterialVers, di.ancestors)
	if len(opHeads) > 0 {
		di.latestMaterialVer = opHeads[len(opHeads)-1]
		di.latestMaterial = di.materialByVer[di.latestMaterialVer]
	} else if len(allMatVers) > 0 {
		allHeads := findDAGHeads(allMatVers, di.ancestors)
		if len(allHeads) > 0 {
			di.latestMaterialVer = allHeads[len(allHeads)-1]
			di.latestMaterial = di.materialByVer[di.latestMaterialVer]
		}
	}

	// Check for raw material StatusAtWrite == StatusAccepted with NO ReviewCommit fact at that version
	// (hostile direct accepted write or legacy write without commit fact).
	for _, e := range mats {
		if e.Fact.DecisionMaterial != nil && e.Fact.DecisionMaterial.StatusAtWrite == StatusAccepted && !commitAtVer[e.Fact.Key.Version] {
			di.hasUnauthorizedAcceptedWrite = true
		}
	}

	// Verify every ReviewCommit fact.
	var verifiedRepairVers []string
	commitIsVerifiedRepair := make(map[string]bool)
	var invalidAcceptReason string
	var invalidPendingKind PendingKind
	hasAnyInvalidCommit := false
	hasUnknownAuthority := false

	for _, e := range commits {
		rc := e.Fact.ReviewCommit
		if rc == nil {
			continue
		}
		ver := e.Fact.Key.Version

		// Determine if this is a repair commit first.
		isRepair := false
		var repairBasis ReviewBasis
		var repairStageSigner string
		var repairStageFound bool
		var repairStageUnique bool
		if rc.InlineReviewBasis != nil && rc.InlineReviewBasis.Action == ReviewActionRepair {
			isRepair = true
			repairBasis = *rc.InlineReviewBasis
			repairStageSigner = e.Fact.Signer
			repairStageFound = true
			repairStageUnique = true
		} else if st, ok := stageByID[rc.ConsumedStageID]; ok && st.Fact.ReviewStage != nil && st.Fact.ReviewStage.ReviewBasis.Action == ReviewActionRepair {
			isRepair = true
			repairBasis = st.Fact.ReviewStage.ReviewBasis
			repairStageSigner = st.Fact.Signer
			repairStageFound = true
			repairStageUnique = stageUseCount[rc.ConsumedStageID] == 1
		}

		if isRepair {
			writerOK, writerKnown := true, true
			if oi != nil {
				writerOK, writerKnown = oi.wasWriterAtReview(e.Fact.Signer, repairBasis.MembershipRevision, e.Fact.ParentVersions)
			}
			validRepair := repairStageFound &&
				repairStageUnique &&
				repairStageSigner == e.Fact.Signer &&
				rc.ConditionalVerified &&
				repairBasis.TargetObjectID == di.objectID &&
				repairBasis.RepairOf != nil &&
				repairBasis.RepairOf.DesiredStatus == rc.Status &&
				writerOK && writerKnown
			if validRepair {
				commitIsVerifiedRepair[ver] = true
				verifiedRepairVers = append(verifiedRepairVers, ver)
			} else if rc.Status == StatusAccepted {
				// An unmatched/forged repair claiming accepted NEVER approves content!
				hasAnyInvalidCommit = true
				invalidAcceptReason = "invalid_repair_status_write"
				invalidPendingKind = PendingReviewStatusConflict
			}
			statusWrites = append(statusWrites, struct {
				ver      string
				status   DecisionStatus
				isRepair bool
			}{ver: ver, status: rc.Status, isRepair: validRepair})
			continue
		}

		statusWrites = append(statusWrites, struct {
			ver      string
			status   DecisionStatus
			isRepair bool
		}{ver: ver, status: rc.Status})

		// Non-repair commits must be accepted or rejected to count as genuine reviews.
		if rc.Status != StatusAccepted && rc.Status != StatusRejected {
			continue
		}

		gr := &genuineReview{
			CommitVersion:      ver,
			Signer:             e.Fact.Signer,
			Actor:              e.Fact.Actor,
			Parents:            append([]string(nil), e.Fact.ParentVersions...),
			IsLegacy:           rc.IsLegacyStatusWrite,
			ReviewerListAtTime: rc.ReviewerListAtTime,
		}
		if rc.Status == StatusAccepted {
			gr.Action = ReviewActionAccept
		} else {
			gr.Action = ReviewActionReject
		}

		// Gardener directive provenance check: gardeners can never accept or reject.
		if e.Fact.Actor == ActorGardener {
			gr.Valid = false
			gr.InvalidReason = "gardener_cannot_review_decision"
			hasAnyInvalidCommit = true
			invalidAcceptReason = gr.InvalidReason
			invalidPendingKind = PendingReviewStatusConflict
			di.allGenuineReviews = append(di.allGenuineReviews, gr)
			continue
		}

		if rc.IsLegacyStatusWrite {
			// Legacy 0.3.0 check: ONLY allowed when predating any Connect stage/review on this record!
			stageAnc := false
			for sid := range stageByID {
				if di.ancestors[ver][sid] {
					stageAnc = true
					break
				}
			}
			if rc.WrittenAfterConnectStage || stageAnc {
				gr.Valid = false
				gr.InvalidReason = "missing_or_overwritten_stage_no_legacy_fallback"
				hasAnyInvalidCommit = true
				invalidAcceptReason = gr.InvalidReason
				invalidPendingKind = PendingReviewStatusConflict
				di.allGenuineReviews = append(di.allGenuineReviews, gr)
				continue
			}

			// Verify writer authority at review time.
			writerOK, writerKnown := true, true
			if oi != nil {
				writerOK, writerKnown = oi.wasWriterAtReview(e.Fact.Signer, "", e.Fact.ParentVersions)
			}
			if !writerKnown {
				hasUnknownAuthority = true
			} else if !writerOK {
				gr.Valid = false
				gr.InvalidReason = "unauthorized_legacy_signer"
				hasAnyInvalidCommit = true
				invalidAcceptReason = gr.InvalidReason
				invalidPendingKind = PendingReviewStatusConflict
				di.allGenuineReviews = append(di.allGenuineReviews, gr)
				continue
			}

			if rc.Status == StatusAccepted {
				if !rc.LegacyBodyCompleteAtWrite {
					gr.Valid = false
					gr.IsLegacyStatusFirst = true
					gr.InvalidReason = "legacy_status_first_body_later"
					hasAnyInvalidCommit = true
					invalidAcceptReason = gr.InvalidReason
					invalidPendingKind = PendingLegacyReview
					di.allGenuineReviews = append(di.allGenuineReviews, gr)
					continue
				}
				matVer := rc.LegacyMaterialVersion
				if matVer == "" {
					matVer = ver
				}
				m, ok := di.materialByVer[matVer]
				if !ok || !materialFieldsComplete(m) {
					if di.historyIncomplete {
						hasUnknownAuthority = true
					} else {
						gr.Valid = false
						gr.InvalidReason = "legacy_incomplete_material"
						hasAnyInvalidCommit = true
						invalidAcceptReason = gr.InvalidReason
						invalidPendingKind = PendingLegacyReview
					}
					di.allGenuineReviews = append(di.allGenuineReviews, gr)
					continue
				}
				gr.AcceptedVersion = matVer
				if (rc.LegacySoloScope || e.Fact.Actor == ActorAgent) && oi != nil && oi.isShared {
					gr.Valid = false
					gr.NeedsSoloToShared = true
					gr.InvalidReason = "solo_acceptance_requires_shared_human_review"
					hasAnyInvalidCommit = true
					invalidAcceptReason = gr.InvalidReason
					invalidPendingKind = PendingSoloToSharedReview
					di.allGenuineReviews = append(di.allGenuineReviews, gr)
					continue
				}
			}

			gr.Valid = true
			di.allGenuineReviews = append(di.allGenuineReviews, gr)
			continue
		}

		// Connect two-step Stage + Commit (or immutable connect-review/v1 inline basis).
		var basis ReviewBasis
		var accVer string
		var stageSigner string
		stageOK := false

		if rc.InlineReviewBasis != nil {
			basis = *rc.InlineReviewBasis
			accVer = rc.InlineAcceptedVersion
			stageSigner = e.Fact.Signer
			stageOK = true
		} else if st, ok := stageByID[rc.ConsumedStageID]; ok && st.Fact.ReviewStage != nil {
			if stageUseCount[rc.ConsumedStageID] != 1 {
				gr.Valid = false
				gr.InvalidReason = "stage_reused"
				hasAnyInvalidCommit = true
				invalidAcceptReason = gr.InvalidReason
				invalidPendingKind = PendingReviewStatusConflict
				di.allGenuineReviews = append(di.allGenuineReviews, gr)
				continue
			}
			// Verify commit causally descends from the exact stage it claims to consume.
			if !di.ancestors[ver][rc.ConsumedStageID] {
				gr.Valid = false
				gr.InvalidReason = "commit_does_not_descend_from_stage"
				hasAnyInvalidCommit = true
				invalidAcceptReason = gr.InvalidReason
				invalidPendingKind = PendingReviewStatusConflict
				di.allGenuineReviews = append(di.allGenuineReviews, gr)
				continue
			}
			// Check if another stage overwrote ConsumedStageID on the causal path before this commit!
			overwritten := false
			for otherStageID := range stageByID {
				if otherStageID == rc.ConsumedStageID {
					continue
				}
				if di.ancestors[otherStageID][rc.ConsumedStageID] && di.ancestors[ver][otherStageID] {
					overwritten = true
					break
				}
			}
			if overwritten {
				gr.Valid = false
				gr.InvalidReason = "stale_overwritten_stage"
				hasAnyInvalidCommit = true
				invalidAcceptReason = gr.InvalidReason
				invalidPendingKind = PendingReviewStatusConflict
				di.allGenuineReviews = append(di.allGenuineReviews, gr)
				continue
			}
			basis = st.Fact.ReviewStage.ReviewBasis
			accVer = st.Fact.ReviewStage.AcceptedVersion
			stageSigner = st.Fact.Signer
			stageOK = true
		}

		if !stageOK {
			gr.Valid = false
			gr.InvalidReason = "missing_consumed_stage"
			hasAnyInvalidCommit = true
			invalidAcceptReason = gr.InvalidReason
			invalidPendingKind = PendingReviewStatusConflict
			di.allGenuineReviews = append(di.allGenuineReviews, gr)
			continue
		}
		if !rc.ConditionalVerified {
			gr.Valid = false
			gr.InvalidReason = "unconditional_raw_status_write"
			hasAnyInvalidCommit = true
			invalidAcceptReason = gr.InvalidReason
			invalidPendingKind = PendingReviewStatusConflict
			di.allGenuineReviews = append(di.allGenuineReviews, gr)
			continue
		}
		if stageSigner != e.Fact.Signer {
			gr.Valid = false
			gr.InvalidReason = "stage_commit_signer_mismatch"
			hasAnyInvalidCommit = true
			invalidAcceptReason = gr.InvalidReason
			invalidPendingKind = PendingReviewStatusConflict
			di.allGenuineReviews = append(di.allGenuineReviews, gr)
			continue
		}
		if basis.TargetObjectID != di.objectID || basis.Action != gr.Action {
			gr.Valid = false
			gr.InvalidReason = "review_basis_action_or_target_mismatch"
			hasAnyInvalidCommit = true
			invalidAcceptReason = gr.InvalidReason
			invalidPendingKind = PendingReviewStatusConflict
			di.allGenuineReviews = append(di.allGenuineReviews, gr)
			continue
		}

		gr.Basis = basis
		if gr.Action == ReviewActionAccept {
			if accVer == "" || accVer != basis.TargetVersion {
				gr.Valid = false
				gr.InvalidReason = "accepted_version_mismatch"
				hasAnyInvalidCommit = true
				invalidAcceptReason = gr.InvalidReason
				invalidPendingKind = PendingReviewStatusConflict
				di.allGenuineReviews = append(di.allGenuineReviews, gr)
				continue
			}
			if _, ok := di.materialByVer[accVer]; !ok {
				if di.historyIncomplete {
					hasUnknownAuthority = true
				} else {
					gr.Valid = false
					gr.InvalidReason = "accepted_version_missing"
					hasAnyInvalidCommit = true
					invalidAcceptReason = gr.InvalidReason
					invalidPendingKind = PendingReviewStatusConflict
				}
				di.allGenuineReviews = append(di.allGenuineReviews, gr)
				continue
			}
			gr.AcceptedVersion = accVer
		}

		// Check writer authority at review time.
		writerOK, writerKnown := true, true
		if oi != nil {
			writerOK, writerKnown = oi.wasWriterAtReview(e.Fact.Signer, basis.MembershipRevision, e.Fact.ParentVersions)
		}
		if !writerKnown {
			hasUnknownAuthority = true
		} else if !writerOK {
			gr.Valid = false
			gr.InvalidReason = "signer_not_writer_at_review_time"
			hasAnyInvalidCommit = true
			invalidAcceptReason = gr.InvalidReason
			invalidPendingKind = PendingReviewStatusConflict
			di.allGenuineReviews = append(di.allGenuineReviews, gr)
			continue
		}

		// Check review-time reviewers list if recorded.
		if rc.ReviewerListAtTime != nil && !controlAllowsAccount(*rc.ReviewerListAtTime, e.Fact.Signer) {
			gr.Valid = false
			gr.InvalidReason = "signer_not_reviewer_at_review_time"
			hasAnyInvalidCommit = true
			invalidAcceptReason = gr.InvalidReason
			invalidPendingKind = PendingReviewStatusConflict
			di.allGenuineReviews = append(di.allGenuineReviews, gr)
			continue
		}

		// Solo-to-shared rule & directive provenance:
		// In a shared space, neither solo-scoped acceptance nor agent acceptance suffices!
		if gr.Action == ReviewActionAccept && oi != nil && oi.isShared {
			if basis.SoloScope || e.Fact.Actor == ActorAgent {
				gr.Valid = false
				gr.NeedsSoloToShared = true
				gr.InvalidReason = "solo_acceptance_requires_shared_human_review"
				hasAnyInvalidCommit = true
				invalidAcceptReason = gr.InvalidReason
				invalidPendingKind = PendingSoloToSharedReview
				di.allGenuineReviews = append(di.allGenuineReviews, gr)
				continue
			}
		}

		gr.Valid = true
		di.allGenuineReviews = append(di.allGenuineReviews, gr)
	}

	// Determine StoredStatus (latest head(s) among all status writes).
	if len(statusWrites) > 0 {
		var sVers []string
		sInfo := make(map[string]struct {
			status   DecisionStatus
			isRepair bool
		})
		for _, sw := range statusWrites {
			sVers = append(sVers, sw.ver)
			sInfo[sw.ver] = struct {
				status   DecisionStatus
				isRepair bool
			}{status: sw.status, isRepair: sw.isRepair}
		}
		sHeads := findDAGHeads(sVers, di.ancestors)
		if len(sHeads) == 1 {
			info := sInfo[sHeads[0]]
			di.storedStatus = info.status
			if info.status == StatusSuperseded && info.isRepair {
				di.lastRetirementWasVerifiedRepair = true
				di.lastRetirementChangeID = sHeads[0]
			}
		} else if len(sHeads) > 1 {
			di.hasConcurrentStoredStatus = true
			// Deterministic stored status display (prefer accepted if any head is accepted so repairs know).
			di.storedStatus = sInfo[sHeads[0]].status
			for _, h := range sHeads {
				if sInfo[h].status == StatusAccepted {
					di.storedStatus = StatusAccepted
					break
				}
			}
		}
	}

	// Disputed fact keys always withhold!
	if di.hasDisputedFact {
		di.class = classDisputedReview
		di.disputeReason = "disputed_fact_payload"
		di.pendingKind = PendingDisputedFact
		return di
	}

	// Check raw unauthorized accepted write without ReviewCommit.
	if di.hasUnauthorizedAcceptedWrite && len(di.allGenuineReviews) == 0 {
		di.class = classDisputedReview
		di.disputeReason = "unverified_direct_accepted_write"
		di.pendingKind = PendingReviewStatusConflict
		return di
	}

	// If no genuine reviews exist at all:
	if len(di.allGenuineReviews) == 0 {
		if di.historyIncomplete || di.budgetExhausted || di.incompleteProjection {
			di.class = classUnknownHistory
			di.disputeReason = "incomplete_history_or_projection"
			return di
		}
		di.class = classNeverAcceptedDraft
		return di
	}

	// Build coverage DAG among genuine reviews on this Decision.
	// Review B covers review A iff A is in B.Basis.PriorStatusChanges OR A is a causal ancestor of B
	// (and B is valid, or if B is an invalid review that is later covered by a fresh valid review C!).
	revByVer := make(map[string]*genuineReview, len(di.allGenuineReviews))
	revParents := make(map[string][]string, len(di.allGenuineReviews))
	var revVers []string
	for _, r := range di.allGenuineReviews {
		revByVer[r.CommitVersion] = r
		revVers = append(revVers, r.CommitVersion)
		var ps []string
		// Direct PriorStatusChanges edges
		for _, prior := range r.Basis.PriorStatusChanges {
			if prior != "" && prior != r.CommitVersion {
				ps = append(ps, prior)
			}
		}
		// Causal ancestors among other genuine reviews
		for _, other := range di.allGenuineReviews {
			if other.CommitVersion != r.CommitVersion && di.ancestors[r.CommitVersion][other.CommitVersion] {
				ps = append(ps, other.CommitVersion)
			}
		}
		revParents[r.CommitVersion] = CanonicalizeAreas(ps)
	}
	revAnc := computeAncestors(revParents)
	revHeads := findDAGHeads(revVers, revAnc)

	// Remember any rejected linking reviews (needed for competing root assignment concurrent-rejection check).
	for _, r := range di.allGenuineReviews {
		if len(r.Basis.RootAssignments) > 0 || len(r.Basis.CompetingReviewChanges) > 0 {
			if r.Action == ReviewActionReject {
				di.rejectedLinkingReviews = append(di.rejectedLinkingReviews, r)
			}
		}
	}

	// Multiple concurrent genuine review heads (e.g. offline accept vs reject!) -> disputed!
	if len(revHeads) > 1 {
		di.class = classDisputedReview
		di.disputeReason = "concurrent_review_status_conflict"
		di.pendingKind = PendingReviewStatusConflict
		for _, h := range revHeads {
			di.competingReviewRefs = append(di.competingReviewRefs, VersionRef{
				SpaceID:  di.spaceID,
				ObjectID: di.objectID,
				Version:  h,
			})
		}
		slices.SortFunc(di.competingReviewRefs, compareVersionRef)
		return di
	}

	if len(revHeads) == 0 {
		// Cycle in review commits -> withheld!
		di.class = classDisputedReview
		di.disputeReason = "review_commit_cycle"
		di.pendingKind = PendingReviewStatusConflict
		return di
	}

	head := revByVer[revHeads[0]]
	di.winningReview = head

	// If the winning review head itself failed validation:
	if !head.Valid {
		if hasUnknownAuthority && head.InvalidReason == "" {
			di.class = classUnknownHistory
			di.disputeReason = "unknown_reviewer_authority"
			return di
		}
		di.class = classDisputedReview
		di.disputeReason = head.InvalidReason
		if head.NeedsSoloToShared {
			di.pendingKind = PendingSoloToSharedReview
		} else if head.IsLegacyStatusFirst {
			di.pendingKind = PendingLegacyReview
		} else if invalidPendingKind != "" {
			di.pendingKind = invalidPendingKind
		} else {
			di.pendingKind = PendingReviewStatusConflict
		}
		return di
	}

	// If head is a valid final rejection:
	if head.Action == ReviewActionReject {
		// Make sure there is no uncovered conflicting review (already guaranteed by len(revHeads)==1).
		if di.historyIncomplete || di.budgetExhausted {
			di.class = classUnknownHistory
			di.disputeReason = "incomplete_history"
			return di
		}
		di.class = classFinallyRejected
		return di
	}

	// Head is a valid acceptance!
	// 1. Check against CURRENT space reviewers restriction (even after repair or reviewer departure!).
	if oi != nil && oi.state.Status == ApplicabilityCurrent {
		if !controlAllowsAccount(oi.state.Reviewers, head.Signer) {
			di.class = classDisputedReview
			di.disputeReason = "reviewer_removed_from_list"
			di.pendingKind = PendingReviewerRemoved
			return di
		}
	}

	// 2. Check post-approval material edits (and concurrent edits) against head.AcceptedVersion!
	accMat := di.materialByVer[head.AcceptedVersion]
	if accMat == nil {
		if di.historyIncomplete {
			di.class = classUnknownHistory
			di.disputeReason = "missing_accepted_material"
			return di
		}
		di.class = classDisputedReview
		di.disputeReason = "missing_accepted_material"
		di.pendingKind = PendingMaterialEditAfterReview
		return di
	}

	// Check every operative material version that is NOT an ancestor of head.AcceptedVersion
	// (covers both descendants of AcceptedVersion — including edit-then-revert — AND concurrent offline edits!).
	for _, ver := range di.operativeMaterialVers {
		if ver == head.AcceptedVersion {
			continue
		}
		if di.ancestors[head.AcceptedVersion][ver] {
			continue // strictly before AcceptedVersion
		}
		// If this version was explicitly covered as a disputed revision in a fresher review?
		// No: a fresh acceptance pins the NEW AcceptedVersion itself! So any version NOT <= AcceptedVersion
		// that differs materially from accMat is an unreviewed post-approval / concurrent edit!
		m := di.materialByVer[ver]
		if !materialFieldsComplete(m) {
			di.incompleteProjection = true
			continue
		}
		if !decisionMaterialEqual(accMat, m) {
			di.postApprovalEditedVers = append(di.postApprovalEditedVers, ver)
		}
	}

	if len(di.postApprovalEditedVers) > 0 {
		slices.Sort(di.postApprovalEditedVers)
		di.class = classDisputedReview
		di.disputeReason = "post_approval_material_edit"
		di.pendingKind = PendingMaterialEditAfterReview
		// Preserve BOTH reviewed subject (via materialForReview) AND every edited version's new subject
		// so moving a Decision out of a disputed subject invalidates BOTH old and new groups!
		oldSubj, oldOK := subjectFromMaterial(di.spaceID, di.objectID, accMat)
		for _, ev := range di.postApprovalEditedVers {
			if newSubj, ok := subjectFromMaterial(di.spaceID, di.objectID, di.materialByVer[ev]); ok {
				if !oldOK || !newSubj.Equal(oldSubj) {
					di.extraEditedSubjects = append(di.extraEditedSubjects, newSubj)
				}
			}
		}
		return di
	}

	// 3. Check confirmed Project binding revision if pinned in reviewBasis.
	if oi != nil && head.Basis.BindingRevision != "" && head.Basis.ProjectID != "" {
		if pb, ok := oi.state.ConfirmedProjects[head.Basis.ProjectID]; ok {
			if pb.Status == ApplicabilityWithheld {
				di.class = classDisputedReview
				di.disputeReason = "project_binding_withheld"
				di.pendingKind = PendingMaterialEditAfterReview
				return di
			}
			if pb.Status == ApplicabilityUnknown {
				di.class = classUnknownHistory
				di.disputeReason = "project_binding_unknown"
				return di
			}
			if pb.BindingRevision != "" && pb.BindingRevision != head.Basis.BindingRevision {
				di.class = classDisputedReview
				di.disputeReason = "project_binding_changed"
				di.pendingKind = PendingMaterialEditAfterReview
				// Also invalidate the new repo binding's subject!
				if pb.CanonicalRepoID != "" && pb.CanonicalRepoID != accMat.Repo && accMat.Key != "" {
					di.extraEditedSubjects = append(di.extraEditedSubjects, SubjectSpec{
						SpaceID:         di.spaceID,
						ProjectID:       accMat.ProjectID,
						CanonicalRepoID: pb.CanonicalRepoID,
						CanonicalAreas:  CanonicalizeAreas(accMat.Areas),
						Key:             accMat.Key,
					})
				}
				return di
			}
		}
	}

	// Also if there was an unrecovered invalid commit attempt that isn't covered by head?
	// Covered by revHeads == 1 since head covers all earlier commits!
	_ = hasAnyInvalidCommit
	_ = invalidAcceptReason

	// Check incomplete history / projection / budget (note: withheld checks above already ran first
	// so withheld > unknown is respected!).
	if di.historyIncomplete || di.budgetExhausted || di.incompleteProjection || hasUnknownAuthority {
		di.class = classUnknownHistory
		di.disputeReason = "incomplete_history_or_budget"
		return di
	}

	di.class = classValidAccepted
	return di
}

type edgeKey struct {
	spaceID  string
	sourceID string
	targetID string
}

func classifyMalformedAndCrossScope(
	refs []ObjectRef,
	byRef map[ObjectRef]*decisionInternal,
	extrinsic ExtrinsicInputs,
) {
	// First compute each Decision's own scope tuple.
	for _, ref := range refs {
		di := byRef[ref]
		m := di.materialForReview()
		if di.postApprovalEditedVers != nil && di.latestMaterial != nil {
			// Use accepted material for original scope if available
			if di.winningReview != nil && di.materialByVer[di.winningReview.AcceptedVersion] != nil {
				m = di.materialByVer[di.winningReview.AcceptedVersion]
			}
		}
		di.scopeTuple, di.scopeKnown = scopeTupleFromMaterial(di.spaceID, m)
	}

	// Helper to check if a NeverAcceptedDraft participates in any self-link, cross-scope, or cycle.
	for _, ref := range refs {
		di := byRef[ref]
		if di.class != classNeverAcceptedDraft {
			continue
		}
		if di.latestMaterial == nil {
			continue
		}
		malformed := false
		for _, targetID := range CanonicalizeAreas(di.latestMaterial.Supersedes) {
			if targetID == di.objectID {
				malformed = true
				break
			}
			tRef := ObjectRef{SpaceID: di.spaceID, ObjectID: targetID}
			tdi, exists := byRef[tRef]
			if !exists {
				// Missing target on draft
				if !di.historyIncomplete {
					malformed = true
					break
				}
				continue
			}
			if di.scopeKnown && tdi.scopeKnown && di.scopeTuple != tdi.scopeTuple {
				malformed = true
				break
			}
		}
		if !malformed && len(di.latestMaterial.Supersedes) > 0 {
			// Check if draft can reach itself via supersedes links (draft cycle).
			if canReachSelfDraft(di.ref, byRef) {
				malformed = true
			}
		}
		if malformed {
			di.quarantinedDraft = true
			di.disputeReason = "quarantined_malformed_draft"
			if subj, ok := subjectFromMaterial(di.spaceID, di.objectID, di.latestMaterial); ok {
				di.subject = subj
				di.subjectID = subj.CanonicalID()
			}
		}
	}

	// Now inspect outgoing edges on accepted / disputed Decisions for self-links and cross-scope links.
	for _, ref := range refs {
		di := byRef[ref]
		if di.quarantinedDraft || di.class == classNeverAcceptedDraft || di.class == classFinallyRejected {
			continue
		}
		m := di.materialForReview()
		if m == nil {
			continue
		}
		srcVer := di.latestMaterialVer
		if di.winningReview != nil && di.winningReview.AcceptedVersion != "" {
			srcVer = di.winningReview.AcceptedVersion
		}
		for _, targetID := range CanonicalizeAreas(m.Supersedes) {
			if targetID == di.objectID {
				di.malformedOutgoingEdges = append(di.malformedOutgoingEdges, ExcludedEdge{
					SourceObjectID: di.objectID,
					SourceVersion:  srcVer,
					LinkChangeID:   srcVer,
					TargetObjectID: targetID,
				})
				continue
			}
			// Explicit foreign-space reference (any://o/<otherSpace>/<objId>) preserved by ExtractFacts:
			// always a cross-scope link set aside at source only; never matches a local object ID!
			if strings.HasPrefix(targetID, "any://o/") {
				di.crossScopeTargets[targetID] = true
				di.malformedOutgoingEdges = append(di.malformedOutgoingEdges, ExcludedEdge{
					SourceObjectID: di.objectID,
					SourceVersion:  srcVer,
					LinkChangeID:   srcVer,
					TargetObjectID: targetID,
				})
				continue
			}
			tRef := ObjectRef{SpaceID: di.spaceID, ObjectID: targetID}
			tdi, exists := byRef[tRef]
			if !exists {
				if !isHistoryComplete(extrinsic.Verification, di.spaceID, di.spaceID+"/"+targetID) ||
					extrinsic.Verification.SnapshotTruncated[di.spaceID] {
					if di.class == classValidAccepted {
						di.class = classUnknownHistory
						di.disputeReason = "missing_supersedes_target_history"
					}
				} else {
					di.malformedOutgoingEdges = append(di.malformedOutgoingEdges, ExcludedEdge{
						SourceObjectID: di.objectID,
						SourceVersion:  srcVer,
						LinkChangeID:   srcVer,
						TargetObjectID: targetID,
					})
				}
				continue
			}
			if !di.scopeKnown || !tdi.scopeKnown {
				if di.class == classValidAccepted {
					di.class = classUnknownHistory
					di.disputeReason = "unknown_scope_for_link"
				}
				continue
			}
			if di.scopeTuple != tdi.scopeTuple {
				// Cross-scope edge: set aside at SOURCE only! Never affects target's scope!
				di.crossScopeTargets[targetID] = true
				di.malformedOutgoingEdges = append(di.malformedOutgoingEdges, ExcludedEdge{
					SourceObjectID: di.objectID,
					SourceVersion:  srcVer,
					LinkChangeID:   srcVer,
					TargetObjectID: targetID,
				})
			}
		}
	}
}

func canReachSelfDraft(start ObjectRef, byRef map[ObjectRef]*decisionInternal) bool {
	vis := make(map[ObjectRef]bool)
	queue := []ObjectRef{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		cdi := byRef[cur]
		if cdi == nil || cdi.class == classFinallyRejected {
			continue
		}
		m := cdi.materialForReview()
		if m == nil {
			continue
		}
		for _, tid := range CanonicalizeAreas(m.Supersedes) {
			next := ObjectRef{SpaceID: cur.SpaceID, ObjectID: tid}
			if next == start {
				return true
			}
			if !vis[next] {
				vis[next] = true
				queue = append(queue, next)
			}
		}
	}
	return false
}

// resolveExclusionsAndRootAssignments validates recovery excludedEdges and resolves
// reviewBasis.rootAssignments by (spaceID, rootID) BEFORE grouping by key!
func resolveExclusionsAndRootAssignments(
	refs []ObjectRef,
	byRef map[ObjectRef]*decisionInternal,
) (
	excludedEdgeSet map[edgeKey]bool,
	excludedByRecovery map[ObjectRef]bool,
	recoveryDamagedSources map[ObjectRef]bool,
	conflictRoots map[ObjectRef]bool,
	conflictSubjects map[string]bool,
	conflictDecisions map[ObjectRef]bool,
	rootAssignMap map[ObjectRef]SubjectSpec,
	pending []PendingItem,
) {
	excludedEdgeSet = make(map[edgeKey]bool)
	excludedByRecovery = make(map[ObjectRef]bool)
	recoveryDamagedSources = make(map[ObjectRef]bool)
	conflictRoots = make(map[ObjectRef]bool)
	conflictSubjects = make(map[string]bool)
	conflictDecisions = make(map[ObjectRef]bool)
	rootAssignMap = make(map[ObjectRef]SubjectSpec)

	// --- Part A: Validate recovery excludedEdges from ValidAccepted Decisions ---
	type recoveryClaim struct {
		recRef     ObjectRef
		spaceID    string
		edges      []ExcludedEdge
		edgeSig    string
		sources    []ObjectRef
		subjectKey string
	}
	var recoveries []recoveryClaim

	for _, ref := range refs {
		di := byRef[ref]
		if di.class != classValidAccepted || di.winningReview == nil || len(di.winningReview.Basis.ExcludedEdges) == 0 {
			continue
		}
		recMat := di.materialForReview()
		if recMat == nil {
			continue
		}
		recScope, recScopeOK := scopeTupleFromMaterial(di.spaceID, recMat)
		if !recScopeOK {
			continue
		}
		recSubj, _ := subjectFromMaterial(di.spaceID, di.objectID, recMat)

		// Validate every excluded edge belongs to this recovery's scope and still matches source's current link!
		validRecovery := true
		var sources []ObjectRef
		edges := make([]ExcludedEdge, len(di.winningReview.Basis.ExcludedEdges))
		copy(edges, di.winningReview.Basis.ExcludedEdges)
		slices.SortFunc(edges, func(a, b ExcludedEdge) int {
			if c := strings.Compare(a.SourceObjectID, b.SourceObjectID); c != 0 {
				return c
			}
			if c := strings.Compare(a.TargetObjectID, b.TargetObjectID); c != 0 {
				return c
			}
			return strings.Compare(a.SourceVersion, b.SourceVersion)
		})

		for _, ex := range edges {
			sRef := ObjectRef{SpaceID: di.spaceID, ObjectID: ex.SourceObjectID}
			sdi, ok := byRef[sRef]
			if !ok {
				validRecovery = false
				break
			}
			// Scope check: only exclude sources in the recovery's own verified scope!
			if !sdi.scopeKnown || sdi.scopeTuple != recScope {
				validRecovery = false
				break
			}
			// Source link version check: if source's link changed after preview, recovery is stale!
			sMat := sdi.materialForReview()
			if sMat == nil || !slices.Contains(sMat.Supersedes, ex.TargetObjectID) {
				validRecovery = false
				break
			}
			if ex.SourceVersion != "" {
				// Ensure no unreviewed link change occurred on source since ex.SourceVersion.
				if sdi.latestMaterialVer != "" && sdi.latestMaterialVer != ex.SourceVersion {
					if mLatest := sdi.materialByVer[sdi.latestMaterialVer]; mLatest != nil {
						if mPinned := sdi.materialByVer[ex.SourceVersion]; mPinned != nil {
							if !slices.Equal(CanonicalizeAreas(mLatest.Supersedes), CanonicalizeAreas(mPinned.Supersedes)) {
								validRecovery = false
								break
							}
						}
					}
				}
			}
			// Recovery MUST also supersede each damaged source!
			if !slices.Contains(recMat.Supersedes, ex.SourceObjectID) {
				validRecovery = false
				break
			}
			sources = append(sources, sRef)
		}

		if !validRecovery {
			di.class = classDisputedReview
			di.disputeReason = "stale_or_invalid_recovery_exclusions"
			di.pendingKind = PendingMalformedLinkRecovery
			continue
		}

		sigBytes, _ := json.Marshal(edges)
		recoveries = append(recoveries, recoveryClaim{
			recRef:     ref,
			spaceID:    di.spaceID,
			edges:      edges,
			edgeSig:    string(sigBytes),
			sources:    sources,
			subjectKey: recSubj.CanonicalID(),
		})
	}

	// Check for incompatible exclusions across recoveries sharing any SourceObjectID.
	recBySource := make(map[ObjectRef][]recoveryClaim)
	for _, rc := range recoveries {
		for _, s := range rc.sources {
			recBySource[s] = append(recBySource[s], rc)
		}
	}
	incompatibleRec := make(map[ObjectRef]bool)
	for _, claims := range recBySource {
		if len(claims) <= 1 {
			continue
		}
		firstSig := claims[0].edgeSig
		firstSubj := claims[0].subjectKey
		for _, c := range claims[1:] {
			if c.edgeSig != firstSig || c.subjectKey != firstSubj {
				// Incompatible exclusions or different keys on overlapping source -> withhold ALL!
				for _, x := range claims {
					incompatibleRec[x.recRef] = true
				}
				break
			}
		}
	}

	for _, rc := range recoveries {
		if incompatibleRec[rc.recRef] {
			di := byRef[rc.recRef]
			di.class = classDisputedReview
			di.disputeReason = "competing_incompatible_recovery_exclusions"
			di.pendingKind = PendingMalformedLinkRecovery
			continue
		}
		excludedByRecovery[rc.recRef] = true
		for _, ex := range rc.edges {
			ek := edgeKey{
				spaceID:  rc.spaceID,
				sourceID: ex.SourceObjectID,
				targetID: ex.TargetObjectID,
			}
			excludedEdgeSet[ek] = true
			sRef := ObjectRef{SpaceID: rc.spaceID, ObjectID: ex.SourceObjectID}
			recoveryDamagedSources[sRef] = true
		}
	}

	// --- Part B: Competing rootAssignments & concurrent opposite rejections ---
	type assignClaim struct {
		decisionRef ObjectRef
		spaceID     string
		rootRef     ObjectRef
		target      SubjectSpec
		disputed    bool
	}
	var allClaims []assignClaim
	claimsByRoot := make(map[ObjectRef][]assignClaim)
	claimsByDecision := make(map[ObjectRef][]assignClaim)

	// 1. Check concurrent opposite rejections touching the same root (even on different Decisions!).
	type rejTouch struct {
		decisionRef ObjectRef
		rev         *genuineReview
		roots       []ObjectRef
		destSubjs   []string
	}
	var rejTouches []rejTouch

	for _, ref := range refs {
		di := byRef[ref]
		if di.class == classFinallyRejected && di.winningReview != nil {
			// Gather roots touched by the rejected linking Decision (from its earlier accept or rejection basis).
			rootMap := make(map[ObjectRef]bool)
			destMap := make(map[string]bool)
			for _, r := range di.allGenuineReviews {
				for _, ra := range r.Basis.RootAssignments {
					// Reject cross-space root assignments: a review in space B can NEVER regroup a root in space A!
					if (ra.SpaceID != "" && ra.SpaceID != di.spaceID) ||
						(ra.SubjectKey.SpaceID != "" && ra.SubjectKey.SpaceID != di.spaceID) {
						continue
					}
					rootMap[ObjectRef{SpaceID: di.spaceID, ObjectID: ra.RootID}] = true
					dest := ra.SubjectKey
					dest.SpaceID = di.spaceID
					destMap[dest.CanonicalID()] = true
				}
				for _, ra := range r.Basis.RemainingAssignments {
					if (ra.SpaceID != "" && ra.SpaceID != di.spaceID) ||
						(ra.SubjectKey.SpaceID != "" && ra.SubjectKey.SpaceID != di.spaceID) {
						continue
					}
					rootMap[ObjectRef{SpaceID: di.spaceID, ObjectID: ra.RootID}] = true
					dest := ra.SubjectKey
					dest.SpaceID = di.spaceID
					destMap[dest.CanonicalID()] = true
				}
			}
			if len(rootMap) > 0 {
				var rList []ObjectRef
				for rr := range rootMap {
					rList = append(rList, rr)
				}
				slices.SortFunc(rList, compareObjectRef)
				var dList []string
				for ds := range destMap {
					dList = append(dList, ds)
				}
				slices.Sort(dList)
				rejTouches = append(rejTouches, rejTouch{
					decisionRef: ref,
					rev:         di.winningReview,
					roots:       rList,
					destSubjs:   dList,
				})
			}
		}
	}

	// Detect pairs of final rejections touching an overlapping root that do NOT cite each other!
	concurrentRejDecisions := make(map[ObjectRef]bool)
	for i := 0; i < len(rejTouches); i++ {
		for j := i + 1; j < len(rejTouches); j++ {
			a, b := rejTouches[i], rejTouches[j]
			if a.decisionRef.SpaceID != b.decisionRef.SpaceID {
				continue
			}
			overlap := false
			for _, ra := range a.roots {
				if slices.Contains(b.roots, ra) {
					overlap = true
					break
				}
			}
			if !overlap {
				continue
			}
			aCoversB := slices.Contains(a.rev.Basis.CompetingReviewChanges, b.rev.CommitVersion) ||
				slices.Contains(a.rev.Basis.PriorStatusChanges, b.rev.CommitVersion)
			bCoversA := slices.Contains(b.rev.Basis.CompetingReviewChanges, a.rev.CommitVersion) ||
				slices.Contains(b.rev.Basis.PriorStatusChanges, a.rev.CommitVersion)
			if !aCoversB && !bCoversA {
				// Concurrent opposite rejections across the same root -> withhold BOTH!
				concurrentRejDecisions[a.decisionRef] = true
				concurrentRejDecisions[b.decisionRef] = true
				for _, rr := range a.roots {
					conflictRoots[rr] = true
				}
				for _, rr := range b.roots {
					conflictRoots[rr] = true
				}
				for _, ds := range a.destSubjs {
					conflictSubjects[ds] = true
				}
				for _, ds := range b.destSubjs {
					conflictSubjects[ds] = true
				}
			}
		}
	}

	// 2. Collect active & disputed rootAssignments from ValidAccepted, DisputedReview,
	//    and concurrent-opposite-rejected linking Decisions.
	for _, ref := range refs {
		di := byRef[ref]
		if di.class == classNeverAcceptedDraft || di.quarantinedDraft {
			continue
		}
		if di.class == classFinallyRejected && !concurrentRejDecisions[ref] {
			// Clean final rejection removes linking Decision's assignment and displacement together!
			continue
		}

		// Gather rootAssignments from winningReview (or any accepted review on a disputed Decision).
		var ras []RootAssignment
		disputed := di.class != classValidAccepted || concurrentRejDecisions[ref]
		if di.winningReview != nil && len(di.winningReview.Basis.RootAssignments) > 0 {
			ras = di.winningReview.Basis.RootAssignments
		} else if disputed {
			for _, r := range di.allGenuineReviews {
				if r.Action == ReviewActionAccept && len(r.Basis.RootAssignments) > 0 {
					ras = append(ras, r.Basis.RootAssignments...)
				}
			}
		}

		for _, ra := range ras {
			// Enforce same-space scope boundary: ignore cross-space rootAssignments.
			if (ra.SpaceID != "" && ra.SpaceID != di.spaceID) ||
				(ra.SubjectKey.SpaceID != "" && ra.SubjectKey.SpaceID != di.spaceID) {
				continue
			}
			sp := di.spaceID
			rr := ObjectRef{SpaceID: sp, ObjectID: ra.RootID}
			target := ra.SubjectKey
			target.SpaceID = sp
			target.CanonicalAreas = CanonicalizeAreas(target.CanonicalAreas)
			cl := assignClaim{
				decisionRef: ref,
				spaceID:     sp,
				rootRef:     rr,
				target:      target,
				disputed:    disputed,
			}
			allClaims = append(allClaims, cl)
			claimsByRoot[rr] = append(claimsByRoot[rr], cl)
			claimsByDecision[ref] = append(claimsByDecision[ref], cl)
		}
	}

	// 3. Identify roots with incompatible or disputed claims.
	initialConflictRoots := make(map[ObjectRef]bool)
	for rr := range conflictRoots {
		initialConflictRoots[rr] = true
	}

	rootKeys := make([]ObjectRef, 0, len(claimsByRoot))
	for rr := range claimsByRoot {
		rootKeys = append(rootKeys, rr)
	}
	slices.SortFunc(rootKeys, compareObjectRef)

	for _, rr := range rootKeys {
		claims := claimsByRoot[rr]
		firstID := claims[0].target.CanonicalID()
		incompatible := false
		for _, c := range claims {
			if c.disputed || c.target.CanonicalID() != firstID {
				incompatible = true
				break
			}
		}
		if incompatible {
			initialConflictRoots[rr] = true
		}
	}

	// 4. Transitive closure over all overlapping roots, linking Decisions, and destination subjects!
	if len(initialConflictRoots) > 0 {
		// Build connected components of conflicting claims so we emit clean Pending items per component.
		visitedRoots := make(map[ObjectRef]bool)
		seedRoots := make([]ObjectRef, 0, len(initialConflictRoots))
		for rr := range initialConflictRoots {
			seedRoots = append(seedRoots, rr)
		}
		slices.SortFunc(seedRoots, compareObjectRef)

		for _, seed := range seedRoots {
			if visitedRoots[seed] {
				continue
			}
			compRoots := make(map[ObjectRef]bool)
			compDecs := make(map[ObjectRef]bool)
			compSubjs := make(map[string]bool)

			queue := []ObjectRef{seed}
			visitedRoots[seed] = true
			compRoots[seed] = true

			for len(queue) > 0 {
				curRoot := queue[0]
				queue = queue[1:]
				for _, cl := range claimsByRoot[curRoot] {
					compDecs[cl.decisionRef] = true
					compSubjs[cl.target.CanonicalID()] = true
					// Follow every other root claimed by the same linking Decision!
					for _, siblingCl := range claimsByDecision[cl.decisionRef] {
						compSubjs[siblingCl.target.CanonicalID()] = true
						if !visitedRoots[siblingCl.rootRef] {
							visitedRoots[siblingCl.rootRef] = true
							compRoots[siblingCl.rootRef] = true
							queue = append(queue, siblingCl.rootRef)
						}
					}
				}
				// Also pull in any linking Decisions claiming a destination subject in compSubjs!
				for _, cl := range allClaims {
					if compSubjs[cl.target.CanonicalID()] && !compDecs[cl.decisionRef] {
						compDecs[cl.decisionRef] = true
						for _, siblingCl := range claimsByDecision[cl.decisionRef] {
							compSubjs[siblingCl.target.CanonicalID()] = true
							if !visitedRoots[siblingCl.rootRef] {
								visitedRoots[siblingCl.rootRef] = true
								compRoots[siblingCl.rootRef] = true
								queue = append(queue, siblingCl.rootRef)
							}
						}
					}
				}
			}

			var sortedRoots []ObjectRef
			for rr := range compRoots {
				conflictRoots[rr] = true
				sortedRoots = append(sortedRoots, rr)
			}
			slices.SortFunc(sortedRoots, compareObjectRef)

			var competingRefs []VersionRef
			for dref := range compDecs {
				conflictDecisions[dref] = true
				if ddi := byRef[dref]; ddi != nil {
					v := ddi.latestMaterialVer
					if ddi.winningReview != nil && ddi.winningReview.AcceptedVersion != "" {
						v = ddi.winningReview.AcceptedVersion
					}
					competingRefs = append(competingRefs, VersionRef{
						SpaceID:  dref.SpaceID,
						ObjectID: dref.ObjectID,
						Version:  v,
					})
				}
			}
			slices.SortFunc(competingRefs, compareVersionRef)

			for sid := range compSubjs {
				conflictSubjects[sid] = true
			}

			// Also mark any Decision that supersedes a conflicting root (e.g. late sibling Y'!) as affected!
			var affectedRefs []VersionRef
			for _, ref := range refs {
				di := byRef[ref]
				if di.quarantinedDraft || di.class == classFinallyRejected {
					continue
				}
				if reachesAnyRoot(ref, compRoots, byRef, excludedEdgeSet) {
					conflictDecisions[ref] = true
					affectedRefs = append(affectedRefs, VersionRef{
						SpaceID:  ref.SpaceID,
						ObjectID: ref.ObjectID,
						Version:  di.latestMaterialVer,
					})
				}
			}
			slices.SortFunc(affectedRefs, compareVersionRef)

			pending = append(pending, PendingItem{
				ID:            "pending:root-assignment:" + seed.SpaceID + ":" + seed.ObjectID,
				Kind:          PendingRootAssignmentConflict,
				SpaceID:       seed.SpaceID,
				Summary:       "Competing root assignments require resolution before grouping answers",
				CompetingRefs: competingRefs,
				AffectedRefs:  affectedRefs,
				AffectedRoots: sortedRoots,
			})
		}
	}

	// Populate unambiguous root assignments for non-conflicting roots.
	for _, rr := range rootKeys {
		if conflictRoots[rr] {
			continue
		}
		rootAssignMap[rr] = claimsByRoot[rr][0].target
	}

	return
}

func reachesAnyRoot(start ObjectRef, targets map[ObjectRef]bool, byRef map[ObjectRef]*decisionInternal, excluded map[edgeKey]bool) bool {
	if targets[start] {
		return true
	}
	vis := map[ObjectRef]bool{start: true}
	queue := []ObjectRef{start}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		cdi := byRef[cur]
		if cdi == nil || cdi.class == classFinallyRejected || cdi.quarantinedDraft {
			continue
		}
		m := cdi.materialForReview()
		if m == nil {
			continue
		}
		for _, tid := range CanonicalizeAreas(m.Supersedes) {
			ek := edgeKey{spaceID: cur.SpaceID, sourceID: cur.ObjectID, targetID: tid}
			if excluded[ek] || cdi.crossScopeTargets[tid] {
				continue
			}
			next := ObjectRef{SpaceID: cur.SpaceID, ObjectID: tid}
			if targets[next] {
				return true
			}
			if !vis[next] {
				vis[next] = true
				queue = append(queue, next)
			}
		}
	}
	return false
}

// assignSubjectsAndDetectCycles resolves canonical subjects (inheriting from roots and
// unambiguous rootAssignments) and detects uncovered cycles and malformed links per subject.
func assignSubjectsAndDetectCycles(
	refs []ObjectRef,
	byRef map[ObjectRef]*decisionInternal,
	excludedEdgeSet map[edgeKey]bool,
	rootAssignMap map[ObjectRef]SubjectSpec,
	conflictDecisions map[ObjectRef]bool,
) (map[string]bool, []PendingItem) {
	cycleBlockedSubjects := make(map[string]bool)
	var pending []PendingItem

	// Build active same-scope, non-excluded supersedes adjacency:
	// - adj excludes FinallyRejected (used for cycle detection on active/disputed Decisions)
	// - lineageAdj includes FinallyRejected so replacements like C in keyless A <- B <- C
	//   still trace through rejected intermediate B to original root A.
	adj := make(map[ObjectRef][]ObjectRef)
	lineageAdj := make(map[ObjectRef][]ObjectRef)
	for _, ref := range refs {
		di := byRef[ref]
		if di.quarantinedDraft {
			continue
		}
		m := di.materialForReview()
		if m == nil {
			continue
		}
		for _, tid := range CanonicalizeAreas(m.Supersedes) {
			ek := edgeKey{spaceID: di.spaceID, sourceID: di.objectID, targetID: tid}
			if excludedEdgeSet[ek] || di.crossScopeTargets[tid] {
				continue
			}
			tRef := ObjectRef{SpaceID: di.spaceID, ObjectID: tid}
			if tdi, ok := byRef[tRef]; ok && !tdi.quarantinedDraft {
				lineageAdj[ref] = append(lineageAdj[ref], tRef)
				if di.class != classFinallyRejected {
					adj[ref] = append(adj[ref], tRef)
				}
			}
		}
	}

	// Find cycles among accepted/disputed Decisions using Tarjan's SCC!
	var activeNodes []ObjectRef
	activeSet := make(map[ObjectRef]bool)
	for _, ref := range refs {
		di := byRef[ref]
		if di.quarantinedDraft || di.class == classNeverAcceptedDraft || di.class == classFinallyRejected {
			continue
		}
		activeNodes = append(activeNodes, ref)
		activeSet[ref] = true
	}

	inCycle := make(map[ObjectRef]bool)
	var cycleEdgesByNode = make(map[ObjectRef][]ExcludedEdge)

	// Tarjan SCC on activeNodes
	idx := 0
	indexMap := make(map[ObjectRef]int)
	lowlink := make(map[ObjectRef]int)
	onStack := make(map[ObjectRef]bool)
	var stack []ObjectRef
	var sccs [][]ObjectRef

	var strongConnect func(v ObjectRef)
	strongConnect = func(v ObjectRef) {
		indexMap[v] = idx
		lowlink[v] = idx
		idx++
		stack = append(stack, v)
		onStack[v] = true

		for _, w := range adj[v] {
			if !activeSet[w] {
				continue
			}
			if _, visited := indexMap[w]; !visited {
				strongConnect(w)
				if lowlink[w] < lowlink[v] {
					lowlink[v] = lowlink[w]
				}
			} else if onStack[w] {
				if indexMap[w] < lowlink[v] {
					lowlink[v] = indexMap[w]
				}
			}
		}

		if lowlink[v] == indexMap[v] {
			var comp []ObjectRef
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[w] = false
				comp = append(comp, w)
				if w == v {
					break
				}
			}
			sccs = append(sccs, comp)
		}
	}

	for _, v := range activeNodes {
		if _, visited := indexMap[v]; !visited {
			strongConnect(v)
		}
	}

	for _, comp := range sccs {
		isCyclic := len(comp) > 1
		if len(comp) == 1 {
			v := comp[0]
			if slices.Contains(adj[v], v) {
				isCyclic = true
			}
		}
		if !isCyclic {
			continue
		}
		compSet := make(map[ObjectRef]bool, len(comp))
		for _, v := range comp {
			compSet[v] = true
			inCycle[v] = true
		}
		for _, v := range comp {
			vdi := byRef[v]
			vVer := vdi.latestMaterialVer
			if vdi.winningReview != nil && vdi.winningReview.AcceptedVersion != "" {
				vVer = vdi.winningReview.AcceptedVersion
			}
			for _, w := range adj[v] {
				if compSet[w] {
					cycleEdgesByNode[v] = append(cycleEdgesByNode[v], ExcludedEdge{
						SourceObjectID: v.ObjectID,
						SourceVersion:  vVer,
						LinkChangeID:   vVer,
						TargetObjectID: w.ObjectID,
					})
				}
			}
		}
	}

	// Assign subjects for every non-quarantined Decision!
	// Pass 1: roots (zero valid same-scope supersedes edges in lineageAdj, OR linking Decision with explicit RootAssignments).
	rootSubject := make(map[ObjectRef]SubjectSpec)
	for _, ref := range refs {
		di := byRef[ref]
		if di.quarantinedDraft {
			continue
		}
		if assigned, ok := rootAssignMap[ref]; ok {
			rootSubject[ref] = assigned
			continue
		}
		m := di.materialForReview()
		ownSubj, _ := subjectFromMaterial(di.spaceID, di.objectID, m)
		if len(lineageAdj[ref]) == 0 {
			rootSubject[ref] = ownSubj
		} else if di.winningReview != nil && len(di.winningReview.Basis.RootAssignments) > 0 && !conflictDecisions[ref] {
			// Verify at least one valid same-space RootAssignment exists on this linking Decision.
			for _, ra := range di.winningReview.Basis.RootAssignments {
				if (ra.SpaceID == "" || ra.SpaceID == di.spaceID) &&
					(ra.SubjectKey.SpaceID == "" || ra.SubjectKey.SpaceID == di.spaceID) {
					dest := ra.SubjectKey
					dest.SpaceID = di.spaceID
					dest.CanonicalAreas = CanonicalizeAreas(dest.CanonicalAreas)
					rootSubject[ref] = dest
					break
				}
			}
		}
	}

	// Pass 2: resolve every Decision's subject by walking adj to its root(s).
	for _, ref := range refs {
		di := byRef[ref]
		if di.quarantinedDraft {
			continue
		}
		if s, ok := rootSubject[ref]; ok {
			di.subject = s
			di.subjectID = s.CanonicalID()
			continue
		}

		// BFS along adj (following non-excluded same-scope edges, including through finally-rejected
		// nodes like B in A <- B <- C so C still inherits A's subject even after B is rejected!).
		foundRoots := make(map[string]SubjectSpec)
		vis := map[ObjectRef]bool{ref: true}
		queue := []ObjectRef{ref}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			cdi := byRef[cur]
			if cdi == nil || cdi.quarantinedDraft {
				continue
			}
			if cur != ref {
				if rs, ok := rootSubject[cur]; ok {
					foundRoots[rs.CanonicalID()] = rs
					continue
				}
			}
			m := cdi.materialForReview()
			if m == nil {
				continue
			}
			for _, tid := range CanonicalizeAreas(m.Supersedes) {
				ek := edgeKey{spaceID: cur.SpaceID, sourceID: cur.ObjectID, targetID: tid}
				if excludedEdgeSet[ek] || cdi.crossScopeTargets[tid] {
					continue
				}
				next := ObjectRef{SpaceID: cur.SpaceID, ObjectID: tid}
				if !vis[next] {
					vis[next] = true
					queue = append(queue, next)
				}
			}
		}

		if len(foundRoots) == 1 {
			for sid, spec := range foundRoots {
				di.subject = spec
				di.subjectID = sid
			}
		} else if len(foundRoots) > 1 {
			// Multiple distinct subjects reached without a valid rootAssignment!
			// Use own subject if keyed, otherwise keyless, and quarantine malformed drafts
			// or flag cross-subject links at source.
			m := di.materialForReview()
			ownSubj, _ := subjectFromMaterial(di.spaceID, di.objectID, m)
			di.subject = ownSubj
			di.subjectID = ownSubj.CanonicalID()
			if di.class == classNeverAcceptedDraft && !di.historyIncomplete && !di.budgetExhausted {
				di.quarantinedDraft = true
				di.disputeReason = "quarantined_malformed_draft"
				di.pendingKind = PendingMalformedLinkRecovery
			} else if di.class != classNeverAcceptedDraft && di.class != classFinallyRejected {
				for _, tid := range CanonicalizeAreas(m.Supersedes) {
					tRef := ObjectRef{SpaceID: di.spaceID, ObjectID: tid}
					rs, isRoot := rootSubject[tRef]
					if !isRoot || rs.CanonicalID() != di.subjectID {
						di.crossSubjectTargets[tid] = true
						ek := edgeKey{spaceID: di.spaceID, sourceID: di.objectID, targetID: tid}
						if !excludedEdgeSet[ek] {
							di.malformedOutgoingEdges = append(di.malformedOutgoingEdges, ExcludedEdge{
								SourceObjectID: di.objectID,
								SourceVersion:  di.latestMaterialVer,
								LinkChangeID:   di.latestMaterialVer,
								TargetObjectID: tid,
							})
						}
					}
				}
			}
		} else {
			// Zero roots reached (e.g. pure cycle with no surviving root) -> use own subject!
			m := di.materialForReview()
			ownSubj, _ := subjectFromMaterial(di.spaceID, di.objectID, m)
			di.subject = ownSubj
			di.subjectID = ownSubj.CanonicalID()
		}
	}

	// Check for uncovered malformed edges & uncovered cycles per subject!
	uncoveredBySubject := make(map[string][]ExcludedEdge)
	damagedNodesBySubject := make(map[string]map[ObjectRef]bool)
	addUncovered := func(sid string, node ObjectRef, edge ExcludedEdge) {
		uncoveredBySubject[sid] = append(uncoveredBySubject[sid], edge)
		if damagedNodesBySubject[sid] == nil {
			damagedNodesBySubject[sid] = make(map[ObjectRef]bool)
		}
		damagedNodesBySubject[sid][node] = true
	}

	for _, ref := range refs {
		di := byRef[ref]
		if di.quarantinedDraft || di.class == classNeverAcceptedDraft || di.class == classFinallyRejected {
			continue
		}
		for _, me := range di.malformedOutgoingEdges {
			ek := edgeKey{spaceID: di.spaceID, sourceID: me.SourceObjectID, targetID: me.TargetObjectID}
			if !excludedEdgeSet[ek] {
				di.isDamagedSource = true
				addUncovered(di.subjectID, ref, me)
			}
		}
		if inCycle[ref] {
			di.isDamagedSource = true
			for _, ce := range cycleEdgesByNode[ref] {
				ek := edgeKey{spaceID: di.spaceID, sourceID: ce.SourceObjectID, targetID: ce.TargetObjectID}
				if !excludedEdgeSet[ek] {
					addUncovered(di.subjectID, ref, ce)
				}
			}
		}
	}

	subjKeys := make([]string, 0, len(uncoveredBySubject))
	for sid := range uncoveredBySubject {
		subjKeys = append(subjKeys, sid)
	}
	slices.Sort(subjKeys)

	for _, sid := range subjKeys {
		cycleBlockedSubjects[sid] = true
		edges := uncoveredBySubject[sid]
		slices.SortFunc(edges, func(a, b ExcludedEdge) int {
			if c := strings.Compare(a.SourceObjectID, b.SourceObjectID); c != 0 {
				return c
			}
			return strings.Compare(a.TargetObjectID, b.TargetObjectID)
		})
		// Compute exposed valid heads in this subject (giving damaged sources zero displacement power!).
		var exposed []VersionRef
		damaged := damagedNodesBySubject[sid]
		var sp string
		for _, ref := range refs {
			di := byRef[ref]
			if di.subjectID != sid || di.quarantinedDraft {
				continue
			}
			sp = di.spaceID
			if di.class == classValidAccepted && !damaged[ref] {
				// Check if displaced by any non-damaged ValidAccepted member in sid.
				disp := false
				for _, otherRef := range refs {
					odi := byRef[otherRef]
					if odi.subjectID != sid || odi.class != classValidAccepted || damaged[otherRef] || odi.isDamagedSource {
						continue
					}
					if om := odi.materialForReview(); om != nil && slices.Contains(om.Supersedes, ref.ObjectID) {
						disp = true
						break
					}
				}
				if !disp {
					exposed = append(exposed, VersionRef{
						SpaceID:  di.spaceID,
						ObjectID: di.objectID,
						Version:  di.winningReview.AcceptedVersion,
					})
				}
			}
		}
		slices.SortFunc(exposed, compareVersionRef)

		pending = append(pending, PendingItem{
			ID:            "pending:malformed-links:" + sid,
			Kind:          PendingMalformedLinkRecovery,
			SpaceID:       sp,
			SubjectID:     sid,
			Summary:       "Malformed or cyclic supersedes links withhold subject until checked recovery acceptance",
			ExcludedEdges: edges,
			ExposedHeads:  exposed,
		})
	}

	return cycleBlockedSubjects, pending
}

// checkPredecessorMaterialEdits verifies that pinned predecessors in reviewBasis.Predecessors
// (and transitively through replacement chains) have NOT suffered unreviewed material edits
// after the pinned version.
func checkPredecessorMaterialEdits(
	refs []ObjectRef,
	byRef map[ObjectRef]*decisionInternal,
	excludedEdgeSet map[edgeKey]bool,
) {
	// Direct check on pinned predecessors.
	for _, ref := range refs {
		di := byRef[ref]
		if di.class != classValidAccepted || di.winningReview == nil {
			continue
		}
		coveredDisputed := make(map[VersionRef]bool)
		for _, dr := range di.winningReview.Basis.DisputedRevisions {
			coveredDisputed[dr] = true
		}

		for _, predRef := range di.winningReview.Basis.Predecessors {
			pdi, ok := byRef[predRef.ObjectRef()]
			if !ok {
				continue
			}
			pinnedMat := pdi.materialByVer[predRef.Version]
			if pinnedMat == nil {
				continue
			}
			// Check every operative material version of pdi NOT strictly before predRef.Version.
			for _, ver := range pdi.operativeMaterialVers {
				if ver == predRef.Version || pdi.ancestors[predRef.Version][ver] {
					continue
				}
				if coveredDisputed[VersionRef{SpaceID: pdi.spaceID, ObjectID: pdi.objectID, Version: ver}] {
					continue
				}
				m := pdi.materialByVer[ver]
				if m != nil && materialFieldsComplete(m) && !decisionMaterialEqual(pinnedMat, m) {
					di.class = classDisputedReview
					di.disputeReason = "predecessor_material_edited"
					di.pendingKind = PendingMaterialEditAfterReview
					break
				}
			}
			if di.class != classValidAccepted {
				break
			}
		}
	}

	// Fixed-point transitive propagation through replacement chains:
	// track the set of underlying edited predecessor VersionRefs on each invalidated Decision
	// so a fresher resolution explicitly naming those revisions in DisputedRevisions can clear it!
	editedPredSources := make(map[ObjectRef][]VersionRef)
	for _, ref := range refs {
		di := byRef[ref]
		if di.class == classDisputedReview && di.disputeReason == "post_approval_material_edit" {
			for _, ev := range di.postApprovalEditedVers {
				editedPredSources[ref] = append(editedPredSources[ref], VersionRef{
					SpaceID:  di.spaceID,
					ObjectID: di.objectID,
					Version:  ev,
				})
			}
		}
	}
	// Populate direct predecessor edit causes found in first pass above.
	for _, ref := range refs {
		di := byRef[ref]
		if di.class == classDisputedReview && di.disputeReason == "predecessor_material_edited" && di.winningReview != nil {
			for _, predRef := range di.winningReview.Basis.Predecessors {
				pdi := byRef[predRef.ObjectRef()]
				if pdi == nil {
					continue
				}
				pinnedMat := pdi.materialByVer[predRef.Version]
				if pinnedMat == nil {
					continue
				}
				for _, ver := range pdi.operativeMaterialVers {
					if ver == predRef.Version || pdi.ancestors[predRef.Version][ver] {
						continue
					}
					if m := pdi.materialByVer[ver]; m != nil && materialFieldsComplete(m) && !decisionMaterialEqual(pinnedMat, m) {
						editedPredSources[ref] = append(editedPredSources[ref], VersionRef{
							SpaceID:  pdi.spaceID,
							ObjectID: pdi.objectID,
							Version:  ver,
						})
					}
				}
			}
		}
	}

	changed := true
	for changed {
		changed = false
		for _, ref := range refs {
			di := byRef[ref]
			if di.class != classValidAccepted || di.winningReview == nil {
				continue
			}
			m := di.materialForReview()
			if m == nil {
				continue
			}
			for _, tid := range CanonicalizeAreas(m.Supersedes) {
				ek := edgeKey{spaceID: di.spaceID, sourceID: di.objectID, targetID: tid}
				if excludedEdgeSet[ek] || di.crossScopeTargets[tid] || di.crossSubjectTargets[tid] {
					continue
				}
				tRef := ObjectRef{SpaceID: di.spaceID, ObjectID: tid}
				tdi := byRef[tRef]
				if tdi == nil {
					continue
				}
				if tdi.class == classDisputedReview &&
					(tdi.disputeReason == "post_approval_material_edit" || tdi.disputeReason == "predecessor_material_edited") {
					causes := editedPredSources[tRef]
					allCovered := len(causes) > 0
					for _, cv := range causes {
						if !slices.Contains(di.winningReview.Basis.DisputedRevisions, cv) {
							allCovered = false
							break
						}
					}
					if !allCovered {
						di.class = classDisputedReview
						di.disputeReason = "predecessor_material_edited"
						di.pendingKind = PendingMaterialEditAfterReview
						editedPredSources[ref] = append(editedPredSources[ref], causes...)
						changed = true
						break
					}
				}
			}
		}
	}
}

func emitMemberPending(pending *[]PendingItem, di *decisionInternal, sid string) {
	if di.disputeReason == "competing_root_assignment" || di.disputeReason == "" {
		return
	}
	kind := di.pendingKind
	if kind == "" {
		kind = PendingReviewStatusConflict
	}
	ver := di.latestMaterialVer
	if di.winningReview != nil && di.winningReview.AcceptedVersion != "" {
		ver = di.winningReview.AcceptedVersion
	}
	*pending = append(*pending, PendingItem{
		ID:            "pending:decision:" + di.spaceID + ":" + di.objectID + ":" + di.disputeReason,
		Kind:          kind,
		SpaceID:       di.spaceID,
		SubjectID:     sid,
		Summary:       "Decision " + di.objectID + " withheld (" + di.disputeReason + ")",
		CompetingRefs: di.competingReviewRefs,
		AffectedRefs:  []VersionRef{{SpaceID: di.spaceID, ObjectID: di.objectID, Version: ver}},
	})
}

func buildDecisionView(
	di *decisionInternal,
	app Applicability,
	reason string,
	winner *VersionRef,
	authorExcluded bool,
) DecisionView {
	ver := di.latestMaterialVer
	m := di.latestMaterial
	var accVer, appChangeID, reviewer string
	if di.winningReview != nil {
		if di.winningReview.AcceptedVersion != "" {
			accVer = di.winningReview.AcceptedVersion
			if am, ok := di.materialByVer[accVer]; ok && app == ApplicabilityCurrent {
				ver = accVer
				m = am
			}
		}
		appChangeID = di.winningReview.CommitVersion
		reviewer = di.winningReview.Signer
	}
	derivedStatus := di.storedStatus
	switch {
	case app == ApplicabilityCurrent:
		derivedStatus = StatusAccepted
	case reason == "superseded":
		derivedStatus = StatusSuperseded
	case di.class == classFinallyRejected:
		derivedStatus = StatusRejected
	case di.class == classNeverAcceptedDraft:
		derivedStatus = StatusProposed
	}
	ref := VersionRef{SpaceID: di.spaceID, ObjectID: di.objectID, Version: ver}
	dv := DecisionView{
		Ref:              ref,
		StoredStatus:     di.storedStatus,
		DerivedStatus:    derivedStatus,
		Applicability:    app,
		AuthorExcluded:   authorExcluded,
		Subject:          di.subject,
		SubjectID:        di.subjectID,
		AcceptedVersion:  accVer,
		ApprovalChangeID: appChangeID,
		ReviewerAccount:  reviewer,
		WinnerRef:        winner,
		Reason:           reason,
		QuarantinedDraft: di.quarantinedDraft,
		SemanticRevision: computeDecisionSemanticRevision(ref, m, reviewer, derivedStatus),
	}
	if m != nil {
		dv.CreatedAt = m.CreatedAt
		dv.Title = m.Title
		dv.Summary = m.Summary
		dv.Body = m.Body
	}
	if len(di.allGenuineReviews) > 0 {
		var priorRevs []string
		for _, r := range di.allGenuineReviews {
			if r.CommitVersion != "" {
				priorRevs = append(priorRevs, r.CommitVersion)
			}
		}
		dv.PriorReviewChanges = CanonicalizeAreas(priorRevs)
	}
	if len(di.postApprovalEditedVers) > 0 {
		dv.PostApprovalEditedVers = append([]string(nil), di.postApprovalEditedVers...)
	}
	return dv
}

func setDecisionViewIfHigher(
	views map[ObjectRef]DecisionView,
	di *decisionInternal,
	app Applicability,
	reason string,
	winner *VersionRef,
	authorExcluded bool,
) {
	nv := buildDecisionView(di, app, reason, winner, authorExcluded)
	if existing, ok := views[di.ref]; ok {
		// If a Decision appears in both old and new subjects due to material edit, keep stricter label.
		if applicabilityRank(existing.Applicability) > applicabilityRank(nv.Applicability) {
			return
		}
	}
	views[di.ref] = nv
}

func emitSubjectRepairs(
	effects *[]EffectRequest,
	warnings *[]string,
	sid string,
	spaceID string,
	members []ObjectRef,
	byRef map[ObjectRef]*decisionInternal,
	heads []*decisionInternal,
	displacedMap map[ObjectRef]bool,
	hasDisputedMember bool,
	hasUnknownMember bool,
	subjBlockedApp Applicability,
	excludedByRecovery map[ObjectRef]bool,
	extrinsic ExtrinsicInputs,
) {
	if subjBlockedApp == ApplicabilityUnknown {
		return
	}

	condSupported := extrinsic.Verification.ConditionalWriteSupported

	for _, ref := range members {
		di := byRef[ref]

		// Case 1: Retire an unchanged accepted target (or recovery-covered malformed source) to superseded.
		if di.storedStatus == StatusAccepted && displacedMap[ref] && len(di.displacedBy) > 0 {
			// Ensure displacing replacement is a ValidAccepted (never a status-first legacy or disputed!).
			var determining []string
			isRecovery := false
			for _, repRef := range di.displacedBy {
				rdi := byRef[repRef]
				if rdi != nil && rdi.class == classValidAccepted && rdi.winningReview != nil {
					determining = append(determining, rdi.winningReview.CommitVersion)
					if excludedByRecovery[repRef] {
						isRecovery = true
					}
				}
			}
			slices.Sort(determining)
			if len(determining) > 0 && (di.class == classValidAccepted || isRecovery) {
				origApproval := ""
				if di.winningReview != nil {
					origApproval = di.winningReview.CommitVersion
				}
				eff := EffectRequest{
					ID:            "effect:repair:" + spaceID + ":" + ref.ObjectID + ":superseded",
					Kind:          EffectRepairStatus,
					Domain:        DomainSharedProjectSpace,
					SpaceID:       spaceID,
					ObjectID:      ref.ObjectID,
					TargetVersion: di.latestMaterialVer,
					DesiredStatus: StatusSuperseded,
					RepairOf: &RepairBasis{
						OriginalApprovalChangeID: origApproval,
						DeterminingReviewChanges: determining,
						DesiredStatus:            StatusSuperseded,
						IsRecoveryRetirement:     isRecovery,
					},
				}
				if !condSupported {
					eff.BlockedByMissingConditional = true
					eff.Warning = "conditional write support unavailable; legacy status repair withheld"
					*warnings = append(*warnings, eff.Warning)
				}
				*effects = append(*effects, eff)
			}
		}

		// Case 2: Restore A to accepted only when all 5 conditions hold:
		// 1. StoredStatus == superseded AND prior retirement was a verified status repair
		// 2. A's original approval is independently valid (ValidAccepted) & unchanged
		// 3. Subject has no disputes/unknowns and A is the SOLE current head (len(heads)==1 && heads[0]==A)
		// 4. At least one predecessor-displacing successor was finally rejected (and NO other accepted or unresolved successor exists)
		// 5. Never restore a recovery-retired malformed source.
		if di.storedStatus == StatusSuperseded &&
			di.lastRetirementWasVerifiedRepair &&
			di.class == classValidAccepted &&
			!di.isDamagedSource &&
			subjBlockedApp == ApplicabilityCurrent &&
			!hasDisputedMember &&
			!hasUnknownMember &&
			len(heads) == 1 &&
			heads[0].ref == ref {

			// Verify no non-rejected successor names A (and gather final rejection change IDs).
			hasBlockingSuccessor := false
			var rejectionIDs []string
			for _, otherRef := range members {
				if otherRef == ref {
					continue
				}
				odi := byRef[otherRef]
				if odi == nil || odi.quarantinedDraft {
					continue
				}
				om := odi.materialForReview()
				if om == nil || !slices.Contains(om.Supersedes, ref.ObjectID) {
					continue
				}
				if odi.class == classFinallyRejected && odi.winningReview != nil {
					rejectionIDs = append(rejectionIDs, odi.winningReview.CommitVersion)
				} else if odi.class != classNeverAcceptedDraft {
					// Another accepted, disputed, or unknown successor blocks automatic restoration!
					hasBlockingSuccessor = true
					break
				}
			}
			slices.Sort(rejectionIDs)
			if !hasBlockingSuccessor && len(rejectionIDs) > 0 {
				eff := EffectRequest{
					ID:            "effect:repair:" + spaceID + ":" + ref.ObjectID + ":accepted",
					Kind:          EffectRepairStatus,
					Domain:        DomainSharedProjectSpace,
					SpaceID:       spaceID,
					ObjectID:      ref.ObjectID,
					TargetVersion: di.winningReview.AcceptedVersion,
					DesiredStatus: StatusAccepted,
					RepairOf: &RepairBasis{
						OriginalApprovalChangeID: di.winningReview.CommitVersion,
						CorrectedStatusChangeID:  di.lastRetirementChangeID,
						DeterminingReviewChanges: rejectionIDs,
						DesiredStatus:            StatusAccepted,
					},
				}
				if !condSupported {
					eff.BlockedByMissingConditional = true
					eff.Warning = "conditional write support unavailable; legacy status restore withheld"
					*warnings = append(*warnings, eff.Warning)
				}
				*effects = append(*effects, eff)
			}
		}
	}
}
