package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	syncHashWindowBytes int64 = 4096
	syncNewlineLookback int64 = 64 * 1024
	syncInlineMaxBytes  int64 = 256 * 1024
	syncInlineTimeout         = 1500 * time.Millisecond
	syncMaxBackoff            = 15 * time.Minute
	syncBaseBackoff           = 10 * time.Second
	manifestFilePrefix        = "manifest-r"
	segmentFilePrefix         = "seg-r"
	sessionSyncDirName        = "session-sync"
)

// syncSegmentMaxBytes bounds each raw transcript segment before gzipping.
// Overridable in unit tests to verify multi-segment splitting without huge files.
// There is intentionally NO 200 MiB whole-session cutoff (docs/v2/session-sync.md).
var syncSegmentMaxBytes int64 = 4 << 20 // 4 MiB

// ErrSessionSyncGaps is returned by downloadSessionTranscript when a revision contains
// explicit gaps (e.g. metadata-only ranges) or missing segments and allowPartial is false.
var ErrSessionSyncGaps = errors.New("session transcript contains gaps or missing segments")

type syncSegment struct {
	Index        int    `json:"index"`
	Revision     int    `json:"revision"`
	StartByte    int64  `json:"startByte"`
	EndByte      int64  `json:"endByte"`
	Permitted    bool   `json:"permitted"`
	Mode         string `json:"mode"` // "full" | "metadata-only"
	RepoID       string `json:"repoId,omitempty"`
	Reason       string `json:"reason,omitempty"` // populated for gaps
	RawSHA256    string `json:"rawSha256,omitempty"`
	LocalGzFile  string `json:"localGzFile,omitempty"`
	RemoteFileID string `json:"remoteFileId,omitempty"`
}

type pinnedRevision struct {
	Revision       int           `json:"revision"`
	SavedOffset    int64         `json:"savedOffset"`
	Reason         string        `json:"reason"`
	PinnedAt       string        `json:"pinnedAt"`
	Segments       []syncSegment `json:"segments"`
	ManifestFileID string        `json:"manifestFileId,omitempty"`
}

type sessionSyncJournal struct {
	SessionID       string           `json:"sessionId"`
	Harness         string           `json:"harness,omitempty"`
	SeatID          string           `json:"seatId,omitempty"`
	TranscriptPath  string           `json:"transcriptPath,omitempty"`
	LastRepoID      string           `json:"lastRepoId,omitempty"`
	Revision        int              `json:"revision"`
	SavedOffset     int64            `json:"savedOffset"`
	PrefixSHA256    string           `json:"prefixSha256,omitempty"`
	BoundarySHA256  string           `json:"boundarySha256,omitempty"`
	Segments        []syncSegment    `json:"segments,omitempty"`
	PinnedRevisions []pinnedRevision `json:"pinnedRevisions,omitempty"`
	ManifestFileID  string           `json:"manifestFileId,omitempty"`
	ManifestSynced  bool             `json:"manifestSynced,omitempty"`
	Ended           bool             `json:"ended,omitempty"`
	LastError       string           `json:"lastError,omitempty"`
	Attempts        int              `json:"attempts,omitempty"`
	NextRetryAt     int64            `json:"nextRetryAt,omitempty"`
	UpdatedAt       int64            `json:"updatedAt,omitempty"`
}

type sessionSyncManifest struct {
	Version       int           `json:"version"`
	SessionID     string        `json:"sessionId"`
	Harness       string        `json:"harness,omitempty"`
	SeatID        string        `json:"seatId,omitempty"`
	Revision      int           `json:"revision"`
	ExpectedBytes int64         `json:"expectedBytes"`
	Ended         bool          `json:"ended"`
	UpdatedAt     string        `json:"updatedAt"`
	Segments      []syncSegment `json:"segments"`
}

type transcriptGap struct {
	StartByte int64
	EndByte   int64
	Reason    string
}

type downloadedTranscript struct {
	Data        []byte
	Gaps        []transcriptGap
	SourceSpace string
	Revision    int
}

func sessionSyncRoot() string {
	return filepath.Join(stateDir(), sessionSyncDirName)
}

func sessionSyncDir(sessionID string) string {
	h := sha256.Sum256([]byte(sessionID))
	slug := slugify(sessionID)
	if len(slug) > 40 {
		slug = slug[:40]
	}
	return filepath.Join(sessionSyncRoot(), slug+"-"+hex.EncodeToString(h[:4]))
}

func sessionSyncJournalPath(sessionID string) string {
	return filepath.Join(sessionSyncDir(sessionID), "journal.json")
}

func loadSessionSyncJournal(sessionID string) *sessionSyncJournal {
	if sessionID == "" {
		return nil
	}
	b, err := os.ReadFile(sessionSyncJournalPath(sessionID))
	if err != nil {
		return nil
	}
	var j sessionSyncJournal
	if err := json.Unmarshal(b, &j); err != nil {
		return nil
	}
	if j.SessionID == "" {
		j.SessionID = sessionID
	}
	if j.Revision < 1 {
		j.Revision = 1
	}
	return &j
}

func saveSessionSyncJournal(j *sessionSyncJournal) error {
	if j == nil || j.SessionID == "" {
		return fmt.Errorf("missing session id for sync journal")
	}
	j.UpdatedAt = time.Now().Unix()
	dir := sessionSyncDir(j.SessionID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	return writePrivateFile(filepath.Join(dir, "journal.json"), append(b, '\n'))
}

func sha256FileRange(f *os.File, start, length int64) (string, error) {
	if length <= 0 {
		return "", nil
	}
	sr := io.NewSectionReader(f, start, length)
	h := sha256.New()
	if _, err := io.Copy(h, sr); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func currentWindowHashes(f *os.File, offset int64) (prefixHex, boundaryHex string, err error) {
	if offset <= 0 {
		return "", "", nil
	}
	pLen := min(offset, syncHashWindowBytes)
	prefixHex, err = sha256FileRange(f, 0, pLen)
	if err != nil {
		return "", "", err
	}
	bStart := offset - pLen
	boundaryHex, err = sha256FileRange(f, bStart, pLen)
	if err != nil {
		return "", "", err
	}
	return prefixHex, boundaryHex, nil
}

func (j *sessionSyncJournal) pendingUploadBytes() int64 {
	var total int64
	for _, seg := range j.Segments {
		if seg.Permitted && seg.RemoteFileID == "" {
			total += seg.EndByte - seg.StartByte
		}
	}
	return total
}

var (
	sessionJournalMuMap   sync.Mutex
	sessionJournalMutexes = map[string]*sync.Mutex{}
)

func sessionJournalMutex(sessionID string) *sync.Mutex {
	sessionJournalMuMap.Lock()
	defer sessionJournalMuMap.Unlock()
	m := sessionJournalMutexes[sessionID]
	if m == nil {
		m = &sync.Mutex{}
		sessionJournalMutexes[sessionID] = m
	}
	return m
}

// withSessionJournalLock serializes overlapping hook invocations targeting the
// same session transcript journal both within a process and across processes.
func withSessionJournalLock(sessionID string, fn func() error) error {
	if sessionID == "" {
		return fn()
	}
	mu := sessionJournalMutex(sessionID)
	mu.Lock()
	defer mu.Unlock()

	dir := sessionSyncDir(sessionID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	lf, err := os.OpenFile(filepath.Join(dir, "journal.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN) }()
	return fn()
}

func (j *sessionSyncJournal) hasPermittedSegments() bool {
	for _, seg := range j.Segments {
		if seg.Permitted {
			return true
		}
	}
	for _, pr := range j.PinnedRevisions {
		for _, seg := range pr.Segments {
			if seg.Permitted {
				return true
			}
		}
	}
	return false
}

func (j *sessionSyncJournal) needsRemoteSync() bool {
	for _, pr := range j.PinnedRevisions {
		hasPerm := false
		for _, seg := range pr.Segments {
			if seg.Permitted {
				hasPerm = true
				if seg.RemoteFileID == "" {
					return true
				}
			}
		}
		if hasPerm && pr.ManifestFileID == "" {
			return true
		}
	}
	curPerm := false
	for _, seg := range j.Segments {
		if seg.Permitted {
			curPerm = true
			if seg.RemoteFileID == "" {
				return true
			}
		}
	}
	return curPerm && !j.ManifestSynced
}

func syncRetryBackoff(sessionID string, attempts int) time.Duration {
	if attempts < 1 {
		attempts = 1
	}
	d := syncBaseBackoff
	for i := 1; i < attempts && d < syncMaxBackoff; i++ {
		d *= 2
	}
	if d > syncMaxBackoff {
		d = syncMaxBackoff
	}
	// Hash-jittered +/- 20% so retries never herd together.
	h := fnv.New64a()
	_, _ = h.Write([]byte(fmt.Sprintf("%s:%d", sessionID, attempts)))
	jitter := int64(h.Sum64()%41) - 20 // [-20, +20]%
	return d + (d*time.Duration(jitter))/100
}

// captureTranscriptCheckpoint performs a pure local disk checkpoint of transcriptPath
// into <stateDir>/session-sync/<session>/. It performs NO network I/O.
//
// Guarantees:
//   - Detects truncation/rotation/compaction via file size and prefix/boundary SHA-256;
//     pins the prior revision and starts Revision+1 instead of concatenating divergent bytes.
//   - Evaluates effectiveTranscriptMode(canonicalRepoID) at capture time for [SavedOffset:Size]:
//     metadata-only ranges record an explicit gap WITHOUT reading/copying those bytes to spool.
//   - Splits permitted bytes into bounded segments (syncSegmentMaxBytes), never hitting a
//     whole-session 200 MiB cutoff.
func captureTranscriptCheckpoint(sessionID, transcriptPath, canonicalRepoID string, ended bool) (*sessionSyncJournal, error) {
	var j *sessionSyncJournal
	err := withSessionJournalLock(sessionID, func() error {
		var cerr error
		j, cerr = captureTranscriptCheckpointUnlocked(sessionID, transcriptPath, canonicalRepoID, ended)
		return cerr
	})
	return j, err
}

func captureTranscriptCheckpointUnlocked(sessionID, transcriptPath, canonicalRepoID string, ended bool) (*sessionSyncJournal, error) {
	if sessionID == "" {
		return nil, fmt.Errorf("missing session id")
	}
	j := loadSessionSyncJournal(sessionID)
	if j == nil {
		j = &sessionSyncJournal{
			SessionID: sessionID,
			Harness:   currentTool().Name(),
			SeatID:    currentSeatID(),
			Revision:  1,
		}
	}
	if transcriptPath != "" {
		j.TranscriptPath = transcriptPath
	}
	if canonicalRepoID != "" {
		j.LastRepoID = canonicalRepoID
	}
	if ended {
		if !j.Ended {
			j.Ended = true
			j.ManifestSynced = false
		}
	}
	if j.Harness == "" {
		j.Harness = currentTool().Name()
	}
	if j.SeatID == "" {
		j.SeatID = currentSeatID()
	}
	if j.TranscriptPath == "" {
		if err := saveSessionSyncJournal(j); err != nil {
			return nil, err
		}
		return j, nil
	}

	fi, err := os.Stat(j.TranscriptPath)
	if err != nil {
		// Keep journal intact for later retry (never wipe TranscriptPath/RepoID).
		_ = saveSessionSyncJournal(j)
		return j, err
	}
	f, err := os.Open(j.TranscriptPath)
	if err != nil {
		_ = saveSessionSyncJournal(j)
		return j, err
	}
	defer f.Close()

	// Detect truncation, rotation, or in-place prefix/boundary rewrite.
	if j.SavedOffset > 0 {
		reason := ""
		if fi.Size() < j.SavedOffset {
			reason = "truncated_or_rotated"
		} else {
			pref, bound, herr := currentWindowHashes(f, j.SavedOffset)
			if herr != nil {
				return j, herr
			}
			if (j.PrefixSHA256 != "" && pref != j.PrefixSHA256) || (j.BoundarySHA256 != "" && bound != j.BoundarySHA256) {
				reason = "source_rewritten_or_compacted"
			}
		}
		if reason != "" {
			if len(j.Segments) > 0 {
				j.PinnedRevisions = append(j.PinnedRevisions, pinnedRevision{
					Revision:       j.Revision,
					SavedOffset:    j.SavedOffset,
					Reason:         reason,
					PinnedAt:       time.Now().UTC().Format(time.RFC3339),
					Segments:       j.Segments,
					ManifestFileID: j.ManifestFileID,
				})
			}
			j.Revision++
			j.SavedOffset = 0
			j.PrefixSHA256 = ""
			j.BoundarySHA256 = ""
			j.Segments = nil
			j.ManifestFileID = ""
			j.ManifestSynced = false
		}
	}

	if fi.Size() == j.SavedOffset {
		if err := saveSessionSyncJournal(j); err != nil {
			return nil, err
		}
		return j, nil
	}

	repoForMode := canonicalRepoID
	if repoForMode == "" {
		repoForMode = j.LastRepoID
	}
	mode := effectiveTranscriptMode(repoForMode)
	dir := sessionSyncDir(j.SessionID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}

	if mode == transcriptModeMeta {
		// Record explicit gap WITHOUT reading or spooling excluded bytes.
		seg := syncSegment{
			Index:     len(j.Segments),
			Revision:  j.Revision,
			StartByte: j.SavedOffset,
			EndByte:   fi.Size(),
			Permitted: false,
			Mode:      transcriptModeMeta,
			RepoID:    repoForMode,
			Reason:    transcriptModeMeta,
		}
		j.Segments = append(j.Segments, seg)
		j.SavedOffset = fi.Size()
		pref, bound, herr := currentWindowHashes(f, j.SavedOffset)
		if herr == nil {
			j.PrefixSHA256 = pref
			j.BoundarySHA256 = bound
		}
		j.ManifestSynced = false
		if err := saveSessionSyncJournal(j); err != nil {
			return nil, err
		}
		return j, nil
	}

	// Capture permitted [SavedOffset:Size] in bounded chunks.
	maxChunk := syncSegmentMaxBytes
	if maxChunk <= 0 {
		maxChunk = 4 << 20
	}
	for j.SavedOffset < fi.Size() {
		remaining := fi.Size() - j.SavedOffset
		chunkLen := min(remaining, maxChunk)
		buf := make([]byte, chunkLen)
		n, rerr := f.ReadAt(buf, j.SavedOffset)
		if n == 0 && rerr != nil {
			if rerr == io.EOF {
				break
			}
			return j, rerr
		}
		buf = buf[:n]
		// Prefer splitting cleanly on '\n' inside the last 64 KiB when more bytes follow.
		if int64(n) == maxChunk && remaining > maxChunk {
			lookback := min(int64(len(buf)), syncNewlineLookback)
			tail := buf[int64(len(buf))-lookback:]
			if idx := bytes.LastIndexByte(tail, '\n'); idx >= 0 {
				cut := len(buf) - int(lookback) + idx + 1
				if cut > 0 {
					buf = buf[:cut]
				}
			}
		}
		sum := sha256.Sum256(buf)
		shaHex := hex.EncodeToString(sum[:])
		segIdx := len(j.Segments)
		segName := fmt.Sprintf("%s%d-%04d-%s.jsonl.gz", segmentFilePrefix, j.Revision, segIdx, shaHex[:12])
		var gzBuf bytes.Buffer
		gz := gzip.NewWriter(&gzBuf)
		if _, err := gz.Write(buf); err != nil {
			return j, err
		}
		if err := gz.Close(); err != nil {
			return j, err
		}
		if err := writePrivateFile(filepath.Join(dir, segName), gzBuf.Bytes()); err != nil {
			return j, err
		}
		start := j.SavedOffset
		end := start + int64(len(buf))
		j.Segments = append(j.Segments, syncSegment{
			Index:       segIdx,
			Revision:    j.Revision,
			StartByte:   start,
			EndByte:     end,
			Permitted:   true,
			Mode:        transcriptModeFull,
			RepoID:      repoForMode,
			RawSHA256:   shaHex,
			LocalGzFile: segName,
		})
		j.SavedOffset = end
		pref, bound, herr := currentWindowHashes(f, j.SavedOffset)
		if herr == nil {
			j.PrefixSHA256 = pref
			j.BoundarySHA256 = bound
		}
		j.ManifestSynced = false
		if err := saveSessionSyncJournal(j); err != nil {
			return j, err
		}
		if rerr != nil && rerr != io.EOF {
			return j, rerr
		}
	}
	return j, nil
}

// syncSessionJournalToOwnerArchive uploads any pending permitted segments and the
// revision manifest to Owner archive ONLY (never to Agents!).
// Reconciles existing attachments by filename before uploading so retries after a
// lost ack or transient 503 never create duplicate segment files.
func syncSessionJournalToOwnerArchive(c *Client, st *State, j *sessionSyncJournal) (string, error) {
	if j == nil {
		return "skipped:empty", nil
	}
	if !j.hasPermittedSegments() {
		j.ManifestSynced = true
		j.LastError = ""
		j.NextRetryAt = 0
		_ = saveSessionSyncJournal(j)
		return "skipped:metadata-only", nil
	}
	oa, err := ensureOwnerArchive(c, st)
	if err != nil {
		recordSyncFailure(j, err)
		return "", fmt.Errorf("owner archive: %w", err)
	}
	oaObjID, err := ensureOwnerArchiveSessionObject(c, st, oa, j)
	if err != nil {
		recordSyncFailure(j, err)
		return "", err
	}

	existingByName := map[string]string{}
	if files, ferr := c.fileList(oa.Id, oaObjID); ferr == nil {
		for _, f := range files {
			if f.Name != "" && f.FileId != "" {
				existingByName[f.Name] = f.FileId
			}
		}
	}

	dir := sessionSyncDir(j.SessionID)
	uploadSegments := func(segs []syncSegment) error {
		for i := range segs {
			seg := &segs[i]
			if !seg.Permitted || seg.RemoteFileID != "" {
				continue
			}
			if existingID, ok := existingByName[seg.LocalGzFile]; ok {
				seg.RemoteFileID = existingID
				_ = saveSessionSyncJournal(j)
				continue
			}
			data, rerr := os.ReadFile(filepath.Join(dir, seg.LocalGzFile))
			if rerr != nil {
				recordSyncFailure(j, rerr)
				return fmt.Errorf("read spooled segment %s: %w", seg.LocalGzFile, rerr)
			}
			fid, uerr := c.AttachFile(oa.Id, oaObjID, seg.LocalGzFile, data)
			if uerr != nil {
				recordSyncFailure(j, uerr)
				return uerr
			}
			seg.RemoteFileID = fid
			existingByName[seg.LocalGzFile] = fid
			j.ManifestSynced = false
			_ = saveSessionSyncJournal(j)
		}
		return nil
	}

	// Upload pinned revisions created by truncation/compaction BEFORE the active revision
	// so earlier transcript history is never stranded locally.
	latestPinnedManifest := ""
	for pi := range j.PinnedRevisions {
		pr := &j.PinnedRevisions[pi]
		hasPerm := false
		for _, seg := range pr.Segments {
			if seg.Permitted {
				hasPerm = true
				break
			}
		}
		if !hasPerm {
			continue
		}
		if err := uploadSegments(pr.Segments); err != nil {
			return "", err
		}
		if pr.ManifestFileID == "" {
			prManifestName := fmt.Sprintf("%s%d.json", manifestFilePrefix, pr.Revision)
			prManifest := sessionSyncManifest{
				Version:       1,
				SessionID:     j.SessionID,
				Harness:       j.Harness,
				SeatID:        j.SeatID,
				Revision:      pr.Revision,
				ExpectedBytes: pr.SavedOffset,
				Ended:         false,
				UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
				Segments:      pr.Segments,
			}
			prBytes, merr := json.MarshalIndent(prManifest, "", "  ")
			if merr != nil {
				recordSyncFailure(j, merr)
				return "", merr
			}
			prMFID, uerr := c.AttachFile(oa.Id, oaObjID, prManifestName, prBytes)
			if uerr != nil {
				recordSyncFailure(j, uerr)
				return "", uerr
			}
			pr.ManifestFileID = prMFID
			_ = saveSessionSyncJournal(j)
		}
		latestPinnedManifest = pr.ManifestFileID
	}

	curHasPerm := false
	for _, seg := range j.Segments {
		if seg.Permitted {
			curHasPerm = true
			break
		}
	}
	if !curHasPerm {
		if latestPinnedManifest != "" {
			if err := c.SetProperties(oa.Id, oaObjID, oa.owner("session"), props(oa, "session", map[string]any{
				"transcript": fileLink(oa.Id, latestPinnedManifest),
			})); err != nil {
				recordSyncFailure(j, err)
				return "", err
			}
			j.ManifestFileID = latestPinnedManifest
		}
		j.ManifestSynced = true
		j.LastError = ""
		j.Attempts = 0
		j.NextRetryAt = 0
		_ = saveSessionSyncJournal(j)
		return ownerArchiveSpaceName, nil
	}

	if err := uploadSegments(j.Segments); err != nil {
		return "", err
	}

	manifestName := fmt.Sprintf("%s%d.json", manifestFilePrefix, j.Revision)
	manifest := sessionSyncManifest{
		Version:       1,
		SessionID:     j.SessionID,
		Harness:       j.Harness,
		SeatID:        j.SeatID,
		Revision:      j.Revision,
		ExpectedBytes: j.SavedOffset,
		Ended:         j.Ended,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
		Segments:      j.Segments,
	}
	manifestBytes, merr := json.MarshalIndent(manifest, "", "  ")
	if merr != nil {
		recordSyncFailure(j, merr)
		return "", merr
	}
	mfid, uerr := c.AttachFile(oa.Id, oaObjID, manifestName, manifestBytes)
	if uerr != nil {
		recordSyncFailure(j, uerr)
		return "", uerr
	}
	j.ManifestFileID = mfid
	if err := c.SetProperties(oa.Id, oaObjID, oa.owner("session"), props(oa, "session", map[string]any{
		"transcript": fileLink(oa.Id, mfid),
	})); err != nil {
		recordSyncFailure(j, err)
		return "", err
	}
	j.ManifestSynced = true
	j.LastError = ""
	j.Attempts = 0
	j.NextRetryAt = 0
	_ = saveSessionSyncJournal(j)
	return ownerArchiveSpaceName, nil
}

func recordSyncFailure(j *sessionSyncJournal, err error) {
	if j == nil {
		return
	}
	j.LastError = err.Error()
	j.Attempts++
	j.NextRetryAt = time.Now().Add(syncRetryBackoff(j.SessionID, j.Attempts)).Unix()
	_ = saveSessionSyncJournal(j)
}

func ensureOwnerArchiveSessionObject(c *Client, st *State, oa *Space, j *sessionSyncJournal) (string, error) {
	if row := sessionById(c, oa, j.SessionID); row != nil {
		if id, _ := row["id"].(string); id != "" {
			return id, nil
		}
	}
	seat := j.SeatID
	if seat == "" {
		seat = currentSeatID()
	}
	tool := j.Harness
	if tool == "" {
		tool = currentTool().Name()
	}
	status := "active"
	vals := map[string]any{
		"sessionId": j.SessionID,
		"status":    []string{status},
		"tool":      []string{tool},
		"owner":     []string{st.me()},
	}
	if j.Ended {
		vals["status"] = []string{"ended"}
		vals["endedAt"] = dateVal(time.Now())
	}
	title := fmt.Sprintf("Archived transcript %s (%s)", shortId(j.SessionID), seat)
	return newObject(c, oa, pageType, []string{oa.owner("session")}, title, map[string]map[string]any{
		oa.owner("session"): props(oa, "session", vals),
	}, "Owner-only session transcript archive (segments + manifest; any-connect D3).\n")
}

// syncPendingSessionJournals scans all durable local journals and retries any ended
// or pending uploads whose NextRetryAt backoff has elapsed (or all when force is true).
func syncPendingSessionJournals(c *Client, st *State, excludeSessionID string, force bool) (synced, failed int) {
	entries, err := os.ReadDir(sessionSyncRoot())
	if err != nil {
		return 0, 0
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	now := time.Now().Unix()
	for _, ent := range entries {
		if !ent.IsDir() {
			continue
		}
		jb, err := os.ReadFile(filepath.Join(sessionSyncRoot(), ent.Name(), "journal.json"))
		if err != nil {
			continue
		}
		var j sessionSyncJournal
		if json.Unmarshal(jb, &j) != nil || j.SessionID == "" || j.SessionID == excludeSessionID {
			continue
		}
		if j.Ended && j.TranscriptPath != "" {
			if _, statErr := os.Stat(j.TranscriptPath); statErr == nil {
				if updated, cerr := captureTranscriptCheckpoint(j.SessionID, j.TranscriptPath, j.LastRepoID, true); cerr == nil && updated != nil {
					j = *updated
				}
			}
		}
		if !j.needsRemoteSync() {
			continue
		}
		if !force && j.NextRetryAt > now {
			continue
		}
		if _, serr := syncSessionJournalToOwnerArchive(c, st, &j); serr != nil {
			recordErrorStat("session sync", serr)
			failed++
			continue
		}
		synced++
	}
	return synced, failed
}

// spawnBackgroundSessionSync launches a detached `session sync --background` process
// so short-deadline hooks (e.g. Codex 3s SessionEnd) never block on network transfers.
func spawnBackgroundSessionSync() {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
	if err != nil {
		return
	}
	cmd := exec.Command(exe, "session", "sync", "--background")
	cmd.Stdin = devNull
	cmd.Stdout = devNull
	cmd.Stderr = devNull
	cmd.Env = os.Environ()
	_ = cmd.Start()
	_ = devNull.Close()
}

// downloadSessionTranscript retrieves a session's transcript, preferring Owner archive
// (segmented manifest first, then legacy single .jsonl.gz) and falling back to legacy
// Agents attachments for pre-Connect sessions. It never creates a space or changes which
// archive this device remembers, so an attempt made before sync has finished does no harm.
func downloadSessionTranscript(c *Client, st *State, ref string, allowPartial bool) (*downloadedTranscript, error) {
	archives, err := visibleOwnerArchives(c, st)
	if err != nil {
		return nil, err
	}
	// Only a fallback needs the private space, which can arrive later. A
	// link to any other space returns nil without setting it up.
	private := func(linked string) (*Space, error) {
		id := st.Private
		if id == "" {
			var err error
			if id, _, err = resolvePrivateSpace(c, false); err != nil {
				return nil, err
			}
		}
		if linked != "" && linked != id {
			return nil, nil
		}
		if sp := st.private(); sp != nil && sp.has("session") {
			return sp, nil
		}
		if err := ensureSetup(c, st, false); err != nil {
			return nil, err
		}
		return st.private(), nil
	}
	sessionID := ref
	var pageSpace *Space
	var page map[string]any
	// Agents and Owner archive have different page IDs for the same native
	// session. Resolve a page in its own space before searching the other.
	if strings.HasPrefix(ref, "any://") || strings.HasPrefix(ref, "bafy") {
		var linkedSpace string
		if path, ok := strings.CutPrefix(ref, "any://o/"); ok {
			linkedSpace, _, _ = strings.Cut(path, "/")
		}
		inArchive := false
		var waiting error
		for _, sp := range archives {
			if linkedSpace != "" && linkedSpace != sp.Id {
				continue
			}
			inArchive = linkedSpace != ""
			if sp.err != nil {
				waiting = sp.err
				continue
			}
			if page, err = lookupSession(c, sp.Space, ref); err != nil {
				return nil, err
			}
			if page != nil {
				pageSpace = sp.Space
				break
			}
		}
		if page == nil && !inArchive {
			priv, perr := private(linkedSpace)
			if priv != nil {
				if page, err = lookupSession(c, priv, ref); err != nil {
					return nil, err
				}
				pageSpace = priv
			}
			waiting = cmp.Or(waiting, perr)
		}
		if page == nil {
			if waiting != nil {
				return nil, fmt.Errorf("cannot find page %s on this device yet: %w", ref, waiting)
			}
			return nil, fmt.Errorf("cannot find page %s on this device — if it comes from another device, wait for sync and run again", ref)
		}
		sessionID = strOf(page, pageSpace.owner("session"), pageSpace.prop("session", "sessionId"))
		if sessionID == "" {
			return nil, fmt.Errorf("cannot resolve a session ID for page %s", ref)
		}
	}

	// Only absence permits legacy fallback. A failed archive lookup must
	// never make an older Agents attachment appear to be the latest revision.
	from := func(sp *Space) (*downloadedTranscript, error) {
		row := page
		if sp != pageSpace {
			var err error
			if row, err = lookupSession(c, sp, sessionID); err != nil || row == nil {
				return nil, err
			}
		}
		return downloadFromSpaceObject(c, sp, row, sessionID, allowPartial)
	}
	var waiting error
	for _, sp := range archives {
		if sp.err != nil {
			waiting = sp.err
			continue
		}
		if res, err := from(sp.Space); res != nil || err != nil {
			return res, err
		}
	}
	if waiting != nil {
		return nil, fmt.Errorf("cannot tell where the latest transcript of session %s is: %w", sessionID, waiting)
	}
	const elsewhere = "if another device archived it, wait for sync and run again"
	priv, err := private("")
	if err != nil {
		return nil, fmt.Errorf("no transcript archived for session %s (%s): %w", sessionID, elsewhere, err)
	}
	res, err := from(priv)
	if res == nil && err == nil {
		return nil, fmt.Errorf("no transcript archived for session %s — %s", sessionID, elsewhere)
	}
	if res != nil {
		fmt.Fprintf(os.Stderr, "any-agents: this is the copy in %s, no %s on this device has the session. It may not be the latest — %s\n", priv.Name, ownerArchiveSpaceName, elsewhere)
	}
	return res, err
}

func downloadFromSpaceObject(c *Client, sp *Space, row map[string]any, sessionID string, allowPartial bool) (*downloadedTranscript, error) {
	objID, _ := row["id"].(string)
	txLink := strOf(row, sp.owner("session"), sp.prop("session", "transcript"))
	var manifestBytes []byte
	var fileRevision int
	if fid := fileIdOf(txLink); fid != "" {
		b, err := c.DownloadFile(sp.Id, fid)
		if err != nil {
			return nil, err
		}
		if len(b) >= 2 && b[0] == 0x1f && b[1] == 0x8b {
			raw, gerr := gunzipBytes(b)
			if gerr != nil {
				return nil, gerr
			}
			return &downloadedTranscript{Data: raw, SourceSpace: sp.Name, Revision: 1}, nil
		}
		manifestBytes = b
	} else if objID != "" {
		files, err := c.fileList(sp.Id, objID)
		if err != nil {
			return nil, err
		}
		var best FileInfo
		for _, f := range files {
			var rev int
			if _, err := fmt.Sscanf(f.Name, manifestFilePrefix+"%d.json", &rev); err == nil &&
				rev > 0 && rev >= fileRevision && strings.HasSuffix(f.Name, ".json") {
				fileRevision, best = rev, f
			}
		}
		if best.FileId == "" {
			return nil, nil
		}
		manifestBytes, err = c.DownloadFile(sp.Id, best.FileId)
		if err != nil {
			return nil, err
		}
	} else {
		return nil, nil
	}
	var m sessionSyncManifest
	if err := json.Unmarshal(manifestBytes, &m); err != nil {
		return nil, fmt.Errorf("parse transcript manifest: %w", err)
	}
	if m.Version != 1 || sessionID == "" || m.SessionID != sessionID || m.Revision < 1 ||
		(fileRevision != 0 && fileRevision != m.Revision) || m.ExpectedBytes <= 0 {
		return nil, fmt.Errorf("invalid transcript manifest identity, version or length")
	}
	// The manifest is ordered. Sorting would conceal swapped ranges. A hole
	// is recoverable only as a partial export, including an omitted final row.
	var out bytes.Buffer
	var gaps []transcriptGap
	var cursor int64
	prevIndex := -1
	for _, seg := range m.Segments {
		if seg.Revision != m.Revision || seg.StartByte < cursor || seg.EndByte <= seg.StartByte || seg.EndByte > m.ExpectedBytes ||
			seg.Index <= prevIndex || (seg.StartByte == cursor && seg.Index != prevIndex+1) {
			return nil, fmt.Errorf("invalid transcript range or revision at segment %d", seg.Index)
		}
		if seg.StartByte > cursor {
			gaps = append(gaps, transcriptGap{StartByte: cursor, EndByte: seg.StartByte, Reason: "missing_segment"})
		}
		cursor, prevIndex = seg.EndByte, seg.Index
		if !seg.Permitted {
			reason := seg.Reason
			if reason == "" {
				reason = seg.Mode
			}
			gaps = append(gaps, transcriptGap{StartByte: seg.StartByte, EndByte: seg.EndByte, Reason: reason})
			continue
		}
		if seg.RemoteFileID == "" {
			gaps = append(gaps, transcriptGap{StartByte: seg.StartByte, EndByte: seg.EndByte, Reason: "missing_segment"})
			continue
		}
		if seg.Mode != transcriptModeFull || seg.RawSHA256 == "" {
			return nil, fmt.Errorf("segment %d missing full capture permission or digest", seg.Index)
		}
		raw, err := gunzipFileFromSpace(c, sp.Id, seg.RemoteFileID)
		if err != nil {
			gaps = append(gaps, transcriptGap{StartByte: seg.StartByte, EndByte: seg.EndByte, Reason: "download_error"})
			continue
		}
		if int64(len(raw)) != seg.EndByte-seg.StartByte {
			return nil, fmt.Errorf("segment %d length mismatch", seg.Index)
		}
		sum := sha256.Sum256(raw)
		if hex.EncodeToString(sum[:]) != seg.RawSHA256 {
			return nil, fmt.Errorf("segment %d integrity mismatch (sha256)", seg.Index)
		}
		out.Write(raw)
	}
	if cursor < m.ExpectedBytes {
		gaps = append(gaps, transcriptGap{StartByte: cursor, EndByte: m.ExpectedBytes, Reason: "missing_segment"})
	}
	res := &downloadedTranscript{
		Data:        out.Bytes(),
		Gaps:        gaps,
		SourceSpace: sp.Name,
		Revision:    m.Revision,
	}
	if len(gaps) > 0 && !allowPartial {
		res.Data = nil // Report the ranges, but only expose bytes on explicit opt-in.
		return res, fmt.Errorf("%w: %d gap(s) in revision %d (pass --allow-partial to export intact ranges)", ErrSessionSyncGaps, len(gaps), m.Revision)
	}
	return res, nil
}

func gunzipFileFromSpace(c *Client, spaceID, fileID string) ([]byte, error) {
	gz, err := c.DownloadFile(spaceID, fileID)
	if err != nil {
		return nil, err
	}
	return gunzipBytes(gz)
}

func gunzipBytes(gz []byte) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	var out bytes.Buffer
	if _, err := out.ReadFrom(zr); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
