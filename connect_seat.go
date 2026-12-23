package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var legacyStartedHostRe = regexp.MustCompile(`(Started [^\n]*? on )(\S+)`)

const (
	ownerArchiveSpaceName = "Owner archive"
	transcriptModeFull    = "full"
	transcriptModeMeta    = "metadata-only"

	seatReachEqual            = "equal"
	seatReachWider            = "wider"
	seatReachNarrowedPending  = "narrowed_pending_isolation"
	seatReachUnknown          = "unknown"
	maxTranscriptArchiveBytes = 200 << 20 // 200 MiB
	localCollToolCallCounters = "connect_tool_counters"
)

// ConnectConfig holds per-seat advisory configuration stored in <stateDir>/connect.json.
// Notice: NO cross-project repo binding map is ever stored in Agents or synced config!
type ConnectConfig struct {
	SeatID                 string            `json:"seatId,omitempty"`
	SeatReach              string            `json:"seatReach,omitempty"`              // equal | wider | narrowed_pending_isolation | unknown
	SeatSpaces             []string          `json:"seatSpaces,omitempty"`             // optional advisory allowlist of space IDs for this seat
	OtherSeatsCommonSpaces []string          `json:"otherSeatsCommonSpaces,omitempty"` // spaces readable by all readers of Agents
	TranscriptMode         string            `json:"transcriptMode,omitempty"`         // full (default) | metadata-only
	RepoTranscriptModes    map[string]string `json:"repoTranscriptModes,omitempty"`    // canonicalRepoId -> full | metadata-only
	BriefSpaces            map[string]string `json:"briefSpaces,omitempty"`            // seatId -> brief spaceId
}

func connectConfigPath() string {
	return filepath.Join(stateDir(), "connect.json")
}

func loadConnectConfig() *ConnectConfig {
	cfg := &ConnectConfig{
		SeatReach:           seatReachEqual,
		TranscriptMode:      transcriptModeFull,
		RepoTranscriptModes: map[string]string{},
		BriefSpaces:         map[string]string{},
	}
	b, err := os.ReadFile(connectConfigPath())
	if err != nil {
		if !os.IsNotExist(err) {
			// Unreadable config -> fail safe to metadata-only and unknown reach.
			cfg.SeatReach = seatReachUnknown
			cfg.TranscriptMode = transcriptModeMeta
		}
	} else if uerr := json.Unmarshal(b, cfg); uerr != nil {
		// Corrupt config -> fail safe to metadata-only and unknown reach.
		*cfg = ConnectConfig{
			SeatReach:           seatReachUnknown,
			TranscriptMode:      transcriptModeMeta,
			RepoTranscriptModes: map[string]string{},
			BriefSpaces:         map[string]string{},
		}
	}
	if cfg.RepoTranscriptModes == nil {
		cfg.RepoTranscriptModes = map[string]string{}
	}
	if cfg.BriefSpaces == nil {
		cfg.BriefSpaces = map[string]string{}
	}
	// Environment overrides for deterministic testing and per-invocation control.
	if v := strings.TrimSpace(os.Getenv("ANY_CONNECT_SEAT_ID")); v != "" {
		cfg.SeatID = v
	}
	if v := strings.TrimSpace(os.Getenv("ANY_CONNECT_SEAT_REACH")); v != "" {
		cfg.SeatReach = v
	}
	if v := strings.TrimSpace(os.Getenv("ANY_CONNECT_TRANSCRIPT_MODE")); v != "" {
		cfg.TranscriptMode = v
	}
	if cfg.TranscriptMode == "" {
		cfg.TranscriptMode = transcriptModeFull
	}
	if cfg.SeatReach == "" {
		cfg.SeatReach = seatReachEqual
	}
	return cfg
}

func saveConnectConfig(cfg *ConnectConfig) error {
	if err := os.MkdirAll(stateDir(), 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(connectConfigPath(), b)
}

func currentSeatID() string {
	cfg := loadConnectConfig()
	if cfg.SeatID != "" {
		return cfg.SeatID
	}
	host, _ := os.Hostname()
	return currentTool().Name() + "@" + host
}

// isWiderSeat reports whether this seat must route transcripts and hold private writes
// in Owner archive under the seat audience rule.
// Unknown reach is treated as wider!
func isWiderSeat() bool {
	cfg := loadConnectConfig()
	switch cfg.SeatReach {
	case seatReachEqual:
		return false
	case seatReachWider, seatReachNarrowedPending, seatReachUnknown:
		return true
	default:
		return true
	}
}

// effectiveTranscriptMode returns "full" or "metadata-only" (per-repo overrides global).
func effectiveTranscriptMode(canonicalRepoID string) string {
	cfg := loadConnectConfig()
	if canonicalRepoID != "" {
		if m := cfg.RepoTranscriptModes[canonicalRepoID]; m == transcriptModeMeta || m == transcriptModeFull {
			return m
		}
	}
	if cfg.TranscriptMode == transcriptModeMeta {
		return transcriptModeMeta
	}
	return transcriptModeFull
}

// spaceReadableBySeat checks the advisory seat space list (in Phase 1).
func spaceReadableBySeat(st *State, spaceID string) bool {
	if spaceID == "" {
		return false
	}
	if st != nil && spaceID == st.OwnerArchive {
		return false // no seat token covers Owner archive
	}
	cfg := loadConnectConfig()
	if len(cfg.SeatSpaces) == 0 {
		return true
	}
	return slices.Contains(cfg.SeatSpaces, spaceID)
}

// allPrivateReadersCanSee reports whether every reader of the private Agents space
// may see targetSpaceID. If this seat is wider or targetSpaceID is
// outside OtherSeatsCommonSpaces (when configured), returns false so restricted links
// stay in /v1/local instead of leaking into Agents!
func allPrivateReadersCanSee(st *State, targetSpaceID string) bool {
	if st == nil || targetSpaceID == "" {
		return false
	}
	if targetSpaceID == st.Private {
		return true
	}
	if isWiderSeat() {
		return false
	}
	cfg := loadConnectConfig()
	if len(cfg.OtherSeatsCommonSpaces) > 0 {
		return slices.Contains(cfg.OtherSeatsCommonSpaces, targetSpaceID)
	}
	return true
}

// checkExclusiveOwnerArchive reports whether spaceID is strictly owned by this
// account with no other active members (never a 1-to-1 or shared space).
func checkExclusiveOwnerArchive(c *Client, spaceID string) (exclusive, loading bool) {
	info, ierr := c.GetSpace(spaceID)
	if ierr != nil {
		return false, true
	}
	if info.OwnRole == "" || info.OwnRole == "none" {
		return false, true
	}
	if info.OwnRole != "owner" {
		return false, false
	}
	members, merr := c.Members(spaceID)
	if merr != nil {
		return false, true
	}
	if _, isOneToOne := resolveSpaceOwner(info, members); isOneToOne {
		return false, false
	}
	active := 0
	for _, m := range members {
		if m.Status == "" || m.Status == "active" {
			active++
		}
	}
	if active > 1 {
		return false, false
	}
	return true, false
}

// ensureOwnerArchive resolves or creates the owner-only "Owner archive" space.
func ensureOwnerArchive(c *Client, st *State) (*Space, error) {
	if st.OwnerArchive != "" {
		if sp := st.ownerArchive(); sp != nil && !sp.Created {
			exclusive, loading := checkExclusiveOwnerArchive(c, st.OwnerArchive)
			if loading {
				return nil, fmt.Errorf("space %q (%s) is still syncing to this device — wait and run again", ownerArchiveSpaceName, st.OwnerArchive)
			}
			if !exclusive {
				// Never upload private transcripts into a space with other members.
				st.OwnerArchive = ""
			}
		}
	}
	if sp := st.ownerArchive(); sp != nil && sp.ready() && sp.SetupVersion == setupVersion {
		return sp, nil
	}
	if st.OwnerArchive == "" {
		spaces, err := c.ListSpaces()
		if err != nil {
			return nil, err
		}
		loading := false
		for _, s := range spaces {
			if s.Name != ownerArchiveSpaceName {
				continue
			}
			exclusive, sLoading := checkExclusiveOwnerArchive(c, s.Id)
			if exclusive {
				st.OwnerArchive = s.Id
				st.addSpace(s.Id, ownerArchiveSpaceName, kindOwnerArchive)
				break
			}
			if sLoading {
				loading = true
			}
		}
		if st.OwnerArchive == "" && loading {
			return nil, fmt.Errorf("space %q is not loaded on this device yet — wait for sync and run again", ownerArchiveSpaceName)
		}
		if st.OwnerArchive == "" {
			id, err := c.CreateSpace(ownerArchiveSpaceName, "Owner-only archive for wider-seat transcripts, held Pending writes, Policies, and receipts (any-connect)")
			if err != nil {
				return nil, err
			}
			st.OwnerArchive = id
			sp := st.addSpace(id, ownerArchiveSpaceName, kindOwnerArchive)
			sp.Created = true
		}
		if err := st.save(); err != nil {
			return nil, err
		}
	}
	sp := st.ownerArchive()
	if err := ensureSpaceSetup(c, sp); err != nil {
		return nil, err
	}
	return sp, nil
}

// visibleArchive is an Owner archive on this device, or the reason why its
// sessions cannot be read yet.
type visibleArchive struct {
	*Space
	err error
}

// visibleOwnerArchives returns the Owner archives this device can see, the
// remembered one first. It only reads. On a new device the real archive can
// still be syncing, and creating or remembering another one here would hide
// it from later attempts.
func visibleOwnerArchives(c *Client, st *State) ([]visibleArchive, error) {
	spaces, err := c.ListSpaces()
	if err != nil {
		return nil, err
	}
	var out []visibleArchive
	for _, s := range spaces {
		if bound := st.ownerArchive(); bound != nil && bound.Id == s.Id && bound.has("session") {
			out = slices.Insert(out, 0, visibleArchive{Space: bound})
			continue
		}
		if s.Name != ownerArchiveSpaceName {
			continue
		}
		sp := &Space{Id: s.Id, Name: s.Name, Kind: kindOwnerArchive} // not part of the saved state
		waiting := fmt.Errorf("%s (%s) is still syncing to this device — wait and run again", s.Name, s.Id)
		exclusive, sLoading := checkExclusiveOwnerArchive(c, s.Id)
		if sLoading {
			out = append(out, visibleArchive{sp, waiting})
			continue
		}
		if !exclusive {
			continue // shared or another account's
		}
		bundles, synced, err := c.ListBundles(s.Id)
		for _, b := range bundles {
			if b.Id == bundleIds["session"] && b.RootId != "" {
				err = populateBundleCache(c, sp, "session", b.RootId)
			}
		}
		if err == nil && !sp.has("session") {
			if synced {
				continue // no session was ever archived here
			}
			err = waiting
		}
		out = append(out, visibleArchive{sp, err})
	}
	return out, nil
}

// archiveSessionTranscript checkpoints and routes a session transcript to Owner archive
// per 01-core-design.md D3 and docs/v2/session-sync.md (522e1e2):
//   - transcript == "metadata-only" (global or per-repo): records an explicit gap
//     without copying excluded bytes and returns "skipped:metadata-only"
//   - ALL full-capture seats (equal, wider, narrowed_pending_isolation, unknown):
//     store bounded gzipped segments + manifest EXCLUSIVELY in owner-only "Owner archive",
//     leaving `transcript` UNSET on the Agents session page!
//   - No 200 MiB whole-session cutoff (split into bounded segments).
func archiveSessionTranscript(c *Client, st *State, sessionID, transcriptPath, canonicalRepoID string) (destination string, err error) {
	err = withSessionJournalLock(sessionID, func() error {
		j, cerr := captureTranscriptCheckpointUnlocked(sessionID, transcriptPath, canonicalRepoID, false)
		if cerr != nil {
			return cerr
		}
		var serr error
		destination, serr = syncSessionJournalToOwnerArchive(c, st, j)
		return serr
	})
	return destination, err
}

// holdPrivateWrite stores a wider-seat deliberate private write (e.g., record kind=session
// or private record) in Owner archive (Pending), clearly labeled as advisory in Phase 1 open mode.
// Fail closed if /v1/local is disabled or unavailable.
func holdPrivateWrite(c *Client, st *State, kind, title, body, sessionID string) (objectID, receipt string, err error) {
	return holdPrivateWriteWithSummary(c, st, kind, title, "", body, sessionID)
}

func holdPrivateWriteWithSummary(c *Client, st *State, kind, title, summary, body, sessionID string) (objectID, receipt string, err error) {
	// Verify /v1/local is enabled and reachable (fail closed on any local-store error).
	if err := c.LocalEnsureCollection("account", "", localCollSpaceMeta, nil); err != nil {
		if isLocalDisabled(err) {
			return "", "", fmt.Errorf("refusing held write: local store disabled (409 local.disabled)")
		}
		return "", "", fmt.Errorf("refusing held write: local store unavailable: %w", err)
	}
	oa, err := ensureOwnerArchive(c, st)
	if err != nil {
		return "", "", fmt.Errorf("owner archive: %w", err)
	}
	if title == "" {
		title = fmt.Sprintf("Pending %s (%s)", kind, shortId(sessionID))
	}
	content := strings.TrimSpace(body)
	if s := strings.TrimSpace(summary); s != "" {
		if content != "" {
			content = fmt.Sprintf("**Summary:** %s\n\n%s", s, content)
		} else {
			content = fmt.Sprintf("**Summary:** %s", s)
		}
	}
	holdBody := fmt.Sprintf("<!-- pending: kind=%s seat=%s session=%s mode=phase1-open-advisory -->\n\n%s\n",
		kind, currentSeatID(), sessionID, content)
	cols := []string{oa.owner("doc")}
	groups := map[string]map[string]any{
		oa.owner("doc"): props(oa, "doc", map[string]any{
			"kind":   []string{"note"},
			"author": []string{st.me()},
			"date":   dateVal(time.Now()),
		}),
	}
	if oa.has("origin") {
		cols = append(cols, oa.owner("origin"))
		groups[oa.owner("origin")] = props(oa, "origin", map[string]any{
			"actor":   []string{"agent"},
			"harness": currentTool().Name(),
			"seat":    currentSeatID(),
		})
	}
	oid, err := newObject(c, oa, pageType, cols, "[Pending] "+title, groups, holdBody)
	if err != nil {
		return "", "", err
	}
	return oid, fmt.Sprintf("held in %s (Pending — advisory in Phase 1 open mode; review with `any-connect review`)", ownerArchiveSpaceName), nil
}

// shareSessionDetached creates a detached agents-doc/v1 document in target space `to`
// with no sharedTo or sharedFrom links.
// Never copies cwd, host, terminal, collabs, or Origin.sessionKey.
func shareSessionDetached(c *Client, st *State, row map[string]any, to *Space, withTranscript bool) (string, error) {
	sp := st.private()
	t := sp.owner("session")
	srcId, _ := row["id"].(string)
	body, err := c.MarkdownGet(sp.Id, srcId)
	if err != nil {
		return "", err
	}
	if cwd := strOf(row, t, sp.prop("session", "cwd")); cwd != "" {
		body = strings.ReplaceAll(body, cwd, "<local-path>")
	}
	if host := strOf(row, t, sp.prop("session", "host")); host != "" {
		body = strings.ReplaceAll(body, host, "<host>")
	}
	body = legacyStartedHostRe.ReplaceAllString(body, "${1}<host>")
	summary := strOf(row, t, sp.prop("session", "summary"))
	if summary != "" {
		body = fmt.Sprintf("**Summary:** %s\n\n%s", summary, body)
	}
	docCols := []string{to.owner("doc")}
	docGroups := map[string]map[string]any{
		to.owner("doc"): props(to, "doc", map[string]any{
			"kind":   []string{"note"},
			"author": []string{st.me()},
			"date":   dateVal(time.Now()),
		}),
	}
	if to.has("origin") {
		docCols = append(docCols, to.owner("origin"))
		// Attribute the export to the human action; leave sessionKey and unrelated Origin fields empty.
		docGroups[to.owner("origin")] = props(to, "origin", map[string]any{
			"actor": []string{"human"},
		})
	}
	id, err := newObject(c, to, pageType, docCols, nameOf(row), docGroups, body)
	if err != nil {
		return "", err
	}
	if withTranscript {
		if err := checkReviewEnv(); err != nil {
			return "", err
		}
		sid := strOf(row, t, sp.prop("session", "sessionId"))
		if tx, derr := downloadSessionTranscript(c, st, sid, false); derr == nil && tx != nil && len(tx.Data) > 0 {
			var buf bytes.Buffer
			gz := gzip.NewWriter(&buf)
			if _, err := gz.Write(tx.Data); err == nil && gz.Close() == nil {
				_, _ = c.AttachFile(to.Id, id, "excerpt-transcript-"+shortId(sid)+".jsonl.gz", buf.Bytes())
			}
		}
	}
	// CRITICAL D3 RULE: Do NOT write sharedTo on the private session or sharedFrom on the detached copy!
	return id, nil
}

// --- S4 Turn-End Usage Counters (model, tokensIn, tokensOut, toolCalls) ---

type transcriptUsage struct {
	Model     string
	TokensIn  int64
	TokensOut int64
}

// parseTranscriptUsage extracts model name and token counts from a local JSONL transcript
// (supporting Claude Code, Codex, and Antigravity JSONL shapes) without uploading any text.
func parseTranscriptUsage(path string) transcriptUsage {
	if path == "" {
		return transcriptUsage{}
	}
	f, err := os.Open(path)
	if err != nil {
		return transcriptUsage{}
	}
	defer f.Close()

	var u transcriptUsage
	seenMsgIDs := map[string]bool{}
	var codexTotalIn, codexTotalOut int64
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var obj map[string]any
		if json.Unmarshal(line, &obj) != nil {
			continue
		}
		extractUsageFromMap(obj, &u, false)
		if msg, ok := obj["message"].(map[string]any); ok {
			dup := false
			if mid, ok := msg["id"].(string); ok && mid != "" {
				if seenMsgIDs[mid] {
					dup = true
				} else {
					seenMsgIDs[mid] = true
				}
			}
			extractUsageFromMap(msg, &u, dup)
		}
		if payload, ok := obj["payload"].(map[string]any); ok {
			extractUsageFromMap(payload, &u, false)
			// Codex rollout cumulative token_count shape: payload.info.total_token_usage
			if info, ok := payload["info"].(map[string]any); ok {
				if tot, ok := info["total_token_usage"].(map[string]any); ok {
					if n, ok := tot["input_tokens"].(float64); ok && int64(n) > codexTotalIn {
						codexTotalIn = int64(n)
					}
					if n, ok := tot["output_tokens"].(float64); ok && int64(n) > codexTotalOut {
						codexTotalOut = int64(n)
					}
				}
			}
		}
	}
	if codexTotalIn > u.TokensIn {
		u.TokensIn = codexTotalIn
	}
	if codexTotalOut > u.TokensOut {
		u.TokensOut = codexTotalOut
	}
	return u
}

func extractUsageFromMap(m map[string]any, u *transcriptUsage, skipTokens bool) {
	if model, ok := m["model"].(string); ok && model != "" {
		u.Model = model
	}
	if skipTokens {
		return
	}
	if usage, ok := m["usage"].(map[string]any); ok {
		for _, k := range []string{"input_tokens", "prompt_tokens", "tokensIn", "inputTokens"} {
			if n, ok := usage[k].(float64); ok && n > 0 {
				u.TokensIn += int64(n)
			}
		}
		for _, k := range []string{"output_tokens", "completion_tokens", "tokensOut", "outputTokens"} {
			if n, ok := usage[k].(float64); ok && n > 0 {
				u.TokensOut += int64(n)
			}
		}
	}
}

func bumpLocalToolCallCount(sessionID string) int {
	if sessionID == "" {
		return 0
	}
	p := sessionFile(sessionID, ".toolcalls")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	count := 0
	if b, err := os.ReadFile(p); err == nil {
		_, _ = fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &count)
	}
	count++
	_ = writePrivateFile(p, []byte(fmt.Sprintf("%d\n", count)))
	return count
}

func readLocalToolCallCount(sessionID string) int {
	if sessionID == "" {
		return 0
	}
	p := sessionFile(sessionID, ".toolcalls")
	count := 0
	if b, err := os.ReadFile(p); err == nil {
		_, _ = fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &count)
	}
	return count
}

// updateSessionTurnMetadata updates ONLY S4 metadata counters (model, tokensIn, tokensOut, toolCalls)
// on the root Session page at turn end. Never writes transcript text, cwd, or host.
func updateSessionTurnMetadata(c *Client, st *State, sessionID, payloadModel, transcriptPath string) error {
	if sessionID == "" || st == nil || st.private() == nil {
		return nil
	}
	sp := st.private()
	row := sessionById(c, sp, sessionID)
	if row == nil {
		return nil
	}
	objectID, _ := row["id"].(string)
	usage := parseTranscriptUsage(transcriptPath)
	model := payloadModel
	if model == "" {
		model = usage.Model
	}
	toolCalls := readLocalToolCallCount(sessionID)

	patch := map[string]any{}
	if model != "" && sp.prop("session", "model") != "" {
		patch["model"] = model
	}
	if usage.TokensIn > 0 && sp.prop("session", "tokensIn") != "" {
		patch["tokensIn"] = usage.TokensIn
	}
	if usage.TokensOut > 0 && sp.prop("session", "tokensOut") != "" {
		patch["tokensOut"] = usage.TokensOut
	}
	if toolCalls > 0 && sp.prop("session", "toolCalls") != "" {
		patch["toolCalls"] = toolCalls
	}
	if len(patch) == 0 {
		return nil
	}
	return c.SetProperties(sp.Id, objectID, sp.owner("session"), props(sp, "session", patch))
}
