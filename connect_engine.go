package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/anyproto/any-agents/internal/pureengine"
)

const (
	localCollRowCache     = "connect_row_cache"
	localCollSpaceMeta    = "connect_space_meta"
	localCollConversation = "connect_conversations"
	localCollTelemetry    = "connect_usage_telemetry"
	localCollPrivateLinks = "connect_private_links"

	defaultHistoryBudget = 40
	defaultPromptTimeout = 4 * time.Second
)

// BuildSchemaMap constructs the concrete pureengine.SchemaMap for a space from
// its resolved bundle definitions.
func BuildSchemaMap(sp *Space) pureengine.SchemaMap {
	return pureengine.SchemaMap{
		DecisionCollID:           sp.owner("decision"),
		DecisionStatusPropID:     sp.prop("decision", "status"),
		DecisionAreaPropID:       sp.prop("decision", "area"),
		DecisionKeyPropID:        sp.prop("decision", "key"),
		DecisionRepoPropID:       sp.prop("decision", "repo"),
		DecisionSupersedesPropID: sp.prop("decision", "supersedes"),

		LearningCollID:      sp.owner("learning"),
		LearningKindPropID:  sp.prop("learning", "kind"),
		LearningAreaPropID:  sp.prop("learning", "area"),
		LearningKeyPropID:   sp.prop("learning", "key"),
		LearningRepoPropID:  sp.prop("learning", "repo"),
		LearningStalePropID: sp.prop("learning", "stale"),

		OriginCollID:                sp.owner("origin"),
		OriginActorPropID:           sp.prop("origin", "actor"),
		OriginAcceptedVersionPropID: sp.prop("origin", "acceptedVersion"),
		OriginReviewBasisPropID:     sp.prop("origin", "reviewBasis"),
		OriginContributorsPropID:    sp.prop("origin", "contributors"),

		ProjectCollID:          sp.owner("project"),
		ProjectOwnerTermPropID: sp.prop("project", "ownerTerm"),
		ProjectRepoIdsPropID:   sp.prop("project", "repoIds"),
		ProjectReviewersPropID: sp.prop("project", "reviewers"),
		ProjectAuthorsPropID:   sp.prop("project", "authors"),
	}
}

// ProjectOptions controls one ProjectSpaces invocation.
type ProjectOptions struct {
	Spaces         []*Space
	RepoQuery      string
	TargetScope    pureengine.ScopeFilter
	Conversations  map[string]pureengine.ConversationState
	Queries        []pureengine.ApplicabilityQuery
	HistoryBudget  int // 0 = unlimited (full scan); >0 = bounded verification (prompt hook)
	Deadline       time.Time
	PrioritizeRefs []pureengine.ObjectRef // checked first within budget (shown guidance)
	ReadOnly       bool                   // skip all /v1/local and disk cache writes
}

// Live observations from this request only. Routing still checks each
// readable project manifest before loading a cached route.
type projectionPrecheck struct {
	bindings    map[string]pureengine.LocalBindingConfirmation
	verified    map[string]verifiedSpace
	routingOnly bool
}

type verifiedSpace struct {
	digest string
	access pureengine.SpaceAccess
}

// ProjectSpaces scans covered spaces using (storeEpoch, objectId, _ver.modifiedAt)
// per-device caching in /v1/local, fetches /history + /history/diff for changed objects
// and immutable connect-review/v1 records, and runs pureengine.ExtractFacts + pureengine.Project.
func ProjectSpaces(c *Client, st *State, opts ProjectOptions) (pureengine.DerivedState, []pureengine.EffectRequest, error) {
	return projectSpaces(c, st, opts, nil)
}

func projectSpaces(c *Client, st *State, opts ProjectOptions, pre *projectionPrecheck) (pureengine.DerivedState, []pureengine.EffectRequest, error) {
	spaces := opts.Spaces
	if len(spaces) == 0 {
		if priv := st.private(); priv != nil && priv.ready() {
			spaces = append(spaces, priv)
		}
		for _, cs := range st.collabs() {
			if cs.ready() {
				spaces = append(spaces, cs)
			}
		}
	}

	// Load personal routing confirmations from /v1/local (checks 409 local.disabled!).
	readOnly := opts.ReadOnly || c.readOnly
	var confirmedBindings map[string]pureengine.LocalBindingConfirmation
	var localDisabled bool
	forPrompt := pre != nil && !pre.routingOnly
	if pre != nil {
		confirmedBindings = pre.bindings
	} else {
		var err error
		confirmedBindings, localDisabled, err = loadLocalRoutingConfirmations(c)
		if err != nil {
			return pureengine.DerivedState{}, nil, err
		}
	}

	scopeFilter := opts.TargetScope
	if opts.RepoQuery != "" && scopeFilter.RepoQuery == "" {
		scopeFilter.RepoQuery = opts.RepoQuery
	}

	var allFacts pureengine.FactSet
	readableSpaces := make(map[string]pureengine.SpaceAccess, len(spaces))
	spaceDigests := make(map[string]string, len(spaces))
	verMeta := pureengine.VerificationMeta{
		HistoryComplete:           map[string]bool{},
		SnapshotTruncated:         map[string]bool{},
		BudgetExhaustedObjects:    map[string]bool{},
		ConditionalWriteSupported: false, // SA5 live finding on any v0.7.3
		LocalStoreDisabled:        localDisabled,
	}

	budgetRemaining := opts.HistoryBudget
	useBudget := opts.HistoryBudget > 0
	allFastHit := !localDisabled && !useBudget

	type cachedSpaceRef struct {
		sp     *Space
		digest string // empty if wire verification is needed
	}
	var orderedSpaces []cachedSpaceRef

	// Fast metadata pass: verify live storeEpoch + access + reviews (or row tokens for small/changed spaces)
	// against /v1/local manifest so unchanged spaces skip transferring/unmarshaling connect_row_cache.
	for _, sp := range spaces {
		if sp == nil || !sp.ready() {
			continue
		}
		if !spaceReadableBySeat(st, sp.Id) {
			continue
		}
		if !opts.Deadline.IsZero() && time.Now().After(opts.Deadline) {
			verMeta.PromptTimedOut = true
			allFastHit = false
			break
		}

		// Always respect 409 local.disabled before trusting any local cache file.
		if !localDisabled && !useBudget {
			var checked verifiedSpace
			var fastHit, disabled bool
			if forPrompt {
				checked, fastHit = pre.verified[sp.Id]
			} else {
				checked.digest, checked.access, fastHit, disabled = checkSpaceFastManifest(c, sp, nil)
			}
			if disabled {
				verMeta.LocalStoreDisabled = true
				localDisabled = true
				allFastHit = false
				readableSpaces[sp.Id] = checked.access
				continue
			}
			if fastHit {
				readableSpaces[sp.Id] = checked.access
				spaceDigests[sp.Id] = checked.digest
				orderedSpaces = append(orderedSpaces, cachedSpaceRef{sp: sp, digest: checked.digest})
				continue
			}
		}

		allFastHit = false
		orderedSpaces = append(orderedSpaces, cachedSpaceRef{sp: sp})
	}

	// Whole-projection fast path when every space matched its verified /v1/local manifest.
	projectHash := ""
	if allFastHit && !verMeta.LocalStoreDisabled && !verMeta.PromptTimedOut && len(opts.Conversations) == 0 && len(opts.Queries) == 0 {
		projectHash = computeProjectHash(st.Identity, currentSeatID(), scopeFilter, confirmedBindings, spaceDigests)
		if pre != nil && pre.routingOnly {
			if route, ok := loadCachedRouting(projectHash); ok {
				return pureengine.DerivedState{Routing: route}, nil, nil
			}
		}
		if d, eff, ok := loadCachedDerived(projectHash); ok {
			if pre != nil && !readOnly {
				_ = saveCachedSlim(projectHash, d)
			}
			return d, eff, nil
		}
	}

	for _, entry := range orderedSpaces {
		sp := entry.sp
		if entry.digest != "" && !verMeta.LocalStoreDisabled && !verMeta.PromptTimedOut {
			if addCachedSpaceFacts(&allFacts, sp.Id, entry.digest) {
				continue
			}
			// A fresh wire scan may see a changed revision. Never publish
			// that result under a digest computed before the scan.
			delete(spaceDigests, sp.Id)
			projectHash = ""
		}

		if !opts.Deadline.IsZero() && time.Now().After(opts.Deadline) {
			verMeta.PromptTimedOut = true
			break
		}

		wire, access, storeEpoch, digestTokens, spaceLocalDisabled, budgetHit, timedOut, serr := loadSpaceWireInput(
			c, st, sp, useBudget, &budgetRemaining, opts.Deadline, opts.PrioritizeRefs, &verMeta,
		)
		if spaceLocalDisabled {
			verMeta.LocalStoreDisabled = true
		}
		if timedOut {
			verMeta.PromptTimedOut = true
		}
		if serr != nil {
			verMeta.HistoryComplete[sp.Id] = false
			continue
		}
		readableSpaces[sp.Id] = access

		extracted := pureengine.ExtractFacts(wire)
		allFacts = allFacts.Union(extracted)

		// Persist verified FactSet + /v1/local manifest when scan for this space is 100% complete.
		if !readOnly && !spaceLocalDisabled && !budgetHit && !timedOut && !spaceHasIncompleteHistory(sp.Id, &verMeta) && storeEpoch != "" {
			digestHash := computeSpaceDigestHash(sp.Id, storeEpoch, access, digestTokens, wire.ReviewRecords)
			if err := saveCachedSpaceFacts(sp.Id, digestHash, extracted); err == nil {
				_ = saveSpaceManifest(c, sp.Id, storeEpoch, len(digestTokens), access, wire.ReviewRecords, digestHash)
				spaceDigests[sp.Id] = digestHash
			}
		}
	}

	extrinsic := pureengine.ExtrinsicInputs{
		CallerAccountID:           st.Identity,
		SeatID:                    currentSeatID(),
		ReadableSpaces:            readableSpaces,
		ConfirmedBindings:         confirmedBindings,
		TargetScope:               scopeFilter,
		DefaultDigestMaxItems:     defaultContextMaxItems,
		DefaultDigestBudgetTokens: defaultContextBudgetTokens,
		LogicalTime:               time.Now().Unix(),
		Conversations:             opts.Conversations,
		Verification:              verMeta,
		Queries:                   opts.Queries,
	}

	var derived pureengine.DerivedState
	var effects []pureengine.EffectRequest
	if forPrompt {
		derived = pureengine.ProjectForPrompt(allFacts, extrinsic)
	} else {
		derived, effects = pureengine.Project(allFacts, extrinsic)
	}
	if !readOnly && !verMeta.LocalStoreDisabled && !verMeta.PromptTimedOut && len(opts.Queries) == 0 && len(spaceDigests) == len(orderedSpaces) && len(readableSpaces) > 0 {
		if projectHash == "" {
			projectHash = computeProjectHash(st.Identity, currentSeatID(), scopeFilter, confirmedBindings, spaceDigests)
		}
		if !forPrompt && len(opts.Conversations) == 0 {
			_ = saveCachedDerived(projectHash, derived, effects)
		} else {
			_ = saveCachedSlim(projectHash, derived)
		}
	}
	return derived, effects, nil
}

// loadSpaceWireInput fetches current rows with _ver + storeEpoch, reconciles against
// /v1/local cache (invalidation BEFORE verification budget!), and fetches /history + /history/diff
// for changed or uncached objects plus immutable connect-review/v1 records.
func loadSpaceWireInput(
	c *Client,
	st *State,
	sp *Space,
	useBudget bool,
	budgetRemaining *int,
	deadline time.Time,
	prioritize []pureengine.ObjectRef,
	verMeta *pureengine.VerificationMeta,
) (pureengine.WireSpaceInput, pureengine.SpaceAccess, string, []string, bool, bool, bool, error) {
	schemaMap := BuildSchemaMap(sp)
	wire := pureengine.WireSpaceInput{
		SpaceID:                   sp.Id,
		Schema:                    schemaMap,
		ConditionalWriteSupported: false,
	}

	info, err := c.GetSpace(sp.Id)
	if err != nil {
		return wire, pureengine.SpaceAccess{}, "", nil, false, false, false, err
	}
	members, _ := c.Members(sp.Id)

	wire.SpaceInfo = &pureengine.WireSpaceInfo{
		ID:        info.Id,
		Name:      info.Name,
		Author:    info.Author,
		OwnRole:   info.OwnRole,
		SpaceType: info.SpaceType,
		Type:      info.Type,
		Status:    info.Status,
	}
	activeCount := 0
	for _, m := range members {
		wire.Members = append(wire.Members, pureengine.WireMember{
			Identity:   m.Identity,
			Permission: m.Permission,
			Status:     m.Status,
		})
		if m.Status == "" || m.Status == "active" {
			activeCount++
		}
	}
	_, isOneToOne := resolveSpaceOwner(info, members)
	if activeCount == 0 {
		if isOneToOne {
			activeCount = 2
		} else {
			activeCount = 1
		}
	}

	ownRole := pureengine.Role(info.OwnRole)
	if ownRole == "" {
		ownRole = pureengine.RoleOwner
	}
	access := pureengine.SpaceAccess{
		CanRead:        true,
		CanWrite:       pureengine.CanWriteRole(ownRole),
		Role:           ownRole,
		IsOwnerArchive: sp.Kind == kindOwnerArchive,
		IsShared:       isOneToOne || activeCount > 1 || sp.Kind == kindCollab,
		MemberCount:    activeCount,
	}

	// Build collection filter for Decisions, Learnings, and (in non-private/non-archive spaces) Projects.
	// D4/M6: private Agents and Owner archive spaces never host shared repo bindings or project owner controls.
	includeProjects := sp.Kind != kindPrivate && sp.Kind != kindOwnerArchive
	rawColls := []string{schemaMap.DecisionCollID, schemaMap.LearningCollID}
	if includeProjects {
		rawColls = append(rawColls, schemaMap.ProjectCollID)
	}
	var colls []string
	for _, id := range rawColls {
		if id != "" {
			colls = append(colls, id)
		}
	}
	if len(colls) == 0 {
		return wire, access, "", nil, false, false, false, nil
	}

	// Single projected query with _ver + modifiedAt + any.collections + storeEpoch (SA5!).
	rows, storeEpoch, err := c.QueryObjectsAllWithEpoch(sp.Id, Query{
		Filter: map[string]any{
			"$and": []any{
				map[string]any{"any.collections": map[string]any{"$in": colls}},
				map[string]any{"any.collections": map[string]any{"$nin": []string{"bin"}}},
			},
		},
		Projection: map[string]any{
			"_ver":            1,
			"any.type":        1,
			"any.collections": 1,
			"modifiedAt":      1,
			"modifiedBy":      1,
		},
		Sort: []string{"id"},
	})
	if err != nil {
		return wire, access, "", nil, false, false, false, err
	}

	// Load /v1/local row cache for this space. Fail closed on 409 local.disabled!
	cachedRows, prevEpoch, localDisabled := loadSpaceRowCache(c, sp.Id)
	if localDisabled {
		return wire, access, storeEpoch, nil, true, false, false, nil
	}

	// Step 1: Invalidate before budgeting verification.
	// If storeEpoch changed, invalidate all cached row tokens for this space immediately.
	epochChanged := storeEpoch != "" && prevEpoch != "" && prevEpoch != storeEpoch
	if epochChanged {
		cachedRows = map[string]cachedObjectEntry{}
	}

	// Determine which objects changed or are uncached, ordering prioritized (shown) refs first!
	prioSet := make(map[string]bool, len(prioritize))
	for _, r := range prioritize {
		if r.SpaceID == sp.Id {
			prioSet[r.ObjectID] = true
		}
	}

	type rowMeta struct {
		objID    string
		kind     string // "decision", "learning", "project"
		token    string
		priority bool
	}
	var items []rowMeta
	seenIDs := make(map[string]bool, len(rows))
	for _, r := range rows {
		id, _ := r["id"].(string)
		if id == "" {
			continue
		}
		seenIDs[id] = true
		kind := ""
		switch {
		case schemaMap.DecisionCollID != "" && inCollection(r, schemaMap.DecisionCollID):
			kind = "decision"
		case schemaMap.LearningCollID != "" && inCollection(r, schemaMap.LearningCollID):
			kind = "learning"
		case includeProjects && schemaMap.ProjectCollID != "" && inCollection(r, schemaMap.ProjectCollID):
			kind = "project"
		default:
			continue
		}
		tok := pureengine.RowChangeToken(storeEpoch, id, r)
		items = append(items, rowMeta{
			objID:    id,
			kind:     kind,
			token:    tok,
			priority: prioSet[id] || kind == "project", // always check project owner controls first!
		})
	}
	// Put priority items first, then deterministic objectId order.
	slices.SortFunc(items, func(a, b rowMeta) int {
		if a.priority != b.priority {
			if a.priority {
				return -1
			}
			return 1
		}
		return strings.Compare(a.objID, b.objID)
	})

	// Remove deleted/disappeared IDs from local cache immediately.
	var staleIDs []string
	for id := range cachedRows {
		if !seenIDs[id] {
			staleIDs = append(staleIDs, id)
			delete(cachedRows, id)
		}
	}
	if len(staleIDs) > 0 {
		_ = c.LocalDelete("space", sp.Id, localCollRowCache, staleIDs)
	}

	// Build ordered slots and reserve budget deterministically before fetching uncached rows.
	type itemSlot struct {
		meta      rowMeta
		cached    *pureengine.WireObjectHistory
		needFetch bool
		wh        pureengine.WireObjectHistory
		ok        bool
		timedOut  bool
	}
	slots := make([]itemSlot, len(items))
	var fetchIdxs []int
	budgetHit := false
	timedOut := false

	for i, it := range items {
		slots[i].meta = it
		cached, hit := cachedRows[it.objID]
		if hit && cached.Token == it.token && cached.History != nil {
			slots[i].cached = cached.History
			continue
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			timedOut = true
			slots[i].timedOut = true
			verMeta.BudgetExhaustedObjects[sp.Id+"/"+it.objID] = true
			verMeta.HistoryComplete[sp.Id+"/"+it.objID] = false
			continue
		}
		if useBudget && *budgetRemaining <= 0 {
			budgetHit = true
			verMeta.BudgetExhaustedObjects[sp.Id+"/"+it.objID] = true
			verMeta.HistoryComplete[sp.Id+"/"+it.objID] = false
			continue
		}
		if useBudget {
			*budgetRemaining--
		}
		slots[i].needFetch = true
		fetchIdxs = append(fetchIdxs, i)
	}

	// Save storeEpoch early when beginning to populate cache rows so budgeted runs accumulate progress.
	if !c.readOnly && len(fetchIdxs) > 0 && storeEpoch != "" && prevEpoch != storeEpoch {
		if err := saveSpaceEpoch(c, sp.Id, storeEpoch); err != nil && isLocalDisabled(err) {
			return wire, access, storeEpoch, nil, true, budgetHit, timedOut, nil
		}
	}

	const (
		fetchWaveSize    = 32
		fetchConcurrency = 8
	)
	for wStart := 0; wStart < len(fetchIdxs); wStart += fetchWaveSize {
		wEnd := min(wStart+fetchWaveSize, len(fetchIdxs))
		wave := fetchIdxs[wStart:wEnd]

		if !deadline.IsZero() && time.Now().After(deadline) {
			timedOut = true
			for _, idx := range fetchIdxs[wStart:] {
				slots[idx].needFetch = false
				slots[idx].timedOut = true
				verMeta.BudgetExhaustedObjects[sp.Id+"/"+slots[idx].meta.objID] = true
				verMeta.HistoryComplete[sp.Id+"/"+slots[idx].meta.objID] = false
			}
			break
		}

		sem := make(chan struct{}, fetchConcurrency)
		var wg sync.WaitGroup
		for _, idx := range wave {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				if !deadline.IsZero() && time.Now().After(deadline) {
					slots[idx].timedOut = true
					return
				}
				it := slots[idx].meta
				wh, ferr := fetchObjectWireHistory(c, sp.Id, it.objID, it.kind == "decision")
				if ferr != nil {
					return
				}
				slots[idx].wh = wh
				slots[idx].ok = true
			}(idx)
		}
		wg.Wait()

		var waveDocs []map[string]any
		waveTimedOut := false
		for _, idx := range wave {
			s := &slots[idx]
			if s.timedOut {
				waveTimedOut = true
				timedOut = true
				verMeta.BudgetExhaustedObjects[sp.Id+"/"+s.meta.objID] = true
				verMeta.HistoryComplete[sp.Id+"/"+s.meta.objID] = false
				continue
			}
			if !s.ok {
				verMeta.HistoryComplete[sp.Id+"/"+s.meta.objID] = false
				continue
			}
			rawHist, merr := json.Marshal(s.wh)
			if merr != nil {
				continue
			}
			waveDocs = append(waveDocs, map[string]any{
				"id":          s.meta.objID,
				"kind":        s.meta.kind,
				"token":       s.meta.token,
				"historyJson": string(rawHist),
			})
		}

		if !c.readOnly && len(waveDocs) > 0 {
			if err := c.LocalUpsert("space", sp.Id, localCollRowCache, waveDocs); err != nil {
				if isLocalDisabled(err) {
					return wire, access, storeEpoch, nil, true, budgetHit, timedOut, nil
				}
				recordErrorStat("local row cache", err)
			}
		}

		if waveTimedOut {
			for _, idx := range fetchIdxs[wEnd:] {
				slots[idx].needFetch = false
				slots[idx].timedOut = true
				verMeta.BudgetExhaustedObjects[sp.Id+"/"+slots[idx].meta.objID] = true
				verMeta.HistoryComplete[sp.Id+"/"+slots[idx].meta.objID] = false
			}
			break
		}
	}

	// Reassemble wire histories in exact deterministic slot order.
	for i := range slots {
		s := &slots[i]
		if s.cached != nil {
			appendWireHistory(&wire, s.meta.kind, *s.cached)
		} else if s.ok {
			appendWireHistory(&wire, s.meta.kind, s.wh)
		}
	}

	if !c.readOnly && storeEpoch != "" && (prevEpoch != storeEpoch || len(fetchIdxs) == 0) {
		if err := saveSpaceEpoch(c, sp.Id, storeEpoch); err != nil && isLocalDisabled(err) {
			return wire, access, storeEpoch, nil, true, budgetHit, timedOut, nil
		}
	}

	// Read immutable connect-review/v1 records from the space's review bundle root.
	if sp.has("review") {
		reviews, rerr := loadConnectReviewRecords(c, sp)
		if rerr == nil {
			wire.ReviewRecords = reviews
			stripDerivedCompatibilityStatusWrites(&wire)
		}
	}

	digestTokens := make([]string, 0, len(items))
	for _, it := range items {
		digestTokens = append(digestTokens, it.objID+"="+it.token)
	}
	slices.Sort(digestTokens)

	return wire, access, storeEpoch, digestTokens, false, budgetHit, timedOut, nil
}

// --- Space-level digest manifest & gzipped FactSet/DerivedState cache ---

type spaceDigestMeta struct {
	tokens []string
}

func spaceTargetColls(sp *Space, schemaMap pureengine.SchemaMap) ([]string, bool) {
	includeProjects := sp.Kind != kindPrivate && sp.Kind != kindOwnerArchive
	rawColls := []string{schemaMap.DecisionCollID, schemaMap.LearningCollID}
	if includeProjects {
		rawColls = append(rawColls, schemaMap.ProjectCollID)
	}
	var colls []string
	for _, id := range rawColls {
		if id != "" {
			colls = append(colls, id)
		}
	}
	return colls, includeProjects
}

func buildSpaceAccess(sp *Space, info *SpaceInfo, members []Member) pureengine.SpaceAccess {
	activeCount := 0
	for _, m := range members {
		if m.Status == "" || m.Status == "active" {
			activeCount++
		}
	}
	_, isOneToOne := resolveSpaceOwner(info, members)
	if activeCount == 0 {
		if isOneToOne {
			activeCount = 2
		} else {
			activeCount = 1
		}
	}
	ownRole := pureengine.Role(info.OwnRole)
	if ownRole == "" {
		ownRole = pureengine.RoleOwner
	}
	return pureengine.SpaceAccess{
		CanRead:        true,
		CanWrite:       pureengine.CanWriteRole(ownRole),
		Role:           ownRole,
		IsOwnerArchive: sp.Kind == kindOwnerArchive,
		IsShared:       isOneToOne || activeCount > 1 || sp.Kind == kindCollab,
		MemberCount:    activeCount,
	}
}

type prefetchedSpaceMeta struct {
	info    *SpaceInfo
	members []Member
}

func fetchSpaceDigestMeta(c *Client, sp *Space, access pureengine.SpaceAccess) (meta spaceDigestMeta, outAccess pureengine.SpaceAccess, storeEpoch string, reviews []pureengine.WireConnectReviewRecord, localDisabled bool, err error) {
	outAccess = access
	schemaMap := BuildSchemaMap(sp)
	colls, includeProjects := spaceTargetColls(sp, schemaMap)
	var rows []map[string]any
	var qerr error
	var wg sync.WaitGroup
	if len(colls) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows, storeEpoch, qerr = c.QueryObjectsAllWithEpoch(sp.Id, Query{
				Filter: map[string]any{
					"$and": []any{
						map[string]any{"any.collections": map[string]any{"$in": colls}},
						map[string]any{"any.collections": map[string]any{"$nin": []string{"bin"}}},
					},
				},
				Projection: map[string]any{
					"_ver":            1,
					"any.type":        1,
					"any.collections": 1,
					"modifiedAt":      1,
					"modifiedBy":      1,
				},
				Sort: []string{"id"},
			})
		}()
	}
	if sp.has("review") {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if revs, rerr := loadConnectReviewRecords(c, sp); rerr == nil {
				reviews = revs
			}
		}()
	}
	wg.Wait()
	if qerr != nil {
		return meta, outAccess, "", nil, false, qerr
	}
	for _, r := range rows {
		id, _ := r["id"].(string)
		if id == "" {
			continue
		}
		if (schemaMap.DecisionCollID != "" && inCollection(r, schemaMap.DecisionCollID)) ||
			(schemaMap.LearningCollID != "" && inCollection(r, schemaMap.LearningCollID)) ||
			(includeProjects && schemaMap.ProjectCollID != "" && inCollection(r, schemaMap.ProjectCollID)) {
			meta.tokens = append(meta.tokens, id+"="+pureengine.RowChangeToken(storeEpoch, id, r))
		}
	}
	slices.Sort(meta.tokens)
	return meta, outAccess, storeEpoch, reviews, false, nil
}

func spaceAccessSig(access pureengine.SpaceAccess) string {
	return fmt.Sprintf("role=%s|shared=%v|oa=%v|mc=%d", access.Role, access.IsShared, access.IsOwnerArchive, access.MemberCount)
}

func reviewRecordsSig(reviews []pureengine.WireConnectReviewRecord) string {
	if len(reviews) == 0 {
		return "0"
	}
	rb, err := json.Marshal(reviews)
	if err != nil {
		return fmt.Sprintf("%d", len(reviews))
	}
	sum := sha256.Sum256(rb)
	return hex.EncodeToString(sum[:12])
}

func docIntField(doc map[string]any, key string) int {
	switch v := doc[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	default:
		return 0
	}
}

// checkSpaceFastManifest verifies a space's cached digest against /v1/local manifest.
// For larger spaces (savedTotal >= 64), it uses a single 1-row storeEpoch probe (~7ms)
// after checking space access and review signatures. Always fails closed on 409 local.disabled.
func checkSpaceFastManifest(c *Client, sp *Space, pre *prefetchedSpaceMeta) (digestHash string, access pureengine.SpaceAccess, fastHit bool, localDisabled bool) {
	var doc map[string]any
	var found bool
	var gerr error
	var info *SpaceInfo
	var ierr error
	var members []Member

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		doc, found, gerr = c.LocalGet("space", sp.Id, localCollSpaceMeta, "manifest")
	}()
	if pre != nil && pre.info != nil {
		info = pre.info
		members = pre.members
	} else {
		wg.Add(2)
		go func() {
			defer wg.Done()
			info, ierr = c.GetSpace(sp.Id)
		}()
		go func() {
			defer wg.Done()
			members, _ = c.Members(sp.Id)
		}()
	}
	wg.Wait()

	if isLocalDisabled(gerr) {
		return "", access, false, true
	}
	if ierr != nil || info == nil {
		return "", access, false, false
	}
	access = buildSpaceAccess(sp, info, members)

	// Without a manifest there is no digest to match. The caller must
	// fetch rows and reviews during wire verification, so only do that once.
	savedHash, _ := doc["digestHash"].(string)
	if gerr != nil || !found || savedHash == "" {
		return "", access, false, false
	}
	savedEpoch, _ := doc["storeEpoch"].(string)
	savedTotal := docIntField(doc, "totalRows")
	savedAccessSig, _ := doc["accessSig"].(string)
	savedReviewSig, _ := doc["reviewSig"].(string)
	if savedTotal >= 64 && savedEpoch != "" && savedAccessSig == spaceAccessSig(access) {
		var liveEpoch string
		var qerr error
		reviewsOK := savedReviewSig == "0"
		var rwg sync.WaitGroup
		rwg.Add(1)
		go func() {
			defer rwg.Done()
			_, liveEpoch, _, qerr = c.QueryObjectsWithEpoch(sp.Id, Query{
				Limit:      1,
				Projection: map[string]any{"id": 1},
			})
		}()
		if sp.has("review") {
			rwg.Add(1)
			go func() {
				defer rwg.Done()
				if revs, rerr := loadConnectReviewRecords(c, sp); rerr == nil && reviewRecordsSig(revs) == savedReviewSig {
					reviewsOK = true
				} else {
					reviewsOK = false
				}
			}()
		}
		rwg.Wait()
		if reviewsOK && qerr == nil && liveEpoch != "" && liveEpoch == savedEpoch {
			return savedHash, access, true, false
		}
	}

	// Fallback: full row-token digest verification reusing already-fetched space access.
	meta, fbAccess, storeEpoch, reviews, mLocalDisabled, merr := fetchSpaceDigestMeta(c, sp, access)
	if mLocalDisabled {
		return "", fbAccess, false, true
	}
	if merr != nil {
		return "", access, false, false
	}
	digestHash = computeSpaceDigestHash(sp.Id, storeEpoch, fbAccess, meta.tokens, reviews)
	return digestHash, fbAccess, savedHash == digestHash, false
}

func computeSpaceDigestHash(spID, storeEpoch string, access pureengine.SpaceAccess, tokens []string, reviews []pureengine.WireConnectReviewRecord) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "v=%s\nschema=v4\nsp=%s\nep=%s\nrole=%s\nshared=%v\noa=%v\nmc=%d\n",
		version, spID, storeEpoch, access.Role, access.IsShared, access.IsOwnerArchive, access.MemberCount)
	sorted := append([]string(nil), tokens...)
	slices.Sort(sorted)
	for _, t := range sorted {
		_, _ = fmt.Fprintln(h, t)
	}
	if len(reviews) > 0 {
		if rb, err := json.Marshal(reviews); err == nil {
			_, _ = h.Write(rb)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

func computeProjectHash(callerID, seatID string, scopeFilter pureengine.ScopeFilter, bindings map[string]pureengine.LocalBindingConfirmation, spaceDigests map[string]string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "v=%s\nderived-schema=v6\ncaller=%s\nseat=%s\n", version, callerID, seatID)
	if sb, err := json.Marshal(scopeFilter); err == nil {
		_, _ = h.Write(sb)
	}
	if len(bindings) > 0 {
		keys := make([]string, 0, len(bindings))
		for k := range bindings {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			if bb, err := json.Marshal(bindings[k]); err == nil {
				_, _ = fmt.Fprintf(h, "\nb=%s:", k)
				_, _ = h.Write(bb)
			}
		}
	}
	spKeys := make([]string, 0, len(spaceDigests))
	for k := range spaceDigests {
		spKeys = append(spKeys, k)
	}
	slices.Sort(spKeys)
	for _, k := range spKeys {
		_, _ = fmt.Fprintf(h, "\ns=%s:%s", k, spaceDigests[k])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func spaceHasIncompleteHistory(spID string, verMeta *pureengine.VerificationMeta) bool {
	if verMeta == nil {
		return false
	}
	prefix := spID + "/"
	for k, ok := range verMeta.HistoryComplete {
		if !ok && (k == spID || strings.HasPrefix(k, prefix)) {
			return true
		}
	}
	return false
}

func saveSpaceManifest(c *Client, spaceID, storeEpoch string, totalRows int, access pureengine.SpaceAccess, reviews []pureengine.WireConnectReviewRecord, digestHash string) error {
	if err := c.LocalEnsureCollection("space", spaceID, localCollSpaceMeta, nil); err != nil {
		return err
	}
	return c.LocalUpsert("space", spaceID, localCollSpaceMeta, []map[string]any{{
		"id":         "manifest",
		"storeEpoch": storeEpoch,
		"totalRows":  totalRows,
		"accessSig":  spaceAccessSig(access),
		"reviewSig":  reviewRecordsSig(reviews),
		"digestHash": digestHash,
	}})
}

func connectCacheDir() string {
	return filepath.Join(stateDir(), "cache")
}

func safeCacheFile(prefix, key string) string {
	return safeCacheFileExt(prefix, key, ".json.gz")
}

func safeCacheFileExt(prefix, key, ext string) string {
	sum := sha256.Sum256([]byte(key))
	return filepath.Join(connectCacheDir(), fmt.Sprintf("%s-%s%s", prefix, hex.EncodeToString(sum[:12]), ext))
}

// Two prompts can rebuild the same key concurrently. Publish only a
// complete file, without sharing a temporary name between writers.
func publishCache(path string, encode func(io.Writer) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".cache-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	// Stream into the unpublished file. Both codecs already buffer the
	// encoded value, so a second full-size copy only adds allocation cost.
	w := bufio.NewWriter(f)
	writeErr := encode(w)
	if writeErr == nil {
		writeErr = w.Flush()
	}
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

func writeGobFile(path string, v any) error {
	return publishCache(path, func(w io.Writer) error {
		return gob.NewEncoder(w).Encode(v)
	})
}

func readGobFile(path string, out any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// The decoder buffers each message. Avoid retaining a separate copy
	// of the entire slim projection while decoding its verified bodies.
	return gob.NewDecoder(f).Decode(out)
}

func writeGzipJSON(path string, v any) error {
	return publishCache(path, func(w io.Writer) error {
		gw := gzip.NewWriter(w)
		if err := json.NewEncoder(gw).Encode(v); err != nil {
			_ = gw.Close()
			return err
		}
		return gw.Close()
	})
}

func readGzipJSON(path string, out any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	gr, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	defer gr.Close()
	dec := json.NewDecoder(gr)
	if err := dec.Decode(out); err != nil {
		return err
	}
	// Read through the gzip trailer, which also verifies its checksum.
	if err := dec.Decode(new(json.RawMessage)); err != io.EOF {
		return fmt.Errorf("invalid cache trailer or extra JSON value")
	}
	return nil
}

type cachedFactsBundle struct {
	DigestHash string                  `json:"digestHash"`
	Facts      []pureengine.SignedFact `json:"facts"`
}

// Add only after digest verification, directly into the aggregate. Building
// a temporary FactSet and then calling Union would hash every payload twice.
func addCachedSpaceFacts(dst *pureengine.FactSet, spID, wantDigestHash string) bool {
	if spID == "" || wantDigestHash == "" {
		return false
	}
	var b cachedFactsBundle
	if err := readGzipJSON(safeCacheFile("facts", spID), &b); err != nil || b.DigestHash != wantDigestHash || b.Facts == nil {
		return false
	}
	for _, fact := range b.Facts {
		dst.Add(fact)
	}
	return true
}

func saveCachedSpaceFacts(spID, digestHash string, fs pureengine.FactSet) error {
	entries := fs.SortedEntries()
	facts := make([]pureengine.SignedFact, len(entries))
	for i, e := range entries {
		facts[i] = e.Fact
	}
	return writeGzipJSON(safeCacheFile("facts", spID), cachedFactsBundle{
		DigestHash: digestHash,
		Facts:      facts,
	})
}

type cachedDerivedBundle struct {
	ProjectHash      string                                    `json:"projectHash"`
	DisputedFactKeys []pureengine.FactKey                      `json:"disputedFactKeys,omitempty"`
	Spaces           map[string]pureengine.SpaceOwnershipState `json:"spaces,omitempty"`
	Routing          pureengine.RoutingResolution              `json:"routing"`
	Decisions        []pureengine.DecisionView                 `json:"decisions,omitempty"`
	Subjects         map[string]pureengine.SubjectView         `json:"subjects,omitempty"`
	Learnings        []pureengine.LearningView                 `json:"learnings,omitempty"`
	Queries          map[string]pureengine.ApplicabilityResult `json:"queries,omitempty"`
	DefaultDigest    pureengine.DigestResult                   `json:"defaultDigest"`
	Pending          []pureengine.PendingItem                  `json:"pending,omitempty"`
	Warnings         []string                                  `json:"warnings,omitempty"`
	Effects          []pureengine.EffectRequest                `json:"effects,omitempty"`
}

func loadCachedDerived(projectHash string) (pureengine.DerivedState, []pureengine.EffectRequest, bool) {
	if projectHash == "" {
		return pureengine.DerivedState{}, nil, false
	}
	var b cachedDerivedBundle
	if err := readGzipJSON(safeCacheFile("derived", projectHash), &b); err != nil {
		return pureengine.DerivedState{}, nil, false
	}
	if b.ProjectHash != projectHash {
		return pureengine.DerivedState{}, nil, false
	}
	d := pureengine.DerivedState{
		DisputedFactKeys: b.DisputedFactKeys,
		Spaces:           b.Spaces,
		Routing:          b.Routing,
		Decisions:        make(map[pureengine.ObjectRef]pureengine.DecisionView, len(b.Decisions)),
		Subjects:         b.Subjects,
		Learnings:        make(map[pureengine.ObjectRef]pureengine.LearningView, len(b.Learnings)),
		Queries:          b.Queries,
		DefaultDigest:    b.DefaultDigest,
		Pending:          b.Pending,
		Warnings:         b.Warnings,
	}
	for _, dv := range b.Decisions {
		d.Decisions[dv.Ref.ObjectRef()] = dv
	}
	for _, lv := range b.Learnings {
		d.Learnings[lv.Ref.ObjectRef()] = lv
	}
	return d, b.Effects, true
}

type cachedSlimBundle struct {
	Routing     pureengine.RoutingResolution              `json:"routing"`
	ProjectHash string                                    `json:"projectHash"`
	Spaces      map[string]pureengine.SpaceOwnershipState `json:"spaces,omitempty"`
	Decisions   []pureengine.DecisionView                 `json:"decisions,omitempty"`
	Learnings   []pureengine.LearningView                 `json:"learnings,omitempty"`
}

// Decode just the route from the same verified projection. Older slim
// files have no routing field and must fall back to the full projection.
func loadCachedRouting(projectHash string) (pureengine.RoutingResolution, bool) {
	var b struct {
		ProjectHash string
		Routing     pureengine.RoutingResolution
	}
	err := readGobFile(safeCacheFileExt("slim", projectHash, ".gob"), &b)
	return b.Routing, err == nil && projectHash != "" && b.ProjectHash == projectHash && b.Routing.Status != ""
}

func loadCachedSlim(projectHash string) (pureengine.DerivedState, bool) {
	if projectHash == "" {
		return pureengine.DerivedState{}, false
	}
	var b cachedSlimBundle
	gobPath := safeCacheFileExt("slim", projectHash, ".gob")
	if err := readGobFile(gobPath, &b); err != nil || b.ProjectHash != projectHash {
		b = cachedSlimBundle{}
		if err := readGzipJSON(safeCacheFile("slim", projectHash), &b); err != nil || b.ProjectHash != projectHash {
			return pureengine.DerivedState{}, false
		}
		// Materialize fast binary gob sibling for subsequent prompts (~4ms vs ~40ms gzip+JSON).
		_ = writeGobFile(gobPath, b)
	}
	d := pureengine.DerivedState{
		Spaces:    b.Spaces,
		Decisions: make(map[pureengine.ObjectRef]pureengine.DecisionView, len(b.Decisions)),
		Learnings: make(map[pureengine.ObjectRef]pureengine.LearningView, len(b.Learnings)),
	}
	for _, dv := range b.Decisions {
		d.Decisions[dv.Ref.ObjectRef()] = dv
	}
	for _, lv := range b.Learnings {
		d.Learnings[lv.Ref.ObjectRef()] = lv
	}
	return d, true
}

func saveCachedSlim(projectHash string, d pureengine.DerivedState) error {
	if projectHash == "" {
		return nil
	}
	// Keep the verified text with the exact reference that authorized it. A
	// search chunk or a later Markdown read by object ID can be a different
	// revision. Omit ineligible bodies and the rest of the full projection.
	slimDecs := make([]pureengine.DecisionView, 0, len(d.Decisions))
	for _, dv := range d.Decisions {
		if !dv.RecallEligible() {
			dv.Body = ""
		}
		slimDecs = append(slimDecs, dv)
	}
	slimLrns := make([]pureengine.LearningView, 0, len(d.Learnings))
	for _, lv := range d.Learnings {
		if !lv.RecallEligible() {
			lv.Body = ""
		}
		slimLrns = append(slimLrns, lv)
	}
	bundle := cachedSlimBundle{
		ProjectHash: projectHash,
		Routing:     d.Routing,
		Spaces:      d.Spaces,
		Decisions:   slimDecs,
		Learnings:   slimLrns,
	}
	// The gob already contains the complete slim projection. Keep the
	// legacy JSON reader and fallback without compressing a second copy.
	if err := writeGobFile(safeCacheFileExt("slim", projectHash, ".gob"), bundle); err != nil {
		return writeGzipJSON(safeCacheFile("slim", projectHash), bundle)
	}
	return nil
}

func saveCachedDerived(projectHash string, d pureengine.DerivedState, effects []pureengine.EffectRequest) error {
	if projectHash == "" {
		return nil
	}
	decs := make([]pureengine.DecisionView, 0, len(d.Decisions))
	for _, dv := range d.Decisions {
		decs = append(decs, dv)
	}
	lrns := make([]pureengine.LearningView, 0, len(d.Learnings))
	for _, lv := range d.Learnings {
		lrns = append(lrns, lv)
	}
	_ = saveCachedSlim(projectHash, d)
	return writeGzipJSON(safeCacheFile("derived", projectHash), cachedDerivedBundle{
		ProjectHash:      projectHash,
		DisputedFactKeys: d.DisputedFactKeys,
		Spaces:           d.Spaces,
		Routing:          d.Routing,
		Decisions:        decs,
		Subjects:         d.Subjects,
		Learnings:        lrns,
		Queries:          d.Queries,
		DefaultDigest:    d.DefaultDigest,
		Pending:          d.Pending,
		Warnings:         d.Warnings,
		Effects:          effects,
	})
}

// ProjectSpacesForPrompt serves per-prompt recall checks from the slim index
// when every target space matches its live storeEpoch/access/review manifest (~10ms).
// Fails closed on 409 local.disabled and reprojects verified facts on cache
// misses or when a previously shown item may no longer be current.
func ProjectSpacesForPrompt(
	c *Client,
	st *State,
	spaces []*Space,
	conv *StoredConversation,
	sessionID string,
	deadline time.Time,
) (pureengine.DerivedState, string, bool, error) {
	return projectSpacesForPromptWithPrecheck(c, st, spaces, conv, sessionID, deadline, nil, false, nil)
}

func projectSpacesForPromptWithPrecheck(
	c *Client,
	st *State,
	spaces []*Space,
	conv *StoredConversation,
	sessionID string,
	deadline time.Time,
	preBindings map[string]pureengine.LocalBindingConfirmation,
	hasPreBindings bool,
	preMeta map[string]*prefetchedSpaceMeta,
) (pureengine.DerivedState, string, bool, error) {
	confirmedBindings := preBindings
	if !hasPreBindings {
		var localDisabled bool
		var err error
		confirmedBindings, localDisabled, err = loadLocalRoutingConfirmations(c)
		if err != nil {
			return pureengine.DerivedState{}, "", false, err
		}
		if localDisabled {
			return pureengine.DerivedState{}, "", true, nil
		}
	}

	// A space can arrive through more than one route. Use one manifest
	// observation per ID for both the cache key and the rebuild.
	var activeSpaces []*Space
	seen := make(map[string]bool, len(spaces))
	for _, sp := range spaces {
		if sp != nil && !seen[sp.Id] && sp.ready() && spaceReadableBySeat(st, sp.Id) {
			seen[sp.Id] = true
			activeSpaces = append(activeSpaces, sp)
		}
	}
	if len(activeSpaces) == 0 {
		return pureengine.DerivedState{}, "", false, nil
	}

	type checkRes struct {
		spID string
		verifiedSpace
		fastHit       bool
		localDisabled bool
	}
	results := make([]checkRes, len(activeSpaces))
	var wg sync.WaitGroup
	for i, sp := range activeSpaces {
		wg.Add(1)
		go func(i int, sp *Space) {
			defer wg.Done()
			var pm *prefetchedSpaceMeta
			if preMeta != nil {
				pm = preMeta[sp.Id]
			}
			dig, access, hit, ld := checkSpaceFastManifest(c, sp, pm)
			results[i] = checkRes{spID: sp.Id, verifiedSpace: verifiedSpace{digest: dig, access: access}, fastHit: hit, localDisabled: ld}
		}(i, sp)
	}
	wg.Wait()

	allHit := true
	spaceDigests := make(map[string]string, len(activeSpaces))
	for _, r := range results {
		if r.localDisabled {
			return pureengine.DerivedState{}, "", true, nil
		}
		if !r.fastHit || r.digest == "" {
			allHit = false
		} else {
			spaceDigests[r.spID] = r.digest
		}
	}

	if allHit {
		projectHash := computeProjectHash(st.Identity, currentSeatID(), pureengine.ScopeFilter{}, confirmedBindings, spaceDigests)
		if slim, ok := loadCachedSlim(projectHash); ok {
			allShownCurrent := true
			if conv != nil && len(conv.Shown) > 0 {
				for _, s := range conv.Shown {
					if s.NoticeDelivered {
						continue
					}
					oref := s.Ref.ObjectRef()
					if s.Kind == "decision" {
						dv, exists := slim.Decisions[oref]
						if !exists || dv.AccessDenied || dv.AuthorExcluded || dv.Applicability != pureengine.ApplicabilityCurrent || (s.Ref.Version != "" && dv.Ref.Version != s.Ref.Version) {
							allShownCurrent = false
							break
						}
					} else if s.Kind == "learning" {
						lv, exists := slim.Learnings[oref]
						if !exists || lv.AccessDenied || lv.AuthorExcluded || lv.Stale || lv.Applicability != pureengine.ApplicabilityCurrent || (s.Ref.Version != "" && lv.Ref.Version != s.Ref.Version) {
							allShownCurrent = false
							break
						}
					} else {
						allShownCurrent = false
						break
					}
				}
			}
			if allShownCurrent {
				return slim, "", false, nil
			}
		}
	}

	// On a miss, reuse only this request's successful manifest checks.
	verified := make(map[string]verifiedSpace, len(results))
	for _, r := range results {
		if r.fastHit && r.digest != "" {
			verified[r.spID] = r.verifiedSpace
		}
	}
	var convs map[string]pureengine.ConversationState
	var prio []pureengine.ObjectRef
	if conv != nil && len(conv.Shown) > 0 && sessionID != "" {
		for _, s := range conv.Shown {
			prio = append(prio, s.Ref.ObjectRef())
		}
		convs = map[string]pureengine.ConversationState{
			sessionID: {
				ConversationID: sessionID,
				VerifiedRoot:   true,
				Shown:          conv.Shown,
				Seen:           conv.Seen,
			},
		}
	}
	d, _, perr := projectSpaces(c, st, ProjectOptions{
		Spaces:         activeSpaces,
		Conversations:  convs,
		Deadline:       deadline,
		PrioritizeRefs: prio,
	}, &projectionPrecheck{bindings: confirmedBindings, verified: verified})
	if perr != nil {
		return pureengine.DerivedState{}, "", false, perr
	}
	if len(convs) > 0 {
		co := d.Conversations[sessionID]
		if co.Digest.DisabledByLocalStore {
			return pureengine.DerivedState{}, "", true, nil
		}
		conv.Shown = co.UpdatedShown
		conv.Seen = co.UpdatedSeen
		return d, co.WithdrawalNotice, false, nil
	}
	return d, "", d.DefaultDigest.DisabledByLocalStore, nil
}

// stripDerivedCompatibilityStatusWrites removes only Connect's own derived legacy
// compatibility mirror writes (tagged with connect-origin/v1.reviewBasis.action=="repair"
// referencing a verified connect-review/v1 record ID in this space) from Decision
// EffectDiffs before feeding pureengine.ExtractFacts.
// All material edits (title, summary, body, area, repo, key, supersedes), all
// unbacked raw status writes, all pre-Connect legacy 0.3.0 writes, and all
// connect-review/v1 records remain 100% intact for pureengine verification!
func stripDerivedCompatibilityStatusWrites(wire *pureengine.WireSpaceInput) {
	if wire == nil || len(wire.ReviewRecords) == 0 || len(wire.Decisions) == 0 {
		return
	}
	knownReviews := make(map[string]pureengine.WireConnectReviewRecord, len(wire.ReviewRecords))
	for _, r := range wire.ReviewRecords {
		if r.ID != "" {
			knownReviews[r.ID] = r
		}
	}
	schema := wire.Schema
	for i := range wire.Decisions {
		dec := &wire.Decisions[i]
		// Index effectDiffs by version and walk oldest-first via HistoryList.
		diffIdx := make(map[string]int, len(dec.EffectDiffs))
		for idx, de := range dec.EffectDiffs {
			diffIdx[de.Version] = idx
		}
		var order []string
		if dec.HistoryList != nil && len(dec.HistoryList.Changes) > 0 {
			for j := len(dec.HistoryList.Changes) - 1; j >= 0; j-- {
				order = append(order, dec.HistoryList.Changes[j].Version)
			}
		} else {
			for j := len(dec.EffectDiffs) - 1; j >= 0; j-- {
				order = append(order, dec.EffectDiffs[j].Version)
			}
		}

		pendingRepairDesired := ""
		skipVers := map[string]bool{}
		for _, ver := range order {
			idx, ok := diffIdx[ver]
			if !ok {
				continue
			}
			de := dec.EffectDiffs[idx]
			if isOriginRepairTagForKnownReview(dec.ObjectID, de.Diff, schema, knownReviews, &pendingRepairDesired) {
				skipVers[ver] = true
				continue
			}
			if pendingRepairDesired != "" && isStatusOnlyDiffMatching(de.Diff, schema, pendingRepairDesired) {
				skipVers[ver] = true
				pendingRepairDesired = ""
				continue
			}
			// Any other write clears the pending repair marker so unrelated writes are never skipped!
			pendingRepairDesired = ""
		}

		if len(skipVers) == 0 {
			continue
		}
		var keptDiffs []pureengine.WireEffectDiffEntry
		for _, de := range dec.EffectDiffs {
			if !skipVers[de.Version] {
				keptDiffs = append(keptDiffs, de)
			}
		}
		dec.EffectDiffs = keptDiffs
		if dec.HistoryList != nil {
			var keptChanges []pureengine.WireHistoryChange
			for _, ch := range dec.HistoryList.Changes {
				if !skipVers[ch.Version] {
					keptChanges = append(keptChanges, ch)
				}
			}
			dec.HistoryList = &pureengine.WireHistoryList{Changes: keptChanges}
		}
	}
}

func isOriginRepairTagForKnownReview(
	decObjectID string,
	diff pureengine.WireHistoryDiff,
	schema pureengine.SchemaMap,
	knownReviews map[string]pureengine.WireConnectReviewRecord,
	outDesired *string,
) bool {
	if schema.OriginCollID == "" || schema.OriginReviewBasisPropID == "" || decObjectID == "" {
		return false
	}
	var action, tagTargetID, origRevID, desired string
	hasNonOriginField := false
	for _, ds := range diff.Datasets {
		if ds.Dataset != "objects" {
			return false
		}
		for _, rec := range ds.Records {
			for _, f := range rec.Fields {
				if len(f.Path) == 1 && (f.Path[0] == "modifiedAt" || f.Path[0] == "modifiedBy") {
					continue
				}
				if len(f.Path) >= 2 && f.Path[0] == schema.OriginCollID && f.Path[1] == schema.OriginReviewBasisPropID {
					if len(f.Path) == 2 {
						if m, ok := f.After.(map[string]any); ok {
							action, _ = m["action"].(string)
							tagTargetID, _ = m["targetId"].(string)
							if ro, ok := m["repairOf"].(map[string]any); ok {
								origRevID, _ = ro["originalApprovalChangeId"].(string)
								desired, _ = ro["desiredStatus"].(string)
							}
						}
					} else if len(f.Path) == 3 && f.Path[2] == "action" {
						action, _ = f.After.(string)
					} else if len(f.Path) == 3 && f.Path[2] == "targetId" {
						tagTargetID, _ = f.After.(string)
					} else if len(f.Path) == 3 && f.Path[2] == "repairOf" {
						if ro, ok := f.After.(map[string]any); ok {
							origRevID, _ = ro["originalApprovalChangeId"].(string)
							desired, _ = ro["desiredStatus"].(string)
						}
					} else if len(f.Path) == 4 && f.Path[2] == "repairOf" && f.Path[3] == "originalApprovalChangeId" {
						origRevID, _ = f.After.(string)
					} else if len(f.Path) == 4 && f.Path[2] == "repairOf" && f.Path[3] == "desiredStatus" {
						desired, _ = f.After.(string)
					}
					continue
				}
				hasNonOriginField = true
			}
		}
	}
	if hasNonOriginField || action != "repair" || origRevID == "" || desired == "" {
		return false
	}
	if tagTargetID != "" && pureengine.NormalizeAnyObjectID(tagTargetID) != decObjectID {
		return false
	}
	rev, exists := knownReviews[origRevID]
	if !exists {
		return false
	}
	if !reviewGovernsRepair(rev, decObjectID, desired) {
		return false
	}
	*outDesired = desired
	return true
}

// reviewGovernsRepair verifies that `rev` is a connect-review/v1 record that actually
// authorizes `desired` status on `decObjectID`:
//   - "accepted" / "rejected": rev must directly target decObjectID with matching action.
//   - "superseded": rev must be an "accept" review whose reviewBasis.predecessors names decObjectID.
func reviewGovernsRepair(rev pureengine.WireConnectReviewRecord, decObjectID, desired string) bool {
	revAct := strings.ToLower(strings.TrimSpace(rev.Action))
	revTarget := pureengine.NormalizeAnyObjectID(rev.TargetID)
	switch desired {
	case string(pureengine.StatusAccepted):
		return revTarget == decObjectID && revAct == string(pureengine.ReviewActionAccept)
	case string(pureengine.StatusRejected):
		return revTarget == decObjectID && revAct == string(pureengine.ReviewActionReject)
	case string(pureengine.StatusSuperseded):
		if revAct != string(pureengine.ReviewActionAccept) || rev.ReviewBasis == nil {
			return false
		}
		if preds, ok := rev.ReviewBasis["predecessors"].([]any); ok {
			for _, raw := range preds {
				if pm, ok := raw.(map[string]any); ok {
					oid, _ := pm["objectId"].(string)
					if pureengine.NormalizeAnyObjectID(oid) == decObjectID {
						return true
					}
				}
			}
		}
		if disps, ok := rev.ReviewBasis["disputedRevisions"].([]any); ok {
			for _, raw := range disps {
				if pm, ok := raw.(map[string]any); ok {
					oid, _ := pm["objectId"].(string)
					if pureengine.NormalizeAnyObjectID(oid) == decObjectID {
						return true
					}
				}
			}
		}
		return false
	default:
		return false
	}
}

func isStatusOnlyDiffMatching(diff pureengine.WireHistoryDiff, schema pureengine.SchemaMap, wantStatus string) bool {
	if schema.DecisionCollID == "" || schema.DecisionStatusPropID == "" {
		return false
	}
	sawStatus := false
	for _, ds := range diff.Datasets {
		if ds.Dataset != "objects" {
			return false
		}
		for _, rec := range ds.Records {
			for _, f := range rec.Fields {
				if len(f.Path) == 1 && (f.Path[0] == "modifiedAt" || f.Path[0] == "modifiedBy") {
					continue
				}
				if len(f.Path) == 2 && f.Path[0] == schema.DecisionCollID && f.Path[1] == schema.DecisionStatusPropID {
					vals := toStringList(f.After)
					if len(vals) == 1 && vals[0] == wantStatus {
						sawStatus = true
						continue
					}
					return false
				}
				return false
			}
		}
	}
	return sawStatus
}

func appendWireHistory(wire *pureengine.WireSpaceInput, kind string, wh pureengine.WireObjectHistory) {
	switch kind {
	case "decision":
		wire.Decisions = append(wire.Decisions, wh)
	case "learning":
		wire.Learnings = append(wire.Learnings, wh)
	case "project":
		wire.Projects = append(wire.Projects, wh)
	}
}

func compactSnapshotRecord(snap map[string]any, objID string) map[string]any {
	if snap == nil {
		return nil
	}
	out := make(map[string]any, 6)
	if id, ok := snap["id"].(string); ok && id != "" {
		out["id"] = id
	} else if objID != "" {
		out["id"] = objID
	}
	for _, k := range []string{"createdAt", "modifiedAt", "modifiedBy", "_ver"} {
		if v, ok := snap[k]; ok {
			out[k] = v
		}
	}
	if anyMap, ok := snap["any"].(map[string]any); ok {
		slim := make(map[string]any, 3)
		for _, k := range []string{"type", "name", "collections"} {
			if v, ok := anyMap[k]; ok {
				slim[k] = v
			}
		}
		if len(slim) > 0 {
			out["any"] = slim
		}
	}
	return out
}

func fetchObjectWireHistory(c *Client, spaceID, objID string, fetchLegacyViewAt bool) (pureengine.WireObjectHistory, error) {
	wh := pureengine.WireObjectHistory{
		SpaceID:  spaceID,
		ObjectID: objID,
	}
	snap, err := c.GetObject(spaceID, objID)
	if err != nil {
		return wh, err
	}
	wh.Snapshot = &pureengine.WireObjectSnapshot{
		ObjectID: objID,
		Record:   compactSnapshotRecord(snap, objID),
	}
	hist, err := c.ObjectHistory(spaceID, objID, 200)
	if err != nil {
		return wh, err
	}
	wh.HistoryList = hist

	if len(hist.Changes) > 0 {
		diffs := make([]*pureengine.WireHistoryDiff, len(hist.Changes))
		if len(hist.Changes) > 2 {
			sem := make(chan struct{}, 4)
			var wg sync.WaitGroup
			for i, ch := range hist.Changes {
				wg.Add(1)
				go func(i int, ver string) {
					defer wg.Done()
					sem <- struct{}{}
					defer func() { <-sem }()
					if diff, derr := c.ObjectHistoryDiff(spaceID, objID, ver); derr == nil && diff != nil {
						diffs[i] = diff
					}
				}(i, ch.Version)
			}
			wg.Wait()
		} else {
			for i, ch := range hist.Changes {
				if diff, derr := c.ObjectHistoryDiff(spaceID, objID, ch.Version); derr == nil && diff != nil {
					diffs[i] = diff
				}
			}
		}
		for i, ch := range hist.Changes {
			if diffs[i] == nil {
				continue
			}
			wh.EffectDiffs = append(wh.EffectDiffs, pureengine.WireEffectDiffEntry{
				Version: ch.Version,
				Author:  ch.Author,
				Dataset: ch.Dataset,
				Diff:    *diffs[i],
			})
		}
	}
	// For Decisions, also sample ViewAt on the earliest objects change if it might be a legacy 0.3.0 status-first write.
	if fetchLegacyViewAt && len(hist.Changes) > 0 {
		oldest := hist.Changes[len(hist.Changes)-1]
		if v, verr := c.ObjectHistoryViewAt(spaceID, objID, oldest.Version); verr == nil && v != nil {
			wh.ViewsAt = append(wh.ViewsAt, pureengine.WireViewAtSample{
				Version: oldest.Version,
				View:    *v,
			})
		}
	}
	return wh, nil
}

// loadConnectReviewRecords reads all immutable connect-review/v1 records from the space.
func loadConnectReviewRecords(c *Client, sp *Space) ([]pureengine.WireConnectReviewRecord, error) {
	rootID := sp.owner("review")
	ds := sp.lookup("review").Collections[dsReviews]
	if rootID == "" || ds == "" {
		return nil, nil
	}
	rows, err := c.QueryRecordsAll(sp.Id, rootID, ds, nil, []string{"id"})
	if err != nil {
		return nil, err
	}
	out := make([]pureengine.WireConnectReviewRecord, 0, len(rows))
	for _, r := range rows {
		id, _ := r["id"].(string)
		targetID, _ := r["targetId"].(string)
		action, _ := r["action"].(string)
		accVer, _ := r["acceptedVersion"].(string)
		reviewer, _ := r["reviewer"].(string)
		actor, _ := r["actor"].(string)
		basis, _ := r["reviewBasis"].(map[string]any)
		var recAt *pureengine.WireDate
		if m, ok := r["recordedAt"].(map[string]any); ok {
			if dsStr, ok := m["$date"].(string); ok {
				recAt = &pureengine.WireDate{Date: dsStr}
			}
		}
		out = append(out, pureengine.WireConnectReviewRecord{
			ID:              id,
			TargetID:        targetID,
			Action:          action,
			AcceptedVersion: accVer,
			ReviewBasis:     basis,
			Reviewer:        reviewer,
			RecordedAt:      recAt,
			Actor:           actor,
		})
	}
	return out, nil
}

// writeConnectReviewRecord appends one immutable connect-review/v1 record using
// idRule: "auto" (id: "", upsert: true) so Any derives a unique changeId and
// concurrent offline reviews can NEVER collide and split!
func writeConnectReviewRecord(
	c *Client,
	sp *Space,
	targetID string,
	action pureengine.ReviewAction,
	acceptedVersion string,
	basis pureengine.ReviewBasis,
	actor pureengine.ActorKind,
	note string,
) (string, error) {
	rootID := sp.owner("review")
	ds := sp.lookup("review").Collections[dsReviews]
	if rootID == "" || ds == "" {
		return "", fmt.Errorf("connect-review/v1 bundle not installed in %s — run `any-connect install`", sp.Name)
	}
	basisRaw, err := json.Marshal(basis)
	if err != nil {
		return "", err
	}
	var basisMap map[string]any
	if err := json.Unmarshal(basisRaw, &basisMap); err != nil {
		return "", err
	}
	val := map[string]any{
		"targetId":        targetID,
		"action":          string(action),
		"acceptedVersion": acceptedVersion,
		"reviewBasis":     basisMap,
	}
	if actor != "" {
		val["actor"] = string(actor)
	}
	if note != "" {
		val["note"] = note
	}
	res, err := c.Modify(sp.Id, rootID, ds, []ModifyRecord{{
		Id:     "",
		Upsert: true,
		Ops:    []ModifyOp{{Type: "$set", Path: "", Value: val}},
	}})
	if err != nil {
		return "", err
	}
	if len(res.Rejections) > 0 {
		return "", fmt.Errorf("connect-review rejected (%s): %s", res.Rejections[0].Code, res.Rejections[0].Reason)
	}
	if len(res.RecordIds) > 0 {
		return res.RecordIds[0], nil
	}
	return res.ChangeId, nil
}

type cachedObjectEntry struct {
	Token   string
	Kind    string
	History *pureengine.WireObjectHistory
}

func loadSpaceRowCache(c *Client, spaceID string) (map[string]cachedObjectEntry, string, bool) {
	if err := c.LocalEnsureCollection("space", spaceID, localCollRowCache, nil); err != nil {
		if isLocalDisabled(err) {
			return nil, "", true
		}
		return map[string]cachedObjectEntry{}, "", false
	}
	_ = c.LocalEnsureCollection("space", spaceID, localCollSpaceMeta, nil)

	prevEpoch := ""
	if doc, ok, err := c.LocalGet("space", spaceID, localCollSpaceMeta, "epoch"); err == nil && ok && doc != nil {
		prevEpoch, _ = doc["storeEpoch"].(string)
	} else if isLocalDisabled(err) {
		return nil, "", true
	}

	rows, err := c.LocalQueryAll("space", spaceID, localCollRowCache, nil)
	if err != nil {
		if isLocalDisabled(err) {
			return nil, "", true
		}
		return map[string]cachedObjectEntry{}, prevEpoch, false
	}
	type parsedRow struct {
		id    string
		entry cachedObjectEntry
		ok    bool
	}
	parsed := make([]parsedRow, len(rows))
	decodeRow := func(i int) {
		r := rows[i]
		id, _ := r["id"].(string)
		tok, _ := r["token"].(string)
		kind, _ := r["kind"].(string)
		hjson, _ := r["historyJson"].(string)
		if id == "" || hjson == "" {
			return
		}
		var wh pureengine.WireObjectHistory
		if json.Unmarshal([]byte(hjson), &wh) == nil {
			parsed[i] = parsedRow{id: id, entry: cachedObjectEntry{Token: tok, Kind: kind, History: &wh}, ok: true}
		}
	}
	if len(rows) > 200 {
		workers := min(8, len(rows))
		var wg sync.WaitGroup
		chunk := (len(rows) + workers - 1) / workers
		for w := 0; w < workers; w++ {
			start := w * chunk
			end := min(start+chunk, len(rows))
			if start >= end {
				break
			}
			wg.Add(1)
			go func(start, end int) {
				defer wg.Done()
				for i := start; i < end; i++ {
					decodeRow(i)
				}
			}(start, end)
		}
		wg.Wait()
	} else {
		for i := range rows {
			decodeRow(i)
		}
	}
	out := make(map[string]cachedObjectEntry, len(rows))
	for _, p := range parsed {
		if p.ok {
			out[p.id] = p.entry
		}
	}
	return out, prevEpoch, false
}

func saveSpaceEpoch(c *Client, spaceID, storeEpoch string) error {
	if err := c.LocalEnsureCollection("space", spaceID, localCollSpaceMeta, nil); err != nil {
		return err
	}
	return c.LocalUpsert("space", spaceID, localCollSpaceMeta, []map[string]any{{
		"id":         "epoch",
		"storeEpoch": storeEpoch,
	}})
}

// --- Per-conversation tracking & D9 handle table in /v1/local ---

// HandleEntry pins a short handle to one exact space + full object ID + optional revision (D9).
type HandleEntry struct {
	Handle   string `json:"handle"`
	SpaceID  string `json:"spaceId"`
	ObjectID string `json:"objectId"`
	Version  string `json:"version,omitempty"`
}

// StoredConversation persists per-conversation tracking state in /v1/local.
type StoredConversation struct {
	ConversationID string                  `json:"id"`
	SeatID         string                  `json:"seatId"`
	RootSessionID  string                  `json:"rootSessionId"`
	IsChild        bool                    `json:"isChild,omitempty"`
	ChildID        string                  `json:"childId,omitempty"`
	SessionToken   string                  `json:"sessionToken,omitempty"`
	Closed         bool                    `json:"closed,omitempty"`
	Shown          []pureengine.ShownItem  `json:"shown,omitempty"`
	Seen           []pureengine.VersionRef `json:"seen,omitempty"`
	Handles        map[string]HandleEntry  `json:"handles,omitempty"`
}

func generateSessionToken() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "sess_" + hex.EncodeToString(b[:])
}

func loadConversation(c *Client, convID string) (*StoredConversation, bool, error) {
	if convID == "" {
		return nil, false, nil
	}
	doc, ok, err := c.LocalGet("account", "", localCollConversation, convID)
	if err != nil {
		if isLocalDisabled(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	if !ok || doc == nil {
		return nil, false, nil
	}
	raw, _ := json.Marshal(doc)
	var sc StoredConversation
	if err := json.Unmarshal(raw, &sc); err != nil {
		return nil, false, err
	}
	if sc.Handles == nil {
		sc.Handles = map[string]HandleEntry{}
	}
	return &sc, false, nil
}

func saveConversation(c *Client, sc *StoredConversation) error {
	if sc == nil || sc.ConversationID == "" {
		return nil
	}
	if err := c.LocalEnsureCollection("account", "", localCollConversation, nil); err != nil {
		return err
	}
	raw, err := json.Marshal(sc)
	if err != nil {
		return err
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return err
	}
	doc["id"] = sc.ConversationID
	return c.LocalUpsert("account", "", localCollConversation, []map[string]any{doc})
}

func findConversationByToken(c *Client, token string) (*StoredConversation, bool, error) {
	if token == "" {
		return nil, false, nil
	}
	if err := c.LocalEnsureCollection("account", "", localCollConversation, nil); err != nil {
		if isLocalDisabled(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	rows, err := c.LocalQueryAll("account", "", localCollConversation, map[string]any{"sessionToken": token})
	if err != nil {
		if isLocalDisabled(err) {
			return nil, true, nil
		}
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	raw, _ := json.Marshal(rows[0])
	var sc StoredConversation
	if err := json.Unmarshal(raw, &sc); err != nil {
		return nil, false, err
	}
	if sc.Handles == nil {
		sc.Handles = map[string]HandleEntry{}
	}
	return &sc, false, nil
}

// issueConversationHandle computes a D9 short handle (at least 5 chars after "bafyrei")
// unique within this conversation and pins it to (spaceID, objectID, version).
func (sc *StoredConversation) issueHandle(spaceID, objectID, version string) string {
	if sc == nil {
		return spaceID + "/" + objectID
	}
	if sc.Handles == nil {
		sc.Handles = map[string]HandleEntry{}
	}
	for h, e := range sc.Handles {
		if e.SpaceID == spaceID && e.ObjectID == objectID {
			return h
		}
	}
	stem := strings.TrimPrefix(objectID, "bafyrei")
	n := 5
	if len(stem) < n {
		n = len(stem)
	}
	for n <= len(stem) {
		cand := stem[:n]
		if existing, used := sc.Handles[cand]; !used || (existing.SpaceID == spaceID && existing.ObjectID == objectID) {
			sc.Handles[cand] = HandleEntry{Handle: cand, SpaceID: spaceID, ObjectID: objectID, Version: version}
			return cand
		}
		n++
	}
	sc.Handles[objectID] = HandleEntry{Handle: objectID, SpaceID: spaceID, ObjectID: objectID, Version: version}
	return objectID
}

// --- Exposure & Explicit-Use Telemetry in /v1/local ---
// Counting NEVER modifies source records or invalidates prompt caches!

func recordTelemetry(c *Client, spaceID, objectID string, exposureDelta, explicitUseDelta int) {
	if c == nil || spaceID == "" || objectID == "" || (exposureDelta == 0 && explicitUseDelta == 0) {
		return
	}
	if err := c.LocalEnsureCollection("account", "", localCollTelemetry, nil); err != nil {
		return // ignore if local.disabled or unavailable
	}
	id := spaceID + "/" + objectID
	var exposures, uses float64
	if doc, ok, err := c.LocalGet("account", "", localCollTelemetry, id); err == nil && ok && doc != nil {
		exposures, _ = doc["exposures"].(float64)
		uses, _ = doc["explicitUses"].(float64)
	}
	_ = c.LocalUpsert("account", "", localCollTelemetry, []map[string]any{{
		"id":           id,
		"spaceId":      spaceID,
		"objectId":     objectID,
		"exposures":    int(exposures) + exposureDelta,
		"explicitUses": int(uses) + explicitUseDelta,
		"updatedAt":    time.Now().Unix(),
	}})
}

func loadTelemetry(c *Client, spaceID, objectID string) (exposures, explicitUses int, ok bool) {
	if c == nil || spaceID == "" || objectID == "" {
		return 0, 0, false
	}
	doc, found, err := c.LocalGet("account", "", localCollTelemetry, spaceID+"/"+objectID)
	if err != nil || !found || doc == nil {
		return 0, 0, false
	}
	e, _ := doc["exposures"].(float64)
	u, _ := doc["explicitUses"].(float64)
	return int(e), int(u), true
}

// recordPrivateLocalLink keeps restricted project/machine/terminal/collab links in /v1/local
// instead of writing them onto the shared Agents session page when another seat cannot see the target (D3).
func recordPrivateLocalLink(c *Client, sessionID, kind, value string) {
	if c == nil || sessionID == "" || value == "" {
		return
	}
	if err := c.LocalEnsureCollection("account", "", localCollPrivateLinks, nil); err != nil {
		return
	}
	id := sessionID + ":" + kind
	var vals []string
	if doc, ok, err := c.LocalGet("account", "", localCollPrivateLinks, id); err == nil && ok && doc != nil {
		if arr, ok := doc["values"].([]any); ok {
			for _, v := range arr {
				if s, ok := v.(string); ok {
					vals = append(vals, s)
				}
			}
		}
	}
	if !slices.Contains(vals, value) {
		vals = append(vals, value)
	}
	_ = c.LocalUpsert("account", "", localCollPrivateLinks, []map[string]any{{
		"id":        id,
		"sessionId": sessionID,
		"kind":      kind,
		"values":    vals,
	}})
}
