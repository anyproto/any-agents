package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// Roma #5: Codex config.toml section header with trailing comment must survive reinstall & uninstall.
func TestRoma5CodexTomlTrailingCommentHeader(t *testing.T) {
	src := "[features]\nfoo = true\n\n[mcp_servers.any-connect]\ncommand = \"/old/any-connect\"\nargs = [\"mcp\"]\n\n[tui] # mine\ndone = true\n"
	updated, _ := upsertCodexMCPToml(src, "/new/any-connect", false)
	if !strings.Contains(updated, "[tui] # mine\ndone = true") {
		t.Fatalf("upsert deleted trailing-comment section:\n%s", updated)
	}
	if err := validateCodexMCPToml(updated, "/new/any-connect"); err != nil {
		t.Fatalf("validate failed: %v\n%s", err, updated)
	}
	removed := removeCodexMCPToml(updated, "")
	if !strings.Contains(removed, "[tui] # mine\ndone = true") {
		t.Fatalf("uninstall deleted trailing-comment section:\n%s", removed)
	}
	if strings.Contains(removed, "mcp_servers.any-connect") {
		t.Fatalf("expected any-connect section removed:\n%s", removed)
	}
}

// Roma #6: memory share --move rejects duplicate record IDs before uploading or deleting either file.
func TestRoma6ShareMemoriesRejectsDuplicateID(t *testing.T) {
	dir := t.TempDir()
	aPath := filepath.Join(dir, "a.md")
	bPath := filepath.Join(dir, "b.md")
	body := "---\nname: dup-slug\ndescription: test\ntype: project\n---\nhello\n"
	if err := os.WriteFile(aPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	itemA, _ := parseMemFile(aPath, "repo")
	itemB, _ := parseMemFile(bPath, "repo")
	items := []shareItem{{item: itemA, path: aPath}, {item: itemB, path: bPath}}
	recs := []UpsertRecord{itemA.upsertRecord("me"), itemB.upsertRecord("me")}
	sp := &Space{Id: "sp-1", Name: "Team", Kind: kindCollab, Bundles: map[string]*BundleState{"app": {RootId: "app-1", Collections: map[string]string{"memories": "m-1"}}}}
	err := shareMemories(NewClient(), &State{Identity: "me"}, dir, "repo", sp, items, recs, true)
	if err == nil || !strings.Contains(err.Error(), "duplicate memory id") {
		t.Fatalf("expected duplicate id error, got %v", err)
	}
	if _, e := os.Stat(aPath); e != nil {
		t.Fatalf("expected %s kept intact", aPath)
	}
	if _, e := os.Stat(bPath); e != nil {
		t.Fatalf("expected %s kept intact", bPath)
	}
}

// Roma #7: corrupt connect.json fails safe to metadata-only + unknown reach,
// and ensureOwnerArchive skips a 2-member "Owner archive" space.
func TestRoma7CorruptConfigAndSharedOwnerArchive(t *testing.T) {
	agHome := t.TempDir()
	t.Setenv("ANY_AGENTS_HOME", agHome)
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "")
	t.Setenv("ANY_CONNECT_SEAT_REACH", "")
	if err := os.WriteFile(filepath.Join(agHome, "connect.json"), []byte("{corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := loadConnectConfig()
	if cfg.TranscriptMode != transcriptModeMeta || cfg.SeatReach != seatReachUnknown {
		t.Fatalf("expected metadata-only + unknown on corrupt connect.json, got mode=%q reach=%q", cfg.TranscriptMode, cfg.SeatReach)
	}

	created := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case r.Method == "GET" && p == "/v1/spaces":
			_, _ = w.Write([]byte(`{"spaces":[{"id":"shared-oa","name":"Owner archive","ownRole":"owner"}]}`))
		case r.Method == "GET" && p == "/v1/spaces/shared-oa":
			_, _ = w.Write([]byte(`{"id":"shared-oa","name":"Owner archive","ownRole":"owner"}`))
		case r.Method == "GET" && p == "/v1/spaces/shared-oa/members":
			_, _ = w.Write([]byte(`{"members":[{"identity":"owner-1","role":"owner","status":"active"},{"identity":"peer-2","role":"writer","status":"active"}]}`))
		case r.Method == "POST" && p == "/v1/spaces":
			created++
			_, _ = w.Write([]byte(`{"id":"solo-oa"}`))
		case strings.HasSuffix(p, "/bundles") && r.Method == "GET":
			_, _ = w.Write([]byte(`{"bundles":[],"synced":true}`))
		case strings.HasSuffix(p, "/bundles") && r.Method == "POST":
			_, _ = w.Write([]byte(`{"bundle":{"id":"x","rootId":"t-x"},"installed":false}`))
		case strings.HasSuffix(p, "/properties") && r.Method == "GET":
			_, _ = w.Write([]byte(`{"properties":[]}`))
		case strings.HasSuffix(p, "/parts") && r.Method == "GET":
			_, _ = w.Write([]byte(`{"parts":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer ts.Close()
	c := NewClient()
	c.base = ts.URL
	st := &State{Identity: "owner-1", Spaces: map[string]*Space{}}
	oa, err := ensureOwnerArchive(c, st)
	if err != nil {
		t.Fatalf("ensureOwnerArchive failed: %v", err)
	}
	if oa.Id != "solo-oa" || created != 1 {
		t.Fatalf("expected shared Owner archive skipped and solo-oa created (got id=%q created=%d)", oa.Id, created)
	}
}

// Roma #8: Antigravity uninstall preserves user-added files inside plugins/any-connect/.
func TestRoma8AntigravityUninstallPreservesUserFiles(t *testing.T) {
	home := t.TempDir()
	agHome := filepath.Join(home, ".any-agents")
	pluginDir := filepath.Join(home, ".gemini", "config", "plugins", "any-connect")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(agHome, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"plugin.json", "hooks.json", "mcp_config.json", connectAntigravityMark} {
		if err := os.WriteFile(filepath.Join(pluginDir, name), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	userFile := filepath.Join(pluginDir, "my-custom-rule.md")
	if err := os.WriteFile(userFile, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("ANY_AGENTS_HOME", agHome)
	receipt := &installReceipt{}
	receipt.Antigravity.PluginDir = pluginDir
	if err := saveInstallReceipt(receipt); err != nil {
		t.Fatal(err)
	}
	if err := runConnectUninstall([]Tool{&antigravityTool{}}, false); err != nil {
		t.Fatalf("uninstall failed: %v", err)
	}
	if _, err := os.Stat(userFile); err != nil {
		t.Fatalf("expected user-added file preserved, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(pluginDir, "hooks.json")); !os.IsNotExist(err) {
		t.Fatalf("expected managed hooks.json removed")
	}
}

// Roma #13: MCP collab join/say/done must write zero bytes to os.Stdout.
func TestRoma13MCPCollabDoesNotPolluteStdout(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	cid := "bafyreicollabtest00000000000000000000000000000000000000001"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case r.Method == "GET" && strings.HasSuffix(p, "/objects/"+cid):
			_, _ = w.Write([]byte(`{"record":{"id":"` + cid + `","any":{"name":"Test","collections":["t-collab"]},"t-collab":{"p-status":["in_progress"],"p-requester":["any://u/me"],"p-assignees":["any://u/me"],"p-agreed":[]}}}`))
		case r.Method == "POST" && strings.HasSuffix(p, "/query"):
			_, _ = w.Write([]byte(`{"records":[]}`))
		case r.Method == "GET" && strings.HasSuffix(p, "/members"):
			_, _ = w.Write([]byte(`{"members":[{"identity":"me","name":"Me","status":"active"}]}`))
		default:
			_, _ = w.Write([]byte(`{"id":"m1","record":{"id":"m1"}}`))
		}
	}))
	defer ts.Close()
	c := NewClient()
	c.base = ts.URL
	sp := &Space{
		Id:   "sp-c",
		Name: "Collab",
		Kind: kindCollab,
		Bundles: map[string]*BundleState{
			"collab": {
				RootId: "t-collab",
				Props: map[string]string{
					"status": "p-status", "requester": "p-requester",
					"assignees": "p-assignees", "agreed": "p-agreed", "resolvedAt": "p-resolved",
				},
			},
		},
	}
	st := &State{Identity: "me", Spaces: map[string]*Space{"sp-c": sp}}

	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	var outBuf bytes.Buffer
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(&outBuf, r)
		close(done)
	}()

	ref := "any://o/sp-c/" + cid
	_, jerr := ConnectCollab(c, st, nil, CollabArgs{Action: "join", Ref: ref})
	_, serr := ConnectCollab(c, st, nil, CollabArgs{Action: "say", Ref: ref, Text: "hello"})
	_, derr := ConnectCollab(c, st, nil, CollabArgs{Action: "done", Ref: ref, Met: "verified"})

	_ = w.Close()
	os.Stdout = origStdout
	<-done

	if jerr != nil || serr != nil || derr != nil {
		t.Fatalf("unexpected errors: join=%v say=%v done=%v", jerr, serr, derr)
	}
	if outBuf.Len() != 0 {
		t.Fatalf("MCP collab leaked to os.Stdout: %q", outBuf.String())
	}
}

// Roma #14: compacted session uploads pinned Revision 1 before Revision 2,
// and concurrent captureTranscriptCheckpoint calls serialize safely.
func TestRoma14CompactedRevisionUploadsAndJournalLock(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANY_AGENTS_HOME", home)
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "full")

	tf := filepath.Join(home, "sess.jsonl")
	rev1 := `{"type":"user","text":"first revision original content line"}` + "\n"
	if err := os.WriteFile(tf, []byte(rev1), 0o600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			_, _ = captureTranscriptCheckpoint("sess-r14", tf, "repo-1", false)
		})
	}
	wg.Wait()

	// Rewrite/compact transcript in place -> pins rev1, starts rev2.
	rev2 := `{"type":"user","text":"compacted summary"}` + "\n"
	if err := os.WriteFile(tf, []byte(rev2), 0o600); err != nil {
		t.Fatal(err)
	}
	j, err := captureTranscriptCheckpoint("sess-r14", tf, "repo-1", false)
	if err != nil {
		t.Fatal(err)
	}
	if j.Revision != 2 || len(j.PinnedRevisions) != 1 {
		t.Fatalf("expected rev=2 and 1 pinned revision, got rev=%d pinned=%d", j.Revision, len(j.PinnedRevisions))
	}

	var uploadedNames []string
	var mu sync.Mutex
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case r.Method == "GET" && p == "/v1/spaces/oa-1":
			_, _ = w.Write([]byte(`{"id":"oa-1","name":"Owner archive","ownRole":"owner"}`))
		case r.Method == "GET" && p == "/v1/spaces/oa-1/members":
			_, _ = w.Write([]byte(`{"members":[{"identity":"me","role":"owner","status":"active"}]}`))
		case r.Method == "GET" && strings.HasSuffix(p, "/files"):
			_, _ = w.Write([]byte(`{"files":[]}`))
		case r.Method == "POST" && strings.HasSuffix(p, "/files"):
			name := r.URL.Query().Get("name")
			mu.Lock()
			uploadedNames = append(uploadedNames, name)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"fileId":"f-` + name + `"}`))
		case r.Method == "POST" && strings.HasSuffix(p, "/query"):
			_, _ = w.Write([]byte(`{"records":[{"id":"oa-sess-1"}]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer ts.Close()
	c := NewClient()
	c.base = ts.URL
	oa := &Space{
		Id:           "oa-1",
		Name:         ownerArchiveSpaceName,
		Kind:         kindOwnerArchive,
		SetupVersion: setupVersion,
		Bundles: map[string]*BundleState{
			"session": {RootId: "t-sess", Props: map[string]string{"transcript": "p-tr", "sessionId": "p-sid"}},
		},
	}
	st := &State{Identity: "me", OwnerArchive: "oa-1", Spaces: map[string]*Space{"oa-1": oa}}
	oa.st = st
	// Mark oa as Created in test so ensureOwnerArchive doesn't re-run awaitRegistry;
	// checkExclusiveOwnerArchive is already tested directly in TestRoma7.
	oa.Created = true
	if _, err := syncSessionJournalToOwnerArchive(c, st, j); err != nil {
		t.Fatalf("syncSessionJournalToOwnerArchive failed: %v", err)
	}
	joined := strings.Join(uploadedNames, ",")
	if !strings.Contains(joined, "seg-r1-") || !strings.Contains(joined, "manifest-r1.json") || !strings.Contains(joined, "manifest-r2.json") {
		t.Fatalf("expected both pinned rev1 and active rev2 uploaded, got %v", uploadedNames)
	}
	if strings.Index(joined, "manifest-r1.json") > strings.Index(joined, "manifest-r2.json") {
		t.Fatalf("expected manifest-r1.json uploaded before manifest-r2.json, got %v", uploadedNames)
	}
	_ = json.Marshal // keep import check tidy if needed
}
