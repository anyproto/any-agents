package pureengine

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
)

// Applicability represents the four permitted-read applicability labels defined
// in 01-core-design.md §7 ("Revision applicability"), plus AccessDenied when the
// caller lacks read access (zero disclosure).
type Applicability string

const (
	ApplicabilityDenied     Applicability = "denied"
	ApplicabilityWithheld   Applicability = "withheld"
	ApplicabilityUnknown    Applicability = "unknown"
	ApplicabilityHistorical Applicability = "historical"
	ApplicabilityCurrent    Applicability = "current"
)

// applicabilityRank encodes the table-order precedence for combining required
// current checks: withheld > unknown > historical > current.
// Denied takes highest precedence if ever passed in directly.
func applicabilityRank(a Applicability) int {
	switch a {
	case ApplicabilityDenied:
		return 5
	case ApplicabilityWithheld:
		return 4
	case ApplicabilityUnknown:
		return 3
	case ApplicabilityHistorical:
		return 2
	case ApplicabilityCurrent:
		return 1
	default:
		return 3 // treat unrecognized as unknown
	}
}

// CombineApplicability combines required current checks in table order
// (denied > withheld > unknown > historical > current), independent of arrival
// or traversal order. Unrecognized labels fail closed to unknown.
// An empty input yields ApplicabilityCurrent.
func CombineApplicability(results ...Applicability) Applicability {
	if len(results) == 0 {
		return ApplicabilityCurrent
	}
	best := ApplicabilityCurrent
	for _, r := range results {
		switch r {
		case ApplicabilityDenied, ApplicabilityWithheld, ApplicabilityUnknown, ApplicabilityHistorical, ApplicabilityCurrent:
		default:
			r = ApplicabilityUnknown
		}
		if applicabilityRank(r) > applicabilityRank(best) {
			best = r
		}
	}
	return best
}

// UseMode distinguishes snapshot inspection from current operational guidance.
type UseMode string

const (
	UseSnapshot UseMode = "snapshot"
	UseCurrent  UseMode = "current"
)

// Domain tags each wire / effect with its architectural boundary (01-core-design.md §7).
type Domain string

const (
	DomainOriginatingDevice  Domain = "originating_device"
	DomainSharedProjectSpace Domain = "shared_project_space"
	DomainOwnerArchive       Domain = "owner_archive"
	DomainExecutingDevice    Domain = "executing_device"
)

// Role represents a member's space role in Any [A4].
type Role string

const (
	RoleOwner  Role = "owner"
	RoleAdmin  Role = "admin"
	RoleWriter Role = "writer"
	RoleReader Role = "reader"
	RoleGuest  Role = "guest"
	RoleNone   Role = "none"
)

// CanWriteRole reports whether role permits writing records to a space.
func CanWriteRole(r Role) bool {
	return r == RoleOwner || r == RoleAdmin || r == RoleWriter
}

// ActorKind identifies who authored a change (description in Origin / provenance).
type ActorKind string

const (
	ActorHuman    ActorKind = "human"
	ActorAgent    ActorKind = "agent"
	ActorGardener ActorKind = "gardener"
	ActorUnknown  ActorKind = ""
)

// DecisionStatus matches mp.decision/v1.status values [M3].
type DecisionStatus string

const (
	StatusProposed   DecisionStatus = "proposed"
	StatusAccepted   DecisionStatus = "accepted"
	StatusSuperseded DecisionStatus = "superseded"
	StatusRejected   DecisionStatus = "rejected"
)

// ReviewAction names the action recorded inside reviewBasis.
type ReviewAction string

const (
	ReviewActionAccept ReviewAction = "accept"
	ReviewActionReject ReviewAction = "reject"
	ReviewActionRepair ReviewAction = "repair"
)

// ObjectRef identifies an Any object by full space ID and full object ID.
type ObjectRef struct {
	SpaceID  string `json:"spaceId"`
	ObjectID string `json:"objectId"`
}

func (o ObjectRef) String() string {
	return o.SpaceID + "/" + o.ObjectID
}

// MarshalText implements encoding.TextMarshaler so map[ObjectRef]T marshals deterministically to JSON.
func (o ObjectRef) MarshalText() ([]byte, error) {
	return []byte(o.SpaceID + "/" + o.ObjectID), nil
}

// UnmarshalText implements encoding.TextUnmarshaler for JSON map keys.
func (o *ObjectRef) UnmarshalText(text []byte) error {
	s := string(text)
	idx := strings.IndexByte(s, '/')
	if idx < 0 {
		o.SpaceID = ""
		o.ObjectID = s
		return nil
	}
	o.SpaceID = s[:idx]
	o.ObjectID = s[idx+1:]
	return nil
}

// VersionRef pins an exact object revision (space/object@version).
type VersionRef struct {
	SpaceID  string `json:"spaceId"`
	ObjectID string `json:"objectId"`
	Version  string `json:"version"`
}

func (v VersionRef) String() string {
	return v.SpaceID + "/" + v.ObjectID + "@" + v.Version
}

func (v VersionRef) ObjectRef() ObjectRef {
	return ObjectRef{SpaceID: v.SpaceID, ObjectID: v.ObjectID}
}

func compareObjectRef(a, b ObjectRef) int {
	if c := strings.Compare(a.SpaceID, b.SpaceID); c != 0 {
		return c
	}
	return strings.Compare(a.ObjectID, b.ObjectID)
}

func compareVersionRef(a, b VersionRef) int {
	if c := compareObjectRef(a.ObjectRef(), b.ObjectRef()); c != 0 {
		return c
	}
	return strings.Compare(a.Version, b.Version)
}

// FactKind enumerates all immutable one-shot facts consumed by Project.
type FactKind string

const (
	FactDecisionMaterial    FactKind = "DecisionMaterial"
	FactReviewStage         FactKind = "ReviewStage"
	FactReviewCommit        FactKind = "ReviewCommit"
	FactOwnershipGrant      FactKind = "OwnershipGrant"
	FactMemberRoleChange    FactKind = "MemberRoleChange"
	FactOwnerControlsSigned FactKind = "OwnerControlsSigned"
	FactLearningMaterial    FactKind = "LearningMaterial"
)

// FactKey is the structural identity of a SignedFact:
// (SpaceID, ObjectID, Version, Kind, SubKey).
type FactKey struct {
	Kind   FactKind `json:"kind"`
	SubKey string   `json:"subKey,omitempty"`

	SpaceID  string `json:"spaceId,omitempty"`
	ObjectID string `json:"objectId,omitempty"`
	Version  string `json:"version,omitempty"`
}

func compareFactKey(a, b FactKey) int {
	if c := strings.Compare(string(a.Kind), string(b.Kind)); c != 0 {
		return c
	}
	if c := strings.Compare(a.SpaceID, b.SpaceID); c != 0 {
		return c
	}
	if c := strings.Compare(a.ObjectID, b.ObjectID); c != 0 {
		return c
	}
	if c := strings.Compare(a.Version, b.Version); c != 0 {
		return c
	}
	return strings.Compare(a.SubKey, b.SubKey)
}

// SignedFact is a single immutable, account-signed fact in the grow-only FactSet.
// Exactly one payload pointer matching Key.Kind should be non-nil.
type SignedFact struct {
	Key            FactKey   `json:"key"`
	Signer         string    `json:"signer"`
	Actor          ActorKind `json:"actor,omitempty"`
	ParentVersions []string  `json:"parentVersions,omitempty"`
	Domain         Domain    `json:"domain,omitempty"`

	DecisionMaterial    *DecisionMaterialPayload    `json:"decisionMaterial,omitempty"`
	ReviewStage         *ReviewStagePayload         `json:"reviewStage,omitempty"`
	ReviewCommit        *ReviewCommitPayload        `json:"reviewCommit,omitempty"`
	OwnershipGrant      *OwnershipGrantPayload      `json:"ownershipGrant,omitempty"`
	MemberRoleChange    *MemberRoleChangePayload    `json:"memberRoleChange,omitempty"`
	OwnerControlsSigned *OwnerControlsSignedPayload `json:"ownerControlsSigned,omitempty"`
	LearningMaterial    *LearningMaterialPayload    `json:"learningMaterial,omitempty"`
}

// DecisionMaterialPayload captures the exact material state of a Decision at a
// historical version.
type DecisionMaterialPayload struct {
	Title             string   `json:"title"`
	TitlePresent      bool     `json:"titlePresent"`
	TitleAbsent       bool     `json:"titleAbsent,omitempty"`
	Summary           string   `json:"summary"`
	SummaryPresent    bool     `json:"summaryPresent"`          // true even for verified empty/absent summary; false means partial read!
	SummaryAbsent     bool     `json:"summaryAbsent,omitempty"` // true when any.description is verified absent (distinct from explicit "")
	Body              string   `json:"body"`
	BodyPresent       bool     `json:"bodyPresent"`
	Areas             []string `json:"areas,omitempty"`
	AreasPresent      bool     `json:"areasPresent"` // true for verified [] or non-empty; false means partial read!
	Repo              string   `json:"repo,omitempty"`
	RepoPresent       bool     `json:"repoPresent"`
	Key               string   `json:"key,omitempty"`
	KeyPresent        bool     `json:"keyPresent"`
	Supersedes        []string `json:"supersedes,omitempty"`
	SupersedesPresent bool     `json:"supersedesPresent"`
	ProjectID         string   `json:"projectId,omitempty"`
	ProjectPresent    bool     `json:"projectPresent"`

	CreatedAt int64 `json:"createdAt,omitempty"`

	// StatusAtWrite records mp.decision/v1.status if written in this change.
	StatusAtWrite DecisionStatus `json:"statusAtWrite,omitempty"`
	// NonOperativeOnly is true when a historical change only touched non-operative
	// organizational fields (relations, repair timestamps, usage counts).
	NonOperativeOnly bool `json:"nonOperativeOnly,omitempty"`
	// MaterialFieldsComplete indicates whether all operative fields were read completely.
	// If false (or if any *Present flag is false), incomplete evidence yields unknown.
	MaterialFieldsComplete bool `json:"materialFieldsComplete"`
}

// RootAssignment pins an original keyless root ID to a canonical keyed subject
// inside reviewBasis.rootAssignments.
type RootAssignment struct {
	SpaceID    string      `json:"spaceId"`
	RootID     string      `json:"rootId"`
	SubjectKey SubjectSpec `json:"subjectKey"`
}

// ExcludedEdge pins one malformed or cyclic link excluded by a checked recovery
// acceptance inside reviewBasis.excludedEdges.
type ExcludedEdge struct {
	SourceObjectID string `json:"sourceObjectId"`
	SourceVersion  string `json:"sourceVersion"`
	LinkChangeID   string `json:"linkChangeId"`
	TargetObjectID string `json:"targetObjectId"`
	TargetVersion  string `json:"targetVersion,omitempty"`
}

// RepairBasis records the aux witness for action="repair" status writes.
type RepairBasis struct {
	OriginalApprovalChangeID string         `json:"originalApprovalChangeId,omitempty"`
	CorrectedStatusChangeID  string         `json:"correctedStatusChangeId,omitempty"`
	DeterminingReviewChanges []string       `json:"determiningReviewChanges,omitempty"`
	DesiredStatus            DecisionStatus `json:"desiredStatus"`
	IsRecoveryRetirement     bool           `json:"isRecoveryRetirement,omitempty"`
}

// ReviewBasis is the explicit aux witness staged on connect-origin/v1 (or
// immutable connect-review/v1) and consumed at commit.
type ReviewBasis struct {
	Action                 ReviewAction     `json:"action"`
	TargetObjectID         string           `json:"targetObjectId"`
	TargetVersion          string           `json:"targetVersion"`
	Subject                SubjectSpec      `json:"subject"`
	ProjectID              string           `json:"projectId,omitempty"`
	BindingRevision        string           `json:"bindingRevision,omitempty"`
	SoloScope              bool             `json:"soloScope,omitempty"`
	MembershipRevision     string           `json:"membershipRevision,omitempty"`
	ListRevisions          []string         `json:"listRevisions,omitempty"`
	PriorStatusChanges     []string         `json:"priorStatusChanges,omitempty"`
	Predecessors           []VersionRef     `json:"predecessors,omitempty"`
	DisputedRevisions      []VersionRef     `json:"disputedRevisions,omitempty"`
	RootAssignments        []RootAssignment `json:"rootAssignments,omitempty"`
	CompetingReviewChanges []string         `json:"competingReviewChanges,omitempty"`
	RemainingAssignments   []RootAssignment `json:"remainingAssignments,omitempty"`
	ExcludedEdges          []ExcludedEdge   `json:"excludedEdges,omitempty"`
	RepairOf               *RepairBasis     `json:"repairOf,omitempty"`
}

// ReviewStagePayload represents step 1 ("Stage") of a two-step review on connect-origin/v1.
type ReviewStagePayload struct {
	AcceptedVersion string      `json:"acceptedVersion,omitempty"`
	ReviewBasis     ReviewBasis `json:"reviewBasis"`
}

// ReviewCommitPayload represents step 2 ("Commit") of a review status write on
// mp.decision/v1.status (or an immutable connect-review/v1 one-shot fact).
type ReviewCommitPayload struct {
	Status          DecisionStatus `json:"status"`
	ConsumedStageID string         `json:"consumedStageId,omitempty"`
	// InlineAcceptedVersion and InlineReviewBasis are set when using an explicit
	// immutable connect-review/v1 one-shot fact, avoiding a separate stage lookup.
	InlineAcceptedVersion string       `json:"inlineAcceptedVersion,omitempty"`
	InlineReviewBasis     *ReviewBasis `json:"inlineReviewBasis,omitempty"`

	// ConditionalVerified records whether the server/extractor verified the conditional
	// check against the exact unused stage and observed dependencies.
	ConditionalVerified bool `json:"conditionalVerified"`

	// IsLegacyStatusWrite marks a pre-Connect (e.g. Multimem 0.3.0) status write.
	IsLegacyStatusWrite bool `json:"isLegacyStatusWrite,omitempty"`
	// LegacyMaterialVersion pins the material version present AT the legacy acceptance change.
	LegacyMaterialVersion string `json:"legacyMaterialVersion,omitempty"`
	// LegacyBodyCompleteAtWrite is true ONLY when the complete material (including body)
	// was already written at or before the legacy accepting change (false for M11 status-first).
	LegacyBodyCompleteAtWrite bool `json:"legacyBodyCompleteAtWrite,omitempty"`
	// LegacySoloScope marks whether the space was verified single-member at the legacy acceptance.
	LegacySoloScope bool `json:"legacySoloScope,omitempty"`

	// WrittenAfterConnectStage is set by extractor if any Connect stage/review already existed
	// on this object prior to this commit (a missing/overwritten stage cannot fall back to legacy).
	WrittenAfterConnectStage bool `json:"writtenAfterConnectStage,omitempty"`

	// ReviewerListAtTime optionally records the space reviewer list active at the time of review
	// (nil or Default means any writer qualified at review time).
	ReviewerListAtTime *ControlChoice `json:"reviewerListAtTime,omitempty"`
}

// OwnershipGrantPayload records a space ownership grant change in history.
// Its FactKey.Version is the ownership term ID (ownerTerm).
type OwnershipGrantPayload struct {
	OwnerAccountID      string   `json:"ownerAccountId"`
	IsOwnerlessOneToOne bool     `json:"isOwnerlessOneToOne,omitempty"`
	IsShared            bool     `json:"isShared,omitempty"`
	MemberCount         int      `json:"memberCount,omitempty"`
	InitialWriters      []string `json:"initialWriters,omitempty"`
}

// MemberRoleChangePayload records a space member role grant or change in history.
type MemberRoleChangePayload struct {
	AccountID    string   `json:"accountId"`
	Role         Role     `json:"role"`
	ActiveAtRefs []string `json:"activeAtRefs,omitempty"` // optional causal markers; also checked via ParentVersions
}

// ControlChoiceMode represents an explicit owner choice for reviewers or authors.
type ControlChoiceMode string

const (
	ChoiceUnset   ControlChoiceMode = ""
	ChoiceDefault ControlChoiceMode = "default"
	ChoiceList    ControlChoiceMode = "list"
)

// ControlChoice captures an explicit "default" vs explicit account list (empty list allows nobody).
type ControlChoice struct {
	Mode     ControlChoiceMode `json:"mode"`
	Accounts []string          `json:"accounts,omitempty"`
}

// RepoBindingChoice captures ownerTerm + repoIds written together on agents-project/v1.
type RepoBindingChoice struct {
	CanonicalRepoID string   `json:"canonicalRepoId,omitempty"`
	Aliases         []string `json:"aliases,omitempty"`
	ExplicitEmpty   bool     `json:"explicitEmpty,omitempty"`
}

// OwnerControlsSignedPayload records an owner-signed change on agents-project/v1.
// Reviewers/Authors and RepoBinding are tracked separately even if interleaved
// across changes so neither overwrites the other's signer or revision.
type OwnerControlsSignedPayload struct {
	ProjectID             string             `json:"projectId"`
	OwnerTerm             string             `json:"ownerTerm"`
	DescendsFromOwnerTerm bool               `json:"descendsFromOwnerTerm"`
	HeldGrantAtSign       bool               `json:"heldGrantAtSign"`
	Reviewers             *ControlChoice     `json:"reviewers,omitempty"`
	Authors               *ControlChoice     `json:"authors,omitempty"`
	RepoBinding           *RepoBindingChoice `json:"repoBinding,omitempty"`
}

// LearningMaterialPayload records a Learning creation or edit revision.
type LearningMaterialPayload struct {
	Title              string   `json:"title"`
	Summary            string   `json:"summary,omitempty"`
	Body               string   `json:"body"`
	Kind               string   `json:"kind,omitempty"`
	Areas              []string `json:"areas,omitempty"`
	Repo               string   `json:"repo,omitempty"`
	Key                string   `json:"key,omitempty"`
	ProjectID          string   `json:"projectId,omitempty"`
	Stale              bool     `json:"stale,omitempty"`
	StaleReason        string   `json:"staleReason,omitempty"`
	CreatedAt          int64    `json:"createdAt,omitempty"`
	OriginContributors []string `json:"originContributors,omitempty"`
	NonOperativeOnly   bool     `json:"nonOperativeOnly,omitempty"`
}

// SubjectSpec encodes a Decision's canonical subject identity.
// Keyless subjects have Key == "" and RootID != "".
// Keyed subjects have Key != "" and (SpaceID, ProjectID, CanonicalRepoID, CanonicalAreas, Key).
type SubjectSpec struct {
	SpaceID         string   `json:"spaceId"`
	ProjectID       string   `json:"projectId,omitempty"`
	CanonicalRepoID string   `json:"canonicalRepoId,omitempty"`
	CanonicalAreas  []string `json:"canonicalAreas,omitempty"` // sorted, deduplicated UTF-8
	Key             string   `json:"key,omitempty"`
	RootID          string   `json:"rootId,omitempty"` // populated only when Key == ""
}

// CanonicalizeAreas deduplicates exact area strings and sorts them by UTF-8 bytes.
func CanonicalizeAreas(areas []string) []string {
	if len(areas) == 0 {
		return nil
	}
	cp := make([]string, len(areas))
	copy(cp, areas)
	slices.Sort(cp)
	cp = slices.Compact(cp)
	return cp
}

// CanonicalID returns an unambiguous length-prefixed encoding of the SubjectSpec
// with explicit absence markers so distinct tuples can never collide.
func (s SubjectSpec) CanonicalID() string {
	var b strings.Builder
	writeField := func(tag, val string) {
		b.WriteString(tag)
		b.WriteByte(':')
		var buf [8]byte
		binary.BigEndian.PutUint64(buf[:], uint64(len(val)))
		b.WriteString(hex.EncodeToString(buf[:]))
		b.WriteByte(':')
		b.WriteString(val)
		b.WriteByte('|')
	}
	if s.Key == "" {
		b.WriteString("keyless|")
		writeField("sp", s.SpaceID)
		writeField("root", s.RootID)
		return b.String()
	}
	b.WriteString("keyed|")
	writeField("sp", s.SpaceID)
	writeField("proj", s.ProjectID)
	writeField("repo", s.CanonicalRepoID)
	areas := CanonicalizeAreas(s.CanonicalAreas)
	b.WriteString("areas[")
	for i, a := range areas {
		if i > 0 {
			b.WriteByte(',')
		}
		writeField("a", a)
	}
	b.WriteString("]|")
	writeField("key", s.Key)
	return b.String()
}

// ScopeTuple returns the verified scope tuple (SpaceID, ProjectID, CanonicalRepoID, CanonicalAreas)
// without Key, used for cross-scope link checks.
func (s SubjectSpec) ScopeTuple() string {
	tmp := SubjectSpec{
		SpaceID:         s.SpaceID,
		ProjectID:       s.ProjectID,
		CanonicalRepoID: s.CanonicalRepoID,
		CanonicalAreas:  CanonicalizeAreas(s.CanonicalAreas),
		Key:             "__scope__",
	}
	return tmp.CanonicalID()
}

// Equal compares two SubjectSpecs canonically.
func (s SubjectSpec) Equal(other SubjectSpec) bool {
	return s.CanonicalID() == other.CanonicalID()
}

// CanonicalHash computes a deterministic SHA-256 hex digest of a SignedFact.
// Go's encoding/json sorts map keys deterministically, and we normalize unordered
// helper slices inside a copy before marshaling so identical logical payloads
// always produce the exact same hash.
func (f SignedFact) CanonicalHash() string {
	norm := f.normalizedCopy()
	raw, _ := json.Marshal(norm)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func sortedStringsCopy(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, len(in))
	copy(out, in)
	slices.Sort(out)
	return out
}

func (f SignedFact) normalizedCopy() SignedFact {
	cp := f
	cp.ParentVersions = sortedStringsCopy(f.ParentVersions)
	if f.DecisionMaterial != nil {
		m := *f.DecisionMaterial
		// Preserve Areas order inside the raw fact payload so identical raw facts dedup,
		// while differing raw payloads under the same (space, object, version) are caught as disputed!
		if m.Areas != nil {
			a := make([]string, len(m.Areas))
			copy(a, m.Areas)
			m.Areas = a
		}
		if m.Supersedes != nil {
			s := make([]string, len(m.Supersedes))
			copy(s, m.Supersedes)
			m.Supersedes = s
		}
		cp.DecisionMaterial = &m
	}
	return cp
}

// FactEntry pairs a SignedFact with its precomputed canonical payload hash.
type FactEntry struct {
	Fact SignedFact
	Hash string
}

// FactSet is an unordered, grow-only set of SignedFacts keyed structurally by FactKey.
// Identical duplicates deduplicate; conflicting payloads under the same FactKey
// preserve BOTH entries and mark the key as disputed.
type FactSet struct {
	byKey map[FactKey][]FactEntry
}

// NewFactSet constructs a FactSet from an arbitrary slice of SignedFacts in any order.
func NewFactSet(facts ...SignedFact) FactSet {
	fs := FactSet{
		byKey: make(map[FactKey][]FactEntry, len(facts)),
	}
	for _, f := range facts {
		fs.Add(f)
	}
	return fs
}

// Clone returns a deep copy of the FactSet so callers can branch replica histories safely.
func (fs FactSet) Clone() FactSet {
	out := FactSet{
		byKey: make(map[FactKey][]FactEntry, len(fs.byKey)),
	}
	for k, entries := range fs.byKey {
		cp := make([]FactEntry, len(entries))
		copy(cp, entries)
		out.byKey[k] = cp
	}
	return out
}

// Add inserts fact into the FactSet. Identical duplicates are ignored; same key
// with differing canonical payload preserves both in sorted Hash order.
func (fs *FactSet) Add(fact SignedFact) {
	if fs.byKey == nil {
		fs.byKey = make(map[FactKey][]FactEntry)
	}
	h := fact.CanonicalHash()
	entries := fs.byKey[fact.Key]
	for _, e := range entries {
		if e.Hash == h {
			return // identical duplicate -> deduplicate
		}
	}
	entries = append(entries, FactEntry{Fact: fact, Hash: h})
	slices.SortFunc(entries, func(a, b FactEntry) int {
		return strings.Compare(a.Hash, b.Hash)
	})
	fs.byKey[fact.Key] = entries
}

// Union returns a new FactSet containing the grow-only union of fs and other.
func (fs FactSet) Union(other FactSet) FactSet {
	out := fs.Clone()
	for _, e := range other.SortedEntries() {
		out.Add(e.Fact)
	}
	return out
}

// Len returns the total number of distinct (FactKey, Hash) entries.
func (fs FactSet) Len() int {
	n := 0
	for _, entries := range fs.byKey {
		n += len(entries)
	}
	return n
}

// DisputedKeys returns all FactKeys that contain >1 differing payload, in sorted order.
func (fs FactSet) DisputedKeys() []FactKey {
	var keys []FactKey
	for k, entries := range fs.byKey {
		if len(entries) > 1 {
			keys = append(keys, k)
		}
	}
	slices.SortFunc(keys, compareFactKey)
	return keys
}

// IsDisputed reports whether k has conflicting payloads.
func (fs FactSet) IsDisputed(k FactKey) bool {
	return len(fs.byKey[k]) > 1
}

// EntriesForKey returns all entries stored for k in canonical hash order.
func (fs FactSet) EntriesForKey(k FactKey) []FactEntry {
	entries := fs.byKey[k]
	if len(entries) == 0 {
		return nil
	}
	out := make([]FactEntry, len(entries))
	copy(out, entries)
	return out
}

// SortedEntries returns every entry in strict canonical order (FactKey, Hash),
// ensuring 100% deterministic projection regardless of insertion or Go map order.
func (fs FactSet) SortedEntries() []FactEntry {
	keys := make([]FactKey, 0, len(fs.byKey))
	for k := range fs.byKey {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, compareFactKey)
	out := make([]FactEntry, 0, fs.Len())
	for _, k := range keys {
		out = append(out, fs.byKey[k]...)
	}
	return out
}

// SpaceAccess represents the caller/seat's extrinsic read/write access to one space.
type SpaceAccess struct {
	CanRead        bool   `json:"canRead"`
	CanWrite       bool   `json:"canWrite"`
	Role           Role   `json:"role"`
	GrantRevoked   bool   `json:"grantRevoked,omitempty"`
	IsOwnerArchive bool   `json:"isOwnerArchive,omitempty"`
	IsShared       bool   `json:"isShared,omitempty"`
	MemberCount    int    `json:"memberCount,omitempty"`
	ActiveGrantRev string `json:"activeGrantRev,omitempty"`
}

// LocalBindingConfirmation represents the user's personal device-local confirmation
// stored in /v1/local.
type LocalBindingConfirmation struct {
	SpaceID         string `json:"spaceId"`
	ProjectID       string `json:"projectId"`
	CanonicalRepoID string `json:"canonicalRepoId"`
	MatchedAlias    string `json:"matchedAlias,omitempty"`
	OwnerTerm       string `json:"ownerTerm"`
	BindingRevision string `json:"bindingRevision"`
	Confirmed       bool   `json:"confirmed"`
}

// ShownItem tracks one rule/learning revision shown as current in a verified conversation.
type ShownItem struct {
	Ref             VersionRef `json:"ref"`
	Kind            string     `json:"kind"` // "decision" or "learning"
	NoticeDelivered bool       `json:"noticeDelivered,omitempty"`
}

// ConversationState captures per-conversation /v1/local tracking inputs.
type ConversationState struct {
	ConversationID     string       `json:"conversationId"`
	VerifiedRoot       bool         `json:"verifiedRoot"`
	IsChild            bool         `json:"isChild"`
	ChildID            string       `json:"childId,omitempty"`
	Shown              []ShownItem  `json:"shown,omitempty"`
	Seen               []VersionRef `json:"seen,omitempty"`
	DigestMaxItems     int          `json:"digestMaxItems,omitempty"`
	DigestBudgetTokens int          `json:"digestBudgetTokens,omitempty"`
}

// VerificationMeta captures extrinsic completeness, truncation, and budget flags.
type VerificationMeta struct {
	// HistoryComplete maps spaceID or "spaceID/objectID" -> bool.
	// Absent key defaults to true unless SpaceSnapshotTruncated or BudgetExhausted applies.
	HistoryComplete map[string]bool `json:"historyComplete,omitempty"`
	// SnapshotTruncated maps spaceID -> true when a partial snapshot cannot prove absence.
	SnapshotTruncated map[string]bool `json:"snapshotTruncated,omitempty"`
	// BudgetExhaustedObjects maps "spaceID/objectID" or spaceID -> true when prompt budget ran out.
	BudgetExhaustedObjects map[string]bool `json:"budgetExhaustedObjects,omitempty"`
	// ConditionalWriteSupported reports server conditional-write capability.
	ConditionalWriteSupported bool `json:"conditionalWriteSupported"`
	// LocalStoreDisabled reports 409 local.disabled -> fail closed.
	LocalStoreDisabled bool `json:"localStoreDisabled,omitempty"`
	// PromptTimedOut reports a hook timeout -> emit nothing, preserve shown set unchanged.
	PromptTimedOut bool `json:"promptTimedOut,omitempty"`
}

// ApplicabilityQuery asks Project to evaluate an exact revision under a declared use.
type ApplicabilityQuery struct {
	QueryID string     `json:"queryId"`
	Ref     VersionRef `json:"ref"`
	Kind    string     `json:"kind"` // "decision", "learning"
	Use     UseMode    `json:"use"`
}

// ScopeFilter optionally filters digest generation to a target repository / project / space.
type ScopeFilter struct {
	SpaceID         string   `json:"spaceId,omitempty"`
	ProjectID       string   `json:"projectId,omitempty"`
	CanonicalRepoID string   `json:"canonicalRepoId,omitempty"`
	Areas           []string `json:"areas,omitempty"`
	RepoQuery       string   `json:"repoQuery,omitempty"` // checkout repo/alias to match confirmed bindings
}

// ExtrinsicInputs collects every extrinsic input to Project.
// Project reads NO wall clock, NO network, and NO disk outside this struct.
type ExtrinsicInputs struct {
	CallerAccountID           string                              `json:"callerAccountId"`
	SeatID                    string                              `json:"seatId,omitempty"`
	SeatGrantRevision         string                              `json:"seatGrantRevision,omitempty"`
	ReadableSpaces            map[string]SpaceAccess              `json:"readableSpaces,omitempty"`
	ConfirmedBindings         map[string]LocalBindingConfirmation `json:"confirmedBindings,omitempty"` // keyed by "spaceId/projectId"
	DeclaredUse               UseMode                             `json:"declaredUse,omitempty"`
	TargetScope               ScopeFilter                         `json:"targetScope,omitempty"`
	DefaultDigestMaxItems     int                                 `json:"defaultDigestMaxItems,omitempty"`
	DefaultDigestBudgetTokens int                                 `json:"defaultDigestBudgetTokens,omitempty"`
	LogicalTime               int64                               `json:"logicalTime,omitempty"`
	Conversations             map[string]ConversationState        `json:"conversations,omitempty"`
	Verification              VerificationMeta                    `json:"verification,omitempty"`
	Queries                   []ApplicabilityQuery                `json:"queries,omitempty"`
}

// PendingKind classifies review queue items emitted by Project.
type PendingKind string

const (
	PendingDecisionConflict        PendingKind = "decision_conflict"
	PendingRootAssignmentConflict  PendingKind = "root_assignment_conflict"
	PendingMalformedLinkRecovery   PendingKind = "malformed_link_recovery"
	PendingMaterialEditAfterReview PendingKind = "material_edit_after_review"
	PendingReviewStatusConflict    PendingKind = "review_status_conflict"
	PendingSoloToSharedReview      PendingKind = "solo_to_shared_review"
	PendingLegacyReview            PendingKind = "legacy_review"
	PendingOwnerControlsConflict   PendingKind = "owner_controls_conflict"
	PendingOwnershipTransferReview PendingKind = "ownership_transfer_review"
	PendingReviewerRemoved         PendingKind = "reviewer_removed"
	PendingDisputedFact            PendingKind = "disputed_fact"
)

// PendingItem is a deterministic review queue item derived from facts.
type PendingItem struct {
	ID            string         `json:"id"`
	Kind          PendingKind    `json:"kind"`
	SpaceID       string         `json:"spaceId"`
	SubjectID     string         `json:"subjectId,omitempty"`
	Summary       string         `json:"summary"`
	CompetingRefs []VersionRef   `json:"competingRefs,omitempty"`
	AffectedRefs  []VersionRef   `json:"affectedRefs,omitempty"`
	ExcludedEdges []ExcludedEdge `json:"excludedEdges,omitempty"`
	ExposedHeads  []VersionRef   `json:"exposedHeads,omitempty"`
	AffectedRoots []ObjectRef    `json:"affectedRoots,omitempty"`
}

// EffectKind enumerates domain-tagged side-effect requests returned by Project.
type EffectKind string

const (
	EffectRepairStatus   EffectKind = "repair_status"
	EffectEmitWithdrawal EffectKind = "emit_withdrawal"
)

// EffectRequest is an explicit, deterministic effect intent emitted by Project
// for the Domain-tagged Any.app host gateways to execute outside Project.
type EffectRequest struct {
	ID                          string         `json:"id"`
	Kind                        EffectKind     `json:"kind"`
	Domain                      Domain         `json:"domain"`
	SpaceID                     string         `json:"spaceId,omitempty"`
	ObjectID                    string         `json:"objectId,omitempty"`
	TargetVersion               string         `json:"targetVersion,omitempty"`
	DesiredStatus               DecisionStatus `json:"desiredStatus,omitempty"`
	RepairOf                    *RepairBasis   `json:"repairOf,omitempty"`
	ConversationID              string         `json:"conversationId,omitempty"`
	NoticeText                  string         `json:"noticeText,omitempty"`
	WithdrawnRefs               []VersionRef   `json:"withdrawnRefs,omitempty"`
	BlockedByMissingConditional bool           `json:"blockedByMissingConditional,omitempty"`
	Warning                     string         `json:"warning,omitempty"`
}

// SpaceOwnershipState captures the verified ownership term, trusted lists, and bindings for a space.
type SpaceOwnershipState struct {
	SpaceID             string                       `json:"spaceId"`
	Status              Applicability                `json:"status"` // current, withheld, unknown
	CurrentTerm         string                       `json:"currentTerm,omitempty"`
	CurrentOwner        string                       `json:"currentOwner,omitempty"`
	IsOwnerlessOneToOne bool                         `json:"isOwnerlessOneToOne,omitempty"`
	WasTransferred      bool                         `json:"wasTransferred,omitempty"`
	Reviewers           ControlChoice                `json:"reviewers"`
	Authors             ControlChoice                `json:"authors"`
	ConfirmedProjects   map[string]ProjectBindingOut `json:"confirmedProjects,omitempty"`
	Reason              string                       `json:"reason,omitempty"`
}

// ProjectBindingOut summarizes a project's owner-confirmed repo binding and local confirmation state.
type ProjectBindingOut struct {
	SpaceID            string        `json:"spaceId"`
	ProjectID          string        `json:"projectId"`
	Status             Applicability `json:"status"`
	CanonicalRepoID    string        `json:"canonicalRepoId,omitempty"`
	Aliases            []string      `json:"aliases,omitempty"`
	OwnerTerm          string        `json:"ownerTerm,omitempty"`
	BindingRevision    string        `json:"bindingRevision,omitempty"`
	LocallyConfirmed   bool          `json:"locallyConfirmed"`
	AutoRoutePermitted bool          `json:"autoRoutePermitted"`
}

// DecisionView is the derived state for a single Decision object.
type DecisionView struct {
	Ref                    VersionRef     `json:"ref"`
	StoredStatus           DecisionStatus `json:"storedStatus,omitempty"`
	DerivedStatus          DecisionStatus `json:"derivedStatus,omitempty"`
	Applicability          Applicability  `json:"applicability"`
	AccessDenied           bool           `json:"accessDenied,omitempty"`
	AuthorExcluded         bool           `json:"authorExcluded,omitempty"`
	Subject                SubjectSpec    `json:"subject"`
	SubjectID              string         `json:"subjectId,omitempty"`
	AcceptedVersion        string         `json:"acceptedVersion,omitempty"`
	ApprovalChangeID       string         `json:"approvalChangeId,omitempty"`
	ReviewerAccount        string         `json:"reviewerAccount,omitempty"`
	WinnerRef              *VersionRef    `json:"winnerRef,omitempty"`
	Reason                 string         `json:"reason,omitempty"`
	CreatedAt              int64          `json:"createdAt,omitempty"`
	Title                  string         `json:"title,omitempty"`
	Summary                string         `json:"summary,omitempty"`
	Body                   string         `json:"body,omitempty"`
	SemanticRevision       string         `json:"semanticRevision,omitempty"`
	QuarantinedDraft       bool           `json:"quarantinedDraft,omitempty"`
	PriorReviewChanges     []string       `json:"priorReviewChanges,omitempty"`
	PostApprovalEditedVers []string       `json:"postApprovalEditedVers,omitempty"`
}

// SubjectView summarizes the derived resolution of a canonical Decision subject.
type SubjectView struct {
	SubjectID     string        `json:"subjectId"`
	Subject       SubjectSpec   `json:"subject"`
	Applicability Applicability `json:"applicability"`
	Heads         []VersionRef  `json:"heads,omitempty"`
	CurrentWinner *VersionRef   `json:"currentWinner,omitempty"`
	Members       []ObjectRef   `json:"members,omitempty"`
	Reason        string        `json:"reason,omitempty"`
}

// LearningView is the derived state for a single Learning object.
type LearningView struct {
	Ref              VersionRef    `json:"ref"`
	Stale            bool          `json:"stale"`
	Applicability    Applicability `json:"applicability"`
	AccessDenied     bool          `json:"accessDenied,omitempty"`
	AuthorExcluded   bool          `json:"authorExcluded,omitempty"`
	Contributors     []string      `json:"contributors,omitempty"`
	Reason           string        `json:"reason,omitempty"`
	CreatedAt        int64         `json:"createdAt,omitempty"`
	Title            string        `json:"title,omitempty"`
	Summary          string        `json:"summary,omitempty"`
	Body             string        `json:"body,omitempty"`
	Kind             string        `json:"kind,omitempty"`
	Key              string        `json:"key,omitempty"`
	ProjectID        string        `json:"projectId,omitempty"`
	Repo             string        `json:"repo,omitempty"`
	Areas            []string      `json:"areas,omitempty"`
	SemanticRevision string        `json:"semanticRevision,omitempty"`
}

// RecallEligible describes the projection checks shared by the prompt cache,
// ranker and renderer. Scope and relevance checks still apply at selection.
func (v DecisionView) RecallEligible() bool {
	return v.Applicability == ApplicabilityCurrent && !v.AccessDenied && !v.AuthorExcluded &&
		(v.AcceptedVersion == "" || v.AcceptedVersion == v.Ref.Version)
}

func (v LearningView) RecallEligible() bool {
	return v.Applicability == ApplicabilityCurrent && !v.AccessDenied && !v.AuthorExcluded && !v.Stale
}

// ApplicabilityResult is the answer to an explicit ApplicabilityQuery.
type ApplicabilityResult struct {
	QueryID           string        `json:"queryId"`
	Ref               VersionRef    `json:"ref"`
	Use               UseMode       `json:"use"`
	AccessDenied      bool          `json:"accessDenied,omitempty"`
	Applicability     Applicability `json:"applicability"`
	SnapshotPermitted bool          `json:"snapshotPermitted,omitempty"`
	StoredStatus      string        `json:"storedStatus,omitempty"`
	AuthorExcluded    bool          `json:"authorExcluded,omitempty"`
	WinnerRef         *VersionRef   `json:"winnerRef,omitempty"`
	Reason            string        `json:"reason,omitempty"`
}

// DigestItem represents one operative item rendered in a cache-stable digest.
type DigestItem struct {
	Ref              VersionRef `json:"ref"`
	Kind             string     `json:"kind"` // "decision" or "learning"
	CreatedAt        int64      `json:"createdAt"`
	Title            string     `json:"title"`
	Summary          string     `json:"summary,omitempty"`
	Body             string     `json:"body,omitempty"`
	VerifiedAuthor   string     `json:"verifiedAuthor"`
	SemanticRevision string     `json:"semanticRevision"`
}

// DigestResult holds the deterministic, cache-stable digest for a conversation or scope.
type DigestResult struct {
	Items                    []DigestItem `json:"items,omitempty"`
	OmittedAcceptedDecisions int          `json:"omittedAcceptedDecisions,omitempty"`
	OmittedLearnings         int          `json:"omittedLearnings,omitempty"`
	UnverifiedCount          int          `json:"unverifiedCount,omitempty"`
	Text                     string       `json:"text"`
	Fingerprint              string       `json:"fingerprint"`
	DisabledByLocalStore     bool         `json:"disabledByLocalStore,omitempty"`
}

// ConversationOutput holds updated per-conversation tracking and any one-time withdrawal notice.
type ConversationOutput struct {
	ConversationID   string       `json:"conversationId"`
	UpdatedShown     []ShownItem  `json:"updatedShown,omitempty"`
	UpdatedSeen      []VersionRef `json:"updatedSeen,omitempty"`
	WithdrawalNotice string       `json:"withdrawalNotice,omitempty"`
	WithdrawnRefs    []VersionRef `json:"withdrawnRefs,omitempty"`
	Digest           DigestResult `json:"digest"`
	UntrackedWarning bool         `json:"untrackedWarning,omitempty"`
}

// RoutingResolution captures verified project routing for TargetScope.RepoQuery.
type RoutingResolution struct {
	Status     string              `json:"status"` // "confirmed", "no_verified_project", "ambiguous", "needs_local_confirmation"
	Match      *ProjectBindingOut  `json:"match,omitempty"`
	Candidates []ProjectBindingOut `json:"candidates,omitempty"` // ONLY readable spaces, never hidden!
}

// DerivedState is the complete, deterministic pure output of Project.
type DerivedState struct {
	DisputedFactKeys []FactKey                      `json:"disputedFactKeys,omitempty"`
	Spaces           map[string]SpaceOwnershipState `json:"spaces,omitempty"`
	Routing          RoutingResolution              `json:"routing"`
	Decisions        map[ObjectRef]DecisionView     `json:"decisions,omitempty"`
	Subjects         map[string]SubjectView         `json:"subjects,omitempty"`
	Learnings        map[ObjectRef]LearningView     `json:"learnings,omitempty"`
	Queries          map[string]ApplicabilityResult `json:"queries,omitempty"`
	DefaultDigest    DigestResult                   `json:"defaultDigest"`
	Conversations    map[string]ConversationOutput  `json:"conversations,omitempty"`
	Pending          []PendingItem                  `json:"pending,omitempty"`
	Warnings         []string                       `json:"warnings,omitempty"`
}
