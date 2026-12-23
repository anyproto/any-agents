package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anyproto/any-agents/internal/pureengine"
)

// TestLiveConnectIntegration exercises the Connect bridge end-to-end against
// an isolated `/Applications/Any Nightly.app/Contents/MacOS/any` (v0.7.3) daemon on
// loopback port 127.0.0.1:17421 (NEVER touching live Any 127.0.0.1:2046 or ~/.any!).
//
// Run with: ANY_CONNECT_LIVE_TEST=1 go test -v -race -run TestLiveConnectIntegration .
func TestLiveConnectIntegration(t *testing.T) {
	if os.Getenv("ANY_CONNECT_LIVE_TEST") != "1" {
		t.Skip("set ANY_CONNECT_LIVE_TEST=1 to run isolated live any v0.7.3 integration test")
	}

	const (
		anyBin   = "/Applications/Any Nightly.app/Contents/MacOS/any"
		liveAddr = "127.0.0.1:17421"
	)
	nodeconfPath, err := filepath.Abs("testdata/nodeconf-placeholder.yml")
	if err != nil {
		t.Fatalf("resolve nodeconf placeholder: %v", err)
	}
	if _, err := os.Stat(nodeconfPath); err != nil {
		t.Fatalf("nodeconf placeholder missing at %s: %v", nodeconfPath, err)
	}
	if _, err := os.Stat(anyBin); err != nil {
		t.Fatalf("Any Nightly binary missing at %s: %v", anyBin, err)
	}

	sandbox := t.TempDir()
	homeDir := filepath.Join(sandbox, "home")
	dataDir := filepath.Join(sandbox, "data")
	cfgPath := filepath.Join(sandbox, "config.yaml")
	anyAgentsHome := filepath.Join(sandbox, ".any-agents")
	claudeDir := filepath.Join(sandbox, ".claude")
	for _, d := range []string{homeDir, dataDir, anyAgentsHome, claudeDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	cfgYAML := fmt.Sprintf(`mode: standalone
listen:
  addr: %s
webUI:
  enabled: false
network:
  nodeconfPath: %q
p2p:
  enabled: false
  port: 0
  serviceName: "_anyp1a_bridge._tcp"
  localDiscovery: false
  global:
    enabled: false
index:
  enabled: true
  embedder: none
  embedStartDelay: 0s
`, liveAddr, nodeconfPath)
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	daemonEnv := func() []string {
		var env []string
		for _, kv := range os.Environ() {
			if strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "XDG_CONFIG_HOME=") || strings.HasPrefix(kv, "XDG_CACHE_HOME=") || strings.HasPrefix(kv, "ANY_") {
				continue
			}
			env = append(env, kv)
		}
		return append(env,
			"HOME="+homeDir,
			"XDG_CONFIG_HOME="+filepath.Join(homeDir, ".config"),
			"XDG_CACHE_HOME="+filepath.Join(homeDir, ".cache"),
		)
	}

	// 1. Initialize isolated standalone account.
	initCmd := exec.Command(anyBin, "init", "--config", cfgPath, "--data-dir", dataDir)
	initCmd.Env = daemonEnv()
	if out, err := initCmd.CombinedOutput(); err != nil {
		t.Fatalf("any init failed: %v\n%s", err, string(out))
	}

	// 2. Start isolated daemon on 127.0.0.1:17421 and guarantee clean shutdown!
	runCmd := exec.Command(anyBin, "run", "--config", cfgPath, "--data-dir", dataDir, "--addr", liveAddr)
	runCmd.Env = daemonEnv()
	if err := runCmd.Start(); err != nil {
		t.Fatalf("any run start failed: %v", err)
	}
	t.Cleanup(func() {
		stopCmd := exec.Command(anyBin, "stop", "--config", cfgPath, "--data-dir", dataDir)
		stopCmd.Env = daemonEnv()
		_ = stopCmd.Run()
		done := make(chan error, 1)
		go func() { done <- runCmd.Wait() }()
		select {
		case <-done:
		case <-time.After(8 * time.Second):
			_ = runCmd.Process.Kill()
			<-done
		}
	})

	hc := &http.Client{Timeout: 5 * time.Second}
	deadline := time.Now().Add(20 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		resp, err := hc.Get("http://" + liveAddr + "/v1/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				ready = true
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("isolated any daemon failed to become healthy on %s", liveAddr)
	}

	// Isolate bridge environment cleanly (never touching ~/.any-agents or live Any!).
	t.Setenv("ANY_AGENTS_HOME", anyAgentsHome)
	t.Setenv("ANY_AGENTS_ADDR", liveAddr)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "full")
	// Clear harness session vars so D17 review works in test terminal!
	for _, k := range harnessSessionEnvVars {
		t.Setenv(k, "")
	}
	resolvedAddr = ""
	resolvedAddrSource = ""

	c := NewClient()
	st, err := loadState()
	if err != nil {
		t.Fatal(err)
	}

	// 3. Setup private space (Agents) + a shared project space (Team Export).
	if err := ensureSetup(c, st, true); err != nil {
		t.Fatalf("ensureSetup private failed: %v", err)
	}
	teamID, err := c.CreateSpace("Team Export", "Live integration test project space")
	if err != nil {
		t.Fatalf("CreateSpace failed: %v", err)
	}
	st.addSpace(teamID, "Team Export", kindCollab).Created = true
	teamSp, err := addCollabSpace(c, st, teamID)
	if err != nil {
		t.Fatalf("addCollabSpace failed: %v", err)
	}

	// Verify SA4 bundles installed cleanly with derived: true and NO mp.session/v1 (SA1)!
	bundles, _, err := c.ListBundles(teamSp.Id)
	if err != nil {
		t.Fatal(err)
	}
	bundleByID := map[string]Bundle{}
	for _, b := range bundles {
		bundleByID[b.Id] = b
	}
	for _, bid := range []string{"connect-origin/v1", "mp.decision/v1", "mp.learning/v1", "connect-review/v1"} {
		b, ok := bundleByID[bid]
		if !ok {
			t.Fatalf("expected bundle %s to be installed in Team Export", bid)
		}
		if !b.Derived {
			t.Errorf("bundle %s expected derived:true", bid)
		}
	}
	if _, hasMpSess := bundleByID["mp.session/v1"]; hasMpSess {
		t.Fatalf("SA1 violation: mp.session/v1 was auto-installed")
	}

	// 4. D4 Per-Project Binding: create isolated git repo with non-default port origin, bind & confirm!
	repoDir := filepath.Join(sandbox, "export-repo")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repoDir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@e.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@e.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}
	runGit("init")
	runGit("remote", "add", "origin", "https://git.example:8443/team/Export.git")

	// Before binding -> must return ErrNoVerifiedProject ("No verified project")!
	if _, err := ResolveProjectRoute(c, st, repoDir, ""); err != ErrNoVerifiedProject {
		t.Fatalf("expected ErrNoVerifiedProject before binding, got %v", err)
	}
	// Bind on agents-project/v1 inside Team Export + confirm locally in /v1/local!
	route, err := BindProjectRepo(c, st, teamSp, repoDir, nil, true)
	if err != nil {
		t.Fatalf("BindProjectRepo failed: %v", err)
	}
	if route.CanonicalRepoID != "git.example:8443/team/Export" {
		t.Fatalf("canonical repo id = %q", route.CanonicalRepoID)
	}
	// After binding + confirmation -> ResolveProjectRoute resolves cleanly!
	resolved, err := ResolveProjectRoute(c, st, repoDir, "")
	if err != nil || resolved.Space.Id != teamSp.Id {
		t.Fatalf("ResolveProjectRoute after bind = %+v, %v", resolved, err)
	}

	// 5. Decision lifecycle: propose -> review accept -> recall -> supersede -> withdrawal!
	rootCaller, err := ValidateCaller(c, "", &CallerProof{
		VerifiedRoot: true,
		RootID:       "live-root-1",
		SeatID:       currentSeatID(),
	})
	if err != nil || !rootCaller.VerifiedRoot {
		t.Fatalf("ValidateCaller root failed: %+v, %v", rootCaller, err)
	}

	// 5a. Propose D1 (tabs) in shared project space -> must be stored as proposed, NOT in digest!
	d1Out, err := ConnectRecord(c, st, rootCaller, RecordArgs{
		Kind:    "decision",
		Title:   "Export TSV separator",
		Summary: "Use ASCII tabs for TSV exports.",
		Body:    "All TSV exports MUST use ASCII tab (`\\t`) as the delimiter.",
		Scope:   "project",
		Cwd:     repoDir,
		Key:     "export.separator",
		Fields:  map[string]any{"area": "export"},
	})
	if err != nil {
		t.Fatalf("propose D1 failed: %v", err)
	}
	if d1Out.Status != "proposed" {
		t.Fatalf("expected D1 status proposed, got %q", d1Out.Status)
	}
	ctxBefore, err := ConnectContext(c, st, rootCaller, ContextArgs{Scope: "project", Cwd: repoDir})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ctxBefore.Text, "Export TSV separator") {
		t.Fatalf("proposed Decision D1 leaked into automatic context digest:\n%s", ctxBefore.Text)
	}

	// 5b. Accept D1 via CommitReview (immutable connect-review/v1 with idRule:auto)!
	rev1ID, _, derivedAfter1, err := CommitReview(c, st, "", d1Out.Ref, pureengine.ReviewActionAccept, "approved tabs")
	if err != nil || rev1ID == "" {
		t.Fatalf("CommitReview accept D1 failed: rev=%q err=%v", rev1ID, err)
	}
	d1ObjID := strings.Split(d1Out.Ref, "/")[1]
	if dv := derivedAfter1.Decisions[pureengine.ObjectRef{SpaceID: teamSp.Id, ObjectID: d1ObjID}]; dv.Applicability != pureengine.ApplicabilityCurrent {
		t.Fatalf("expected D1 current after accept, got %+v", dv)
	}

	// Verify connect-review/v1 rejects deletes (409 dataset.undeletable)!
	delErr := c.DeleteRecords(teamSp.Id, teamSp.owner("review"), teamSp.bundle("review").Collections[dsReviews], []string{rev1ID})
	if !isCode(delErr, "dataset.undeletable") {
		t.Fatalf("expected 409 dataset.undeletable on connect-review/v1 delete, got %v", delErr)
	}

	// 5c. Recall D1 in tracked root conversation -> appears in digest + tracked in Shown + exposure telemetry!
	ctxWithD1, err := ConnectContext(c, st, rootCaller, ContextArgs{Scope: "project", Cwd: repoDir})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ctxWithD1.Text, "Export TSV separator") || ctxWithD1.SessionToken == "" {
		t.Fatalf("expected D1 + session token in context:\n%s", ctxWithD1.Text)
	}
	exp, uses, ok := loadTelemetry(c, teamSp.Id, d1ObjID)
	if !ok || exp < 1 || uses != 0 {
		t.Fatalf("expected exposure>=1 explicitUses=0, got exp=%d uses=%d ok=%v", exp, uses, ok)
	}

	// 5d. Propose replacement D2 (commas, supersedes D1, fresh object ID!) -> D1 stays current while D2 is proposed!
	d2Out, err := ConnectRecord(c, st, rootCaller, RecordArgs{
		Kind:    "decision",
		Title:   "Switch TSV separator to commas",
		Summary: "Use commas for exports.",
		Body:    "All exports now use commas (`,`).",
		Scope:   "project",
		Cwd:     repoDir,
		Key:     "export.separator",
		Fields:  map[string]any{"area": "export", "supersedes": []string{d1ObjID}},
	})
	if err != nil {
		t.Fatalf("propose D2 failed: %v", err)
	}
	d2ObjID := strings.Split(d2Out.Ref, "/")[1]
	if d2ObjID == d1ObjID {
		t.Fatalf("D2 reused D1 object ID! Replacement must mint a fresh object ID")
	}

	// 5e. Accept D2 via CommitReview -> D2 current, D1 historical, legacy status repaired to superseded!
	_, _, derivedAfter2, err := CommitReview(c, st, "", d2Out.Ref, pureengine.ReviewActionAccept, "approved commas")
	if err != nil {
		t.Fatalf("CommitReview accept D2 failed: %v", err)
	}
	if dv1 := derivedAfter2.Decisions[pureengine.ObjectRef{SpaceID: teamSp.Id, ObjectID: d1ObjID}]; dv1.Applicability != pureengine.ApplicabilityHistorical {
		t.Fatalf("expected D1 historical after D2 accept, got %+v", dv1)
	}
	if dv2 := derivedAfter2.Decisions[pureengine.ObjectRef{SpaceID: teamSp.Id, ObjectID: d2ObjID}]; dv2.Applicability != pureengine.ApplicabilityCurrent {
		t.Fatalf("expected D2 current after accept, got %+v", dv2)
	}

	// 5f. Next context call on rootCaller emits ONE-TIME withdrawal notice for D1, and does NOT repeat!
	ctxWithdraw, err := ConnectContext(c, st, rootCaller, ContextArgs{Scope: "project", Cwd: repoDir})
	if err != nil {
		t.Fatal(err)
	}
	if ctxWithdraw.WithdrawalNotice == "" || !strings.Contains(ctxWithdraw.WithdrawalNotice, d1ObjID) {
		t.Fatalf("expected one-time withdrawal notice for D1 (%s), got %q", d1ObjID, ctxWithdraw.WithdrawalNotice)
	}
	if !strings.Contains(ctxWithdraw.Text, "Switch TSV separator to commas") {
		t.Fatalf("expected D2 in updated digest:\n%s", ctxWithdraw.Text)
	}
	ctxSecond, err := ConnectContext(c, st, rootCaller, ContextArgs{Scope: "project", Cwd: repoDir})
	if err != nil {
		t.Fatal(err)
	}
	if ctxSecond.WithdrawalNotice != "" {
		t.Fatalf("withdrawal notice repeated on second call: %q", ctxSecond.WithdrawalNotice)
	}

	// 6. D3 Live Private Transcript Sync Routing (Agents vs Owner archive vs metadata-only) + Detached Share!
	privSp := st.private()
	if _, err := sessionStart(c, st, &claudeTool{}, "live-sess-eq", repoDir, "startup"); err != nil {
		t.Fatalf("sessionStart equal failed: %v", err)
	}
	eqRow := sessionById(c, privSp, "live-sess-eq")
	if eqRow == nil {
		t.Fatalf("live-sess-eq page not found")
	}
	// Verify D3 metadata-only: NO cwd, NO host!
	if strOf(eqRow, privSp.owner("session"), privSp.prop("session", "cwd")) != "" ||
		strOf(eqRow, privSp.owner("session"), privSp.prop("session", "host")) != "" {
		t.Fatalf("D3 violation on live session page: cwd or host was written: %+v", eqRow)
	}

	txFile := filepath.Join(sandbox, "live-tx.jsonl")
	txContent := "{\"role\":\"user\",\"text\":\"Use tabs\"}\n{\"role\":\"assistant\",\"model\":\"claude-sonnet-4\",\"usage\":{\"input_tokens\":500,\"output_tokens\":120}}\n"
	if err := os.WriteFile(txFile, []byte(txContent), 0o600); err != nil {
		t.Fatal(err)
	}

	// 6a. Equal-reach -> Owner archive (522e1e2 unified archive; Agents transcript stays UNSET!) + verify manifest reconstructs byte-for-byte!
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	dest, err := archiveSessionTranscript(c, st, "live-sess-eq", txFile, route.CanonicalRepoID)
	if err != nil || dest != ownerArchiveSpaceName {
		t.Fatalf("live equal archive = %q, %v; want %s", dest, err, ownerArchiveSpaceName)
	}
	eqRowAfter := sessionById(c, privSp, "live-sess-eq")
	if txLink := strOf(eqRowAfter, privSp.owner("session"), privSp.prop("session", "transcript")); txLink != "" {
		t.Fatalf("D3 violation (522e1e2): equal-reach seat set transcript %q on Agents session page!", txLink)
	}
	dl, err := downloadSessionTranscript(c, st, "live-sess-eq", false)
	if err != nil {
		t.Fatalf("downloadSessionTranscript failed: %v", err)
	}
	if string(dl.Data) != txContent || dl.SourceSpace != ownerArchiveSpaceName {
		t.Fatalf("downloaded transcript mismatch: space=%q got %q", dl.SourceSpace, string(dl.Data))
	}

	// 6b. Wider seat -> Owner archive ONLY (Agents session transcript stays UNSET!) + Pending hold!
	t.Setenv("ANY_CONNECT_SEAT_REACH", "wider")
	if _, err := sessionStart(c, st, &claudeTool{}, "live-sess-wider", repoDir, "startup"); err != nil {
		t.Fatal(err)
	}
	dest, err = archiveSessionTranscript(c, st, "live-sess-wider", txFile, route.CanonicalRepoID)
	if err != nil || dest != ownerArchiveSpaceName {
		t.Fatalf("live wider archive = %q, %v", dest, err)
	}
	widerRow := sessionById(c, privSp, "live-sess-wider")
	if txLink := strOf(widerRow, privSp.owner("session"), privSp.prop("session", "transcript")); txLink != "" {
		t.Fatalf("D3 violation: wider seat set transcript %q on Agents session page!", txLink)
	}
	holdOut, err := ConnectRecord(c, st, rootCaller, RecordArgs{Kind: "session", Title: "Wider note", Body: "sensitive brief summary"})
	if err != nil || !holdOut.Held || !strings.Contains(holdOut.Receipt, "Owner archive") {
		t.Fatalf("expected wider session note held in Owner archive, got %+v, %v", holdOut, err)
	}

	// 6c. metadata-only -> skipped!
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "metadata-only")
	dest, err = archiveSessionTranscript(c, st, "live-sess-meta", txFile, route.CanonicalRepoID)
	if err != nil || dest != "skipped:metadata-only" {
		t.Fatalf("metadata-only expected skipped, got %q, %v", dest, err)
	}
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "full")

	// 6d. Detached session share -> agents-doc/v1 with ZERO sharedTo / sharedFrom!
	sharedID, err := shareSession(c, st, eqRowAfter, teamSp, false)
	if err != nil {
		t.Fatalf("shareSession failed: %v", err)
	}
	sharedRow, err := c.GetObject(teamSp.Id, sharedID)
	if err != nil {
		t.Fatal(err)
	}
	if !teamSp.isA(sharedRow, "doc") {
		t.Fatalf("expected detached share to be agents-doc/v1, got %+v", sharedRow["any"])
	}
	eqRowPostShare := sessionById(c, privSp, "live-sess-eq")
	if strOf(eqRowPostShare, privSp.owner("session"), privSp.prop("session", "sharedTo")) != "" {
		t.Fatalf("D3 violation: sharedTo link was written on private session")
	}

	// 7. MCP stdio JSON-RPC round-trips against live any v0.7.3!
	mcpSrv := &MCPServer{Client: c, State: st, Cwd: repoDir}
	var inBuf, outBuf bytes.Buffer
	sendRPC := func(id int, method string, params any) {
		b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
		inBuf.Write(b)
		inBuf.WriteByte('\n')
	}
	sendRPC(1, "initialize", map[string]any{})
	sendRPC(2, "tools/list", map[string]any{})
	sendRPC(3, "tools/call", map[string]any{"name": "context", "arguments": map[string]any{"scope": "project"}})
	sendRPC(4, "tools/call", map[string]any{"name": "read", "arguments": map[string]any{"ref": d2Out.Ref}})
	sendRPC(5, "tools/call", map[string]any{"name": "ask", "arguments": map[string]any{"question": "Why commas?"}})
	sendRPC(6, "tools/call", map[string]any{"name": "context", "arguments": map[string]any{"session": "bogus-token"}})

	if err := mcpSrv.ServeStdio(&inBuf, &outBuf); err != nil {
		t.Fatalf("MCP ServeStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	if len(lines) != 6 {
		t.Fatalf("expected 6 JSON-RPC responses, got %d:\n%s", len(lines), outBuf.String())
	}
	// Check context response (#3): contains D2 + Untracked warning!
	var r3 map[string]any
	_ = json.Unmarshal([]byte(lines[2]), &r3)
	txt3 := r3["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt3, "Untracked · recheck before use") || !strings.Contains(txt3, "Switch TSV separator to commas") {
		t.Fatalf("unexpected MCP context reply: %s", txt3)
	}
	// Check read response (#4): shows D2 current applicability!
	var r4 map[string]any
	_ = json.Unmarshal([]byte(lines[3]), &r4)
	txt4 := r4["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt4, "accepted · current") {
		t.Fatalf("unexpected MCP read reply: %s", txt4)
	}
	// Check ask response (#5): safe "no answer"!
	var r5 map[string]any
	_ = json.Unmarshal([]byte(lines[4]), &r5)
	txt5 := r5["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(txt5, "no answer") {
		t.Fatalf("unexpected MCP ask reply: %s", txt5)
	}
	// Check invalid token response (#6): isError == true!
	var r6 map[string]any
	_ = json.Unmarshal([]byte(lines[5]), &r6)
	if isErr, _ := r6["result"].(map[string]any)["isError"].(bool); !isErr {
		t.Fatalf("expected MCP invalid token to fail with isError=true: %s", lines[5])
	}

	// 8. Smoke P2 (multi-repo same-space digest isolation) & Smoke F1 (same-term second owner write)!
	otherRepo := filepath.Join(sandbox, "other-repo")
	if err := os.MkdirAll(otherRepo, 0o755); err != nil {
		t.Fatal(err)
	}
	runGitOther := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", otherRepo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@e.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@e.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git other %v: %v\n%s", args, err, string(out))
		}
	}
	runGitOther("init")
	runGitOther("commit", "--allow-empty", "-m", "init")
	otherRoute, err := BindProjectRepoWithKey(c, st, teamSp, otherRepo, "other-repo", nil, true)
	if err != nil || !strings.HasPrefix(otherRoute.CanonicalRepoID, "local:") {
		t.Fatalf("bind other repo failed: %+v, %v", otherRoute, err)
	}
	otherDec, err := ConnectRecord(c, st, nil, RecordArgs{
		Kind:    "decision",
		Title:   "Other repo uses pipes",
		Summary: "Pipes in the other repo.",
		Body:    "Other repo uses |.",
		Scope:   "project",
		Cwd:     otherRepo,
		Key:     "export.separator",
		Fields:  map[string]any{"area": "export"},
	})
	if err != nil {
		t.Fatalf("propose other repo decision failed: %v", err)
	}
	if _, _, _, err := CommitReview(c, st, "", otherDec.Ref, pureengine.ReviewActionAccept, "approved pipes"); err != nil {
		t.Fatalf("accept other repo decision failed: %v", err)
	}
	// Default unscoped ConnectContext (as invoked by session.start and compact) in repoDir
	// MUST include repoDir's D2 ("commas") and MUST NOT leak otherRepo's "Other repo uses pipes"!
	ctxDefault, err := ConnectContext(c, st, nil, ContextArgs{Cwd: repoDir})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ctxDefault.Text, "Switch TSV separator to commas") {
		t.Fatalf("default digest missing own repo Decision:\n%s", ctxDefault.Text)
	}
	if strings.Contains(ctxDefault.Text, "Other repo uses pipes") {
		t.Fatalf("P2 violation: default digest leaked other repo Decision:\n%s", ctxDefault.Text)
	}

	// Smoke F1: a second same-term owner write updating repoIds with an alias MUST keep routing working!
	if err := reviewConfirmTerms(c, st, []string{
		"--space", teamSp.Name,
		"--project", "Export",
		"--repo-ids", route.CanonicalRepoID + ",https://git.example:8443/team/Export-Alias.git",
	}); err != nil {
		t.Fatalf("same-term second confirm-terms failed: %v", err)
	}
	resolvedAfterF1, err := ResolveProjectRoute(c, st, repoDir, "")
	if err != nil || resolvedAfterF1.Space.Id != teamSp.Id {
		dDiag, _, _ := ProjectSpaces(c, st, ProjectOptions{Spaces: []*Space{teamSp}, RepoQuery: route.CanonicalRepoID})
		whDiag, _ := fetchObjectWireHistory(c, teamSp.Id, route.ProjectID, false)
		bWH, _ := json.Marshal(whDiag.EffectDiffs)
		bR, _ := json.Marshal(dDiag.Routing)
		t.Fatalf("F1 violation: ResolveProjectRoute failed after same-term alias update: %+v, %v\nrouting=%s\nprojDiffs=%s", resolvedAfterF1, err, string(bR), string(bWH))
	}
}
