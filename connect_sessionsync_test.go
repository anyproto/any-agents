package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type syncTestServer struct {
	mu                sync.Mutex
	failNext          int
	nextFileID        int
	nextObjID         int
	filesByID         map[string][]byte
	fileMeta          map[string]FileInfo
	objectFiles       map[string][]FileInfo
	sessBySID         map[string]string
	sidByObj          map[string]string
	agentsPage        map[string]any
	failArchiveLookup bool
	uploads           []string // "<spaceId>/<name>"
	propsSet          []string // "<spaceId>/<objId>"
}

func newSyncTestServer(t *testing.T) (*Client, *State, *syncTestServer) {
	t.Helper()
	srv := &syncTestServer{
		filesByID:   map[string][]byte{},
		fileMeta:    map[string]FileInfo{},
		objectFiles: map[string][]FileInfo{},
		sessBySID:   map[string]string{},
		sidByObj:    map[string]string{},
	}
	var ts *httptest.Server
	ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		p := r.URL.Path
		switch {
		case r.Method == "GET" && p == "/v1/health":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == "GET" && p == "/v1/spaces":
			_, _ = w.Write([]byte(`{"spaces":[{"id":"priv-space","name":"Agents","ownRole":"owner"},{"id":"oa-space","name":"Owner archive","ownRole":"owner"}]}`))
		case strings.HasSuffix(p, "/bundles") && r.Method == "GET":
			_, _ = w.Write([]byte(`{"bundles":[],"synced":true}`))
		case strings.HasSuffix(p, "/bundles") && r.Method == "POST":
			_, _ = w.Write([]byte(`{"bundle":{"id":"x","rootId":"t-x"},"installed":false}`))
		case strings.Contains(p, "/files/") && strings.HasSuffix(p, "/content"):
			parts := strings.Split(p, "/")
			fid := parts[len(parts)-2]
			data, ok := srv.filesByID[fid]
			if !ok {
				w.WriteHeader(404)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"file missing"}}`))
				return
			}
			_, _ = w.Write(data)
		case r.Method == "GET" && strings.HasSuffix(p, "/files"):
			objID := r.URL.Query().Get("objectId")
			list := srv.objectFiles[objID]
			_ = json.NewEncoder(w).Encode(map[string]any{"files": list})
		case r.Method == "GET" && strings.Contains(p, "/objects/"):
			parts := strings.Split(p, "/")
			spaceID, oid := parts[3], parts[5]
			var row map[string]any
			if spaceID == "priv-space" && srv.agentsPage["id"] == oid {
				row = srv.agentsPage
			} else if sid := srv.sidByObj[oid]; spaceID == "oa-space" && sid != "" {
				// No direct transcript link here: use attachment discovery.
				row = map[string]any{"id": oid, "any": map[string]any{"collections": []string{"t-sess"}}, "t-sess": map[string]any{"p-sid": sid}}
			}
			if row == nil {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":{"code":"object.not_found"}}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"record": row})
		case r.Method == "POST" && strings.HasSuffix(p, "/files"):
			if srv.failNext > 0 {
				srv.failNext--
				w.WriteHeader(503)
				_, _ = w.Write([]byte(`{"error":{"code":"unavailable","message":"transient 503"}}`))
				return
			}
			parts := strings.Split(p, "/")
			spaceID := parts[3]
			objID := parts[5]
			name := r.URL.Query().Get("name")
			data, _ := io.ReadAll(r.Body)
			srv.nextFileID++
			fid := fmt.Sprintf("f-%d", srv.nextFileID)
			fi := FileInfo{ObjectId: objID, FileId: fid, Name: name, Size: int64(len(data))}
			srv.filesByID[fid] = data
			srv.fileMeta[fid] = fi
			srv.objectFiles[objID] = append(srv.objectFiles[objID], fi)
			srv.uploads = append(srv.uploads, spaceID+"/"+name)
			_ = json.NewEncoder(w).Encode(fi)
		case r.Method == "POST" && strings.Contains(p, "/properties/"):
			parts := strings.Split(p, "/")
			spaceID := parts[3]
			objID := parts[5]
			b, _ := io.ReadAll(r.Body)
			srv.propsSet = append(srv.propsSet, spaceID+"/"+objID+":"+string(b))
			_, _ = w.Write([]byte(`{"changeId":"chg-1"}`))
		case r.Method == "POST" && strings.HasSuffix(p, "/objects/query"):
			parts := strings.Split(p, "/")
			spaceID := parts[3]
			b, _ := io.ReadAll(r.Body)
			var req Query
			_ = json.Unmarshal(b, &req)
			wantSID, _ := req.Filter["t-sess.p-sid"].(string)
			if wantSID == "" {
				if andList, ok := req.Filter["$and"].([]any); ok {
					for _, item := range andList {
						if m, ok := item.(map[string]any); ok {
							if v, ok := m["t-sess.p-sid"].(string); ok && v != "" {
								wantSID = v
							}
						}
					}
				}
			}
			if spaceID == "oa-space" {
				if srv.failArchiveLookup {
					w.WriteHeader(http.StatusServiceUnavailable)
					fmt.Fprint(w, `{"error":{"code":"archive.unavailable"}}`)
					return
				}
				if oid, ok := srv.sessBySID[wantSID]; ok {
					txLink := ""
					for _, f := range srv.objectFiles[oid] {
						if strings.HasPrefix(f.Name, manifestFilePrefix) {
							txLink = fileLink("oa-space", f.FileId)
						}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"records": []map[string]any{
						{
							"id": oid,
							"t-sess": map[string]any{
								"p-sid":        wantSID,
								"p-transcript": txLink,
							},
						},
					}})
					return
				}
				_, _ = w.Write([]byte(`{"records":[]}`))
				return
			}
			if spaceID == "priv-space" {
				if srv.agentsPage != nil && strOf(srv.agentsPage, "t-sess", "p-sid") == wantSID {
					_ = json.NewEncoder(w).Encode(map[string]any{"records": []map[string]any{srv.agentsPage}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"records": []map[string]any{
					{"id": "priv-sess-1", "t-sess": map[string]any{"p-sid": "s1"}},
				}})
				return
			}
			_, _ = w.Write([]byte(`{"records":[]}`))
		case r.Method == "POST" && strings.HasSuffix(p, "/objects"):
			parts := strings.Split(p, "/")
			spaceID := parts[3]
			b, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(b, &body)
			srv.nextObjID++
			oid := fmt.Sprintf("oa-sess-%d", srv.nextObjID)
			if spaceID == "oa-space" {
				if sets, ok := body["initialProperties"].(map[string]any); ok {
					if sg, ok := sets["t-sess"].(map[string]any); ok {
						if sid, ok := sg["p-sid"].(string); ok && sid != "" {
							srv.sessBySID[sid] = oid
							srv.sidByObj[oid] = sid
						}
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"objectId": oid})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(ts.Close)

	c := NewClient()
	c.base = ts.URL
	return c, syncTestState(), srv
}

func syncTestState() *State {
	priv := &Space{
		Id:           "priv-space",
		Name:         "Agents",
		Kind:         kindPrivate,
		Usecases:     map[string]bool{"collections": true},
		SetupVersion: setupVersion,
		Bundles: map[string]*BundleState{
			"app":     {RootId: "t-app"},
			"session": {RootId: "t-sess", Props: map[string]string{"sessionId": "p-sid", "status": "p-status", "endedAt": "p-end", "transcript": "p-transcript"}},
			"doc":     {RootId: "t-doc", Props: map[string]string{"kind": "p-kind", "author": "p-author", "date": "p-date"}},
		},
	}
	oa := &Space{
		Id:           "oa-space",
		Name:         ownerArchiveSpaceName,
		Kind:         kindOwnerArchive,
		Created:      true,
		Usecases:     map[string]bool{"collections": true},
		SetupVersion: setupVersion,
		Bundles: map[string]*BundleState{
			"app":     {RootId: "t-app"},
			"session": {RootId: "t-sess", Props: map[string]string{"sessionId": "p-sid", "status": "p-status", "endedAt": "p-end", "tool": "p-tool", "owner": "p-owner", "transcript": "p-transcript"}},
			"doc":     {RootId: "t-doc", Props: map[string]string{"kind": "p-kind", "author": "p-author", "date": "p-date"}},
		},
	}
	for _, n := range bundleNames {
		if priv.Bundles[n] == nil {
			priv.Bundles[n] = &BundleState{RootId: "t-" + n, Props: map[string]string{}, Collections: map[string]string{}}
		}
		if oa.Bundles[n] == nil {
			oa.Bundles[n] = &BundleState{RootId: "t-" + n, Props: map[string]string{}, Collections: map[string]string{}}
		}
	}
	st := &State{
		Identity:     "acct-owner",
		Private:      priv.Id,
		OwnerArchive: oa.Id,
		Spaces:       map[string]*Space{priv.Id: priv, oa.Id: oa},
	}
	priv.st = st
	oa.st = st
	return st
}

func TestSessionSyncSegmentedRetryAndReconstruct(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANY_AGENTS_HOME", home)
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "full")
	origMax := syncSegmentMaxBytes
	syncSegmentMaxBytes = 80
	defer func() { syncSegmentMaxBytes = origMax }()

	c, st, srv := newSyncTestServer(t)
	tx := filepath.Join(t.TempDir(), "s1.jsonl")
	raw := strings.Repeat(`{"role":"user","text":"segment-line-0123456789"}`+"\n", 5)
	if err := os.WriteFile(tx, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	// Capture locally first (zero network calls).
	j, err := captureTranscriptCheckpoint("s-retry", tx, "github.com/team/repo", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Segments) < 3 {
		t.Fatalf("expected >=3 segments, got %d", len(j.Segments))
	}
	if len(srv.uploads) != 0 {
		t.Fatalf("captureTranscriptCheckpoint must perform zero uploads, got %v", srv.uploads)
	}

	// Fail on 2nd segment upload with 503.
	srv.failNext = 0
	// Upload segment 0 ok, then fail segment 1 by running a manual wrapper via failNext on second POST.
	// Easier: fail first attempt with 503, verify journal keeps TranscriptPath & RepoID and schedules retry.
	srv.failNext = 1
	if _, err := syncSessionJournalToOwnerArchive(c, st, j); err == nil {
		t.Fatalf("expected transient 503 error")
	}
	reloaded := loadSessionSyncJournal("s-retry")
	if reloaded == nil || reloaded.TranscriptPath != tx || reloaded.LastRepoID != "github.com/team/repo" || reloaded.Attempts != 1 || reloaded.NextRetryAt == 0 {
		t.Fatalf("journal lost retry metadata on 503: %+v", reloaded)
	}

	// Now retry forced sync; must succeed and upload segments + manifest to Owner archive ONLY.
	synced, failed := syncPendingSessionJournals(c, st, "", true)
	if synced != 1 || failed != 0 {
		t.Fatalf("syncPendingSessionJournals = (%d, %d); want (1, 0)", synced, failed)
	}
	for _, u := range srv.uploads {
		if !strings.HasPrefix(u, "oa-space/") {
			t.Fatalf("upload escaped Owner archive: %s", u)
		}
	}
	for _, ps := range srv.propsSet {
		if strings.HasPrefix(ps, "priv-space/") && strings.Contains(ps, "p-transcript") {
			t.Fatalf("Agents session page received transcript prop: %s", ps)
		}
	}

	// Reconstruct byte-for-byte from Owner archive manifest + segments.
	dl, err := downloadSessionTranscript(c, st, "s-retry", false)
	if err != nil {
		t.Fatalf("downloadSessionTranscript failed: %v", err)
	}
	if !bytes.Equal(dl.Data, []byte(raw)) || dl.SourceSpace != ownerArchiveSpaceName || len(dl.Gaps) != 0 {
		t.Fatalf("reconstructed mismatch: space=%q gaps=%v len=%d want=%d", dl.SourceSpace, dl.Gaps, len(dl.Data), len(raw))
	}

	// Idempotent second sync must not re-upload already committed segments!
	beforeUploads := len(srv.uploads)
	if _, err := syncSessionJournalToOwnerArchive(c, st, loadSessionSyncJournal("s-retry")); err != nil {
		t.Fatal(err)
	}
	segReuploads := 0
	for _, u := range srv.uploads[beforeUploads:] {
		if strings.Contains(u, segmentFilePrefix) {
			segReuploads++
		}
	}
	if segReuploads != 0 {
		t.Fatalf("expected 0 duplicate segment uploads, got %d (%v)", segReuploads, srv.uploads[beforeUploads:])
	}
}

func TestSessionSyncRestoreWithoutSource(t *testing.T) {
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "full")
	t.Setenv("ANY_DATA_DIR", t.TempDir())
	source, st, srv := newSyncTestServer(t)
	const sid = "synthetic-restore"
	const raw = "{\"turn\":1}\n{\"turn\":2}\n{\"turn\":3}\n"
	const size = int64(len(raw) / 3)
	sourceHome := t.TempDir()
	t.Setenv("HOME", sourceHome)
	t.Setenv("ANY_AGENTS_HOME", filepath.Join(sourceHome, ".any-agents"))
	path := filepath.Join(sourceHome, "synthetic.jsonl")
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	origMax := syncSegmentMaxBytes
	syncSegmentMaxBytes = size
	j, err := captureTranscriptCheckpoint(sid, path, "github.com/team/repo", true)
	syncSegmentMaxBytes = origMax
	if err != nil || len(j.Segments) != 3 {
		t.Fatalf("capture: %+v, %v", j, err)
	}
	if _, err := syncSessionJournalToOwnerArchive(source, st, j); err != nil {
		t.Fatal(err)
	}
	// Remove only this test's synthetic transcript, journal and spool before
	// the replacement client makes its first archive request.
	if err := os.RemoveAll(sourceHome); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sourceHome); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source still present: %v", err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	t.Setenv("ANY_DATA_DIR", t.TempDir())
	c := NewClient()
	c.base = source.base
	fresh := syncTestState()
	if loadSessionSyncJournal(sid) != nil {
		t.Fatal("unexpected local journal")
	}
	const agentsID = "bafy-agents-page"
	agentsLink := globalLink(fresh.Private, agentsID)
	srv.mu.Lock()
	original := srv.filesByID[j.ManifestFileID]
	oid := srv.sessBySID[sid]
	props := map[string]any{"p-sid": sid}
	srv.agentsPage = map[string]any{"id": agentsID, "any": map[string]any{"collections": []string{"t-sess"}}, "t-sess": props}
	srv.mu.Unlock()
	for _, ref := range []string{agentsLink, agentsID, sid, globalLink(fresh.OwnerArchive, oid)} {
		dl, err := downloadSessionTranscript(c, fresh, ref, false)
		if err != nil || dl == nil || dl.SourceSpace != ownerArchiveSpaceName || dl.Revision != 1 || len(dl.Gaps) != 0 || string(dl.Data) != raw {
			t.Fatalf("restore %s from archive: %+v, %v", ref, dl, err)
		}
	}
	if dl, err := downloadSessionTranscript(c, fresh, globalLink("other", agentsID), false); err == nil || dl != nil {
		t.Fatal("foreign page resolved in a private space")
	}

	// A stale legacy gzip may be used only after a successful archive miss.
	srv.mu.Lock()
	props["p-transcript"] = fileLink(fresh.Private, "legacy-gzip")
	srv.filesByID["legacy-gzip"] = srv.filesByID[j.Segments[0].RemoteFileID]
	srv.failArchiveLookup = true
	srv.mu.Unlock()
	for _, ref := range []string{sid, agentsLink} {
		if dl, err := downloadSessionTranscript(c, fresh, ref, false); !isCode(err, "archive.unavailable") || dl != nil {
			t.Fatalf("archive failure masked by legacy data for %s: %+v, %v", ref, dl, err)
		}
	}
	srv.mu.Lock()
	srv.failArchiveLookup = false
	delete(srv.sessBySID, sid)
	srv.mu.Unlock()
	for _, tc := range []struct{ fileID, want string }{{"legacy-gzip", raw[:size]}, {j.ManifestFileID, raw}} {
		srv.mu.Lock()
		props["p-transcript"] = fileLink(fresh.Private, tc.fileID)
		srv.mu.Unlock()
		dl, err := downloadSessionTranscript(c, fresh, agentsLink, false)
		if err != nil || dl == nil || dl.SourceSpace != "Agents" || string(dl.Data) != tc.want {
			t.Fatalf("legacy restore %s: %+v, %v", tc.fileID, dl, err)
		}
	}
	srv.mu.Lock()
	srv.sessBySID[sid] = oid
	props["p-transcript"] = fileLink(fresh.Private, "legacy-gzip")
	srv.mu.Unlock()

	// Mutate a fresh copy of the archived manifest for each failure case.
	for _, tc := range []struct {
		name string
		edit func(*sessionSyncManifest)
		gap  *transcriptGap // nil means invalid even with partial export
	}{
		{"missing file", func(m *sessionSyncManifest) { m.Segments[1].RemoteFileID = "missing" }, &transcriptGap{size, 2 * size, "download_error"}},
		{"missing prefix", func(m *sessionSyncManifest) { m.Segments = m.Segments[1:] }, &transcriptGap{0, size, "missing_segment"}},
		{"missing row", func(m *sessionSyncManifest) { m.Segments = append(m.Segments[:1], m.Segments[2:]...) }, &transcriptGap{size, 2 * size, "missing_segment"}},
		{"missing tail", func(m *sessionSyncManifest) { m.Segments = m.Segments[:2] }, &transcriptGap{2 * size, 3 * size, "missing_segment"}},
		{"wrong session", func(m *sessionSyncManifest) { m.SessionID = "another-session" }, nil},
		{"mixed revisions", func(m *sessionSyncManifest) { m.Segments[1].Revision++ }, nil},
		{"unsupported version", func(m *sessionSyncManifest) { m.Version++ }, nil},
		{"reordered", func(m *sessionSyncManifest) { m.Segments[1], m.Segments[2] = m.Segments[2], m.Segments[1] }, nil},
		{"duplicate index", func(m *sessionSyncManifest) { m.Segments[1].Index = 0 }, nil},
		{"overlap", func(m *sessionSyncManifest) { m.Segments[1].StartByte-- }, nil},
		{"wrong byte count", func(m *sessionSyncManifest) { m.Segments[1].EndByte-- }, nil},
		{"outside revision", func(m *sessionSyncManifest) { m.ExpectedBytes-- }, nil},
		{"corrupt digest", func(m *sessionSyncManifest) { m.Segments[1].RawSHA256 = m.Segments[0].RawSHA256 }, nil},
		{"missing digest", func(m *sessionSyncManifest) { m.Segments[1].RawSHA256 = "" }, nil},
		{"excluded mode", func(m *sessionSyncManifest) { m.Segments[1].Mode = transcriptModeMeta }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m sessionSyncManifest
			if err := json.Unmarshal(original, &m); err != nil {
				t.Fatal(err)
			}
			tc.edit(&m)
			data, err := json.Marshal(m)
			if err != nil {
				t.Fatal(err)
			}
			srv.mu.Lock()
			srv.filesByID[j.ManifestFileID] = data
			srv.mu.Unlock()
			for _, partial := range []bool{false, true} {
				dl, err := downloadSessionTranscript(c, fresh, sid, partial)
				if tc.gap == nil {
					if err == nil || dl != nil {
						t.Fatalf("invalid manifest accepted (partial=%t): %+v, %v", partial, dl, err)
					}
					continue
				}
				if dl == nil || len(dl.Gaps) != 1 || dl.Gaps[0] != *tc.gap {
					t.Fatalf("missing gap: %+v, %v", dl, err)
				}
				if partial {
					if err != nil || string(dl.Data) != raw[:tc.gap.StartByte]+raw[tc.gap.EndByte:] {
						t.Fatalf("incorrect partial export: %+v, %v", dl, err)
					}
				} else if !errors.Is(err, ErrSessionSyncGaps) || len(dl.Data) != 0 {
					t.Fatalf("unexpected strict export: %+v, %v", dl, err)
				}
			}
		})
	}
}

func TestSessionSyncMetadataOnlyGapAndDelayedFlush(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANY_AGENTS_HOME", home)
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "full")

	cfg := loadConnectConfig()
	cfg.RepoTranscriptModes["github.com/team/secret"] = transcriptModeMeta
	if err := saveConnectConfig(cfg); err != nil {
		t.Fatal(err)
	}

	c, st, srv := newSyncTestServer(t)
	tx := filepath.Join(t.TempDir(), "mixed.jsonl")
	part1 := `{"role":"user","text":"SECRET_REPO_TEXT"}` + "\n"
	if err := os.WriteFile(tx, []byte(part1), 0o600); err != nil {
		t.Fatal(err)
	}

	// Record ended session from secret repo and flush from another session!
	saveEndedSession(&endedSession{
		SessionId:       "s-secret-flush",
		Ended:           true,
		TranscriptPath:  tx,
		CanonicalRepoID: "github.com/team/secret",
	})
	flushPendingTranscripts(c, st.private(), "other-session")
	if len(srv.uploads) != 0 {
		t.Fatalf("delayed flush leaked metadata-only repo bytes: %v", srv.uploads)
	}

	// Now append permitted bytes from a full repo and capture: gap stays excluded, new tail captured!
	part2 := `{"role":"user","text":"ALLOWED_REPO_TEXT"}` + "\n"
	f, _ := os.OpenFile(tx, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(part2)
	_ = f.Close()

	j, err := captureTranscriptCheckpoint("s-secret-flush", tx, "github.com/team/allowed", true)
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Segments) != 2 || j.Segments[0].Permitted || j.Segments[1].Permitted == false {
		t.Fatalf("expected [gap, permitted], got %+v", j.Segments)
	}
	if _, err := syncSessionJournalToOwnerArchive(c, st, j); err != nil {
		t.Fatal(err)
	}
	// Download without --allow-partial must fail with ErrSessionSyncGaps.
	if _, err := downloadSessionTranscript(c, st, "s-secret-flush", false); !errors.Is(err, ErrSessionSyncGaps) {
		t.Fatalf("expected ErrSessionSyncGaps, got %v", err)
	}
	// Download with allowPartial returns ONLY allowed bytes + explicit gap!
	dl, err := downloadSessionTranscript(c, st, "s-secret-flush", true)
	if err != nil {
		t.Fatal(err)
	}
	if string(dl.Data) != part2 || strings.Contains(string(dl.Data), "SECRET_REPO_TEXT") || len(dl.Gaps) != 1 || dl.Gaps[0].Reason != transcriptModeMeta {
		t.Fatalf("partial export wrong: data=%q gaps=%+v", string(dl.Data), dl.Gaps)
	}
}

func TestSessionSyncTruncationStartsNewRevision(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANY_AGENTS_HOME", home)
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "full")

	tx := filepath.Join(t.TempDir(), "rot.jsonl")
	if err := os.WriteFile(tx, []byte("first long transcript revision payload 0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	j1, err := captureTranscriptCheckpoint("s-rot", tx, "github.com/team/repo", false)
	if err != nil || j1.Revision != 1 {
		t.Fatalf("rev1 failed: %+v, %v", j1, err)
	}
	// Truncate/rotate source file.
	if err := os.WriteFile(tx, []byte("short new\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	j2, err := captureTranscriptCheckpoint("s-rot", tx, "github.com/team/repo", false)
	if err != nil {
		t.Fatal(err)
	}
	if j2.Revision != 2 || len(j2.PinnedRevisions) != 1 || j2.PinnedRevisions[0].Revision != 1 {
		t.Fatalf("expected revision 2 with pinned rev 1, got %+v", j2)
	}
}
