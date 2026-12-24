package pureengine

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// SchemaMap identifies the concrete Any collection IDs and property IDs in a space
// (resolved per call via GET /v1/spaces/:id/bundles and collection definitions [A7], D6).
type SchemaMap struct {
	// mp.decision/v1
	DecisionCollID           string `json:"decisionCollId"`
	DecisionStatusPropID     string `json:"decisionStatusPropId"`
	DecisionAreaPropID       string `json:"decisionAreaPropId"`
	DecisionKeyPropID        string `json:"decisionKeyPropId"`
	DecisionRepoPropID       string `json:"decisionRepoPropId"`
	DecisionSupersedesPropID string `json:"decisionSupersedesPropId"`
	DecisionProjectPropID    string `json:"decisionProjectPropId,omitempty"`

	// mp.learning/v1
	LearningCollID        string `json:"learningCollId"`
	LearningKindPropID    string `json:"learningKindPropId,omitempty"`
	LearningAreaPropID    string `json:"learningAreaPropId,omitempty"`
	LearningKeyPropID     string `json:"learningKeyPropId,omitempty"`
	LearningRepoPropID    string `json:"learningRepoPropId,omitempty"`
	LearningStalePropID   string `json:"learningStalePropId,omitempty"`
	LearningProjectPropID string `json:"learningProjectPropId,omitempty"`

	// connect-origin/v1
	OriginCollID                string `json:"originCollId"`
	OriginActorPropID           string `json:"originActorPropId"`
	OriginAcceptedVersionPropID string `json:"originAcceptedVersionPropId"`
	OriginReviewBasisPropID     string `json:"originReviewBasisPropId"`
	OriginContributorsPropID    string `json:"originContributorsPropId"`

	// agents-project/v1
	ProjectCollID          string `json:"projectCollId"`
	ProjectOwnerTermPropID string `json:"projectOwnerTermPropId"`
	ProjectRepoIdsPropID   string `json:"projectRepoIdsPropId"`
	ProjectReviewersPropID string `json:"projectReviewersPropId"`
	ProjectAuthorsPropID   string `json:"projectAuthorsPropId"`
}

// WireDate matches Any's {"$date": "RFC3339"} JSON timestamp representation.
type WireDate struct {
	Date string `json:"$date"`
}

func (w WireDate) Unix() int64 {
	if w.Date == "" {
		return 0
	}
	t, err := time.Parse(time.RFC3339Nano, w.Date)
	if err != nil {
		t, err = time.Parse(time.RFC3339, w.Date)
		if err != nil {
			return 0
		}
	}
	return t.Unix()
}

// WireSpaceInfo matches GET /v1/spaces/:spaceId on any v0.7.3.
type WireSpaceInfo struct {
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Author    string `json:"author,omitempty"`
	OwnRole   string `json:"ownRole,omitempty"`
	SpaceType string `json:"spaceType,omitempty"`
	Type      string `json:"type,omitempty"`
	Status    string `json:"status,omitempty"`
}

// WireMember matches an entry from GET /v1/spaces/:spaceId/members on any v0.7.3.
type WireMember struct {
	Identity   string `json:"identity"`
	Permission string `json:"permission"`
	Status     string `json:"status"`
}

// WireHistoryTouch matches one touched-record entry in /history.
type WireHistoryTouch struct {
	Dataset  string   `json:"dataset"`
	Ops      []string `json:"ops"`
	RecordID string   `json:"recordId"`
}

// WireHistoryChange matches one change in GET .../objects/:id/history on any v0.7.3.
type WireHistoryChange struct {
	Version   string             `json:"version"`
	Author    string             `json:"author"`
	Timestamp int64              `json:"timestamp"`
	Dataset   string             `json:"dataset"`
	GroupSize int                `json:"groupSize"`
	Touched   []WireHistoryTouch `json:"touched"`
}

// WireHistoryList matches the response of GET .../objects/:id/history.
type WireHistoryList struct {
	Changes []WireHistoryChange `json:"changes"`
}

// WireDiffField matches one leaf field diff in /history/diff.
type WireDiffField struct {
	Path   []string `json:"path"`
	Before any      `json:"before,omitempty"`
	After  any      `json:"after,omitempty"`
}

// WireDiffRecord matches one record entry in /history/diff.
type WireDiffRecord struct {
	ID     string          `json:"id"`
	Kind   string          `json:"kind"`
	Fields []WireDiffField `json:"fields"`
}

// WireDiffDataset matches one dataset entry in /history/diff.
type WireDiffDataset struct {
	Dataset string           `json:"dataset"`
	Records []WireDiffRecord `json:"records"`
}

// WireHistoryDiff matches GET .../objects/:id/history/diff?version=<v>.
type WireHistoryDiff struct {
	Base     string            `json:"base,omitempty"`
	Version  string            `json:"version"`
	Datasets []WireDiffDataset `json:"datasets"`
}

// WireEffectDiffEntry pairs a change's metadata with its /history/diff response.
type WireEffectDiffEntry struct {
	Version string          `json:"version"`
	Author  string          `json:"author"`
	Dataset string          `json:"dataset"`
	Diff    WireHistoryDiff `json:"diff"`
}

// WireViewDataset matches one dataset in GET .../objects/:id/history/:version.
type WireViewDataset struct {
	Dataset string           `json:"dataset"`
	Records []map[string]any `json:"records"`
}

// WireViewAt matches GET .../objects/:id/history/:version.
type WireViewAt struct {
	Version  string            `json:"version"`
	Datasets []WireViewDataset `json:"datasets"`
}

// WireViewAtSample wraps a ViewAt sample keyed by Version.
type WireViewAtSample struct {
	Version string     `json:"version"`
	View    WireViewAt `json:"view"`
}

// WireObjectSnapshot wraps GET .../objects/:id or a row from POST .../objects/query.
type WireObjectSnapshot struct {
	ObjectID string         `json:"objectId,omitempty"`
	Record   map[string]any `json:"record"`
}

// WireObjectHistory bundles the wire responses fetched for one Any object.
type WireObjectHistory struct {
	SpaceID       string                `json:"spaceId,omitempty"`
	ObjectID      string                `json:"objectId"`
	DefaultProjID string                `json:"defaultProjectId,omitempty"`
	Snapshot      *WireObjectSnapshot   `json:"snapshot,omitempty"`
	PropertiesGet *WireObjectSnapshot   `json:"propertiesGet,omitempty"`
	HistoryList   *WireHistoryList      `json:"historyList,omitempty"`
	EffectDiffs   []WireEffectDiffEntry `json:"effectDiffs,omitempty"`
	ViewsAt       []WireViewAtSample    `json:"viewsAtSample,omitempty"`
}

// WireConnectReviewRecord matches one immutable record in the connect-review/v1 runtime
// user-type dataset (deleteBy="none", mutableBy="never", server-stamped creator).
type WireConnectReviewRecord struct {
	ID              string         `json:"id"`
	TargetID        string         `json:"targetId"`
	Action          string         `json:"action"`
	AcceptedVersion string         `json:"acceptedVersion"`
	ReviewBasis     map[string]any `json:"reviewBasis"`
	Reviewer        string         `json:"reviewer"`
	RecordedAt      *WireDate      `json:"recordedAt,omitempty"`
	// Optional explicit actor / soloScope metadata when carried on the record or inside reviewBasis.
	Actor string `json:"actor,omitempty"`
}

// WireSpaceInput bundles all live Any v0.7.3 wire JSON payloads for one space.
type WireSpaceInput struct {
	SpaceID                   string                    `json:"spaceId"`
	SpaceInfo                 *WireSpaceInfo            `json:"spaceInfo,omitempty"`
	Members                   []WireMember              `json:"members,omitempty"`
	Schema                    SchemaMap                 `json:"schema"`
	Decisions                 []WireObjectHistory       `json:"decisions,omitempty"`
	Learnings                 []WireObjectHistory       `json:"learnings,omitempty"`
	Projects                  []WireObjectHistory       `json:"projects,omitempty"`
	ReviewRecords             []WireConnectReviewRecord `json:"reviewRecords,omitempty"`
	ConditionalWriteSupported bool                      `json:"conditionalWriteSupported,omitempty"`
}

// RowChangeToken builds a peer-local cache key from (storeEpoch, objectID, _ver.modifiedAt)
// matching the empirical behavior that _ver tokens are peer-local versionIds (never
// cross-peer CIDs) and _ver.modifiedAt advances on every synced write including editor_blocks.
func RowChangeToken(storeEpoch, objectID string, record map[string]any) string {
	verMod := ""
	if verMap, ok := record["_ver"].(map[string]any); ok {
		if s, ok := verMap["modifiedAt"].(string); ok {
			verMod = s
		}
	}
	return storeEpoch + "|" + objectID + "|" + verMod
}

// NormalizeAnyObjectID strips "any://", "any://o/<spaceId>/" prefixes from relation target strings.
func NormalizeAnyObjectID(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "any://o/") {
		rest := strings.TrimPrefix(s, "any://o/")
		if idx := strings.LastIndexByte(rest, '/'); idx >= 0 {
			return rest[idx+1:]
		}
		return rest
	}
	if strings.HasPrefix(s, "any://") {
		return strings.TrimPrefix(s, "any://")
	}
	return s
}

// normalizeRefInSpace resolves an Any object reference relative to currentSpaceID.
// Same-space refs ("any://o/<currentSpaceID>/<obj>" or "any://<obj>" or "<obj>") resolve
// to "<obj>". Foreign-space refs ("any://o/<otherSpace>/<obj>") preserve their full
// "any://o/<otherSpace>/<obj>" form so they NEVER collide with local objects.
// Returns ok=false on empty or structurally malformed references (e.g. "", "any://", "any://o/sp/").
func normalizeRefInSpace(raw, currentSpaceID string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", false
	}
	if strings.HasPrefix(s, "any://o/") {
		rest := strings.TrimPrefix(s, "any://o/")
		idx := strings.IndexByte(rest, '/')
		if idx <= 0 || idx == len(rest)-1 {
			return s, false
		}
		refSpace := rest[:idx]
		refObj := rest[idx+1:]
		if refObj == "" || strings.Contains(refObj, "/") {
			return s, false
		}
		if currentSpaceID != "" && refSpace == currentSpaceID {
			return refObj, true
		}
		return "any://o/" + refSpace + "/" + refObj, true
	}
	if strings.HasPrefix(s, "any://") {
		refObj := strings.TrimPrefix(s, "any://")
		if refObj == "" || strings.Contains(refObj, "/") {
			return s, false
		}
		return refObj, true
	}
	return s, true
}

func isForeignSpaceRef(ref string) bool {
	return strings.HasPrefix(ref, "any://o/")
}

// ExtractFacts translates live Any v0.7.3 JSON payloads into an unordered, grow-only FactSet.
// It performs zero I/O and zero wall-clock reads, and produces deterministic results independent
// of input slice ordering.
func ExtractFacts(input WireSpaceInput) FactSet {
	fs := NewFactSet()
	spaceID := input.SpaceID
	if spaceID == "" && input.SpaceInfo != nil {
		spaceID = input.SpaceInfo.ID
	}

	// 1. Space ownership & members (handling the live any.onetoone SpaceInfo.author quirk!).
	if input.SpaceInfo != nil || len(input.Members) > 0 {
		extractSpaceOwnership(&fs, spaceID, input.SpaceInfo, input.Members)
	}

	// 2. Project owner-signed controls & repo bindings.
	for _, proj := range input.Projects {
		extractProjectControls(&fs, spaceID, proj, input.Schema)
	}

	// 3. Decisions from /history + /history/diff + ViewAt + snapshot.
	for _, dec := range input.Decisions {
		extractDecisionHistory(&fs, spaceID, dec, input.Schema, input.ConditionalWriteSupported)
	}

	// 4. Learnings from /history + /history/diff + snapshot.
	for _, lrn := range input.Learnings {
		extractLearningHistory(&fs, spaceID, lrn, input.Schema)
	}

	// 5. Immutable connect-review/v1 runtime user-type records.
	extractConnectReviewRecords(&fs, spaceID, input.ReviewRecords)

	return fs
}

func extractSpaceOwnership(fs *FactSet, spaceID string, info *WireSpaceInfo, members []WireMember) {
	isOneToOne := false
	isRegularSpace := false
	if info != nil {
		if info.SpaceType == "any.onetoone" || info.Type == "any.onetoone" {
			isOneToOne = true
		} else if info.SpaceType == "any.space" || info.Type == "any.space" {
			isRegularSpace = true
		}
	}

	var owners []string
	var writers []string
	var activeIDs []string
	for _, m := range members {
		if m.Status != "" && m.Status != "active" {
			continue
		}
		if m.Identity != "" {
			activeIDs = append(activeIDs, m.Identity)
		}
		role := Role(m.Permission)
		if role == RoleOwner && m.Identity != "" {
			owners = append(owners, m.Identity)
		}
		if CanWriteRole(role) && m.Identity != "" {
			writers = append(writers, m.Identity)
		}
	}
	owners = CanonicalizeAreas(owners)
	writers = CanonicalizeAreas(writers)
	activeIDs = CanonicalizeAreas(activeIDs)
	activeCount := len(activeIDs)

	// Multiple active owners in members -> emit conflicting grants under the SAME FactKey
	// so FactSet disputes space ownership deterministically regardless of slice order!
	if len(owners) > 1 {
		for _, o := range owners {
			fs.Add(SignedFact{
				Key: FactKey{
					Kind:     FactOwnershipGrant,
					SpaceID:  spaceID,
					ObjectID: "acl",
					Version:  "space-term:" + spaceID,
				},
				Signer: o,
				Actor:  ActorHuman,
				OwnershipGrant: &OwnershipGrantPayload{
					OwnerAccountID:      o,
					IsOwnerlessOneToOne: false,
					IsShared:            activeCount > 1,
					MemberCount:         activeCount,
					InitialWriters:      writers,
				},
			})
		}
		return
	}

	// On a 1-1 space (any.onetoone), SpaceInfo.author reports the
	// OTHER peer's identity while both participants have permission="writer" (no owner!).
	// Never override authoritative members list (or unverifiable missing members/spaceType)
	// by promoting SpaceInfo.author to ACL owner!
	if isOneToOne {
		if activeCount == 0 {
			activeCount = 2
		}
		fs.Add(SignedFact{
			Key: FactKey{
				Kind:     FactOwnershipGrant,
				SpaceID:  spaceID,
				ObjectID: "acl",
				Version:  "space-term:" + spaceID,
			},
			Signer: "",
			Actor:  ActorHuman,
			OwnershipGrant: &OwnershipGrantPayload{
				OwnerAccountID:      "",
				IsOwnerlessOneToOne: true,
				IsShared:            true,
				MemberCount:         activeCount,
				InitialWriters:      writers,
			},
		})
		return
	}

	if len(owners) == 1 {
		ownerID := owners[0]
		fs.Add(SignedFact{
			Key: FactKey{
				Kind:     FactOwnershipGrant,
				SpaceID:  spaceID,
				ObjectID: "acl",
				Version:  "space-term:" + spaceID + ":" + ownerID,
			},
			Signer: ownerID,
			Actor:  ActorHuman,
			OwnershipGrant: &OwnershipGrantPayload{
				OwnerAccountID:      ownerID,
				IsOwnerlessOneToOne: false,
				IsShared:            activeCount > 1,
				MemberCount:         activeCount,
				InitialWriters:      writers,
			},
		})
		return
	}

	// len(owners) == 0 && !isOneToOne:
	// If members were fetched and show active peers with zero owners (and not explicitly a
	// regular space missing its owner), treat as an ownerless 1-1 space (never promoting
	// SpaceInfo.author!). Otherwise (no members list or regular space missing owner), omit
	// FactOwnershipGrant so ownership stays unknown.
	if len(members) > 0 && activeCount > 0 && !isRegularSpace {
		fs.Add(SignedFact{
			Key: FactKey{
				Kind:     FactOwnershipGrant,
				SpaceID:  spaceID,
				ObjectID: "acl",
				Version:  "space-term:" + spaceID,
			},
			Signer: "",
			Actor:  ActorHuman,
			OwnershipGrant: &OwnershipGrantPayload{
				OwnerAccountID:      "",
				IsOwnerlessOneToOne: true,
				IsShared:            true,
				MemberCount:         activeCount,
				InitialWriters:      writers,
			},
		})
	}
}

// indexEffectDiffs groups EffectDiff entries by Version, deduplicating and sorting
// unique variants canonically so ExtractFacts is 100% independent of EffectDiffs slice order.
func indexEffectDiffs(entries []WireEffectDiffEntry) map[string][]WireEffectDiffEntry {
	byVer := make(map[string][]WireEffectDiffEntry, len(entries))
	seen := make(map[string]map[string]bool, len(entries))
	canonKey := make(map[string][]struct {
		key   string
		entry WireEffectDiffEntry
	}, len(entries))

	for _, d := range entries {
		raw, _ := json.Marshal(d)
		k := string(raw)
		if seen[d.Version] == nil {
			seen[d.Version] = make(map[string]bool)
		}
		if seen[d.Version][k] {
			continue
		}
		seen[d.Version][k] = true
		canonKey[d.Version] = append(canonKey[d.Version], struct {
			key   string
			entry WireEffectDiffEntry
		}{key: k, entry: d})
	}
	for ver, list := range canonKey {
		slices.SortFunc(list, func(a, b struct {
			key   string
			entry WireEffectDiffEntry
		}) int {
			return strings.Compare(a.key, b.key)
		})
		out := make([]WireEffectDiffEntry, len(list))
		for i, item := range list {
			out[i] = item.entry
		}
		byVer[ver] = out
	}
	return byVer
}

// indexViewsAt groups ViewAt samples by Version deterministically.
func indexViewsAt(samples []WireViewAtSample) map[string][]WireViewAt {
	byVer := make(map[string][]WireViewAt, len(samples))
	for _, s := range samples {
		byVer[s.Version] = append(byVer[s.Version], s.View)
	}
	return byVer
}

// deterministicChangesFromDiffs returns a permutation-invariant change list when HistoryList
// is absent and only EffectDiffs were supplied.
func deterministicChangesFromDiffs(diffsByVer map[string][]WireEffectDiffEntry) []WireHistoryChange {
	vers := make([]string, 0, len(diffsByVer))
	for v := range diffsByVer {
		vers = append(vers, v)
	}
	slices.Sort(vers)
	out := make([]WireHistoryChange, 0, len(vers))
	for _, v := range vers {
		first := diffsByVer[v][0]
		out = append(out, WireHistoryChange{
			Version: v,
			Author:  first.Author,
			Dataset: first.Dataset,
		})
	}
	return out
}

func extractDecisionHistory(
	fs *FactSet,
	spaceID string,
	wire WireObjectHistory,
	schema SchemaMap,
	condSupported bool,
) {
	sp := wire.SpaceID
	if sp == "" {
		sp = spaceID
	}
	objID := wire.ObjectID
	if objID == "" && wire.Snapshot != nil {
		objID = wire.Snapshot.ObjectID
	}
	if objID == "" && wire.PropertiesGet != nil {
		if id, _ := wire.PropertiesGet.Record["id"].(string); id != "" {
			objID = id
		}
	}

	// Index effectDiffs and viewsAt canonically (order-independent!).
	diffsByVer := indexEffectDiffs(wire.EffectDiffs)
	viewsByVer := indexViewsAt(wire.ViewsAt)

	// Order changes oldest-first from HistoryList (Any returns newest-first!).
	var changes []WireHistoryChange
	if wire.HistoryList != nil && len(wire.HistoryList.Changes) > 0 {
		changes = make([]WireHistoryChange, len(wire.HistoryList.Changes))
		for i, c := range wire.HistoryList.Changes {
			changes[len(wire.HistoryList.Changes)-1-i] = c
		}
	} else if len(diffsByVer) > 0 {
		changes = deterministicChangesFromDiffs(diffsByVer)
	}

	// Fallback: when only Snapshot / PropertiesGet was supplied (no /history list or diffs),
	// extract a material snapshot fact directly from the live record so links & metadata are still visible.
	if len(changes) == 0 {
		if snap := pickSnapshotRecord(wire); snap != nil {
			extractDecisionSnapshotOnly(fs, sp, objID, wire.DefaultProjID, snap, schema)
		}
		return
	}

	// Running reconstructed state (material + editor blocks + origin stage tracking).
	var createdAt int64
	sawCreateRecord := false
	title := ""
	titleSet := false
	titleAbsent := true
	summary := ""
	summaryAbsent := true
	areas := []string(nil)
	repo := ""
	key := ""
	projID := wire.DefaultProjID
	var supersedes []string
	blocks := make(map[string]editorBlockState)
	hasAnyBodyYet := false
	hasAnyConnectStage := false
	var lastMatVer string
	var lastStatusVer string
	var lastStageVer string
	var lastStageSigner string
	var lastStageAcceptedVer string
	var lastStageBasis ReviewBasis
	stageByVer := make(map[string]stageTrack)
	statusBeforeVal := make(map[string]DecisionStatus) // version -> status written

	// Seed createdAt from snapshot if present.
	if snap := pickSnapshotRecord(wire); snap != nil {
		if d, ok := snap["createdAt"].(map[string]any); ok {
			if ds, ok := d["$date"].(string); ok {
				createdAt = (WireDate{Date: ds}).Unix()
			}
		}
	}

	// Replay changes oldest-first, detecting concurrent branches via diff `before` values!
	for _, ch := range changes {
		ver := ch.Version
		signer := ch.Author
		diffVariants := diffsByVer[ver]

		// Listed /history change with NO fetched EffectDiff -> partial read!
		// Emit an explicitly incomplete DecisionMaterial fact so projection never treats
		// unverified/omitted changes as complete or unchanged.
		if len(diffVariants) == 0 {
			var parents []string
			if lastMatVer != "" {
				parents = []string{lastMatVer}
			}
			fs.Add(SignedFact{
				Key:            FactKey{Kind: FactDecisionMaterial, SpaceID: sp, ObjectID: objID, Version: ver},
				Signer:         signer,
				Actor:          ActorHuman,
				ParentVersions: parents,
				DecisionMaterial: &DecisionMaterialPayload{
					Title:                  title,
					TitlePresent:           false,
					TitleAbsent:            titleAbsent,
					Summary:                summary,
					SummaryPresent:         false,
					SummaryAbsent:          summaryAbsent,
					Body:                   renderBlocks(blocks),
					BodyPresent:            false,
					Areas:                  append([]string(nil), areas...),
					AreasPresent:           false,
					Repo:                   repo,
					RepoPresent:            false,
					Key:                    key,
					KeyPresent:             false,
					Supersedes:             append([]string(nil), supersedes...),
					SupersedesPresent:      false,
					ProjectID:              projID,
					ProjectPresent:         false,
					CreatedAt:              createdAt,
					MaterialFieldsComplete: false,
				},
			})
			lastMatVer = ver
			continue
		}

		// Snapshot pre-change state so if multiple conflicting EffectDiffs exist for the SAME
		// version, EVERY variant is evaluated identically against the same pre-change baseline
		// and emitted under the same FactKey -> FactSet disputes it order-independently!
		multiDiff := len(diffVariants) > 1
		baseBlocks := cloneBlocks(blocks)
		baseTitle := title
		baseTitleSet := titleSet
		baseTitleAbsent := titleAbsent
		baseSummary := summary
		baseSummaryAbsent := summaryAbsent
		baseAreas := append([]string(nil), areas...)
		baseRepo := repo
		baseKey := key
		baseProj := projID
		baseSupersedes := append([]string(nil), supersedes...)
		baseSawCreate := sawCreateRecord
		baseCreatedAt := createdAt
		baseHasAnyBodyYet := hasAnyBodyYet
		baseHasAnyConnectStage := hasAnyConnectStage
		baseLastMatVer := lastMatVer
		baseLastStatusVer := lastStatusVer

		for _, diffEntry := range diffVariants {
			// Determine actor from diff if present.
			actor := ActorHuman
			if a := findOriginActorInDiff(diffEntry.Diff, schema); a != "" {
				actor = a
			}

			// Handle editor_blocks changes (Markdown body writes / edits!).
			if ch.Dataset == "editor_blocks" || hasDataset(diffEntry.Diff, "editor_blocks") {
				isConcurrentBranch := false
				bodyMalformed := false
				branchBlocks := cloneBlocks(baseBlocks)
				for _, ds := range diffEntry.Diff.Datasets {
					if ds.Dataset != "editor_blocks" {
						continue
					}
					for _, rec := range ds.Records {
						if rec.Kind == "removed" || rec.Kind == "deleted" {
							delete(branchBlocks, rec.ID)
							continue
						}
						blk := branchBlocks[rec.ID]
						blk.ID = rec.ID
						for _, f := range rec.Fields {
							if len(f.Path) == 1 && f.Path[0] == "text" {
								if beforeStr, ok := f.Before.(string); ok && blk.Text != "" && blk.Text != beforeStr {
									isConcurrentBranch = true
								}
								if f.After == nil {
									blk.Text = ""
								} else if afterStr, ok := f.After.(string); ok {
									blk.Text = afterStr
								} else {
									bodyMalformed = true
								}
							} else if len(f.Path) == 2 && f.Path[0] == "nav" && f.Path[1] == "pos" {
								if afterStr, ok := f.After.(string); ok {
									blk.Pos = afterStr
								}
							}
						}
						branchBlocks[rec.ID] = blk
					}
				}
				bodyText := renderBlocks(branchBlocks)
				complete := baseSawCreate && !bodyMalformed
				if !multiDiff && !isConcurrentBranch {
					blocks = branchBlocks
					hasAnyBodyYet = baseHasAnyBodyYet || bodyText != ""
				}

				var parents []string
				if !isConcurrentBranch && baseLastMatVer != "" {
					parents = []string{baseLastMatVer}
				}
				fs.Add(SignedFact{
					Key:            FactKey{Kind: FactDecisionMaterial, SpaceID: sp, ObjectID: objID, Version: ver},
					Signer:         signer,
					Actor:          actor,
					ParentVersions: parents,
					DecisionMaterial: &DecisionMaterialPayload{
						Title:                  baseTitle,
						TitlePresent:           complete,
						TitleAbsent:            baseTitleAbsent,
						Summary:                baseSummary,
						SummaryPresent:         complete,
						SummaryAbsent:          baseSummaryAbsent,
						Body:                   bodyText,
						BodyPresent:            !bodyMalformed,
						Areas:                  append([]string(nil), baseAreas...),
						AreasPresent:           complete,
						Repo:                   baseRepo,
						RepoPresent:            complete,
						Key:                    baseKey,
						KeyPresent:             complete,
						Supersedes:             append([]string(nil), baseSupersedes...),
						SupersedesPresent:      complete,
						ProjectID:              baseProj,
						ProjectPresent:         complete,
						CreatedAt:              baseCreatedAt,
						MaterialFieldsComplete: complete,
					},
				})
				if !multiDiff && !isConcurrentBranch {
					lastMatVer = ver
				}
				continue
			}

			// Handle objects dataset changes.
			// Empty datasets[] on same-value write (e.g., repeated status=accepted)
			// cannot prove a fresh review or material change — skip emitting a fake commit!
			// (When multiDiff is true, emit baseline material so differing variants always dispute.)
			if len(diffEntry.Diff.Datasets) == 0 {
				if multiDiff {
					var parents []string
					if baseLastMatVer != "" {
						parents = []string{baseLastMatVer}
					}
					fs.Add(SignedFact{
						Key:            FactKey{Kind: FactDecisionMaterial, SpaceID: sp, ObjectID: objID, Version: ver},
						Signer:         signer,
						Actor:          actor,
						ParentVersions: parents,
						DecisionMaterial: &DecisionMaterialPayload{
							Title:                  baseTitle,
							TitlePresent:           baseSawCreate,
							TitleAbsent:            baseTitleAbsent,
							Summary:                baseSummary,
							SummaryPresent:         baseSawCreate,
							SummaryAbsent:          baseSummaryAbsent,
							Body:                   renderBlocks(baseBlocks),
							BodyPresent:            true,
							Areas:                  append([]string(nil), baseAreas...),
							AreasPresent:           baseSawCreate,
							Repo:                   baseRepo,
							RepoPresent:            baseSawCreate,
							Key:                    baseKey,
							KeyPresent:             baseSawCreate,
							Supersedes:             append([]string(nil), baseSupersedes...),
							SupersedesPresent:      baseSawCreate,
							ProjectID:              baseProj,
							ProjectPresent:         baseSawCreate,
							CreatedAt:              baseCreatedAt,
							MaterialFieldsComplete: baseSawCreate,
						},
					})
				}
				continue
			}

			var statusChanged bool
			var statusBefore DecisionStatus
			var statusAfter DecisionStatus
			var materialChanged bool
			var concurrentMaterialBranch bool
			var bMalformed bool
			var stageWritten bool
			var stageAccVer string
			var stageBasisMap map[string]any
			var onlyOriginAccVerTamper bool
			bSawCreate := baseSawCreate
			bCreatedAt := baseCreatedAt

			// Working copy of material fields in case this change is a concurrent offline branch!
			bTitle := baseTitle
			bTitleSet := baseTitleSet
			bTitleAbsent := baseTitleAbsent
			bSummary := baseSummary
			bSummaryAbsent := baseSummaryAbsent
			bAreas := append([]string(nil), baseAreas...)
			bRepo := baseRepo
			bKey := baseKey
			bProj := baseProj
			bSupersedes := append([]string(nil), baseSupersedes...)

			for _, ds := range diffEntry.Diff.Datasets {
				if ds.Dataset != "objects" {
					continue
				}
				for _, rec := range ds.Records {
					if rec.Kind == "added" && (objID == "" || rec.ID == "" || rec.ID == objID) {
						bSawCreate = true
					}
					for _, f := range rec.Fields {
						if len(f.Path) == 0 {
							continue
						}
						switch {
						case len(f.Path) == 1 && f.Path[0] == "createdAt":
							if m, ok := f.After.(map[string]any); ok {
								if ds, ok := m["$date"].(string); ok {
									bCreatedAt = (WireDate{Date: ds}).Unix()
								}
							}
						case len(f.Path) == 2 && f.Path[0] == "any" && f.Path[1] == "name":
							if bef, ok := f.Before.(string); ok && baseTitleSet && baseTitle != bef {
								concurrentMaterialBranch = true
							}
							if f.After == nil {
								bTitle = ""
								bTitleAbsent = true
								bTitleSet = true
								materialChanged = true
							} else if s, ok := f.After.(string); ok {
								bTitle = s
								bTitleAbsent = false
								bTitleSet = true
								materialChanged = true
							} else {
								bMalformed = true
								materialChanged = true
							}
						case len(f.Path) == 2 && f.Path[0] == "any" && f.Path[1] == "description":
							if bef, ok := f.Before.(string); ok && baseSummary != bef {
								concurrentMaterialBranch = true
							}
							if f.After == nil {
								bSummary = ""
								bSummaryAbsent = true
								materialChanged = true
							} else if s, ok := f.After.(string); ok {
								bSummary = s
								bSummaryAbsent = false
								materialChanged = true
							} else {
								bMalformed = true
								materialChanged = true
							}
						case len(f.Path) == 2 && f.Path[0] == schema.DecisionCollID && f.Path[1] == schema.DecisionStatusPropID:
							statusChanged = true
							statusBefore = DecisionStatus(firstString(f.Before))
							statusAfter = DecisionStatus(firstString(f.After))
						case len(f.Path) == 2 && f.Path[0] == schema.DecisionCollID && f.Path[1] == schema.DecisionAreaPropID:
							if bef, ok := strictStringSlice(f.Before); ok && len(bef) > 0 && !slices.Equal(baseAreas, bef) {
								concurrentMaterialBranch = true
							}
							if arr, ok := strictStringSlice(f.After); ok {
								bAreas = arr
							} else {
								bMalformed = true
							}
							materialChanged = true
						case len(f.Path) == 2 && f.Path[0] == schema.DecisionCollID && f.Path[1] == schema.DecisionKeyPropID:
							if bef, ok := f.Before.(string); ok && baseKey != bef {
								concurrentMaterialBranch = true
							}
							if f.After == nil {
								bKey = ""
							} else if s, ok := f.After.(string); ok {
								bKey = s
							} else {
								bMalformed = true
							}
							materialChanged = true
						case len(f.Path) == 2 && f.Path[0] == schema.DecisionCollID && f.Path[1] == schema.DecisionRepoPropID:
							if bef, ok := f.Before.(string); ok && baseRepo != bef {
								concurrentMaterialBranch = true
							}
							if f.After == nil {
								bRepo = ""
							} else if s, ok := f.After.(string); ok {
								bRepo = s
							} else {
								bMalformed = true
							}
							materialChanged = true
						case len(f.Path) == 2 && f.Path[0] == schema.DecisionCollID && f.Path[1] == schema.DecisionSupersedesPropID:
							rawSups, ok := strictStringSlice(f.After)
							if !ok {
								bMalformed = true
							} else {
								var normSups []string
								for _, rs := range rawSups {
									nr, itemOK := normalizeRefInSpace(rs, sp)
									if !itemOK {
										bMalformed = true
									} else {
										normSups = append(normSups, nr)
									}
								}
								bSupersedes = normSups
							}
							materialChanged = true
						case len(f.Path) == 2 && schema.DecisionProjectPropID != "" && f.Path[0] == schema.DecisionCollID && f.Path[1] == schema.DecisionProjectPropID:
							rawProj, ok := strictFirstString(f.After)
							if !ok {
								bMalformed = true
							} else if rawProj == "" {
								bProj = ""
							} else {
								np, itemOK := normalizeRefInSpace(rawProj, sp)
								if !itemOK {
									bMalformed = true
								} else {
									bProj = np
								}
							}
							materialChanged = true
						case len(f.Path) == 2 && schema.OriginCollID != "" && f.Path[0] == schema.OriginCollID && f.Path[1] == schema.OriginAcceptedVersionPropID:
							stageAccVer, _ = f.After.(string)
							if f.Before != nil {
								onlyOriginAccVerTamper = true
							}
						case len(f.Path) >= 2 && schema.OriginCollID != "" && f.Path[0] == schema.OriginCollID && f.Path[1] == schema.OriginReviewBasisPropID:
							stageWritten = true
							if stageBasisMap == nil {
								stageBasisMap = make(map[string]any)
							}
							if len(f.Path) == 2 {
								if m, ok := f.After.(map[string]any); ok {
									stageBasisMap = m
								}
							} else {
								// Leaf path under reviewBasis, e.g. [originColl, reviewBasisProp, "action"]!
								stageBasisMap[f.Path[2]] = f.After
							}
						}
					}
				}
			}

			// Commit material update if any operative field changed (or if multiDiff to guarantee dispute).
			if materialChanged || multiDiff {
				var parents []string
				if !concurrentMaterialBranch && baseLastMatVer != "" {
					parents = []string{baseLastMatVer}
				}
				complete := bSawCreate && !bMalformed
				if !multiDiff && !concurrentMaterialBranch {
					sawCreateRecord = bSawCreate
					createdAt = bCreatedAt
					title = bTitle
					titleSet = bTitleSet
					titleAbsent = bTitleAbsent
					summary = bSummary
					summaryAbsent = bSummaryAbsent
					areas = bAreas
					repo = bRepo
					key = bKey
					projID = bProj
					supersedes = bSupersedes
				}
				bodyText := renderBlocks(baseBlocks)
				fs.Add(SignedFact{
					Key:            FactKey{Kind: FactDecisionMaterial, SpaceID: sp, ObjectID: objID, Version: ver},
					Signer:         signer,
					Actor:          actor,
					ParentVersions: parents,
					DecisionMaterial: &DecisionMaterialPayload{
						Title:                  bTitle,
						TitlePresent:           complete,
						TitleAbsent:            bTitleAbsent,
						Summary:                bSummary,
						SummaryPresent:         complete,
						SummaryAbsent:          bSummaryAbsent,
						Body:                   bodyText,
						BodyPresent:            true,
						Areas:                  append([]string(nil), bAreas...),
						AreasPresent:           complete,
						Repo:                   bRepo,
						RepoPresent:            complete,
						Key:                    bKey,
						KeyPresent:             complete,
						Supersedes:             append([]string(nil), bSupersedes...),
						SupersedesPresent:      complete,
						ProjectID:              bProj,
						ProjectPresent:         complete,
						CreatedAt:              bCreatedAt,
						StatusAtWrite:          statusAfter,
						MaterialFieldsComplete: complete,
					},
				})
				if !multiDiff && !concurrentMaterialBranch {
					lastMatVer = ver
				}
			}

			// Handle Connect ReviewStage write (ONLY when reviewBasis is written; tampering with
			// acceptedVersion alone without a fresh reviewBasis does NOT create a valid stage!).
			vHasConnectStage := baseHasAnyConnectStage
			if stageWritten {
				vHasConnectStage = true
				basis := parseReviewBasisMap(stageBasisMap, sp, objID, stageAccVer)
				if stageAccVer == "" {
					stageAccVer = basis.TargetVersion
				}
				var parents []string
				if baseLastMatVer != "" {
					parents = []string{baseLastMatVer}
				}
				fs.Add(SignedFact{
					Key:            FactKey{Kind: FactReviewStage, SpaceID: sp, ObjectID: objID, Version: ver},
					Signer:         signer,
					Actor:          actor,
					ParentVersions: parents,
					ReviewStage: &ReviewStagePayload{
						AcceptedVersion: stageAccVer,
						ReviewBasis:     basis,
					},
				})
				if !multiDiff {
					hasAnyConnectStage = true
					lastStageVer = ver
					lastStageSigner = signer
					lastStageAcceptedVer = stageAccVer
					lastStageBasis = basis
					stageByVer[ver] = stageTrack{signer: signer, accVer: stageAccVer, basis: basis}
				}
			} else if onlyOriginAccVerTamper {
				// Later tamper editing connect-origin/v1.acceptedVersion alone is explicitly ignored
				// as a stage (later edits to Origin have no authority).
			}

			// Handle Decision status change (Commit or Legacy 0.3.0 status write).
			if statusChanged && (statusAfter == StatusAccepted || statusAfter == StatusRejected || statusAfter == StatusSuperseded) {
				// Detect whether this status write was concurrent with an earlier status write
				// (e.g. both saw before: ["proposed"]).
				isConcurrentStatus := baseLastStatusVer != "" && statusBefore != "" && statusBefore != statusBeforeVal[baseLastStatusVer]

				var parents []string
				if !isConcurrentStatus && baseLastStatusVer != "" {
					parents = append(parents, baseLastStatusVer)
				}

				// Determine whether this is a legacy pre-Connect status write vs Connect Commit.
				isLegacy := !vHasConnectStage && statusAfter != StatusSuperseded
				if isLegacy {
					// Check whether Markdown body was ALREADY complete at this accepting change!
					// Require ALL ViewAt samples for ver to agree non-empty (order-independent fail-closed!).
					bodyComplete := baseHasAnyBodyYet
					if vList, ok := viewsByVer[ver]; ok && len(vList) > 0 {
						bodyComplete = true
						for _, vAt := range vList {
							if !viewHasNonEmptyEditorBlocks(vAt) {
								bodyComplete = false
								break
							}
						}
					}
					matVer := baseLastMatVer
					if materialChanged {
						matVer = ver
					}
					if matVer != "" {
						parents = append(parents, matVer)
					}
					fs.Add(SignedFact{
						Key:            FactKey{Kind: FactReviewCommit, SpaceID: sp, ObjectID: objID, Version: ver},
						Signer:         signer,
						Actor:          actor,
						ParentVersions: CanonicalizeAreas(parents),
						ReviewCommit: &ReviewCommitPayload{
							Status:                    statusAfter,
							IsLegacyStatusWrite:       true,
							LegacyMaterialVersion:     matVer,
							LegacyBodyCompleteAtWrite: bodyComplete,
						},
					})
				} else {
					// Connect status commit: match exact stage by signer (preferring matching-signer stage!).
					consumedStage := ""
					if lastStageVer != "" && lastStageSigner == signer {
						consumedStage = lastStageVer
						_ = lastStageAcceptedVer
						_ = lastStageBasis
					} else {
						// Search stageByVer in reverse chronological order for matching signer.
						for i := len(changes) - 1; i >= 0; i-- {
							sv := changes[i].Version
							if st, ok := stageByVer[sv]; ok && st.signer == signer {
								consumedStage = sv
								break
							}
						}
					}
					if consumedStage != "" {
						parents = append(parents, consumedStage)
					}
					fs.Add(SignedFact{
						Key:            FactKey{Kind: FactReviewCommit, SpaceID: sp, ObjectID: objID, Version: ver},
						Signer:         signer,
						Actor:          actor,
						ParentVersions: CanonicalizeAreas(parents),
						ReviewCommit: &ReviewCommitPayload{
							Status:                   statusAfter,
							ConsumedStageID:          consumedStage,
							ConditionalVerified:      condSupported,
							WrittenAfterConnectStage: vHasConnectStage,
						},
					})
				}
				if !multiDiff {
					statusBeforeVal[ver] = statusAfter
					if !isConcurrentStatus {
						lastStatusVer = ver
					}
				}
			}
		}
	}
}

type stageTrack struct {
	signer string
	accVer string
	basis  ReviewBasis
}

func extractDecisionSnapshotOnly(
	fs *FactSet,
	spaceID string,
	objID string,
	defaultProjID string,
	rec map[string]any,
	schema SchemaMap,
) {
	if objID == "" {
		objID, _ = rec["id"].(string)
	}
	signer, _ := rec["author"].(string)
	if modBy, ok := rec["modifiedBy"].(string); ok && modBy != "" {
		signer = modBy
	}
	var createdAt int64
	if d, ok := rec["createdAt"].(map[string]any); ok {
		if ds, ok := d["$date"].(string); ok {
			createdAt = (WireDate{Date: ds}).Unix()
		}
	}
	var title, summary string
	var titlePresent, titleAbsent bool
	var summaryPresent, summaryAbsent bool
	if anyMap, ok := rec["any"].(map[string]any); ok {
		if tv, exists := anyMap["name"]; exists {
			if tv == nil {
				titlePresent = true
				titleAbsent = true
			} else if s, ok := tv.(string); ok {
				title = s
				titlePresent = true
			}
		}
		if sv, exists := anyMap["description"]; exists {
			if sv == nil {
				summaryPresent = true
				summaryAbsent = true
			} else if s, ok := sv.(string); ok {
				summary = s
				summaryPresent = true
			}
		}
	}
	var areas, supersedes []string
	var repo, key string
	var areasPresent, keyPresent, repoPresent, supersedesPresent, projectPresent bool
	var status DecisionStatus
	projID := defaultProjID
	if decMap, ok := rec[schema.DecisionCollID].(map[string]any); ok {
		status = DecisionStatus(firstString(decMap[schema.DecisionStatusPropID]))
		if av, exists := decMap[schema.DecisionAreaPropID]; exists {
			if arr, ok := strictStringSlice(av); ok {
				areas = arr
				areasPresent = true
			}
		}
		if kv, exists := decMap[schema.DecisionKeyPropID]; exists {
			if kv == nil {
				keyPresent = true
			} else if s, ok := kv.(string); ok {
				key = s
				keyPresent = true
			}
		}
		if rv, exists := decMap[schema.DecisionRepoPropID]; exists {
			if rv == nil {
				repoPresent = true
			} else if s, ok := rv.(string); ok {
				repo = s
				repoPresent = true
			}
		}
		if sv, exists := decMap[schema.DecisionSupersedesPropID]; exists {
			if arr, ok := strictStringSlice(sv); ok {
				allOK := true
				for _, s := range arr {
					nr, itemOK := normalizeRefInSpace(s, spaceID)
					if !itemOK {
						allOK = false
					} else {
						supersedes = append(supersedes, nr)
					}
				}
				supersedesPresent = allOK
			}
		}
		if schema.DecisionProjectPropID != "" {
			if pv, exists := decMap[schema.DecisionProjectPropID]; exists {
				if p, ok := strictFirstString(pv); ok {
					if p == "" {
						projectPresent = true
					} else if np, itemOK := normalizeRefInSpace(p, spaceID); itemOK {
						projID = np
						projectPresent = true
					}
				}
			}
		}
	}
	ver := "snapshot:" + objID
	if verMap, ok := rec["_ver"].(map[string]any); ok {
		if m, ok := verMap["modifiedAt"].(string); ok && m != "" {
			ver = "snapshot:" + m
		}
	}
	// Snapshot-only rows never prove full history, editor_blocks body, or absent projected keys
	// (a partial read cannot prove absence).
	fs.Add(SignedFact{
		Key:    FactKey{Kind: FactDecisionMaterial, SpaceID: spaceID, ObjectID: objID, Version: ver},
		Signer: signer,
		Actor:  ActorHuman,
		DecisionMaterial: &DecisionMaterialPayload{
			Title:                  title,
			TitlePresent:           titlePresent,
			TitleAbsent:            titleAbsent,
			Summary:                summary,
			SummaryPresent:         summaryPresent,
			SummaryAbsent:          summaryAbsent,
			Body:                   "",
			BodyPresent:            false,
			Areas:                  areas,
			AreasPresent:           areasPresent,
			Repo:                   repo,
			RepoPresent:            repoPresent,
			Key:                    key,
			KeyPresent:             keyPresent,
			Supersedes:             supersedes,
			SupersedesPresent:      supersedesPresent,
			ProjectID:              projID,
			ProjectPresent:         projectPresent,
			CreatedAt:              createdAt,
			StatusAtWrite:          status,
			MaterialFieldsComplete: false,
		},
	})
}

func resolveConnectReviewTarget(rec WireConnectReviewRecord, spaceID string) (targetID string, fromDirectField bool, validRef bool) {
	raw := strings.TrimSpace(rec.TargetID)
	if raw != "" {
		norm, ok := normalizeRefInSpace(raw, spaceID)
		return norm, true, ok
	}
	if rec.ReviewBasis != nil {
		if rawBasis := strings.TrimSpace(firstString(rec.ReviewBasis["targetId"])); rawBasis != "" {
			norm, ok := normalizeRefInSpace(rawBasis, spaceID)
			return norm, false, ok
		}
	}
	return "", false, false
}

func extractConnectReviewRecords(fs *FactSet, spaceID string, recs []WireConnectReviewRecord) {
	if len(recs) == 0 {
		return
	}
	// Pre-scan for same non-empty record ID colliding across different targets.
	targetsByID := make(map[string][]string)
	for _, rec := range recs {
		if strings.TrimSpace(rec.ID) == "" {
			continue
		}
		targetID, _, _ := resolveConnectReviewTarget(rec, spaceID)
		if targetID == "" {
			continue
		}
		targetsByID[rec.ID] = append(targetsByID[rec.ID], targetID)
	}
	collidingIDTargets := make(map[string][]string)
	for id, targets := range targetsByID {
		uniq := CanonicalizeAreas(targets)
		if len(uniq) > 1 {
			collidingIDTargets[id] = uniq
		}
	}

	for _, rec := range recs {
		extractConnectReviewRecord(fs, spaceID, rec)
	}

	// For any record ID that appeared on >1 distinct target, emit deterministic conflicting twins
	// on EVERY affected target so FactSet disputes the ID across all affected targets order-independently!
	if len(collidingIDTargets) > 0 {
		ids := make([]string, 0, len(collidingIDTargets))
		for id := range collidingIDTargets {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		for _, id := range ids {
			targets := collidingIDTargets[id]
			tag := "cross-target-id-collision:" + strings.Join(targets, ",")
			for _, tgt := range targets {
				fs.Add(SignedFact{
					Key: FactKey{
						Kind:     FactReviewCommit,
						SpaceID:  spaceID,
						ObjectID: tgt,
						Version:  id,
					},
					Signer: "__cross_target_collision_a__",
					Actor:  ActorHuman,
					ReviewCommit: &ReviewCommitPayload{
						Status:                StatusRejected,
						InlineAcceptedVersion: tag + ":a",
						ConditionalVerified:   false,
					},
				})
				fs.Add(SignedFact{
					Key: FactKey{
						Kind:     FactReviewCommit,
						SpaceID:  spaceID,
						ObjectID: tgt,
						Version:  id,
					},
					Signer: "__cross_target_collision_b__",
					Actor:  ActorHuman,
					ReviewCommit: &ReviewCommitPayload{
						Status:                StatusRejected,
						InlineAcceptedVersion: tag + ":b",
						ConditionalVerified:   false,
					},
				})
			}
		}
	}
}

func extractConnectReviewRecord(fs *FactSet, spaceID string, rec WireConnectReviewRecord) {
	targetID, fromDirectTarget, validTarget := resolveConnectReviewTarget(rec, spaceID)
	if targetID == "" {
		return
	}

	malformed := !fromDirectTarget || !validTarget || isForeignSpaceRef(targetID)
	verID := strings.TrimSpace(rec.ID)
	if verID == "" {
		// Malformed review record with empty ID: NEVER drop silently (which would let a rival accept win!).
		verID = "__malformed_empty_review_id__"
		malformed = true
	}

	basis := parseReviewBasisMap(rec.ReviewBasis, spaceID, targetID, rec.AcceptedVersion)
	if rec.Action != "" {
		if basis.Action != "" && basis.Action != ReviewAction(rec.Action) {
			malformed = true
		}
		basis.Action = ReviewAction(rec.Action)
	}
	if basis.Action == ReviewActionAccept && basis.TargetVersion == "" {
		basis.TargetVersion = rec.AcceptedVersion
	}

	var status DecisionStatus
	switch basis.Action {
	case ReviewActionAccept:
		status = StatusAccepted
	case ReviewActionReject:
		status = StatusRejected
	case ReviewActionRepair:
		if basis.RepairOf != nil {
			status = basis.RepairOf.DesiredStatus
		}
	}

	// Normalize actor from BOTH rec.Actor and rec.ReviewBasis["actor"] (case-insensitive!).
	actor1, ok1 := normalizeActorKind(rec.Actor)
	var actor2 ActorKind
	ok2 := true
	if rec.ReviewBasis != nil {
		if rawA, exists := rec.ReviewBasis["actor"]; exists && rawA != nil {
			if s, ok := rawA.(string); ok {
				actor2, ok2 = normalizeActorKind(s)
			} else {
				ok2 = false
			}
		}
	}
	if !ok1 || !ok2 {
		malformed = true
	}
	if actor1 != "" && actor2 != "" && actor1 != actor2 {
		malformed = true
	}
	actor := ActorHuman
	if actor1 == ActorGardener || actor2 == ActorGardener {
		actor = ActorGardener
	} else if actor1 == ActorAgent || actor2 == ActorAgent {
		actor = ActorAgent
	} else if actor1 != "" {
		actor = actor1
	} else if actor2 != "" {
		actor = actor2
	}

	// Immutable connect-review/v1 records are write-once, undeletable, and server-stamped
	// (creator == reviewer), so they carry InlineReviewBasis with ConditionalVerified=!malformed!
	// If two partitioned nodes collided on caller-chosen rec.ID with differing payloads,
	// FactSet preserves BOTH under the same FactKey and marks the key DISPUTED!
	fs.Add(SignedFact{
		Key: FactKey{
			Kind:     FactReviewCommit,
			SpaceID:  spaceID,
			ObjectID: targetID,
			Version:  verID,
		},
		Signer: rec.Reviewer,
		Actor:  actor,
		ReviewCommit: &ReviewCommitPayload{
			Status:                status,
			InlineAcceptedVersion: rec.AcceptedVersion,
			InlineReviewBasis:     &basis,
			ConditionalVerified:   !malformed,
		},
	})
}

func extractProjectControls(fs *FactSet, spaceID string, wire WireObjectHistory, schema SchemaMap) {
	sp := wire.SpaceID
	if sp == "" {
		sp = spaceID
	}
	projID := wire.ObjectID
	if projID == "" && wire.Snapshot != nil {
		projID = wire.Snapshot.ObjectID
	}
	diffsByVer := indexEffectDiffs(wire.EffectDiffs)
	viewsByVer := indexViewsAt(wire.ViewsAt)

	var changes []WireHistoryChange
	if wire.HistoryList != nil && len(wire.HistoryList.Changes) > 0 {
		changes = make([]WireHistoryChange, len(wire.HistoryList.Changes))
		for i, c := range wire.HistoryList.Changes {
			changes[len(wire.HistoryList.Changes)-1-i] = c
		}
	} else if len(diffsByVer) > 0 {
		changes = deterministicChangesFromDiffs(diffsByVer)
	}

	// Track the running ownerTerm and the signer who wrote it so a second write by the SAME
	// owner in the SAME term (whose Any v0.7.3 /history/diff omits unchanged ownerTerm — Smoke F1)
	// still carries the active ownerTerm without ever letting a different signer or post-transfer
	// writer inherit a prior owner's term!
	lastVer := ""
	curOwnerTerm := ""
	curOwnerTermAuthor := ""

	for _, ch := range changes {
		diffVariants := diffsByVer[ch.Version]
		if len(diffVariants) == 0 {
			continue
		}
		multiDiff := len(diffVariants) > 1
		baseLastVer := lastVer
		baseOwnerTerm := curOwnerTerm
		baseOwnerTermAuthor := curOwnerTermAuthor

		for _, de := range diffVariants {
			var ownerTerm string
			var ownerTermInDiff bool
			var ownerTermCleared bool
			var reviewersSet, authorsSet, repoSet bool
			var reviewers, authors, repoIds []string
			var malformed bool

			for _, ds := range de.Diff.Datasets {
				if ds.Dataset != "objects" {
					continue
				}
				for _, rec := range ds.Records {
					for _, f := range rec.Fields {
						if len(f.Path) != 2 || f.Path[0] != schema.ProjectCollID {
							continue
						}
						switch f.Path[1] {
						case schema.ProjectOwnerTermPropID:
							ownerTermInDiff = true
							if f.After == nil {
								ownerTermCleared = true
								ownerTerm = ""
							} else if s, ok := f.After.(string); ok {
								ownerTerm = s
								if s == "" {
									ownerTermCleared = true
								}
							} else {
								ownerTermCleared = true
								malformed = true
							}
						case schema.ProjectReviewersPropID:
							reviewersSet = true
							if arr, ok := strictStringSlice(f.After); ok {
								reviewers = arr
							} else {
								malformed = true
							}
						case schema.ProjectAuthorsPropID:
							authorsSet = true
							if arr, ok := strictStringSlice(f.After); ok {
								authors = arr
							} else {
								malformed = true
							}
						case schema.ProjectRepoIdsPropID:
							repoSet = true
							if arr, ok := strictStringSlice(f.After); ok {
								repoIds = arr
							} else {
								malformed = true
							}
						}
					}
				}
			}

			// Update running ownerTerm state when ownerTerm explicitly appeared in this diff.
			effectiveTerm := ownerTerm
			if ownerTermInDiff {
				if !multiDiff {
					if ownerTermCleared {
						curOwnerTerm = ""
						curOwnerTermAuthor = ""
					} else {
						curOwnerTerm = ownerTerm
						curOwnerTermAuthor = ch.Author
					}
				}
			} else {
				// Live Any v0.7.3 /history/diff omits unchanged fields!
				// Check point-in-time ViewsAt first if supplied, otherwise carry forward ONLY
				// when the exact same signer previously set curOwnerTerm in history.
				if vList := viewsByVer[ch.Version]; len(vList) > 0 {
					if vt, ok := viewProjectOwnerTerm(vList, projID, schema); ok && vt != "" {
						effectiveTerm = vt
					}
				}
				if effectiveTerm == "" && baseOwnerTerm != "" && baseOwnerTermAuthor != "" && baseOwnerTermAuthor == ch.Author {
					effectiveTerm = baseOwnerTerm
				}
			}

			if malformed || effectiveTerm == "" || (!reviewersSet && !authorsSet && !repoSet) {
				continue
			}

			payload := &OwnerControlsSignedPayload{
				ProjectID:             projID,
				OwnerTerm:             effectiveTerm,
				DescendsFromOwnerTerm: true,
				HeldGrantAtSign:       true,
			}
			if reviewersSet {
				if len(reviewers) == 1 && reviewers[0] == "default" {
					payload.Reviewers = &ControlChoice{Mode: ChoiceDefault}
				} else {
					payload.Reviewers = &ControlChoice{Mode: ChoiceList, Accounts: reviewers}
				}
			}
			if authorsSet {
				if len(authors) == 1 && authors[0] == "default" {
					payload.Authors = &ControlChoice{Mode: ChoiceDefault}
				} else {
					payload.Authors = &ControlChoice{Mode: ChoiceList, Accounts: authors}
				}
			}
			if repoSet {
				if len(repoIds) == 0 {
					payload.RepoBinding = &RepoBindingChoice{ExplicitEmpty: true}
				} else {
					payload.RepoBinding = &RepoBindingChoice{
						CanonicalRepoID: repoIds[0],
						Aliases:         repoIds[1:],
					}
				}
			}
			var parents []string
			if baseLastVer != "" {
				parents = []string{baseLastVer}
			}
			fs.Add(SignedFact{
				Key: FactKey{
					Kind:     FactOwnerControlsSigned,
					SpaceID:  sp,
					ObjectID: projID,
					Version:  ch.Version,
				},
				Signer:              ch.Author,
				Actor:               ActorHuman,
				ParentVersions:      parents,
				OwnerControlsSigned: payload,
			})
			if !multiDiff {
				lastVer = ch.Version
			}
		}
	}
}

func viewProjectOwnerTerm(views []WireViewAt, projID string, schema SchemaMap) (string, bool) {
	if schema.ProjectCollID == "" || schema.ProjectOwnerTermPropID == "" {
		return "", false
	}
	var agreed string
	for i, v := range views {
		found := ""
		for _, ds := range v.Datasets {
			if ds.Dataset != "objects" {
				continue
			}
			for _, rec := range ds.Records {
				if projID != "" {
					if rid, _ := rec["id"].(string); rid != "" && rid != projID {
						continue
					}
				}
				if pm, ok := rec[schema.ProjectCollID].(map[string]any); ok {
					if s, ok := pm[schema.ProjectOwnerTermPropID].(string); ok {
						found = s
					}
				}
			}
		}
		if i == 0 {
			agreed = found
		} else if agreed != found {
			return "", false
		}
	}
	return agreed, agreed != ""
}

func extractLearningHistory(fs *FactSet, spaceID string, wire WireObjectHistory, schema SchemaMap) {
	sp := wire.SpaceID
	if sp == "" {
		sp = spaceID
	}
	objID := wire.ObjectID
	diffsByVer := indexEffectDiffs(wire.EffectDiffs)

	var changes []WireHistoryChange
	if wire.HistoryList != nil && len(wire.HistoryList.Changes) > 0 {
		changes = make([]WireHistoryChange, len(wire.HistoryList.Changes))
		for i, c := range wire.HistoryList.Changes {
			changes[len(wire.HistoryList.Changes)-1-i] = c
		}
	} else if len(diffsByVer) > 0 {
		changes = deterministicChangesFromDiffs(diffsByVer)
	}
	var title, summary, kind, repo, key, projID string
	var areas, contribs []string
	var stale bool
	var createdAt int64
	blocks := make(map[string]editorBlockState)
	lastVer := ""

	for _, ch := range changes {
		diffVariants := diffsByVer[ch.Version]
		if len(diffVariants) == 0 {
			continue
		}
		multiDiff := len(diffVariants) > 1
		baseTitle, baseSummary, baseKind := title, summary, kind
		baseRepo, baseKey, baseProj := repo, key, projID
		baseAreas := append([]string(nil), areas...)
		baseContribs := append([]string(nil), contribs...)
		baseStale := stale
		baseCreatedAt := createdAt
		baseBlocks := cloneBlocks(blocks)
		baseLastVer := lastVer

		for _, de := range diffVariants {
			if len(de.Diff.Datasets) == 0 && !multiDiff {
				continue
			}
			bTitle, bSummary, bKind := baseTitle, baseSummary, baseKind
			bRepo, bKey, bProj := baseRepo, baseKey, baseProj
			bAreas := append([]string(nil), baseAreas...)
			bContribs := append([]string(nil), baseContribs...)
			bStale := baseStale
			bCreatedAt := baseCreatedAt
			bBlocks := cloneBlocks(baseBlocks)

			actor := ActorHuman
			if a := findOriginActorInDiff(de.Diff, schema); a != "" {
				actor = a
			}

			for _, ds := range de.Diff.Datasets {
				if ds.Dataset == "editor_blocks" {
					for _, rec := range ds.Records {
						blk := bBlocks[rec.ID]
						blk.ID = rec.ID
						for _, f := range rec.Fields {
							if len(f.Path) == 1 && f.Path[0] == "text" {
								blk.Text, _ = f.After.(string)
							} else if len(f.Path) == 2 && f.Path[0] == "nav" && f.Path[1] == "pos" {
								blk.Pos, _ = f.After.(string)
							}
						}
						bBlocks[rec.ID] = blk
					}
				} else if ds.Dataset == "objects" {
					for _, rec := range ds.Records {
						for _, f := range rec.Fields {
							if len(f.Path) == 1 && f.Path[0] == "createdAt" {
								if m, ok := f.After.(map[string]any); ok {
									if s, ok := m["$date"].(string); ok {
										bCreatedAt = (WireDate{Date: s}).Unix()
									}
								}
							} else if len(f.Path) == 2 && f.Path[0] == "any" && f.Path[1] == "name" {
								bTitle, _ = f.After.(string)
							} else if len(f.Path) == 2 && f.Path[0] == "any" && f.Path[1] == "description" {
								bSummary, _ = f.After.(string)
							} else if len(f.Path) == 2 && f.Path[0] == schema.LearningCollID {
								switch f.Path[1] {
								case schema.LearningKindPropID:
									bKind = firstString(f.After)
								case schema.LearningAreaPropID:
									bAreas = stringSlice(f.After)
								case schema.LearningRepoPropID:
									bRepo, _ = f.After.(string)
								case schema.LearningKeyPropID:
									bKey, _ = f.After.(string)
								case schema.LearningStalePropID:
									bStale, _ = f.After.(bool)
								case schema.LearningProjectPropID:
									if np, ok := normalizeRefInSpace(firstString(f.After), sp); ok {
										bProj = np
									}
								}
							} else if len(f.Path) == 2 && schema.OriginCollID != "" && f.Path[0] == schema.OriginCollID && f.Path[1] == schema.OriginContributorsPropID {
								bContribs = stringSlice(f.After)
							}
						}
					}
				}
			}
			var parents []string
			if baseLastVer != "" {
				parents = []string{baseLastVer}
			}
			fs.Add(SignedFact{
				Key:            FactKey{Kind: FactLearningMaterial, SpaceID: sp, ObjectID: objID, Version: ch.Version},
				Signer:         ch.Author,
				Actor:          actor,
				ParentVersions: parents,
				LearningMaterial: &LearningMaterialPayload{
					Title:              bTitle,
					Summary:            bSummary,
					Body:               renderBlocks(bBlocks),
					Kind:               bKind,
					Areas:              append([]string(nil), bAreas...),
					Repo:               bRepo,
					Key:                bKey,
					ProjectID:          bProj,
					Stale:              bStale,
					CreatedAt:          bCreatedAt,
					OriginContributors: append([]string(nil), bContribs...),
				},
			})
			if !multiDiff {
				title, summary, kind = bTitle, bSummary, bKind
				repo, key, projID = bRepo, bKey, bProj
				areas, contribs = bAreas, bContribs
				stale, createdAt = bStale, bCreatedAt
				blocks = bBlocks
				lastVer = ch.Version
			}
		}
	}
}

// --- Wire Parsing Helpers ---

type editorBlockState struct {
	ID   string
	Pos  string
	Text string
}

func cloneBlocks(in map[string]editorBlockState) map[string]editorBlockState {
	out := make(map[string]editorBlockState, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

func renderBlocks(blocks map[string]editorBlockState) string {
	if len(blocks) == 0 {
		return ""
	}
	list := make([]editorBlockState, 0, len(blocks))
	for _, b := range blocks {
		list = append(list, b)
	}
	slices.SortFunc(list, func(a, b editorBlockState) int {
		if c := strings.Compare(a.Pos, b.Pos); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	var lines []string
	for _, b := range list {
		if b.Text != "" {
			lines = append(lines, b.Text)
		}
	}
	return strings.Join(lines, "\n")
}

func pickSnapshotRecord(w WireObjectHistory) map[string]any {
	if w.Snapshot != nil && w.Snapshot.Record != nil {
		return w.Snapshot.Record
	}
	if w.PropertiesGet != nil && w.PropertiesGet.Record != nil {
		return w.PropertiesGet.Record
	}
	return nil
}

func hasDataset(diff WireHistoryDiff, name string) bool {
	for _, ds := range diff.Datasets {
		if ds.Dataset == name {
			return true
		}
	}
	return false
}

func viewHasNonEmptyEditorBlocks(view WireViewAt) bool {
	for _, ds := range view.Datasets {
		if ds.Dataset != "editor_blocks" {
			continue
		}
		for _, rec := range ds.Records {
			if txt, ok := rec["text"].(string); ok && strings.TrimSpace(txt) != "" {
				return true
			}
		}
	}
	return false
}

func normalizeActorKind(raw string) (ActorKind, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "":
		return "", true
	case "human":
		return ActorHuman, true
	case "agent":
		return ActorAgent, true
	case "gardener":
		return ActorGardener, true
	default:
		return ActorKind(strings.ToLower(strings.TrimSpace(raw))), false
	}
}

func findOriginActorInDiff(diff WireHistoryDiff, schema SchemaMap) ActorKind {
	if schema.OriginCollID == "" || schema.OriginActorPropID == "" {
		return ""
	}
	for _, ds := range diff.Datasets {
		if ds.Dataset != "objects" {
			continue
		}
		for _, rec := range ds.Records {
			for _, f := range rec.Fields {
				if len(f.Path) == 2 && f.Path[0] == schema.OriginCollID && f.Path[1] == schema.OriginActorPropID {
					s := firstString(f.After)
					if ak, ok := normalizeActorKind(s); ok && ak != "" {
						return ak
					}
				}
			}
		}
	}
	return ""
}

func strictFirstString(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", true
	case string:
		return x, true
	case []string:
		if len(x) == 0 {
			return "", true
		}
		return x[0], true
	case []any:
		if len(x) == 0 {
			return "", true
		}
		s, ok := x[0].(string)
		if !ok {
			return "", false
		}
		return s, true
	default:
		return "", false
	}
}

func strictStringSlice(v any) ([]string, bool) {
	switch x := v.(type) {
	case nil:
		return nil, true
	case []string:
		return append([]string(nil), x...), true
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			s, ok := item.(string)
			if !ok {
				return nil, false
			}
			out = append(out, s)
		}
		return out, true
	default:
		return nil, false
	}
}

func firstString(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		if len(x) > 0 {
			if s, ok := x[0].(string); ok {
				return s
			}
		}
	case []string:
		if len(x) > 0 {
			return x[0]
		}
	}
	return ""
}

func stringSlice(v any) []string {
	switch x := v.(type) {
	case []string:
		return append([]string(nil), x...)
	case []any:
		out := make([]string, 0, len(x))
		for _, item := range x {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case string:
		if x != "" {
			return []string{x}
		}
	}
	return nil
}

func parseReviewBasisMap(m map[string]any, spaceID, fallbackTargetID, fallbackAcceptedVer string) ReviewBasis {
	var basis ReviewBasis
	if len(m) > 0 {
		// Try structured unmarshal first for rich Connect ReviewBasis payloads.
		if raw, err := json.Marshal(m); err == nil {
			_ = json.Unmarshal(raw, &basis)
		}
		if act, ok := m["action"].(string); ok && act != "" {
			basis.Action = ReviewAction(act)
		}
		if tid, ok := m["targetId"].(string); ok && tid != "" {
			if norm, ok := normalizeRefInSpace(tid, spaceID); ok {
				basis.TargetObjectID = norm
			} else {
				basis.TargetObjectID = tid
			}
		}
		if tv, ok := m["acceptedVersion"].(string); ok && tv != "" && basis.TargetVersion == "" {
			basis.TargetVersion = tv
		}
		if tv, ok := m["targetVersion"].(string); ok && tv != "" {
			basis.TargetVersion = tv
		}
		if solo, ok := m["soloScope"].(bool); ok {
			basis.SoloScope = solo
		}
		if priors := stringSlice(m["priorStatusChanges"]); len(priors) > 0 {
			basis.PriorStatusChanges = priors
		}
	}
	if basis.TargetObjectID == "" {
		basis.TargetObjectID = fallbackTargetID
	}
	if basis.TargetVersion == "" && basis.Action == ReviewActionAccept {
		basis.TargetVersion = fallbackAcceptedVer
	}
	return basis
}
