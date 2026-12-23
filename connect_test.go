package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anyproto/any-agents/internal/pureengine"
)

func TestD4CanonicalRepoIDs(t *testing.T) {
	// 1. Network origin URL normalization: lowercase host, preserve non-default ports,
	//    preserve case-sensitive path, strip credentials/query/fragment/.git, drop default port only.
	cases := []struct {
		raw  string
		want string
		ok   bool
	}{
		{"https://GitHub.COM/AnyProto/Any-Agents.git", "github.com/AnyProto/Any-Agents", true},
		{"https://github.com:443/AnyProto/Any-Agents.git", "github.com/AnyProto/Any-Agents", true},
		{"git@GITHUB.COM:AnyProto/Any-Agents.git", "github.com/AnyProto/Any-Agents", true},
		{"ssh://git@github.com:22/AnyProto/Any-Agents.git", "github.com/AnyProto/Any-Agents", true},
		{"https://user:secret@git.example:8443/Team/Export.git?ref=main#top", "git.example:8443/Team/Export", true},
		{"https://git.example:9443/Team/Export.git", "git.example:9443/Team/Export", true},
		{"ssh://git@git.example:2222/Team/Export.git", "git.example:2222/Team/Export", true},
		{"http://git.example:80/Team/Export/", "git.example/Team/Export", true},
		{"git://git.example:9418/Team/Export.git", "git.example/Team/Export", true},
		{"/Users/alice/repos/local-only", "", false},
		{"file:///Users/alice/repos/local-only", "", false},
		{"./relative/repo", "", false},
	}
	for _, tc := range cases {
		got, ok := NormalizeNetworkOrigin(tc.raw)
		if ok != tc.ok || got != tc.want {
			t.Errorf("NormalizeNetworkOrigin(%q) = (%q, %v); want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
		}
	}

	// Verify non-default ports stay distinct!
	p8443, _ := NormalizeNetworkOrigin("https://git.example:8443/team/export")
	p9443, _ := NormalizeNetworkOrigin("https://git.example:9443/team/export")
	if p8443 == p9443 {
		t.Fatalf("non-default ports collided: %q == %q", p8443, p9443)
	}

	// 2. Local no-remote git repo with linked worktree + extensions.worktreeConfig=true [H8].
	base := t.TempDir()
	mainDir := filepath.Join(base, "my-export-repo")
	wtDir := filepath.Join(base, "wt-feature-branch")
	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
		}
	}
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(mainDir, "init")
	if err := os.WriteFile(filepath.Join(mainDir, "README.md"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(mainDir, "add", "README.md")
	runGit(mainDir, "commit", "-m", "init")
	runGit(mainDir, "config", "extensions.worktreeConfig", "true")
	runGit(mainDir, "worktree", "add", "-b", "feat", wtDir)

	// Hook call (createLocalID=false) must NEVER create an ID!
	riHook, err := ResolveCanonicalRepo(wtDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if !riHook.IsGit || riHook.CanonicalID != "" {
		t.Fatalf("hook created local repo id or missed git: %+v", riHook)
	}
	if riHook.DisplayName == ".git" || riHook.DisplayName != "my-export-repo" {
		t.Fatalf("expected display name my-export-repo (never .git), got %q", riHook.DisplayName)
	}

	// Explicit bind/record (createLocalID=true) creates random ID in shared git config!
	riWt, err := ResolveCanonicalRepo(wtDir, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(riWt.CanonicalID, "local:") {
		t.Fatalf("expected local:<hex> id, got %q", riWt.CanonicalID)
	}
	// Poison worktree-local config.worktree with a shadowing value: shared config MUST still win!
	runGit(wtDir, "config", "--worktree", gitRepoIDConfigKey, "local:shadow-wrong")

	riMain, err := ResolveCanonicalRepo(mainDir, false)
	if err != nil {
		t.Fatal(err)
	}
	riWtAfter, err := ResolveCanonicalRepo(wtDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if riMain.CanonicalID != riWt.CanonicalID || riWtAfter.CanonicalID != riWt.CanonicalID {
		t.Fatalf("worktree/main repo id mismatch: main=%q wt=%q wtAfter=%q", riMain.CanonicalID, riWt.CanonicalID, riWtAfter.CanonicalID)
	}

	// 3. Non-Git folder has no repo ID.
	nonGit := t.TempDir()
	riNon, err := ResolveCanonicalRepo(nonGit, true)
	if err != nil {
		t.Fatal(err)
	}
	if riNon.IsGit || riNon.CanonicalID != "" {
		t.Fatalf("non-git folder got repo id: %+v", riNon)
	}
}

func TestD17ReviewEnvGuard(t *testing.T) {
	// Clear all harness vars first.
	for _, k := range append(slices.Clone(harnessSessionEnvVars), "CLAUDECODE") {
		t.Setenv(k, "")
	}
	// Plain terminal is allowed.
	if err := checkReviewEnv(); err != nil {
		t.Fatalf("plain terminal refused: %v", err)
	}
	// CRITICAL [CC2]: mere CLAUDECODE=1 (IDE integrated terminal) MUST BE ALLOWED!
	t.Setenv("CLAUDECODE", "1")
	if err := checkReviewEnv(); err != nil {
		t.Fatalf("CLAUDECODE=1 alone was wrongly refused: %v", err)
	}
	// Every command-scoped session env var MUST be refused!
	for _, k := range harnessSessionEnvVars {
		t.Run(k, func(t *testing.T) {
			for _, other := range harnessSessionEnvVars {
				t.Setenv(other, "")
			}
			t.Setenv(k, "active-session-123")
			if err := checkReviewEnv(); err == nil {
				t.Fatalf("expected %s to refuse review", k)
			}
		})
	}
}

func TestSA4DerivedBundlesAndConnectReview(t *testing.T) {
	drafts := bundleDrafts(kindPrivate)
	// Verify SA4: all new Connect bundles set derived: true.
	for _, key := range []string{"origin", "decision", "learning", "review"} {
		d := drafts[key]
		if d == nil {
			t.Fatalf("missing bundle draft %q", key)
		}
		if !d.Derived {
			t.Errorf("bundle %s (%s) must set derived: true (SA4)", key, d.Id)
		}
	}
	// Verify SA1: mp.session/v1 is NOT auto-installed.
	for key, d := range drafts {
		if d.Id == "mp.session/v1" {
			t.Fatalf("SA1 violation: mp.session/v1 should not be auto-installed (key=%s)", key)
		}
	}
	// Verify S4 fields on agents-session/v1 and agents-project/v1.
	hasProp := func(b *BundleEnsure, xkey string) bool {
		for _, p := range b.Properties {
			if p.XKey == xkey {
				return true
			}
		}
		return false
	}
	for _, k := range []string{"model", "tokensIn", "tokensOut", "toolCalls"} {
		if !hasProp(drafts["session"], k) {
			t.Errorf("agents-session/v1 missing S4 prop %q", k)
		}
	}
	for _, k := range []string{"ownerTerm", "repoIds", "reviewers", "authors"} {
		if !hasProp(drafts["project"], k) {
			t.Errorf("agents-project/v1 missing S4 prop %q", k)
		}
	}

	// Verify connect-review/v1 runtime dataset has idRule=auto, deleteBy=none, mutableBy=never, stamped reviewer/recordedAt.
	rev := drafts["review"]
	if !rev.Hidden || rev.Collection || len(rev.Parts) != 1 {
		t.Fatalf("unexpected connect-review/v1 shape: %+v", rev)
	}
	ds := rev.Parts[0]["datasets"].([]any)[0].(map[string]any)
	if ds["idRule"] != "auto" || ds["deleteBy"] != "none" {
		t.Fatalf("connect-review/v1 dataset rules = idRule:%v deleteBy:%v; want auto/none", ds["idRule"], ds["deleteBy"])
	}
	fields := ds["fields"].([]any)
	sawReviewerStamp, sawRecordedAtStamp := false, false
	for _, rawF := range fields {
		f := rawF.(map[string]any)
		switch f["key"] {
		case "reviewer":
			if f["stamp"] != "creator" {
				t.Errorf("reviewer stamp = %v, want creator", f["stamp"])
			}
			sawReviewerStamp = true
		case "recordedAt":
			if f["stamp"] != "createTime" {
				t.Errorf("recordedAt stamp = %v, want createTime", f["stamp"])
			}
			sawRecordedAtStamp = true
		default:
			if f["mutableBy"] != "never" {
				t.Errorf("field %v mutableBy = %v, want never", f["key"], f["mutableBy"])
			}
		}
	}
	if !sawReviewerStamp || !sawRecordedAtStamp {
		t.Fatalf("missing server stamps on connect-review/v1: reviewer=%v recordedAt=%v", sawReviewerStamp, sawRecordedAtStamp)
	}

	// Verify writeConnectReviewRecord uses id:"" + upsert:true on POST .../modify!
	var gotBody map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		_ = json.NewEncoder(w).Encode(map[string]any{"changeId": "cid-auto-1", "recordIds": []string{"cid-auto-1"}})
	})
	sp := &Space{Id: "sp1", Name: "Team", Bundles: map[string]*BundleState{
		"review": {RootId: "rev-root", Collections: map[string]string{dsReviews: "ds-reviews"}},
	}}
	recID, err := writeConnectReviewRecord(c, sp, "obj-1", pureengine.ReviewActionAccept, "ver-1", pureengine.ReviewBasis{
		Action:         pureengine.ReviewActionAccept,
		TargetObjectID: "obj-1",
		TargetVersion:  "ver-1",
	}, pureengine.ActorHuman, "looks good")
	if err != nil || recID != "cid-auto-1" {
		t.Fatalf("writeConnectReviewRecord = %q, %v", recID, err)
	}
	recs := gotBody["records"].([]any)
	rec0 := recs[0].(map[string]any)
	if rec0["id"] != "" || rec0["upsert"] != true {
		t.Fatalf("expected id:\"\" + upsert:true for idRule:auto, got %+v", rec0)
	}

	// Verify 1-1 space ownerless rule.
	owner, is1to1 := resolveSpaceOwner(
		&SpaceInfo{Id: "s1to1", Type: "any.onetoone", Author: "peer-account-id", OwnRole: "writer"},
		[]Member{{Identity: "me", Permission: "writer", Status: "active"}, {Identity: "peer-account-id", Permission: "writer", Status: "active"}},
	)
	if !is1to1 || owner != "" {
		t.Fatalf("1-1 space must be ownerless (ignore SpaceInfo.author!): owner=%q is1to1=%v", owner, is1to1)
	}
}

func TestD3RoutingAndAllowlist(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	t.Setenv("ANY_CONNECT_SEAT_REACH", "")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "")

	// 1. Live sessionStart writes NO cwd, NO host, NO "Started ... on <host> in <cwd>" body!
	var mu sync.Mutex
	var reqBodies []string
	var uploadedSpaces []string
	var transcriptPropSpaces []string

	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		reqBodies = append(reqBodies, r.Method+" "+r.URL.Path+" "+string(b))
		switch {
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/oa-space"):
			_, _ = w.Write([]byte(`{"id":"oa-space","name":"Owner archive","ownRole":"owner"}`))
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/oa-space/members"):
			_, _ = w.Write([]byte(`{"members":[{"identity":"owner-1","permission":"owner","status":"active"}]}`))
		case r.Method == "POST" && strings.Contains(r.URL.Path, "/files"):
			parts := strings.Split(r.URL.Path, "/")
			uploadedSpaces = append(uploadedSpaces, parts[3])
			_ = json.NewEncoder(w).Encode(map[string]any{"fileId": "file-gz-1"})
		case r.Method == "POST" && strings.Contains(r.URL.Path, "/properties/") && strings.Contains(string(b), "p-transcript"):
			parts := strings.Split(r.URL.Path, "/")
			transcriptPropSpaces = append(transcriptPropSpaces, parts[3])
			_, _ = w.Write([]byte(`{}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/objects/query"):
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{
				map[string]any{"id": "sess-obj-1", "any": map[string]any{"name": "session", "collections": []any{"sess-coll"}}, "sess-coll": map[string]any{"p-sid": "s1"}},
			}})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/objects"):
			_ = json.NewEncoder(w).Encode(map[string]any{"objectId": "new-obj-1"})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/bundles/agents%2Fv1/children"):
			_ = json.NewEncoder(w).Encode(map[string]any{"objectId": "proj-obj-1"})
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/objects/proj-obj-1"):
			_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{"id": "proj-obj-1", "any": map[string]any{"name": "demo"}}})
		case r.Method == "GET" && r.URL.Path == "/v1/spaces":
			_ = json.NewEncoder(w).Encode(map[string]any{"spaces": []any{
				map[string]any{"id": "oa-space", "name": ownerArchiveSpaceName, "ownRole": "owner"},
			}})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	st := &State{Identity: "me", Private: "priv-space", OwnerArchive: "oa-space"}
	priv := st.addSpace("priv-space", "Agents", kindPrivate)
	priv.Usecases["collections"] = true
	priv.SetupVersion = setupVersion
	priv.bundle("session").RootId = "sess-coll"
	priv.bundle("session").Props = map[string]string{
		"sessionId": "p-sid", "status": "p-status", "startedAt": "p-startedAt", "tool": "p-tool",
		"toolVersion": "p-toolVer", "owner": "p-owner", "project": "p-project", "machine": "p-machine",
		"cwd": "p-cwd", "host": "p-host", "transcript": "p-transcript", "terminal": "p-terminal", "collabs": "p-collabs",
	}
	oa := st.addSpace("oa-space", ownerArchiveSpaceName, kindOwnerArchive)
	oa.Usecases["collections"] = true
	oa.SetupVersion = setupVersion
	oa.bundle("session").RootId = "sess-coll"
	oa.bundle("session").Props = map[string]string{"sessionId": "p-sid", "status": "p-status", "transcript": "p-transcript", "tool": "p-tool", "owner": "p-owner", "endedAt": "p-endedAt"}
	for _, bn := range bundleNames {
		if !optionalBundles[bn] && !oa.has(bn) {
			oa.bundle(bn).RootId = "oa-" + bn
		}
		if !optionalBundles[bn] && !priv.has(bn) {
			priv.bundle(bn).RootId = "priv-" + bn
		}
	}

	// Test new session creation (query returns empty so it creates):
	createClient := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqBodies = append(reqBodies, r.Method+" "+r.URL.Path+" "+string(b))
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/objects/query"):
			_, _ = w.Write([]byte(`{"records":[]}`))
		case strings.HasSuffix(r.URL.Path, "/objects"):
			_, _ = w.Write([]byte(`{"objectId":"new-sess-1"}`))
		case strings.Contains(r.URL.Path, "/children"):
			_, _ = w.Write([]byte(`{"objectId":"proj-obj-1"}`))
		case r.Method == "GET" && strings.Contains(r.URL.Path, "/objects/proj-obj-1"):
			_, _ = w.Write([]byte(`{"record":{"id":"proj-obj-1","any":{"name":"demo"}}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	if _, err := sessionStart(createClient, st, &claudeTool{}, "s-new", "/secret/local/checkout/path", "startup"); err != nil {
		t.Fatal(err)
	}
	for _, req := range reqBodies {
		if strings.Contains(req, "/secret/local/checkout/path") || strings.Contains(req, `"p-cwd"`) || strings.Contains(req, `"p-host"`) || strings.Contains(req, "Started ") {
			t.Fatalf("D3 leak in sessionStart request: %s", req)
		}
	}

	// 2. Transcript routing: equal-reach -> Agents; wider -> Owner archive (Agents transcript UNSET!); metadata-only -> skipped!
	tf := filepath.Join(t.TempDir(), "t.jsonl")
	sampleJSONL := "{\"model\":\"claude-sonnet-4\",\"usage\":{\"input_tokens\":120,\"output_tokens\":45}}\n{\"usage\":{\"input_tokens\":80,\"output_tokens\":30}}\n"
	if err := os.WriteFile(tf, []byte(sampleJSONL), 0o600); err != nil {
		t.Fatal(err)
	}
	// Verify parseTranscriptUsage!
	u := parseTranscriptUsage(tf)
	if u.Model != "claude-sonnet-4" || u.TokensIn != 200 || u.TokensOut != 75 {
		t.Fatalf("parseTranscriptUsage = %+v; want model=claude-sonnet-4 in=200 out=75", u)
	}

	// Case A: Equal-reach seat (default transcript: full) -> Owner archive ONLY (522e1e2 unified archive; Agents transcript stays unset)!
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "full")
	dest, err := archiveSessionTranscript(c, st, "s1", tf, "github.com/org/repo")
	if err != nil || dest != ownerArchiveSpaceName {
		t.Fatalf("equal-reach archiveSessionTranscript = %q, %v; want %s", dest, err, ownerArchiveSpaceName)
	}
	if slices.Contains(uploadedSpaces, "priv-space") || slices.Contains(transcriptPropSpaces, "priv-space") {
		t.Fatalf("equal-reach seat leaked outside Owner archive: uploads=%v props=%v", uploadedSpaces, transcriptPropSpaces)
	}
	if !slices.Contains(uploadedSpaces, "oa-space") || !slices.Contains(transcriptPropSpaces, "oa-space") {
		t.Fatalf("expected upload + transcript prop in oa-space, got uploads=%v props=%v", uploadedSpaces, transcriptPropSpaces)
	}

	// Case B: Wider seat -> Owner archive ONLY (Agents transcript stays unset)!
	uploadedSpaces = nil
	transcriptPropSpaces = nil
	t.Setenv("ANY_CONNECT_SEAT_REACH", "wider")
	dest, err = archiveSessionTranscript(c, st, "s1-w", tf, "github.com/org/repo")
	if err != nil || dest != ownerArchiveSpaceName {
		t.Fatalf("wider archiveSessionTranscript = %q, %v; want Owner archive", dest, err)
	}
	if slices.Contains(uploadedSpaces, "priv-space") || slices.Contains(transcriptPropSpaces, "priv-space") {
		t.Fatalf("wider seat leaked outside Owner archive: uploads=%v props=%v", uploadedSpaces, transcriptPropSpaces)
	}
	if !slices.Contains(uploadedSpaces, "oa-space") || !slices.Contains(transcriptPropSpaces, "oa-space") {
		t.Fatalf("expected upload + transcript prop in oa-space, got uploads=%v props=%v", uploadedSpaces, transcriptPropSpaces)
	}

	// Case C: Global metadata-only -> skipped!
	uploadedSpaces = nil
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "metadata-only")
	dest, err = archiveSessionTranscript(c, st, "s1-meta", tf, "github.com/org/repo")
	if err != nil || dest != "skipped:metadata-only" || len(uploadedSpaces) != 0 {
		t.Fatalf("metadata-only archiveSessionTranscript = %q, %v, uploads=%v", dest, err, uploadedSpaces)
	}

	// Case D: Per-repo metadata-only overrides global full!
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "full")
	cfg := loadConnectConfig()
	cfg.RepoTranscriptModes["github.com/org/secret-repo"] = "metadata-only"
	if err := saveConnectConfig(cfg); err != nil {
		t.Fatal(err)
	}
	dest, err = archiveSessionTranscript(c, st, "s1-secret", tf, "github.com/org/secret-repo")
	if err != nil || dest != "skipped:metadata-only" || len(uploadedSpaces) != 0 {
		t.Fatalf("per-repo metadata-only failed: %q, %v, uploads=%v", dest, err, uploadedSpaces)
	}

	// Verify 409 local.disabled fails closed on holdPrivateWrite!
	disabledClient := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/local") {
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"error":{"code":"local.disabled","message":"local store disabled"}}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	if _, _, err := holdPrivateWrite(disabledClient, st, "session", "note", "secret", "s1"); err == nil || !strings.Contains(err.Error(), "local.disabled") {
		t.Fatalf("expected 409 local.disabled to refuse held write, got %v", err)
	}
}

func TestD5D6DecisionValidation(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")

	var mu sync.Mutex
	// Dynamic custom collection properties (to verify D6 live refresh without restart!)
	customProps := []PropertyInfo{
		{Id: "p-sev", XKey: "severity", Kind: "array", XFormat: map[string]any{"options": map[string]any{"low": map[string]any{}, "high": map[string]any{}}}},
	}
	decProps := []PropertyInfo{
		{Id: "d-status", XKey: "status", Kind: "array", XFormat: map[string]any{"options": map[string]any{"proposed": map[string]any{}, "accepted": map[string]any{}, "superseded": map[string]any{}, "rejected": map[string]any{}}}},
		{Id: "d-area", XKey: "area", Kind: "array", XFormat: map[string]any{"options": map[string]any{"export": map[string]any{}, "storage": map[string]any{}}}},
		{Id: "d-repo", XKey: "repo", Kind: "string"},
		{Id: "d-key", XKey: "key", Kind: "string"},
		{Id: "d-sup", XKey: "supersedes", Kind: "array"},
	}
	existingDecisions := []map[string]any{
		{
			"id":  "dec-existing-A",
			"any": map[string]any{"name": "Rule A", "collections": []any{"dec-coll"}},
			"dec-coll": map[string]any{
				"d-status": []any{"accepted"},
				"d-area":   []any{"export"},
				"d-repo":   "github.com/org/export",
				"d-key":    "export.sep",
				"d-sup":    []any{"any://dec-existing-B"},
			},
		},
		{
			"id":  "dec-existing-B",
			"any": map[string]any{"name": "Rule B", "collections": []any{"dec-coll"}},
			"dec-coll": map[string]any{
				"d-status": []any{"accepted"},
				"d-area":   []any{"storage"},
				"d-repo":   "github.com/org/export",
				"d-key":    "storage.wal",
			},
		},
	}

	created := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "GET" && (strings.HasSuffix(r.URL.Path, "/bundles/mp.decision/v1") || strings.HasSuffix(r.URL.EscapedPath(), "/bundles/mp.decision%2Fv1")):
			_ = json.NewEncoder(w).Encode(map[string]any{"bundle": map[string]any{"id": "mp.decision/v1", "rootId": "dec-coll"}})
		case r.Method == "GET" && (strings.HasSuffix(r.URL.Path, "/bundles/custom.incident/v1") || strings.HasSuffix(r.URL.EscapedPath(), "/bundles/custom.incident%2Fv1")):
			_ = json.NewEncoder(w).Encode(map[string]any{"bundle": map[string]any{"id": "custom.incident/v1", "rootId": "custom-coll"}})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/collections/dec-coll/properties"):
			_ = json.NewEncoder(w).Encode(map[string]any{"properties": decProps})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/collections/custom-coll/properties"):
			_ = json.NewEncoder(w).Encode(map[string]any{"properties": customProps})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/spaces/team"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "team", "name": "Team Agents", "ownRole": "owner"})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/spaces/team/members"):
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []any{
				map[string]any{"identity": "me", "permission": "owner", "status": "active"},
				map[string]any{"identity": "teammate", "permission": "writer", "status": "active"},
			}})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/objects/query"):
			_ = json.NewEncoder(w).Encode(map[string]any{"records": existingDecisions})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/objects"):
			created++
			_ = json.NewEncoder(w).Encode(map[string]any{"objectId": "fresh-id-" + string(rune('0'+created))})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	st := &State{Identity: "me", Private: "priv"}
	team := st.addSpace("team", "Team Agents", kindCollab)
	team.Usecases["collections"] = true
	team.SetupVersion = setupVersion
	team.bundle("decision").RootId = "dec-coll"
	team.bundle("decision").Props = map[string]string{"status": "d-status", "area": "d-area", "repo": "d-repo", "key": "d-key", "supersedes": "d-sup"}
	team.bundle("origin").RootId = "orig-coll"
	team.bundle("origin").Props = map[string]string{"actor": "o-actor", "harness": "o-harness", "seat": "o-seat", "sessionKey": "o-sk"}

	// D5: agent attempting status=accepted on shared Decision MUST fail!
	_, err := ConnectRecord(c, st, nil, RecordArgs{
		Kind:   "decision",
		Title:  "Use tabs",
		Space:  "team",
		Fields: map[string]any{"status": "accepted", "area": "export"},
	})
	if err == nil || !strings.Contains(err.Error(), "D5") {
		t.Fatalf("expected D5 error for accepted shared decision, got %v", err)
	}

	// D5: cross-scope supersedes (export -> storage) MUST fail!
	_, err = ConnectRecord(c, st, nil, RecordArgs{
		Kind:   "decision",
		Title:  "Bad cross-scope",
		Space:  "team",
		Fields: map[string]any{"area": "export", "supersedes": []string{"dec-existing-B"}},
	})
	if err == nil || !strings.Contains(err.Error(), "cross-scope") {
		t.Fatalf("expected cross-scope supersedes error, got %v", err)
	}

	// D6: unknown field on decision MUST fail with valid fields + example!
	_, err = ConnectRecord(c, st, nil, RecordArgs{
		Kind:   "decision",
		Title:  "Bad field",
		Space:  "team",
		Fields: map[string]any{"bogusField": "x"},
	})
	if err == nil || !strings.Contains(err.Error(), "valid fields") {
		t.Fatalf("expected D6 valid fields error, got %v", err)
	}

	// D6: invalid choice option on custom bundle fails, then succeeds immediately after live schema grows!
	_, err = ConnectRecord(c, st, nil, RecordArgs{
		Kind:   "custom.incident/v1",
		Title:  "Outage",
		Space:  "team",
		Fields: map[string]any{"severity": "critical"},
	})
	if err == nil || !strings.Contains(err.Error(), "invalid choice") {
		t.Fatalf("expected D6 invalid choice error, got %v", err)
	}
	// Simulate another client adding "critical" choice under the SAME bundle id without restarting!
	mu.Lock()
	customProps[0].XFormat["options"].(map[string]any)["critical"] = map[string]any{}
	mu.Unlock()
	out, err := ConnectRecord(c, st, nil, RecordArgs{
		Kind:   "custom.incident/v1",
		Title:  "Outage",
		Space:  "team",
		Fields: map[string]any{"severity": "critical"},
	})
	if err != nil || !strings.Contains(out.Receipt, "Team Agents (2 members)") {
		t.Fatalf("expected live D6 refresh to succeed with audience receipt, got out=%+v err=%v", out, err)
	}

	// Shared Decision create succeeds as proposed with destination + audience!
	dOut, err := ConnectRecord(c, st, nil, RecordArgs{
		Kind:   "decision",
		Title:  "Use tabs",
		Space:  "team",
		Key:    "export.sep",
		Fields: map[string]any{"area": "export"},
	})
	if err != nil || dOut.Status != "proposed" || !strings.Contains(dOut.Receipt, "Team Agents (2 members)") {
		t.Fatalf("shared decision propose = %+v, %v", dOut, err)
	}
}

func TestMCP6ToolsAndCallerBinding(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	// CRITICAL [CC2]: Set CLAUDE_CODE_SESSION_ID in MCP startup env and prove it is IGNORED as caller proof!
	t.Setenv("CLAUDE_CODE_SESSION_ID", "startup-env-session-must-be-ignored")

	var mu sync.Mutex
	localDocs := map[string]map[string]any{
		"rootA": {
			"id":            "rootA",
			"seatId":        currentSeatID(),
			"rootSessionId": "rootA",
			"sessionToken":  "tok-A",
			"closed":        false,
		},
		"rootClosed": {
			"id":            "rootClosed",
			"seatId":        currentSeatID(),
			"rootSessionId": "rootClosed",
			"sessionToken":  "tok-closed",
			"closed":        true,
		},
		"rootOtherSeat": {
			"id":            "rootOtherSeat",
			"seatId":        "other-seat@other-host",
			"rootSessionId": "rootOtherSeat",
			"sessionToken":  "tok-other-seat",
			"closed":        false,
		},
	}

	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		switch {
		case r.URL.Path == "/v1/local/collections":
			_, _ = w.Write([]byte(`{}`))
		case r.URL.Path == "/v1/local/query":
			var req struct {
				Coll   localCollRef   `json:"coll"`
				Filter map[string]any `json:"filter"`
			}
			_ = json.Unmarshal(b, &req)
			var recs []map[string]any
			if req.Coll.Name == localCollConversation {
				wantTok, _ := req.Filter["sessionToken"].(string)
				for _, doc := range localDocs {
					if wantTok == "" || doc["sessionToken"] == wantTok {
						recs = append(recs, doc)
					}
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"records": recs})
		case r.URL.Path == "/v1/local/get":
			var req struct {
				Coll localCollRef `json:"coll"`
				Id   string       `json:"id"`
			}
			_ = json.Unmarshal(b, &req)
			if req.Coll.Name == localCollConversation {
				if doc, ok := localDocs[req.Id]; ok {
					_ = json.NewEncoder(w).Encode(map[string]any{"record": doc})
					return
				}
			}
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":"local.not_found","message":"not found"}}`))
		case r.URL.Path == "/v1/local/upsert":
			var req struct {
				Coll localCollRef     `json:"coll"`
				Docs []map[string]any `json:"docs"`
			}
			_ = json.Unmarshal(b, &req)
			if req.Coll.Name == localCollConversation {
				for _, d := range req.Docs {
					if id, _ := d["id"].(string); id != "" {
						localDocs[id] = d
					}
				}
			}
			_, _ = w.Write([]byte(`{}`))
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/spaces/priv"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "priv", "name": "Agents", "ownRole": "owner"})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/spaces/priv/members"):
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []any{map[string]any{"identity": "me", "permission": "owner", "status": "active"}}})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/objects/query"):
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}, "storeEpoch": "ep1"})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})

	st := &State{Identity: "me", Private: "priv"}
	priv := st.addSpace("priv", "Agents", kindPrivate)
	priv.Usecases["collections"] = true
	priv.SetupVersion = setupVersion
	for _, bn := range bundleNames {
		if !optionalBundles[bn] {
			priv.bundle(bn).RootId = "r-" + bn
		}
	}

	srv := &MCPServer{Client: c, State: st, Cwd: t.TempDir()}

	rpc := func(method string, params any) map[string]any {
		t.Helper()
		req, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
		raw, ok := srv.HandleMessage(req)
		if !ok {
			t.Fatalf("no reply for %s", method)
		}
		var out map[string]any
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// 1. tools/list exposes exact 6 operations.
	tl := rpc("tools/list", nil)["result"].(map[string]any)["tools"].([]any)
	var names []string
	for _, item := range tl {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	wantTools := []string{"context", "search", "read", "record", "collab", "ask"}
	if !slices.Equal(names, wantTools) {
		t.Fatalf("tools/list = %v; want %v", names, wantTools)
	}

	callTool := func(name string, args map[string]any) (string, bool) {
		res := rpc("tools/call", map[string]any{"name": name, "arguments": args})["result"].(map[string]any)
		txt := res["content"].([]any)[0].(map[string]any)["text"].(string)
		isErr, _ := res["isError"].(bool)
		return txt, isErr
	}

	// 2. Without host proof (even with CLAUDE_CODE_SESSION_ID in env and valid tok-A!), context MUST be marked Untracked!
	txt, isErr := callTool("context", map[string]any{"session": "tok-A"})
	if isErr || !strings.Contains(txt, "Untracked · recheck before use") {
		t.Fatalf("expected Untracked context without host proof, got isErr=%v txt=%q", isErr, txt)
	}

	// 3. Untracked short handle read MUST be refused (D9)!
	txt, isErr = callTool("read", map[string]any{"ref": "abc12"})
	if !isErr || !strings.Contains(txt, "untracked") {
		t.Fatalf("expected untracked short handle refusal, got isErr=%v txt=%q", isErr, txt)
	}

	// 4. Untracked record kind=session MUST be refused!
	txt, isErr = callTool("record", map[string]any{"kind": "session", "body": "summary", "session": "tok-A"})
	if !isErr || !strings.Contains(txt, "host-verified root") {
		t.Fatalf("expected untracked session note refusal, got isErr=%v txt=%q", isErr, txt)
	}

	// 5. Invalid, closed, and cross-seat tokens MUST be rejected even on reads!
	for _, badTok := range []string{"tok-nonexistent", "tok-closed", "tok-other-seat"} {
		txt, isErr = callTool("context", map[string]any{"session": badTok})
		if !isErr {
			t.Fatalf("expected bad token %q to fail on read, got %q", badTok, txt)
		}
	}

	// 6. Conflicting token (host proves rootB while caller passes rootA's live token) MUST fail even on reads!
	srv.HostProofFn = func(_ map[string]any) *CallerProof {
		return &CallerProof{VerifiedRoot: true, RootID: "rootB", SeatID: currentSeatID()}
	}
	txt, isErr = callTool("context", map[string]any{"session": "tok-A"})
	if !isErr || !strings.Contains(txt, "conflicting session token") {
		t.Fatalf("expected conflicting token refusal, got isErr=%v txt=%q", isErr, txt)
	}

	// 7. Verified child caller MUST be refused record kind=session!
	srv.HostProofFn = func(_ map[string]any) *CallerProof {
		return &CallerProof{VerifiedRoot: false, RootID: "rootA", IsChild: true, ChildID: "child-1", SeatID: currentSeatID()}
	}
	txt, isErr = callTool("record", map[string]any{"kind": "session", "body": "child note", "session": "tok-A"})
	if !isErr || !strings.Contains(txt, "host-verified root") {
		t.Fatalf("expected child session note refusal, got isErr=%v txt=%q", isErr, txt)
	}

	// 8. `ask` returns "no answer" safely when no approved brief space exists (D13).
	srv.HostProofFn = nil
	txt, isErr = callTool("ask", map[string]any{"question": "Why did we pick tabs?"})
	if isErr || !strings.Contains(txt, "no answer") {
		t.Fatalf("expected safe 'no answer', got isErr=%v txt=%q", isErr, txt)
	}

	// Silence unused import check for bytes/gzip in case needed.
	var _ bytes.Buffer
	var _ *gzip.Reader
}

func TestRound2BindConfirmSeatGuards(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	t.Setenv("ANY_CONNECT_SEAT_REACH", "")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "")

	// 1. L4 NormalizeNetworkOrigin: ssh+git default port 22 & IPv6 brackets without port,
	//    and idempotence of normalizeRepoIDInput on already-canonical host:port/path and local: IDs.
	if got, ok := NormalizeNetworkOrigin("ssh+git://git@github.com:22/AnyProto/Any-Agents.git"); !ok || got != "github.com/AnyProto/Any-Agents" {
		t.Fatalf("ssh+git normalize = %q, %v", got, ok)
	}
	if got, ok := NormalizeNetworkOrigin("https://[::1]/a/b.git"); !ok || got != "[::1]/a/b" {
		t.Fatalf("IPv6 normalize = %q, %v", got, ok)
	}
	for _, tc := range [][2]string{
		{"git.example:8443/team/Export", "git.example:8443/team/Export"},
		{"[2001:db8::1]:8443/team/Export", "[2001:db8::1]:8443/team/Export"},
		{"[::1]/a/b", "[::1]/a/b"},
		{"local:deadbeef", "local:deadbeef"},
		{"https://GitHub.COM:443/AnyProto/Any-Agents.git", "github.com/AnyProto/Any-Agents"},
		{"git@github.com:AnyProto/Any-Agents.git", "github.com/AnyProto/Any-Agents"},
	} {
		if got := normalizeRepoIDInput(tc[0]); got != tc[1] {
			t.Fatalf("normalizeRepoIDInput(%q) = %q, want %q", tc[0], got, tc[1])
		}
	}

	// 2. M6: readableProjectSpaces excludes private Agents and Owner archive;
	//    BindProjectRepo and reviewConfirmTerms reject private/archive spaces and missing --space.
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	st := &State{Identity: "me", Private: "priv", OwnerArchive: "oa"}
	priv := st.addSpace("priv", "Agents", kindPrivate)
	oa := st.addSpace("oa", ownerArchiveSpaceName, kindOwnerArchive)
	team := st.addSpace("team", "Team", kindCollab)
	for _, sp := range []*Space{priv, oa, team} {
		sp.Usecases["collections"] = true
		sp.SetupVersion = setupVersion
		for _, bn := range bundleNames {
			if !optionalBundles[bn] {
				sp.bundle(bn).RootId = sp.Id + "-" + bn
			}
		}
	}
	rps := readableProjectSpaces(st)
	if len(rps) != 1 || rps[0].Id != "team" {
		t.Fatalf("readableProjectSpaces = %+v, want only [team]", rps)
	}
	if _, err := BindProjectRepo(c, st, priv, t.TempDir(), nil, true); err == nil {
		t.Fatalf("BindProjectRepo accepted private Agents space")
	}
	if _, err := BindProjectRepo(c, st, oa, t.TempDir(), nil, true); err == nil {
		t.Fatalf("BindProjectRepo accepted Owner archive space")
	}
	if err := reviewConfirmTerms(c, st, []string{"--repo-ids", "local:abc"}); err == nil {
		t.Fatalf("reviewConfirmTerms accepted missing --space")
	}
	if err := reviewConfirmTerms(c, st, []string{"--space", "Agents", "--repo-ids", "local:abc"}); err == nil {
		t.Fatalf("reviewConfirmTerms accepted private Agents space")
	}

	// 3. L6: holdPrivateWrite fails closed on non-local.disabled HTTP 500 from /v1/local.
	errClient := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v1/local") {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"db unavailable"}}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	if _, _, err := holdPrivateWrite(errClient, st, "session", "note", "secret", "s1"); err == nil {
		t.Fatalf("expected holdPrivateWrite to fail closed on /v1/local 500 error")
	}

	// 4. H2: seat CLI persists reach, transcript mode, and normalized per-repo override.
	cmdConnectSeat([]string{"--reach", "wider", "--transcript", "metadata-only", "--repo-transcript", "https://GitHub.COM:443/org/repo.git=full"})
	cfg := loadConnectConfig()
	if cfg.SeatReach != seatReachWider || !isWiderSeat() {
		t.Fatalf("seat reach after cmdConnectSeat = %q (wider=%v)", cfg.SeatReach, isWiderSeat())
	}
	if cfg.TranscriptMode != transcriptModeMeta {
		t.Fatalf("transcript mode = %q", cfg.TranscriptMode)
	}
	if got := effectiveTranscriptMode("github.com/org/repo"); got != transcriptModeFull {
		t.Fatalf("per-repo override = %q, want full", got)
	}
}

func TestLocalUpsertChunkingByCountAndBytes(t *testing.T) {
	// 1. 60 small docs split into ceil(60/25)=3 calls.
	var mu sync.Mutex
	var batchSizes []int
	var batchBytes []int
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Docs []map[string]any `json:"docs"`
		}
		_ = json.Unmarshal(raw, &req)
		mu.Lock()
		batchSizes = append(batchSizes, len(req.Docs))
		batchBytes = append(batchBytes, len(raw))
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{})
	})
	docs := make([]map[string]any, 60)
	for i := range docs {
		docs[i] = map[string]any{"id": fmt.Sprintf("doc-%02d", i), "payload": "ok"}
	}
	if err := c.LocalUpsert("space", "sp1", localCollRowCache, docs); err != nil {
		t.Fatalf("LocalUpsert 60 docs: %v", err)
	}
	if len(batchSizes) != 3 || batchSizes[0] != 25 || batchSizes[1] != 25 || batchSizes[2] != 10 {
		t.Fatalf("expected batches [25 25 10], got %v", batchSizes)
	}

	// 2. Large docs (>300 KiB total) split below 256 KiB per batch.
	batchSizes, batchBytes = nil, nil
	bigPayload := strings.Repeat("x", 90*1024)
	bigDocs := make([]map[string]any, 4)
	for i := range bigDocs {
		bigDocs[i] = map[string]any{"id": fmt.Sprintf("big-%d", i), "historyJson": bigPayload}
	}
	if err := c.LocalUpsert("space", "sp1", localCollRowCache, bigDocs); err != nil {
		t.Fatalf("LocalUpsert big docs: %v", err)
	}
	if len(batchSizes) < 2 {
		t.Fatalf("expected byte-bounded split into >=2 batches, got %v (bytes=%v)", batchSizes, batchBytes)
	}
	for i, n := range batchSizes {
		if n > localUpsertMaxDocs {
			t.Errorf("batch %d size %d exceeds %d", i, n, localUpsertMaxDocs)
		}
	}

	// 3. Single bad doc in a multi-doc chunk falls back per-doc so siblings persist.
	var savedIDs []string
	cBad := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Docs []map[string]any `json:"docs"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		for _, d := range req.Docs {
			if d["id"] == "bad" {
				w.WriteHeader(413)
				_, _ = w.Write([]byte(`{"error":{"code":"too_large","message":"doc too big"}}`))
				return
			}
		}
		for _, d := range req.Docs {
			savedIDs = append(savedIDs, d["id"].(string))
		}
		_ = json.NewEncoder(w).Encode(map[string]any{})
	})
	mixed := []map[string]any{
		{"id": "ok-1"},
		{"id": "bad"},
		{"id": "ok-2"},
	}
	if err := cBad.LocalUpsert("space", "sp1", localCollRowCache, mixed); err == nil {
		t.Fatalf("expected error from bad doc fallback")
	}
	sort.Strings(savedIDs)
	if !slices.Equal(savedIDs, []string{"ok-1", "ok-2"}) {
		t.Fatalf("expected siblings [ok-1 ok-2] persisted on fallback, got %v", savedIDs)
	}

	// 4. 409 local.disabled aborts immediately without per-doc retries.
	var disabledCalls atomic.Int32
	cDis := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		disabledCalls.Add(1)
		w.WriteHeader(409)
		_, _ = w.Write([]byte(`{"error":{"code":"local.disabled","message":"disabled"}}`))
	})
	err := cDis.LocalUpsert("space", "sp1", localCollRowCache, docs[:30])
	if !isLocalDisabled(err) {
		t.Fatalf("expected local.disabled error, got %v", err)
	}
	if disabledCalls.Load() != 1 {
		t.Fatalf("expected immediate abort on local.disabled (1 call), got %d", disabledCalls.Load())
	}
}

func TestLoadSpaceWireInputSkipsPrivateProjectsAndFlushesWaves(t *testing.T) {
	var mu sync.Mutex
	var queryFilterJSON string
	savedCache := map[string]map[string]any{}
	savedEpoch := ""
	var projectFetched atomic.Bool

	const (
		spID    = "sp-priv"
		decColl = "coll-dec"
		lrnColl = "coll-lrn"
		prjColl = "coll-prj"
	)

	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/v1/spaces/"+spID:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": spID, "name": "Agents", "ownRole": "owner"})
		case path == "/v1/spaces/"+spID+"/members":
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}})
		case path == "/v1/spaces/"+spID+"/objects/query":
			raw, _ := io.ReadAll(r.Body)
			mu.Lock()
			queryFilterJSON = string(raw)
			mu.Unlock()
			records := []map[string]any{
				{"id": "d1", "_ver": "v1", "modifiedAt": "2026-12-20T00:00:00Z", "any": map[string]any{"type": "page", "collections": []string{decColl}}},
				{"id": "d2", "_ver": "v1", "modifiedAt": "2026-12-20T00:00:00Z", "any": map[string]any{"type": "page", "collections": []string{decColl}}},
				{"id": "l1", "_ver": "v1", "modifiedAt": "2026-12-20T00:00:00Z", "any": map[string]any{"type": "page", "collections": []string{lrnColl}}},
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"records": records, "hasNext": false, "storeEpoch": "epoch-1"})
		case strings.HasPrefix(path, "/v1/spaces/"+spID+"/objects/proj-"):
			projectFetched.Store(true)
			w.WriteHeader(404)
		case strings.HasSuffix(path, "/history"):
			parts := strings.Split(path, "/")
			oid := parts[len(parts)-2]
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": []map[string]any{{"version": "v1-" + oid, "author": "me", "dataset": "objects"}}})
		case strings.HasSuffix(path, "/history/diff"):
			_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []any{}})
		case strings.Contains(path, "/history/v1-"):
			_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []any{}})
		case strings.HasPrefix(path, "/v1/spaces/"+spID+"/objects/"):
			oid := strings.TrimPrefix(path, "/v1/spaces/"+spID+"/objects/")
			_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{
				"id":        oid,
				"createdAt": map[string]any{"$date": "2026-12-20T00:00:00Z"},
				"any":       map[string]any{"type": "page", "name": "Obj " + oid, "collections": []string{decColl}},
				decColl:     map[string]any{"hugeExtraProp": strings.Repeat("Z", 4096)},
			}})
		case path == "/v1/local/collections/ensure":
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case path == "/v1/local/get":
			mu.Lock()
			ep := savedEpoch
			mu.Unlock()
			if ep == "" {
				w.WriteHeader(404)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"doc": map[string]any{"id": "epoch", "storeEpoch": ep}})
		case path == "/v1/local/query":
			mu.Lock()
			var rows []map[string]any
			for _, d := range savedCache {
				rows = append(rows, d)
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"records": rows, "hasNext": false})
		case path == "/v1/local/upsert":
			var req struct {
				Coll struct {
					Name string `json:"name"`
				} `json:"coll"`
				Docs []map[string]any `json:"docs"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if req.Coll.Name == localCollSpaceMeta {
				for _, d := range req.Docs {
					if ep, ok := d["storeEpoch"].(string); ok {
						savedEpoch = ep
					}
				}
			} else if req.Coll.Name == localCollRowCache {
				for _, d := range req.Docs {
					savedCache[d["id"].(string)] = d
				}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	})

	sp := &Space{
		Id:   spID,
		Name: "Agents",
		Kind: kindPrivate,
		Bundles: map[string]*BundleState{
			"decision": {RootId: decColl, Props: map[string]string{"status": "st", "area": "ar", "key": "ky", "repo": "rp", "supersedes": "su"}},
			"learning": {RootId: lrnColl, Props: map[string]string{"kind": "kd", "area": "ar", "key": "ky", "repo": "rp", "stale": "sl"}},
			"project":  {RootId: prjColl, Props: map[string]string{"ownerTerm": "ot", "repoIds": "ri"}},
		},
	}
	st := &State{Identity: "me", Spaces: map[string]*Space{spID: sp}}
	budget := 2
	verMeta := pureengine.VerificationMeta{
		BudgetExhaustedObjects: map[string]bool{},
		HistoryComplete:        map[string]bool{},
	}
	wire, _, _, _, disabled, budgetHit, _, err := loadSpaceWireInput(c, st, sp, true, &budget, time.Time{}, nil, &verMeta)
	if err != nil || disabled {
		t.Fatalf("loadSpaceWireInput err=%v disabled=%v", err, disabled)
	}
	if strings.Contains(queryFilterJSON, prjColl) || projectFetched.Load() {
		t.Fatalf("private space must not query/fetch ProjectCollID; query=%s", queryFilterJSON)
	}
	if !budgetHit {
		t.Fatalf("expected budgetHit=true with budget=2 and 3 objects")
	}
	if savedEpoch != "epoch-1" {
		t.Fatalf("expected storeEpoch persisted early, got %q", savedEpoch)
	}
	if len(savedCache) != 2 {
		t.Fatalf("expected 2 fetched rows flushed to cache despite budget exhaustion, got %d", len(savedCache))
	}
	// Verify snapshot compaction dropped hugeExtraProp.
	for _, dec := range wire.Decisions {
		if dec.Snapshot != nil && dec.Snapshot.Record != nil {
			if _, hasHuge := dec.Snapshot.Record[decColl]; hasHuge {
				t.Fatalf("expected compactSnapshotRecord to drop large collection property map")
			}
		}
	}
	// Second budgeted run resumes and caches the 3rd object.
	budget2 := 2
	verMeta2 := pureengine.VerificationMeta{
		BudgetExhaustedObjects: map[string]bool{},
		HistoryComplete:        map[string]bool{},
	}
	_, _, _, _, _, budgetHit2, _, err := loadSpaceWireInput(c, st, sp, true, &budget2, time.Time{}, nil, &verMeta2)
	if err != nil || budgetHit2 || len(savedCache) != 3 {
		t.Fatalf("second run err=%v budgetHit=%v cached=%d; want nil/false/3", err, budgetHit2, len(savedCache))
	}
}

func TestRecallPickVerifiedBlocksConfigFeedbackAndRanksEligibleBlocks(t *testing.T) {
	sp := &Space{
		Id:   "sp-mp",
		Name: "Shared vault",
		Kind: kindCollab,
		Bundles: map[string]*BundleState{
			"app": {
				RootId:      "app-root",
				Collections: map[string]string{dsMemories: "ds-mem", dsConfig: "ds-cfg", dsFeedback: "ds-fb"},
			},
			"decision": {RootId: "dec-coll"},
			"learning": {RootId: "lrn-coll"},
		},
	}
	derived := pureengine.DerivedState{
		Decisions: map[pureengine.ObjectRef]pureengine.DecisionView{
			{SpaceID: "sp-mp", ObjectID: "dec-withheld"}: {
				Ref:           pureengine.VersionRef{SpaceID: "sp-mp", ObjectID: "dec-withheld", Version: "v1"},
				Title:         "Withheld 0.3.0 decision",
				Applicability: pureengine.ApplicabilityWithheld,
			},
			{SpaceID: "sp-mp", ObjectID: "dec-current"}: {
				Ref:           pureengine.VersionRef{SpaceID: "sp-mp", ObjectID: "dec-current", Version: "v2"},
				Title:         "Current accepted decision",
				Applicability: pureengine.ApplicabilityCurrent,
				Subject:       pureengine.SubjectSpec{CanonicalRepoID: "github.com/anyproto/any-ui"},
			},
		},
		Learnings: map[pureengine.ObjectRef]pureengine.LearningView{
			{SpaceID: "sp-mp", ObjectID: "lrn-current"}: {
				Ref:           pureengine.VersionRef{SpaceID: "sp-mp", ObjectID: "lrn-current", Version: "v1"},
				Title:         "Current verified learning",
				Applicability: pureengine.ApplicabilityCurrent,
				Repo:          "github.com/anyproto/any-ui",
			},
		},
	}

	hits := []SearchHit{
		{Dataset: "ds-cfg", RecordId: "codex:skills:pr-test-analyzer:SKILL.md", Score: 0.98, Data: "skill noise"},
		{Dataset: "ds-fb", RecordId: "fb-1", Score: 0.97, Data: "feedback noise"},
		{Dataset: "editor_blocks", ObjectId: "dec-withheld", RecordId: "b1", Score: 0.96, Data: "withheld rule"},
		{Dataset: "editor_blocks", ObjectId: "lrn-current", RecordId: "b2", Score: 0.93, Data: "good learning"},
		{Dataset: "editor_blocks", ObjectId: "lrn-current", RecordId: "b3", Score: 0.92, Data: "duplicate block of same learning"},
		{Dataset: "editor_blocks", ObjectId: "dec-current", RecordId: "b4", Score: 0.91, Data: "good decision"},
	}

	picked := recallPickVerified(nil, sp, "any-ui", "github.com/anyproto/any-ui", hits, 0.90, map[string]bool{}, 3, &derived)
	if len(picked) != 2 {
		t.Fatalf("expected 2 verified hits [lrn-current, dec-current], got %d: %+v", len(picked), picked)
	}
	if picked[0].ObjectId != "lrn-current" || picked[1].ObjectId != "dec-current" {
		t.Fatalf("unexpected picked order/items: %+v", picked)
	}
}

func TestReviewListHumanTitlesAndAdoptLegacyBatch(t *testing.T) {
	// Clear harness session vars for human-terminal simulation (same pattern as TestVerifierD34ShareSessionDetached).
	for _, k := range harnessSessionEnvVars {
		t.Setenv(k, "")
	}

	const (
		spID    = "sp-leg"
		decColl = "coll-dec"
		revRoot = "rev-root"
		revDS   = "ds-reviews"
		oriRoot = "ori-root"
	)

	var mu sync.Mutex
	latestVer := map[string]string{
		"leg-ok":      "v2-leg-ok",
		"leg-changed": "v2-leg-changed",
		"leg-nonop":   "v3-leg-nonop",
		"leg-badlink": "v2-leg-badlink",
	}
	var writtenReviews []map[string]any
	mkHist := func(oid, ver, title, body, status string, selfLink bool) []map[string]any {
		sup := []string{}
		if selfLink {
			sup = []string{oid}
		}
		v1 := strings.Replace(ver, "v2-", "v1-", 1)
		return []map[string]any{
			{
				"version": ver, "author": "me", "dataset": "editor_blocks",
				"diff": map[string]any{"datasets": []map[string]any{{
					"dataset": "editor_blocks",
					"records": []map[string]any{{"id": "b1", "kind": "create", "fields": []map[string]any{{"path": []string{"text"}, "after": body}}}},
				}}},
			},
			{
				"version": v1, "author": "me", "dataset": "objects",
				"diff": map[string]any{"datasets": []map[string]any{{
					"dataset": "objects",
					"records": []map[string]any{{"id": oid, "kind": "create", "fields": []map[string]any{
						{"path": []string{"any", "name"}, "after": title},
						{"path": []string{"any", "description"}, "after": "Summary for " + oid},
						{"path": []string{decColl, "st"}, "after": []string{status}},
						{"path": []string{decColl, "ar"}, "after": []string{"ui"}},
						{"path": []string{decColl, "rp"}, "after": "github.com/org/repo"},
						{"path": []string{decColl, "ky"}, "after": "key-" + oid},
						{"path": []string{decColl, "su"}, "after": sup},
					}}},
				}}},
			},
		}
	}
	nonopHist := append([]map[string]any{{
		"version": "v3-leg-nonop", "author": "me", "dataset": "",
		"diff": map[string]any{"datasets": []any{}},
	}}, mkHist("leg-nonop", "v2-leg-nonop", "Non-op merge rule", "Keep operative body.", "accepted", false)...)
	histByID := map[string][]map[string]any{
		"leg-ok":      mkHist("leg-ok", "v2-leg-ok", "Use semantic tokens", "Always use tokens.", "accepted", false),
		"leg-changed": mkHist("leg-changed", "v2-leg-changed", "Pin CI actions", "Pin by SHA.", "accepted", false),
		"leg-nonop":   nonopHist,
		"leg-badlink": mkHist("leg-badlink", "v2-leg-badlink", "Self-linked rule", "Legacy cycle.", "accepted", true),
	}

	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/v1/spaces/"+spID:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": spID, "name": "Shared vault", "ownRole": "owner"})
		case path == "/v1/spaces/"+spID+"/members":
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}})
		case path == "/v1/spaces/"+spID+"/objects/query":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"records": []map[string]any{
					{"id": "leg-ok", "_ver": "v2", "any": map[string]any{"type": "page", "collections": []string{decColl}}},
					{"id": "leg-changed", "_ver": "v2", "any": map[string]any{"type": "page", "collections": []string{decColl}}},
					{"id": "leg-nonop", "_ver": "v3", "any": map[string]any{"type": "page", "collections": []string{decColl}}},
					{"id": "leg-badlink", "_ver": "v2", "any": map[string]any{"type": "page", "collections": []string{decColl}}},
				},
				"hasNext":    false,
				"storeEpoch": "ep1",
			})
		case path == "/v1/spaces/"+spID+"/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}, "hasNext": false})
		case path == "/v1/spaces/"+spID+"/modify":
			var req struct {
				Records []ModifyRecord `json:"records"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			id := fmt.Sprintf("rev-%d", len(writtenReviews)+1)
			writtenReviews = append(writtenReviews, req.Records[0].Ops[0].Value.(map[string]any))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"changeId": id, "recordIds": []string{id}})
		case strings.HasSuffix(path, "/history"):
			parts := strings.Split(path, "/")
			oid := parts[len(parts)-2]
			mu.Lock()
			cur := latestVer[oid]
			hs := histByID[oid]
			mu.Unlock()
			var changes []map[string]any
			for i, h := range hs {
				ver := h["version"].(string)
				if i == 0 && cur != "" {
					ver = cur
				}
				changes = append(changes, map[string]any{"version": ver, "author": h["author"], "dataset": h["dataset"]})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": changes})
		case strings.HasSuffix(path, "/history/diff"):
			parts := strings.Split(path, "/")
			oid := parts[len(parts)-3]
			ver := r.URL.Query().Get("version")
			for _, h := range histByID[oid] {
				if h["version"] == ver {
					_ = json.NewEncoder(w).Encode(h["diff"])
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []any{}})
		case strings.Contains(path, "/history/v1-"):
			_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []any{}})
		case strings.HasPrefix(path, "/v1/spaces/"+spID+"/objects/"):
			oid := strings.TrimPrefix(path, "/v1/spaces/"+spID+"/objects/")
			_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{
				"id": oid, "createdAt": map[string]any{"$date": "2026-12-20T00:00:00Z"},
				"any": map[string]any{"type": "page", "name": oid, "collections": []string{decColl}},
			}})
		case path == "/v1/local/get":
			w.WriteHeader(404)
		case path == "/v1/local/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}, "hasNext": false})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	})

	sp := &Space{
		Id:       spID,
		Name:     "Shared vault",
		Kind:     kindCollab,
		Usecases: map[string]bool{"collections": true},
		Bundles: map[string]*BundleState{
			"decision": {RootId: decColl, Props: map[string]string{"status": "st", "area": "ar", "key": "ky", "repo": "rp", "supersedes": "su"}},
			"origin":   {RootId: oriRoot, Props: map[string]string{"reviewBasis": "rb"}},
			"review":   {RootId: revRoot, Collections: map[string]string{dsReviews: revDS}},
		},
	}
	st := &State{Identity: "me", Spaces: map[string]*Space{spID: sp}}

	// 1. review list enriches PendingItems with human titles.
	items, _, _, err := collectReviewItems(c, st, []*Space{sp})
	if err != nil {
		t.Fatalf("collectReviewItems: %v", err)
	}
	foundTitle := false
	for _, it := range items {
		if strings.Contains(it.Ref, "leg-ok") && it.Title == "Use semantic tokens" {
			foundTitle = true
		}
	}
	if !foundTitle {
		t.Fatalf("expected human title on leg-ok review list item, got %+v", items)
	}

	// 2. collectLegacyAdoptionPlan includes clean legacy items (including leg-nonop pinned at v2) and skips malformed self-link.
	plan, err := collectLegacyAdoptionPlan(c, st, []*Space{sp}, "", 0)
	if err != nil {
		t.Fatalf("collectLegacyAdoptionPlan: %v", err)
	}
	if len(plan.Candidates) != 3 || plan.Skipped.MalformedLinks != 1 {
		t.Fatalf("expected 3 candidates & 1 malformed_link skipped, got cands=%d skipped=%+v", len(plan.Candidates), plan.Skipped)
	}
	foundNonop := false
	for _, cand := range plan.Candidates {
		if cand.ObjectID == "leg-nonop" && cand.ExactVersion == "v2-leg-nonop" {
			foundNonop = true
		}
	}
	if !foundNonop {
		t.Fatalf("expected leg-nonop pinned to operative version v2-leg-nonop, got %+v", plan.Candidates)
	}

	// 3. Simulate leg-changed receiving a newer revision between preview and commit -> must skip leg-changed,
	// while adopting BOTH leg-ok and leg-nonop (empty merge commit above v2-leg-nonop)!
	mu.Lock()
	latestVer["leg-changed"] = "v3-leg-changed-after-preview"
	mu.Unlock()

	res, err := CommitLegacyAdoptionBatch(c, st, plan, "batch test")
	if err != nil {
		t.Fatalf("CommitLegacyAdoptionBatch: %v", err)
	}
	if res.Adopted != 2 || res.SkippedChanged != 1 || res.Failed != 0 {
		t.Fatalf("unexpected batch result: %+v", res)
	}
	gotByTarget := map[string]map[string]any{}
	for _, wr := range writtenReviews {
		if tid, ok := wr["targetId"].(string); ok {
			gotByTarget[tid] = wr
		}
	}
	if len(gotByTarget) != 2 || gotByTarget["leg-ok"]["acceptedVersion"] != "v2-leg-ok" || gotByTarget["leg-nonop"]["acceptedVersion"] != "v2-leg-nonop" {
		t.Fatalf("unexpected written connect-review/v1 records: %+v", writtenReviews)
	}
	rb, _ := gotByTarget["leg-ok"]["reviewBasis"].(map[string]any)
	priorRaw, _ := rb["priorStatusChanges"].([]any)
	if len(priorRaw) != 1 || priorRaw[0] != "v1-leg-ok" {
		t.Fatalf("expected reviewBasis.priorStatusChanges=[v1-leg-ok], got %+v", rb["priorStatusChanges"])
	}

	// 4. D17: CommitLegacyAdoptionBatch MUST refuse when any harness session var is set.
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "conv-123")
	if _, err := CommitLegacyAdoptionBatch(c, st, plan, "should refuse"); err == nil {
		t.Fatalf("CommitLegacyAdoptionBatch must refuse under ANTIGRAVITY_CONVERSATION_ID")
	}
}

func TestRenderStatusPageTypeRootFallback(t *testing.T) {
	var wroteChild bool
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/v1/spaces/sp1/objects/app-root/editor/editor_blocks/markdown" && r.Method == http.MethodPut:
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"type root has no editor"}}`))
		case path == "/v1/spaces/sp1/bundles/agents/v1/children":
			_ = json.NewEncoder(w).Encode(map[string]any{"objectId": "status-page-child"})
		case path == "/v1/spaces/sp1/objects/status-page-child":
			_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{"id": "status-page-child", "any": map[string]any{"name": ""}}})
		case path == "/v1/spaces/sp1/objects/status-page-child/editor/editor_blocks/markdown" && r.Method == http.MethodPut:
			wroteChild = true
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case strings.HasSuffix(path, "/objects/query"):
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}})
		case strings.HasSuffix(path, "/aggregate"):
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	})
	sp := &Space{
		Id:   "sp1",
		Name: "Agents",
		Kind: kindPrivate,
		Bundles: map[string]*BundleState{
			"app":     {RootId: "app-root", Collections: map[string]string{dsMemories: "ds-mem"}},
			"project": {RootId: "prj-root"},
			"machine": {RootId: "mch-root", Props: map[string]string{"status": "st", "lastSeen": "ls"}},
			"task":    {RootId: "tsk-root", Props: map[string]string{"status": "st"}},
			"session": {RootId: "ses-root", Props: map[string]string{"startedAt": "sa", "status": "st", "summary": "sm", "machine": "mc", "project": "pr", "host": "ho"}},
			"doc":     {RootId: "doc-root", Props: map[string]string{"archived": "ar", "kind": "kd", "project": "pr"}},
		},
	}
	if err := renderStatusPage(c, sp); err != nil {
		t.Fatalf("renderStatusPage fallback failed: %v", err)
	}
	if !wroteChild {
		t.Fatalf("expected status page fallback write to deterministic child page")
	}
}

func TestLocalQueryAllPagesWithoutHasNext(t *testing.T) {
	total := 2305
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Limit  int `json:"limit"`
			Offset int `json:"offset"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Offset >= total {
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}})
			return
		}
		end := min(req.Offset+req.Limit, total)
		recs := make([]map[string]any, 0, end-req.Offset)
		for i := req.Offset; i < end; i++ {
			recs = append(recs, map[string]any{"id": fmt.Sprintf("r-%d", i)})
		}
		// Intentionally omit hasNext to match any v0.7.3 /v1/local/query.
		_ = json.NewEncoder(w).Encode(map[string]any{"records": recs})
	})
	rows, err := c.LocalQueryAll("space", "sp1", localCollRowCache, nil)
	if err != nil {
		t.Fatalf("LocalQueryAll: %v", err)
	}
	if len(rows) != total {
		t.Fatalf("LocalQueryAll returned %d rows, want %d", len(rows), total)
	}
}

func TestRepoMatchesConfirmedLegacyM7AndSoloMultimem(t *testing.T) {
	// 1. Unambiguous legacy [M7] owner/name matches canonical host/owner/name.
	if !repoMatchesConfirmed("anyproto/any-ui", "github.com/anyproto/any-ui", nil) {
		t.Errorf("expected anyproto/any-ui to match github.com/anyproto/any-ui")
	}
	if repoMatchesConfirmed("anyproto/any", "github.com/anyproto/any-ui", nil) {
		t.Errorf("expected anyproto/any NOT to match github.com/anyproto/any-ui")
	}
	if repoMatchesConfirmed("anyproto/any-ui", "github.com/anyproto/any-ui", map[string]bool{"anyproto/any-ui": true}) {
		t.Errorf("expected ambiguous owner/name to be refused")
	}
	if !repoMatchesConfirmed("github.com/anyproto/any-ui", "github.com/anyproto/any-ui", map[string]bool{"anyproto/any-ui": true}) {
		t.Errorf("expected full canonical repo ID to match even when owner/name is ambiguous")
	}

	// 2. isAdoptedSoloMultimemSpace accepts ONLY 1-member owner mp.*-only spaces.
	for _, tc := range []struct {
		name      string
		ownRole   string
		members   []map[string]any
		spaceType string
		bundles   map[string]*BundleState
		want      bool
	}{
		{"solo_owner_mp_only", "owner", []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}, "any.space", map[string]*BundleState{"learning": {RootId: "l"}}, true},
		{"two_members", "owner", []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}, {"identity": "bob", "permission": "writer", "status": "active"}}, "any.space", map[string]*BundleState{"learning": {RootId: "l"}}, false},
		{"writer_role", "writer", []map[string]any{{"identity": "me", "permission": "writer", "status": "active"}}, "any.space", map[string]*BundleState{"learning": {RootId: "l"}}, false},
		{"one_to_one", "owner", []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}, "any.onetoone", map[string]*BundleState{"learning": {RootId: "l"}}, false},
		{"has_project_bundle", "owner", []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}, "any.space", map[string]*BundleState{"learning": {RootId: "l"}, "project": {RootId: "p"}}, false},
		{"has_app_bundle", "owner", []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}, "any.space", map[string]*BundleState{"learning": {RootId: "l"}, "app": {RootId: "a"}}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/spaces/sp-mm":
					_ = json.NewEncoder(w).Encode(map[string]any{"id": "sp-mm", "ownRole": tc.ownRole, "spaceType": tc.spaceType})
				case "/v1/spaces/sp-mm/members":
					_ = json.NewEncoder(w).Encode(map[string]any{"members": tc.members})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{})
				}
			})
			sp := &Space{Id: "sp-mm", Name: "Shared vault", Kind: kindCollab, Usecases: map[string]bool{"collections": true}, Bundles: tc.bundles}
			if got := isAdoptedSoloMultimemSpace(c, sp); got != tc.want {
				t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestProjectSpacesDigestManifestInvalidatesOnChangeAndFailsClosedOnDisabled(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANY_AGENTS_HOME", home)
	t.Setenv("ANY_CONNECT_SEAT_ID", "seat-test")

	const (
		spID    = "sp-fast"
		lrnColl = "coll-lrn"
	)
	var mu sync.Mutex
	curVer := "v1"
	curMod := "2026-12-21T00:00:01Z"
	localDisabled := false
	historyCalls := 0
	rowCacheQueries := 0
	manifestDoc := map[string]any(nil)
	rowCacheDocs := map[string]map[string]any{}

	srv := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		mu.Lock()
		dis := localDisabled
		ver := curVer
		mod := curMod
		mu.Unlock()
		if strings.HasPrefix(path, "/v1/local/") && dis {
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"error":{"code":"local.disabled","message":"disabled"}}`))
			return
		}
		switch {
		case path == "/v1/spaces/"+spID:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": spID, "name": "Fast", "ownRole": "owner"})
		case path == "/v1/spaces/"+spID+"/members":
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}})
		case path == "/v1/spaces/"+spID+"/objects/query":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"records":    []map[string]any{{"id": "lrn-1", "_ver": map[string]any{"modifiedAt": mod}, "any": map[string]any{"type": "page", "collections": []string{lrnColl}}}},
				"storeEpoch": "ep1",
			})
		case strings.HasSuffix(path, "/history"):
			mu.Lock()
			historyCalls++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": []map[string]any{{"version": ver, "author": "me", "dataset": "objects"}}})
		case strings.HasSuffix(path, "/history/diff"):
			_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []map[string]any{{
				"dataset": "objects",
				"records": []map[string]any{{"id": "lrn-1", "kind": "create", "fields": []map[string]any{
					{"path": []string{"any", "name"}, "after": "Title " + ver},
				}}},
			}}})
		case strings.HasPrefix(path, "/v1/spaces/"+spID+"/objects/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{"id": "lrn-1", "_ver": ver, "any": map[string]any{"type": "page", "collections": []string{lrnColl}}}})
		case path == "/v1/local/get":
			var req struct {
				ID string `json:"id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			md := manifestDoc
			mu.Unlock()
			if req.ID == "manifest" && md != nil {
				_ = json.NewEncoder(w).Encode(map[string]any{"doc": md})
				return
			}
			w.WriteHeader(404)
		case path == "/v1/local/query":
			var req struct {
				Coll struct {
					Name string `json:"name"`
				} `json:"coll"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if req.Coll.Name == localCollRowCache {
				rowCacheQueries++
			}
			var rows []map[string]any
			if req.Coll.Name == localCollRowCache {
				for _, d := range rowCacheDocs {
					rows = append(rows, d)
				}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"records": rows})
		case path == "/v1/local/upsert":
			var req struct {
				Coll struct {
					Name string `json:"name"`
				} `json:"coll"`
				Docs []map[string]any `json:"docs"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			if req.Coll.Name == localCollSpaceMeta {
				for _, d := range req.Docs {
					if d["id"] == "manifest" {
						manifestDoc = d
					}
				}
			} else if req.Coll.Name == localCollRowCache {
				for _, d := range req.Docs {
					rowCacheDocs[d["id"].(string)] = d
				}
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	})

	sp := &Space{Id: spID, Name: "Fast", Kind: kindCollab, Usecases: map[string]bool{"collections": true}, Bundles: map[string]*BundleState{"learning": {RootId: lrnColl}}}
	st := &State{Identity: "me", Spaces: map[string]*Space{spID: sp}}

	// 1. Cold run populates cache & manifest.
	d1, _, err := ProjectSpaces(srv, st, ProjectOptions{Spaces: []*Space{sp}})
	if err != nil || d1.Learnings[pureengine.ObjectRef{SpaceID: spID, ObjectID: "lrn-1"}].Title != "Title v1" {
		t.Fatalf("cold run failed: err=%v learnings=%+v", err, d1.Learnings)
	}
	if historyCalls != 1 {
		t.Fatalf("cold historyCalls = %d, want 1", historyCalls)
	}

	// 2. Warm run hits digest manifest — ZERO row-cache queries and ZERO history calls!
	prevRCQ := rowCacheQueries
	d2, _, err := ProjectSpaces(srv, st, ProjectOptions{Spaces: []*Space{sp}})
	if err != nil || d2.Learnings[pureengine.ObjectRef{SpaceID: spID, ObjectID: "lrn-1"}].Title != "Title v1" {
		t.Fatalf("warm run failed: err=%v", err)
	}
	if rowCacheQueries != prevRCQ || historyCalls != 1 {
		t.Fatalf("expected warm fast-path to skip row_cache & history (rcq=%d->%d, hist=%d)", prevRCQ, rowCacheQueries, historyCalls)
	}

	// 3. Row _ver.modifiedAt changes -> manifest mismatches -> fetches new history!
	mu.Lock()
	curVer = "v2"
	curMod = "2026-12-21T00:00:02Z"
	mu.Unlock()
	d3, _, err := ProjectSpaces(srv, st, ProjectOptions{Spaces: []*Space{sp}})
	if err != nil || d3.Learnings[pureengine.ObjectRef{SpaceID: spID, ObjectID: "lrn-1"}].Title != "Title v2" {
		t.Fatalf("invalidated run failed: err=%v title=%q", err, d3.Learnings[pureengine.ObjectRef{SpaceID: spID, ObjectID: "lrn-1"}].Title)
	}
	if historyCalls != 2 {
		t.Fatalf("expected historyCalls=2 after _ver bump, got %d", historyCalls)
	}

	// 4. 409 local.disabled MUST fail closed even with warm cache files on disk!
	mu.Lock()
	localDisabled = true
	mu.Unlock()
	d4, _, err := ProjectSpaces(srv, st, ProjectOptions{Spaces: []*Space{sp}})
	if err != nil || !d4.DefaultDigest.DisabledByLocalStore {
		t.Fatalf("expected DisabledByLocalStore=true on 409 local.disabled, got err=%v disabled=%v", err, d4.DefaultDigest.DisabledByLocalStore)
	}
}

func TestHookPromptFirstTurnConvAndCorroboratedTitleRecall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANY_AGENTS_HOME", home)
	t.Setenv("ANY_CONNECT_SEAT_ID", "seat-ag")
	t.Setenv("ANY_AGENTS_SPACE", "Agents")

	const (
		privID  = "sp-priv"
		mmID    = "sp-mm"
		lrnColl = "coll-lrn"
		lrnA    = "bafyreiaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		lrnB    = "bafyreibbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		lrnBM25 = "bafyreicccccccccccccccccccccccccccccccccccccccccccccccccccc"
	)

	var mu sync.Mutex
	savedConvs := map[string]map[string]any{}
	mkLrn := func(id, title, body, repo string) map[string]any {
		return map[string]any{
			"id": id, "_ver": "v1", "any": map[string]any{"type": "page", "name": title, "collections": []string{lrnColl}},
			lrnColl: map[string]any{"rp": repo},
		}
	}
	lrnDocs := map[string]map[string]any{
		lrnA:    mkLrn(lrnA, "Use oxfmt short titles", "Shorten titles so oxfmt keeps minimal diffs.", "anyproto/any-ui"),
		lrnB:    mkLrn(lrnB, "Pin any-ui smoke port", "Run isolated smoke servers on free ports.", "anyproto/any-ui"),
		lrnBM25: mkLrn(lrnBM25, "Uncorroborated BM25 noise", "Should never inject without RRF hit.", "anyproto/any-ui"),
	}

	ts := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/v1/spaces/"+privID:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": privID, "name": "Agents", "ownRole": "owner"})
		case path == "/v1/spaces/"+mmID:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": mmID, "name": "Shared vault", "ownRole": "owner", "spaceType": "any.space"})
		case strings.HasSuffix(path, "/members"):
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}})
		case path == "/v1/spaces/"+privID+"/objects/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}, "storeEpoch": "ep-p"})
		case path == "/v1/spaces/"+mmID+"/objects/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []map[string]any{lrnDocs[lrnA], lrnDocs[lrnB], lrnDocs[lrnBM25]}, "storeEpoch": "ep-m"})
		case strings.HasSuffix(path, "/history"):
			parts := strings.Split(path, "/")
			oid := parts[len(parts)-2]
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": []map[string]any{{"version": "v1-" + oid, "author": "me", "dataset": "objects"}}})
		case strings.HasSuffix(path, "/history/diff"):
			parts := strings.Split(path, "/")
			oid := parts[len(parts)-3]
			d := lrnDocs[oid]
			title := d["any"].(map[string]any)["name"].(string)
			repo := d[lrnColl].(map[string]any)["rp"].(string)
			body := map[string]string{lrnA: "Shorten titles so oxfmt keeps minimal diffs.", lrnB: "Run isolated smoke servers on free ports.", lrnBM25: "Noise."}[oid]
			_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []map[string]any{
				{"dataset": "objects", "records": []map[string]any{{"id": oid, "kind": "create", "fields": []map[string]any{
					{"path": []string{"any", "name"}, "after": title},
					{"path": []string{lrnColl, "rp"}, "after": repo},
				}}}},
				{"dataset": "editor_blocks", "records": []map[string]any{{"id": "b1", "kind": "create", "fields": []map[string]any{
					{"path": []string{"text"}, "after": body},
				}}}},
			}})
		case strings.HasPrefix(path, "/v1/spaces/"+mmID+"/objects/"):
			oid := strings.TrimPrefix(path, "/v1/spaces/"+mmID+"/objects/")
			_ = json.NewEncoder(w).Encode(map[string]any{"record": lrnDocs[oid]})
		case path == "/v1/spaces/"+privID+"/search":
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": "hybrid", "scoreScale": "unit", "vectorStatus": "used", "hits": []map[string]any{
				{"scope": "basic", "dataset": "ds-cfg", "recordId": "codex:skills:SKILL.md", "score": 0.99, "data": "skill noise"},
			}})
		case path == "/v1/spaces/"+mmID+"/search":
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": "hybrid", "scoreScale": "unit", "vectorStatus": "used", "hits": []map[string]any{
				{"scope": "basic", "objectId": lrnBM25, "dataset": "prop", "recordId": "name", "score": 45.0, "match": "words", "data": "Uncorroborated BM25 noise"},
				{"scope": "basic", "objectId": lrnA, "dataset": "prop", "recordId": "name", "score": 42.0, "match": "words", "data": "Use oxfmt short titles"},
				{"scope": "basic", "objectId": lrnA, "dataset": "editor_blocks", "recordId": "win_1", "score": 0.50, "data": "oxfmt keeps minimal diffs"},
				{"scope": "basic", "objectId": lrnB, "dataset": "prop", "recordId": "name", "score": 0.95, "data": "Pin any-ui smoke port"},
			}})
		case path == "/v1/local/get":
			var req struct {
				Coll struct {
					Name string `json:"name"`
				} `json:"coll"`
				ID string `json:"id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			doc, ok := savedConvs[req.ID]
			mu.Unlock()
			if req.Coll.Name == localCollConversation && ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"doc": doc})
				return
			}
			w.WriteHeader(404)
		case path == "/v1/local/upsert":
			var req struct {
				Coll struct {
					Name string `json:"name"`
				} `json:"coll"`
				Docs []map[string]any `json:"docs"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Coll.Name == localCollConversation {
				mu.Lock()
				for _, d := range req.Docs {
					savedConvs[d["id"].(string)] = d
				}
				mu.Unlock()
			}
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case path == "/v1/local/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	})
	prevResolvedAddr, prevResolvedSrc := resolvedAddr, resolvedAddrSource
	resolvedAddr, resolvedAddrSource = "", ""
	t.Cleanup(func() { resolvedAddr, resolvedAddrSource = prevResolvedAddr, prevResolvedSrc })
	t.Setenv("ANY_AGENTS_ADDR", strings.TrimPrefix(ts.base, "http://"))

	privBundles := map[string]*BundleState{}
	for _, n := range bundleNames {
		if !optionalBundles[n] {
			privBundles[n] = &BundleState{RootId: n + "-root"}
		}
	}
	privBundles["app"] = &BundleState{RootId: "app-root", Collections: map[string]string{dsConfig: "ds-cfg", dsMemories: "ds-mem", dsFeedback: "ds-fb"}}
	st := &State{
		Identity: "me",
		Private:  privID,
		Spaces: map[string]*Space{
			privID: {
				Id: privID, Name: "Agents", Kind: kindPrivate, Usecases: map[string]bool{"collections": true},
				Bundles: privBundles,
			},
			mmID: {
				Id: mmID, Name: "Shared vault", Kind: kindCollab, Usecases: map[string]bool{"collections": true},
				Bundles: map[string]*BundleState{
					"learning": {RootId: lrnColl, Props: map[string]string{"repo": "rp", "stale": "sl"}},
				},
			},
		},
	}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}

	runHook := func() string {
		origIn, origOut := os.Stdin, os.Stdout
		rIn, wIn, _ := os.Pipe()
		rOut, wOut, _ := os.Pipe()
		_, _ = wIn.Write([]byte(`{"conversationId":"ag-first-turn","cwd":"/tmp","lastUserInput":"how should I shorten oxfmt test titles and run smoke tests"}`))
		_ = wIn.Close()
		os.Stdin, os.Stdout = rIn, wOut
		hookPrompt(&antigravityTool{})
		_ = wOut.Close()
		os.Stdin, os.Stdout = origIn, origOut
		out, _ := io.ReadAll(rOut)
		_ = rIn.Close()
		_ = rOut.Close()
		return string(out)
	}

	turn1 := runHook()
	if !strings.Contains(turn1, lrnA) || !strings.Contains(turn1, lrnB) {
		t.Fatalf("expected corroborated lrnA and unit prop lrnB in turn1 output, got:\n%s", turn1)
	}
	if !strings.Contains(turn1, "Shorten titles so oxfmt keeps minimal diffs.") || !strings.Contains(turn1, "Run isolated smoke servers on free ports.") {
		t.Fatalf("expected full body snippet for prop hits, got:\n%s", turn1)
	}
	if !strings.Contains(turn1, "repo: anyproto/any-ui") {
		t.Fatalf("expected repo label in output, got:\n%s", turn1)
	}
	if strings.Contains(turn1, lrnBM25) || strings.Contains(turn1, "skill noise") {
		t.Fatalf("expected uncorroborated BM25 & dsConfig excluded, got:\n%s", turn1)
	}
	if _, saved := savedConvs["ag-first-turn"]; !saved {
		t.Fatalf("expected first-turn StoredConversation saved in /v1/local")
	}

	// Turn 2 on the same conversationId must emit NO duplicate recall context!
	turn2 := runHook()
	if strings.TrimSpace(turn2) != "" {
		t.Fatalf("expected turn2 dedup to emit nothing, got:\n%s", turn2)
	}
}

func TestHookPromptPropNameDoesNotPoisonAndRagSeenNoPrefixCollision(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANY_AGENTS_HOME", home)
	t.Setenv("ANY_CONNECT_SEAT_ID", "seat-ag")
	t.Setenv("ANY_AGENTS_SPACE", "Agents")

	const (
		privID  = "sp-priv"
		mmID    = "sp-mm"
		lrnColl = "coll-lrn"
		lrnB    = "bafyreibbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		lrnC    = "bafyreidddddddddddddddddddddddddddddddddddddddddddddddddddd"
	)

	lrnDocs := map[string]map[string]any{
		lrnB: {"id": lrnB, "_ver": "v1", "any": map[string]any{"type": "page", "name": "Rule B title", "collections": []string{lrnColl}}, lrnColl: map[string]any{"rp": "anyproto/any-ui"}},
		lrnC: {"id": lrnC, "_ver": "v1", "any": map[string]any{"type": "page", "name": "Rule C title", "collections": []string{lrnColl}}, lrnColl: map[string]any{"rp": "anyproto/any-ui"}},
	}

	// One broken search leg must prevent new context even if the other
	// space succeeded. The next healthy prompt must still see the item.
	var failMode atomic.Value
	failMode.Store("")
	ts := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/v1/spaces/"+privID:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": privID, "name": "Agents", "ownRole": "owner"})
		case path == "/v1/spaces/"+mmID:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": mmID, "name": "Shared vault", "ownRole": "owner", "spaceType": "any.space"})
		case strings.HasSuffix(path, "/members"):
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}})
		case path == "/v1/spaces/"+privID+"/objects/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}, "storeEpoch": "ep-p"})
		case path == "/v1/spaces/"+mmID+"/objects/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []map[string]any{lrnDocs[lrnB], lrnDocs[lrnC]}, "storeEpoch": "ep-m"})
		case strings.HasSuffix(path, "/history"):
			parts := strings.Split(path, "/")
			oid := parts[len(parts)-2]
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": []map[string]any{{"version": "v1-" + oid, "author": "me", "dataset": "objects"}}})
		case strings.HasSuffix(path, "/history/diff"):
			parts := strings.Split(path, "/")
			oid := parts[len(parts)-3]
			title := lrnDocs[oid]["any"].(map[string]any)["name"].(string)
			_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []map[string]any{
				{"dataset": "objects", "records": []map[string]any{{"id": oid, "kind": "create", "fields": []map[string]any{
					{"path": []string{"any", "name"}, "after": title},
					{"path": []string{lrnColl, "rp"}, "after": "anyproto/any-ui"},
				}}}},
				{"dataset": "editor_blocks", "records": []map[string]any{{"id": "b1", "kind": "create", "fields": []map[string]any{
					{"path": []string{"text"}, "after": "Body for " + title},
				}}}},
			}})
		case strings.HasPrefix(path, "/v1/spaces/"+mmID+"/objects/"):
			oid := strings.TrimPrefix(path, "/v1/spaces/"+mmID+"/objects/")
			_ = json.NewEncoder(w).Encode(map[string]any{"record": lrnDocs[oid]})
		case path == "/v1/spaces/"+privID+"/search":
			var req struct{ Mode string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Mode == failMode.Load() {
				http.Error(w, "private failure detail", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": req.Mode, "vectorStatus": "skipped", "hits": []any{}})
		case path == "/v1/spaces/"+mmID+"/search":
			var req struct {
				Query string `json:"query"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			target := lrnB
			if strings.Contains(req.Query, "charlie") {
				target = lrnC
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": "hybrid", "scoreScale": "unit", "vectorStatus": "used", "hits": []map[string]any{
				{"scope": "basic", "objectId": target, "dataset": "prop", "recordId": "name", "score": 0.96, "data": "prop name hit"},
			}})
		case path == "/v1/local/get":
			w.WriteHeader(404)
		case path == "/v1/local/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	})
	prevResolvedAddr, prevResolvedSrc := resolvedAddr, resolvedAddrSource
	resolvedAddr, resolvedAddrSource = "", ""
	t.Cleanup(func() { resolvedAddr, resolvedAddrSource = prevResolvedAddr, prevResolvedSrc })
	t.Setenv("ANY_AGENTS_ADDR", strings.TrimPrefix(ts.base, "http://"))

	privBundles := map[string]*BundleState{}
	for _, n := range bundleNames {
		if !optionalBundles[n] {
			privBundles[n] = &BundleState{RootId: n + "-root"}
		}
	}
	privBundles["app"] = &BundleState{RootId: "app-root", Collections: map[string]string{dsConfig: "ds-cfg", dsMemories: "ds-mem", dsFeedback: "ds-fb"}}
	st := &State{
		Identity: "me",
		Private:  privID,
		Spaces: map[string]*Space{
			privID: {Id: privID, Name: "Agents", Kind: kindPrivate, Usecases: map[string]bool{"collections": true}, Bundles: privBundles},
			mmID:   {Id: mmID, Name: "Shared vault", Kind: kindCollab, Usecases: map[string]bool{"collections": true}, Bundles: map[string]*BundleState{"learning": {RootId: lrnColl, Props: map[string]string{"repo": "rp", "stale": "sl"}}}},
		},
	}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}

	run := func(sid, prompt string) string {
		origIn, origOut := os.Stdin, os.Stdout
		rIn, wIn, _ := os.Pipe()
		rOut, wOut, _ := os.Pipe()
		b, _ := json.Marshal(map[string]any{"session_id": sid, "cwd": "/tmp", "prompt": prompt})
		_, _ = wIn.Write(b)
		_ = wIn.Close()
		os.Stdin, os.Stdout = rIn, wOut
		hookPrompt(&claudeTool{})
		_ = wOut.Close()
		os.Stdin, os.Stdout = origIn, origOut
		out, _ := io.ReadAll(rOut)
		_ = rIn.Close()
		_ = rOut.Close()
		return string(out)
	}

	for _, mode := range []string{searchModeFTS, searchModeVector} {
		failMode.Store(mode)
		if got := run("session-prefix-AAAA", "please explain bravo rule behavior in detail"); got != "" {
			t.Fatalf("partial %s failure leaked context: %q", mode, got)
		}
		if len(loadRagSeen("session-prefix-AAAA")) != 0 {
			t.Fatal("failed search marked a result as shown")
		}
	}
	failMode.Store("")

	// 1. Same session: prop/name hit on lrnB MUST NOT poison prop/name hit on lrnC!
	out1 := run("session-prefix-AAAA", "please explain bravo rule behavior in detail")
	if !strings.Contains(out1, lrnB) {
		t.Fatalf("expected lrnB on turn 1, got:\n%s", out1)
	}
	out2 := run("session-prefix-AAAA", "please explain charlie rule behavior in detail")
	if !strings.Contains(out2, lrnC) {
		t.Fatalf("prop/name poisoned subsequent object lrnC in same session; got:\n%s", out2)
	}

	// 2. Different session sharing 15-char prefix MUST NOT collide in ragSeenPath!
	out3 := run("session-prefix-BBBB", "please explain bravo rule behavior in detail")
	if !strings.Contains(out3, lrnB) {
		t.Fatalf("ragSeenPath collided across 15-char shared prefix; got:\n%s", out3)
	}
}

func TestPromptHookSkippedVectorWithProjectedObjectFailsClosed(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	const privID = "sp-priv-skipped"
	const lrnID = "lrn-indexed-missing"
	const lrnColl = "lrn-coll"
	doc := map[string]any{
		"id":   lrnID,
		"_ver": "v1-" + lrnID,
		"any":  map[string]any{"name": "alpha rule behavior", "collections": []string{lrnColl}},
		lrnColl: map[string]any{
			"rp": "anyproto/any-ui",
			"sl": false,
		},
	}
	ts := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		switch {
		case path == "/v1/spaces/"+privID:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": privID, "name": "Agents", "ownRole": "owner"})
		case path == "/v1/spaces/"+privID+"/members":
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}})
		case path == "/v1/spaces/"+privID+"/objects/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []map[string]any{doc}, "storeEpoch": "ep-p"})
		case strings.HasSuffix(path, "/history"):
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": []map[string]any{{"version": "v1-" + lrnID, "author": "me", "dataset": "objects"}}})
		case strings.HasSuffix(path, "/history/diff"):
			_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []map[string]any{
				{"dataset": "objects", "records": []map[string]any{{"id": lrnID, "kind": "create", "fields": []map[string]any{
					{"path": []string{"any", "name"}, "after": "alpha rule behavior"},
					{"path": []string{lrnColl, "rp"}, "after": "anyproto/any-ui"},
				}}}},
				{"dataset": "editor_blocks", "records": []map[string]any{{"id": "b1", "kind": "create", "fields": []map[string]any{
					{"path": []string{"text"}, "after": "Body for alpha rule behavior"},
				}}}},
			}})
		case path == "/v1/spaces/"+privID+"/objects/"+lrnID:
			_ = json.NewEncoder(w).Encode(map[string]any{"record": doc})
		case path == "/v1/spaces/"+privID+"/search":
			var req struct{ Mode string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			_ = json.NewEncoder(w).Encode(map[string]any{"mode": req.Mode, "vectorStatus": "skipped", "hits": []any{}})
		case path == "/v1/local/get":
			w.WriteHeader(404)
		case path == "/v1/local/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	})
	prevResolvedAddr, prevResolvedSrc := resolvedAddr, resolvedAddrSource
	resolvedAddr, resolvedAddrSource = "", ""
	t.Cleanup(func() { resolvedAddr, resolvedAddrSource = prevResolvedAddr, prevResolvedSrc })
	t.Setenv("ANY_AGENTS_ADDR", strings.TrimPrefix(ts.base, "http://"))

	privBundles := map[string]*BundleState{}
	for _, n := range bundleNames {
		if !optionalBundles[n] {
			privBundles[n] = &BundleState{RootId: n + "-root"}
		}
	}
	privBundles["learning"] = &BundleState{RootId: lrnColl, Props: map[string]string{"repo": "rp", "stale": "sl"}}
	st := &State{
		Identity: "me",
		Private:  privID,
		Spaces: map[string]*Space{
			privID: {Id: privID, Name: "Agents", Kind: kindPrivate, Usecases: map[string]bool{"collections": true}, Bundles: privBundles},
		},
	}
	if err := st.save(); err != nil {
		t.Fatal(err)
	}

	origIn, origOut := os.Stdin, os.Stdout
	rIn, wIn, _ := os.Pipe()
	rOut, wOut, _ := os.Pipe()
	b, _ := json.Marshal(map[string]any{"session_id": "session-skipped-vec", "cwd": "/tmp", "prompt": "please explain alpha rule behavior in detail"})
	_, _ = wIn.Write(b)
	_ = wIn.Close()
	os.Stdin, os.Stdout = rIn, wOut
	hookPrompt(&claudeTool{})
	_ = wOut.Close()
	os.Stdin, os.Stdout = origIn, origOut
	out, _ := io.ReadAll(rOut)
	_ = rIn.Close()
	_ = rOut.Close()
	if string(out) != "" {
		t.Fatalf("non-empty space with skipped vector leaked context: %q", string(out))
	}
	if len(loadRagSeen("session-skipped-vec")) != 0 {
		t.Fatal("failed skipped-vector search marked a result as shown")
	}
}

func TestSoloVaultCrossRepoPortabilityFilter(t *testing.T) {
	sp := &Space{
		Id:   "sp-mm",
		Name: "Shared vault",
		Kind: kindCollab,
		Bundles: map[string]*BundleState{
			"learning": {RootId: "lrn-coll"},
		},
	}
	derived := pureengine.DerivedState{
		Learnings: map[pureengine.ObjectRef]pureengine.LearningView{
			{SpaceID: "sp-mm", ObjectID: "ui-fact"}: {
				Ref:           pureengine.VersionRef{SpaceID: "sp-mm", ObjectID: "ui-fact", Version: "v1"},
				Title:         "no inline styles in widgets",
				Kind:          "fact",
				Areas:         []string{"editor"},
				Repo:          "anyproto/any-ui",
				Applicability: pureengine.ApplicabilityCurrent,
			},
			{SpaceID: "sp-mm", ObjectID: "wf-pref"}: {
				Ref:           pureengine.VersionRef{SpaceID: "sp-mm", ObjectID: "wf-pref", Version: "v1"},
				Title:         "save the draft and stop",
				Kind:          "preference",
				Areas:         []string{"process"},
				Repo:          "anyproto/any-ui",
				Applicability: pureengine.ApplicabilityCurrent,
			},
			{SpaceID: "sp-mm", ObjectID: "agents-trap"}: {
				Ref:           pureengine.VersionRef{SpaceID: "sp-mm", ObjectID: "agents-trap", Version: "v1"},
				Title:         "any-agents trap",
				Kind:          "trap",
				Areas:         []string{"tooling"},
				Repo:          "anyproto/any-agents",
				Applicability: pureengine.ApplicabilityCurrent,
			},
			{SpaceID: "sp-mm", ObjectID: "local-folder"}: {
				Ref:           pureengine.VersionRef{SpaceID: "sp-mm", ObjectID: "local-folder", Version: "v1"},
				Title:         "local folder repo learning",
				Kind:          "trap",
				Repo:          "any-agents",
				Applicability: pureengine.ApplicabilityCurrent,
			},
		},
	}

	const cwdRepoID = "github.com/anyproto/any-agents"
	const cwdDisplay = "any-agents"

	// 1. Cross-repo non-portable fact at 0.936 on generic prompt -> suppressed!
	got := recallPickVerifiedWithCheckout(nil, sp, "any-agents", cwdRepoID, cwdDisplay, "write a regex matching IPv4 addresses", true, []SearchHit{
		{Scope: "basic", ObjectId: "ui-fact", Dataset: "prop", RecordId: "name", Score: 0.936, Data: "no regex lookbehind"},
	}, 0.90, map[string]bool{}, 3, &derived)
	if len(got) != 0 {
		t.Fatalf("expected cross-repo any-ui fact suppressed inside any-agents, got %+v", got)
	}

	// 2. Same cross-repo fact when prompt explicitly mentions "any-ui" at 0.92 -> recalled!
	got = recallPickVerifiedWithCheckout(nil, sp, "any-agents", cwdRepoID, cwdDisplay, "write a regex in any-ui editor", true, []SearchHit{
		{Scope: "basic", ObjectId: "ui-fact", Dataset: "prop", RecordId: "name", Score: 0.92, Data: "no regex lookbehind"},
	}, 0.90, map[string]bool{}, 3, &derived)
	if len(got) != 1 || got[0].ObjectId != "ui-fact" {
		t.Fatalf("expected explicit any-ui mention to recall ui-fact, got %+v", got)
	}

	// 3. Cross-repo non-portable fact at >=0.96 -> recalled!
	got = recallPickVerifiedWithCheckout(nil, sp, "any-agents", cwdRepoID, cwdDisplay, "regex lookbehind safari 16.4", true, []SearchHit{
		{Scope: "basic", ObjectId: "ui-fact", Dataset: "prop", RecordId: "name", Score: 0.97, Data: "no regex lookbehind"},
	}, 0.90, map[string]bool{}, 3, &derived)
	if len(got) != 1 || got[0].ObjectId != "ui-fact" {
		t.Fatalf("expected high-confidence (>=0.96) cross-repo hit recalled, got %+v", got)
	}

	// 4. Portable workflow/preference rule from any-ui at 0.92 inside any-agents -> recalled!
	got = recallPickVerifiedWithCheckout(nil, sp, "any-agents", cwdRepoID, cwdDisplay, "should I push the branch or commit locally", true, []SearchHit{
		{Scope: "basic", ObjectId: "wf-pref", Dataset: "prop", RecordId: "name", Score: 0.92, Data: "commit locally"},
	}, 0.90, map[string]bool{}, 3, &derived)
	if len(got) != 1 || got[0].ObjectId != "wf-pref" {
		t.Fatalf("expected portable preference/process rule to travel across repos, got %+v", got)
	}

	// 5. Same-repo trap (both owner/name and local folder slug) at 0.91 -> recalled!
	got = recallPickVerifiedWithCheckout(nil, sp, "any-agents", cwdRepoID, cwdDisplay, "something in this repo", true, []SearchHit{
		{Scope: "basic", ObjectId: "agents-trap", Dataset: "prop", RecordId: "name", Score: 0.91, Data: "trap"},
		{Scope: "basic", ObjectId: "local-folder", Dataset: "prop", RecordId: "name", Score: 0.91, Data: "local"},
	}, 0.90, map[string]bool{}, 3, &derived)
	if len(got) != 2 {
		t.Fatalf("expected both same-repo Learnings recalled, got %+v", got)
	}
}

func TestFastInspectGitDirAndWorktreeConfigIsolation(t *testing.T) {
	base := t.TempDir()
	runGit := func(dir string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@e.com", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@e.com")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, string(out))
		}
	}

	// 1. Standard repo with network origin remote.
	stdDir := filepath.Join(base, "std")
	if err := os.MkdirAll(stdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(stdDir, "init", "-q")
	runGit(stdDir, "remote", "add", "origin", "https://github.com/anyproto/any-agents.git")
	riStd, err := ResolveCanonicalRepo(stdDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if riStd.CanonicalID != "github.com/anyproto/any-agents" || riStd.DisplayName != "any-agents" || !riStd.IsGit {
		t.Fatalf("unexpected std repo identity: %+v", riStd)
	}

	// 2. Local repo with linked worktree + poisoned config.worktree [H8].
	mainDir := filepath.Join(base, "main")
	wtDir := filepath.Join(base, "wt")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(mainDir, "init", "-q")
	runGit(mainDir, "commit", "--allow-empty", "-m", "init", "-q")
	runGit(mainDir, "config", "extensions.worktreeConfig", "true")
	runGit(mainDir, "config", gitRepoIDConfigKey, "local:shared-true-id")
	runGit(mainDir, "worktree", "add", "-q", "-b", "wt", wtDir)
	runGit(wtDir, "config", "--worktree", gitRepoIDConfigKey, "local:poisoned-worktree-id")

	// Clear cache to ensure fastInspectGitDir reads from disk directly.
	repoIdentityCacheMu.Lock()
	delete(repoIdentityCache, canonicalPath(mainDir))
	delete(repoIdentityCache, canonicalPath(wtDir))
	repoIdentityCacheMu.Unlock()

	riMain, err := ResolveCanonicalRepo(mainDir, false)
	if err != nil {
		t.Fatal(err)
	}
	riWt, err := ResolveCanonicalRepo(wtDir, false)
	if err != nil {
		t.Fatal(err)
	}
	if riMain.CanonicalID != "local:shared-true-id" || riWt.CanonicalID != "local:shared-true-id" {
		t.Fatalf("expected shared config id for main & linked worktree, got main=%+v wt=%+v", riMain, riWt)
	}

	// 3. Non-git directory.
	nonGit := filepath.Join(base, "plain")
	if err := os.MkdirAll(nonGit, 0o755); err != nil {
		t.Fatal(err)
	}
	riPlain, err := ResolveCanonicalRepo(nonGit, false)
	if err != nil {
		t.Fatal(err)
	}
	if riPlain.IsGit || riPlain.CanonicalID != "" {
		t.Fatalf("expected non-git identity, got %+v", riPlain)
	}
}

func TestConnectContextBoundedBudgetAndNearDupCollapse(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANY_AGENTS_HOME", home)
	prevAddr, prevSrc := resolvedAddr, resolvedAddrSource
	resolvedAddr, resolvedAddrSource = "", ""
	t.Cleanup(func() { resolvedAddr, resolvedAddrSource = prevAddr, prevSrc })

	const spID = "sp-ctx-budget"
	const lrnColl = "coll-lrn"
	const decColl = "coll-dec"
	const revRoot = "rev-root"
	const revDS = "ds-reviews"

	docs := map[string]map[string]any{}
	titles := map[string]string{}
	bodies := map[string]string{}
	kinds := map[string]string{}
	isDec := map[string]bool{}
	var allRows []map[string]any

	addDec := func(oid, title string) {
		isDec[oid] = true
		titles[oid] = title
		bodies[oid] = "Decision body for " + title
		row := map[string]any{
			"id":         oid,
			"modifiedAt": map[string]any{"$date": "2026-06-01T00:00:00Z"},
			"any":        map[string]any{"name": title, "collections": []string{decColl}},
			decColl:      map[string]any{"st": "accepted", "k": "key." + oid},
		}
		docs[oid] = row
		allRows = append(allRows, row)
	}
	addLrn := func(oid, title, kind string) {
		titles[oid] = title
		bodies[oid] = strings.Repeat("verbose learning body content ", 35)
		kinds[oid] = kind
		row := map[string]any{
			"id":         oid,
			"modifiedAt": map[string]any{"$date": "2026-06-01T00:00:00Z"},
			"any":        map[string]any{"name": title, "collections": []string{lrnColl}},
			lrnColl:      map[string]any{"kd": kind, "sl": false},
		}
		docs[oid] = row
		allRows = append(allRows, row)
	}

	distinctTitles := []string{
		"SQLite WAL checkpoint stalls when read snapshot stays open",
		"Firefox canvas rect reports zero width after hidden tab restore",
		"Playwright trace archive omits cross-origin iframe console logs",
		"gRPC keepalive pings drop idle tunnels behind corporate proxies",
		"Vite optimizer caches stale CommonJS wrapper after workspace link",
		"Docker buildx invalidates layer digest when symlink mtime drifts",
		"OAuth refresh races when two tabs expire tokens simultaneously",
		"Redis Lua script rejects nondeterministic math.random calls",
		"macOS launchd kills background sync lacking TMPDIR permission",
		"Postgres JSONB containment skips GIN index under coalesce cast",
		"Tailwind CSS purge drops dynamic grid template class strings",
		"Electron IPC drops structured clone errors missing custom fields",
		"Go race detector flags unsynchronized map reads in test cleanup",
		"Homebrew formula relocates rpath incorrectly on ARM64 runners",
		"Safari IndexedDB transaction closes across microtask await gaps",
		"Git LFS smudge skips binary blobs inside detached worktree HEAD",
		"TypeScript project references fail on circular barrel exports",
		"Protobuf enum aliases conflict during JSON unmarshal fallback",
		"Kubernetes readiness probe flaps under CPU throttling bursts",
		"Cloudflare Worker strips Authorization header on cross-host redirect",
		"Nginx proxy buffering delays Server-Sent Events heartbeat flush",
		"ESLint flat config ignores overrides targeting nested dot directories",
		"Cargo workspace feature unification enables dev mocks in release",
		"Python asyncio gathers swallow cancellation inside finally blocks",
		"GraphQL dataloader batches duplicate keys unless normalized first",
		"Jest fake timers freeze native AbortSignal timeout callbacks",
		"Linux inotify exhausts watches across monorepo node_modules trees",
		"OpenSSL legacy renegotiation rejects older TLS client handshakes",
		"Storybook docs iframe resets scroll position on control knob edit",
		"Webpack source map loader warns on missing inline typescript roots",
		"CoreData migration crashes on renamed optional transformable attribute",
		"S3 multipart upload stalls when final chunk checksum mismatches",
	}
	addDec("dec-1", "Accepted Decision One")
	addDec("dec-2", "Accepted Decision Two")
	addLrn("lrn-dup-1", "Parcel jobs end at a draft label; print and post the label only when the owner asks.", "preference")
	addLrn("lrn-dup-2", "Parcel jobs end at a draft label; printing and posting the label wait for the owner's Send Label request", "preference")
	for i, dt := range distinctTitles {
		addLrn(fmt.Sprintf("lrn-%02d", i), dt, "trap")
	}

	reviews := []map[string]any{
		{"id": "r1", "targetId": "dec-1", "action": "accept", "acceptedVersion": "v2-dec-1", "reviewer": "me", "reviewBasis": map[string]any{"action": "accept", "acceptedVersion": "v2-dec-1"}},
		{"id": "r2", "targetId": "dec-2", "action": "accept", "acceptedVersion": "v2-dec-2", "reviewer": "me", "reviewBasis": map[string]any{"action": "accept", "acceptedVersion": "v2-dec-2"}},
	}

	ts := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/v1/spaces/"+spID:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": spID, "name": "Vault", "ownRole": "owner", "spaceType": "any.space"})
		case strings.HasSuffix(p, "/members"):
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}})
		case p == "/v1/spaces/"+spID+"/objects/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": allRows, "storeEpoch": "ep1"})
		case p == "/v1/spaces/"+spID+"/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": reviews})
		case strings.HasSuffix(p, "/history"):
			parts := strings.Split(p, "/")
			oid := parts[len(parts)-2]
			if isDec[oid] {
				_ = json.NewEncoder(w).Encode(map[string]any{"changes": []map[string]any{
					{"version": "v2-" + oid, "author": "me", "dataset": "editor_blocks"},
					{"version": "v1-" + oid, "author": "me", "dataset": "objects"},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": []map[string]any{{"version": "v1-" + oid, "author": "me", "dataset": "objects"}}})
		case strings.HasSuffix(p, "/history/diff"):
			parts := strings.Split(p, "/")
			oid := parts[len(parts)-3]
			ver := r.URL.Query().Get("version")
			if isDec[oid] {
				if strings.HasPrefix(ver, "v2-") {
					_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []map[string]any{
						{"dataset": "editor_blocks", "records": []map[string]any{{"id": "b1", "kind": "added", "fields": []map[string]any{{"path": []string{"text"}, "after": bodies[oid]}}}}},
					}})
					return
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []map[string]any{
					{"dataset": "objects", "records": []map[string]any{{"id": oid, "kind": "added", "fields": []map[string]any{
						{"path": []string{"any", "name"}, "after": titles[oid]},
						{"path": []string{"any", "description"}, "after": "Summary for " + titles[oid]},
						{"path": []string{decColl, "st"}, "after": []string{"proposed"}},
						{"path": []string{decColl, "k"}, "after": "key." + oid},
					}}}},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []map[string]any{
				{"dataset": "objects", "records": []map[string]any{{"id": oid, "kind": "create", "fields": []map[string]any{
					{"path": []string{"any", "name"}, "after": titles[oid]},
					{"path": []string{lrnColl, "kd"}, "after": kinds[oid]},
					{"path": []string{lrnColl, "sl"}, "after": false},
				}}}},
				{"dataset": "editor_blocks", "records": []map[string]any{{"id": "b1", "kind": "create", "fields": []map[string]any{{"path": []string{"text"}, "after": bodies[oid]}}}}},
			}})
		case strings.Contains(p, "/history/v1-"):
			w.WriteHeader(404)
		case strings.HasPrefix(p, "/v1/spaces/"+spID+"/objects/"):
			oid := strings.TrimPrefix(p, "/v1/spaces/"+spID+"/objects/")
			_ = json.NewEncoder(w).Encode(map[string]any{"record": docs[oid]})
		case p == "/v1/local/get":
			w.WriteHeader(404)
		case p == "/v1/local/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	})
	t.Setenv("ANY_AGENTS_ADDR", strings.TrimPrefix(ts.base, "http://"))

	st := &State{
		Identity: "me",
		Spaces: map[string]*Space{
			spID: {
				Id:       spID,
				Name:     "Vault",
				Kind:     kindCollab,
				Usecases: map[string]bool{"collections": true},
				Bundles: map[string]*BundleState{
					"decision": {RootId: decColl, Props: map[string]string{"status": "st", "key": "k"}},
					"learning": {RootId: lrnColl, Props: map[string]string{"kind": "kd", "stale": "sl"}},
					"review":   {RootId: revRoot, Collections: map[string]string{dsReviews: revDS}},
				},
			},
		},
	}
	c := NewClient()
	res, err := ConnectContext(c, st, nil, ContextArgs{Space: "Vault"})
	if err != nil {
		t.Fatalf("ConnectContext failed: %v", err)
	}
	if !strings.Contains(res.Text, "Accepted Decision One") || !strings.Contains(res.Text, "Accepted Decision Two") {
		t.Fatalf("expected both accepted Decisions in bounded ConnectContext:\n%s", res.Text)
	}
	if approxTokens(res.Text) > defaultContextBudgetTokens+80 {
		t.Fatalf("ConnectContext exceeded default budget: %d tokens", approxTokens(res.Text))
	}
	if strings.Contains(res.Text, "lrn-dup-1") && strings.Contains(res.Text, "lrn-dup-2") {
		t.Fatalf("expected duplicate preference Learning collapsed in ConnectContext:\n%s", res.Text)
	}
	if !strings.Contains(res.Text, "Learning(s) omitted due to digest budget") {
		t.Fatalf("expected omitted Learnings line in ConnectContext:\n%s", res.Text)
	}
}

func TestPromptSlimIndexWithdrawalFallback(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANY_AGENTS_HOME", home)
	prevAddr, prevSrc := resolvedAddr, resolvedAddrSource
	resolvedAddr, resolvedAddrSource = "", ""
	t.Cleanup(func() { resolvedAddr, resolvedAddrSource = prevAddr, prevSrc })

	const spID = "sp-slim"
	const lrnColl = "coll-lrn"
	const oid = "lrn-shown-full-object-id"

	stale := false
	epoch := "ep-1"
	localDocs := map[string]map[string]any{}
	var localMu sync.Mutex

	ts := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/v1/spaces/"+spID:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": spID, "name": "Vault", "ownRole": "owner", "spaceType": "any.space"})
		case strings.HasSuffix(p, "/members"):
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}})
		case p == "/v1/spaces/"+spID+"/objects/query":
			mod := "2026-06-01T00:00:00Z"
			if stale {
				mod = "2026-06-02T00:00:00Z"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"storeEpoch": epoch,
				"records": []map[string]any{{
					"id":         oid,
					"modifiedAt": map[string]any{"$date": mod},
					"any":        map[string]any{"name": "Rule one", "collections": []string{lrnColl}},
					lrnColl:      map[string]any{"sl": stale},
				}},
			})
		case strings.HasSuffix(p, "/history"):
			changes := []map[string]any{{"version": "v1", "author": "me", "dataset": "objects"}}
			if stale {
				changes = append([]map[string]any{{"version": "v2", "author": "me", "dataset": "objects"}}, changes...)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": changes})
		case strings.HasSuffix(p, "/history/diff"):
			ver := r.URL.Query().Get("version")
			if ver == "v2" {
				_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []map[string]any{
					{"dataset": "objects", "records": []map[string]any{{"id": oid, "kind": "update", "fields": []map[string]any{
						{"path": []string{lrnColl, "sl"}, "before": false, "after": true},
					}}}},
				}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []map[string]any{
				{"dataset": "objects", "records": []map[string]any{{"id": oid, "kind": "create", "fields": []map[string]any{
					{"path": []string{"any", "name"}, "after": "Rule one"},
					{"path": []string{lrnColl, "sl"}, "after": false},
				}}}},
				{"dataset": "editor_blocks", "records": []map[string]any{{"id": "b1", "kind": "create", "fields": []map[string]any{
					{"path": []string{"text"}, "after": "Full markdown body"},
				}}}},
			}})
		case strings.Contains(p, "/history/v1-"):
			w.WriteHeader(404)
		case strings.HasSuffix(p, "/markdown"):
			t.Error("versioned read requested an unversioned body")
			_ = json.NewEncoder(w).Encode(map[string]any{"content": "Replacement revision"})
		case strings.HasPrefix(p, "/v1/spaces/"+spID+"/objects/"):
			mod := "2026-06-01T00:00:00Z"
			if stale {
				mod = "2026-06-02T00:00:00Z"
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{
				"id":         oid,
				"modifiedAt": map[string]any{"$date": mod},
				"any":        map[string]any{"name": "Rule one", "collections": []string{lrnColl}},
				lrnColl:      map[string]any{"sl": stale},
			}})
		case p == "/v1/local/upsert":
			var req struct {
				Coll struct {
					Scope   string `json:"scope"`
					SpaceID string `json:"spaceId"`
					Name    string `json:"name"`
				} `json:"coll"`
				Docs []map[string]any `json:"docs"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			localMu.Lock()
			for _, d := range req.Docs {
				id, _ := d["id"].(string)
				localDocs[req.Coll.SpaceID+"/"+req.Coll.Name+"/"+id] = d
			}
			localMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{})
		case p == "/v1/local/get":
			var req struct {
				Coll struct {
					Scope   string `json:"scope"`
					SpaceID string `json:"spaceId"`
					Name    string `json:"name"`
				} `json:"coll"`
				ID string `json:"id"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			localMu.Lock()
			doc, ok := localDocs[req.Coll.SpaceID+"/"+req.Coll.Name+"/"+req.ID]
			localMu.Unlock()
			if !ok {
				w.WriteHeader(404)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"record": doc})
		case p == "/v1/local/query":
			var req struct {
				Coll struct {
					SpaceID string `json:"spaceId"`
					Name    string `json:"name"`
				} `json:"coll"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			prefix := req.Coll.SpaceID + "/" + req.Coll.Name + "/"
			var recs []map[string]any
			localMu.Lock()
			for k, v := range localDocs {
				if strings.HasPrefix(k, prefix) {
					recs = append(recs, v)
				}
			}
			localMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"records": recs})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	})
	t.Setenv("ANY_AGENTS_ADDR", strings.TrimPrefix(ts.base, "http://"))

	sp := &Space{
		Id:       spID,
		Name:     "Vault",
		Kind:     kindCollab,
		Usecases: map[string]bool{"collections": true},
		Bundles: map[string]*BundleState{
			"learning": {RootId: lrnColl, Props: map[string]string{"stale": "sl"}},
		},
	}
	st := &State{Identity: "me", Spaces: map[string]*Space{spID: sp}}
	c := NewClient()

	// Turn 1: warms manifest + slim cache.
	d1, wn1, ld1, err := ProjectSpacesForPrompt(c, st, []*Space{sp}, nil, "s1", time.Now().Add(5*time.Second))
	if err != nil || ld1 || wn1 != "" {
		t.Fatalf("turn 1 unexpected: wn=%q ld=%v err=%v", wn1, ld1, err)
	}
	lv1, ok := d1.Learnings[pureengine.ObjectRef{SpaceID: spID, ObjectID: oid}]
	if !ok || lv1.Applicability != pureengine.ApplicabilityCurrent {
		t.Fatalf("expected current learning on turn 1, got %+v ok=%v", lv1, ok)
	}

	// Turn 2: hits slim cache with the projected body and returns no withdrawal notice.
	conv := &StoredConversation{
		ConversationID: "s1",
		Shown:          []pureengine.ShownItem{{Ref: lv1.Ref, Kind: "learning"}},
		Seen:           []pureengine.VersionRef{lv1.Ref},
	}
	d2, wn2, ld2, err := ProjectSpacesForPrompt(c, st, []*Space{sp}, conv, "s1", time.Now().Add(5*time.Second))
	if err != nil || ld2 || wn2 != "" {
		t.Fatalf("turn 2 unexpected: wn=%q ld=%v err=%v", wn2, ld2, err)
	}
	if lv2 := d2.Learnings[pureengine.ObjectRef{SpaceID: spID, ObjectID: oid}]; lv2.Ref != lv1.Ref || lv2.Body != "Full markdown body" || lv2.Body != lv1.Body {
		t.Fatalf("warm cache changed projected revision or body: got %+v, want %+v", lv2, lv1)
	}

	// Opening a search result shares the projected body. A pinned version
	// that is no longer available must not receive the current revision.
	read, err := ConnectRead(c, st, nil, ReadArgs{Ref: lv1.Ref.String()})
	if err != nil || read.Ref != lv1.Ref.String() || read.Body != lv1.Body || read.Title != lv1.Title {
		t.Fatalf("read returned different material: %+v, %v", read, err)
	}
	if read, err := ConnectRead(c, st, nil, ReadArgs{Ref: spID + "/" + oid + "@absent"}); err == nil || read != nil {
		t.Fatalf("read substituted a new version for an unavailable pin: %+v, %v", read, err)
	}

	// Turn 3: mark Learning stale & bump epoch -> must fall back and emit one-time withdrawal notice!
	stale = true
	epoch = "ep-2"
	_, wn3, ld3, err := ProjectSpacesForPrompt(c, st, []*Space{sp}, conv, "s1", time.Now().Add(5*time.Second))
	if err != nil || ld3 {
		t.Fatalf("turn 3 unexpected: ld=%v err=%v", ld3, err)
	}
	if !strings.Contains(wn3, oid) {
		t.Fatalf("expected one-time withdrawal notice referencing %s on turn 3, got %q", oid, wn3)
	}
}

func TestLegacySupersededSkippedAndForeignTargetEligible(t *testing.T) {
	for _, k := range harnessSessionEnvVars {
		t.Setenv(k, "")
	}
	const (
		spID    = "sp-leg-sup"
		decColl = "coll-dec"
		oriRoot = "ori-root"
		revRoot = "rev-root"
		revDS   = "ds-rev"
	)
	mkDecHist := func(oid, title, body, status, key, repo string, areas, sup []string) []map[string]any {
		return []map[string]any{
			{
				"version": "v2-" + oid, "author": "me", "dataset": "editor_blocks",
				"diff": map[string]any{"datasets": []map[string]any{{
					"dataset": "editor_blocks",
					"records": []map[string]any{{"id": "b1", "kind": "added", "fields": []map[string]any{{"path": []string{"text"}, "after": body}}}},
				}}},
			},
			{
				"version": "v1-" + oid, "author": "me", "dataset": "objects",
				"diff": map[string]any{"datasets": []map[string]any{{
					"dataset": "objects",
					"records": []map[string]any{{"id": oid, "kind": "added", "fields": []map[string]any{
						{"path": []string{"any", "name"}, "after": title},
						{"path": []string{"any", "description"}, "after": "Summary for " + oid},
						{"path": []string{decColl, "st"}, "after": []string{status}},
						{"path": []string{decColl, "ar"}, "after": areas},
						{"path": []string{decColl, "rp"}, "after": repo},
						{"path": []string{decColl, "ky"}, "after": key},
						{"path": []string{decColl, "su"}, "after": sup},
					}}},
				}}},
			},
		}
	}
	dSupHist := append([]map[string]any{{
		"version": "v3-d-sup", "author": "me", "dataset": "objects",
		"diff": map[string]any{"datasets": []map[string]any{{
			"dataset": "objects",
			"records": []map[string]any{{"id": "d-sup", "kind": "modified", "fields": []map[string]any{
				{"path": []string{decColl, "st"}, "before": []string{"accepted"}, "after": []string{"superseded"}},
			}}},
		}}},
	}}, mkDecHist("d-sup", "Old superseded rule", "Do not resurrect.", "accepted", "k-old", "github.com/org/repo", []string{"ui"}, []string{})...)
	histByID := map[string][]map[string]any{
		"d-sup":    dSupHist,
		"d-v2":     mkDecHist("d-v2", "Replacement rule", "Supersedes d-sup.", "accepted", "k-old", "github.com/org/repo", []string{"ui"}, []string{"d-sup"}),
		"d-target": mkDecHist("d-target", "Healthy foreign target", "Independent target.", "accepted", "k-target", "github.com/org/repo", []string{"api"}, []string{}),
		"d-source": mkDecHist("d-source", "Cross-subject source", "Points across subject.", "accepted", "k-source", "github.com/org/repo", []string{"ui"}, []string{"d-target"}),
	}
	rows := []map[string]any{
		{"id": "d-sup", "_ver": "v2", "any": map[string]any{"type": "page", "collections": []string{decColl}}},
		{"id": "d-v2", "_ver": "v2", "any": map[string]any{"type": "page", "collections": []string{decColl}}, decColl: map[string]any{"su": []string{"d-sup"}}},
		{"id": "d-target", "_ver": "v2", "any": map[string]any{"type": "page", "collections": []string{decColl}}},
		{"id": "d-source", "_ver": "v2", "any": map[string]any{"type": "page", "collections": []string{decColl}}, decColl: map[string]any{"su": []string{"d-target"}}},
	}

	var mu sync.Mutex
	var reviews []map[string]any
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/v1/spaces/"+spID:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": spID, "name": "Vault", "ownRole": "owner"})
		case strings.HasSuffix(p, "/members"):
			_ = json.NewEncoder(w).Encode(map[string]any{"members": []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}})
		case p == "/v1/spaces/"+spID+"/objects/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": rows, "storeEpoch": "ep1"})
		case p == "/v1/spaces/"+spID+"/modify" && r.Method == "POST":
			var body struct {
				Records []struct {
					Ops []struct {
						Value map[string]any `json:"value"`
					} `json:"ops"`
				} `json:"records"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			for _, rec := range body.Records {
				if len(rec.Ops) > 0 && rec.Ops[0].Value != nil {
					doc := map[string]any{"id": fmt.Sprintf("rev-%d", len(reviews)+1), "reviewer": "me"}
					for k, v := range rec.Ops[0].Value {
						doc[k] = v
					}
					reviews = append(reviews, doc)
				}
			}
			id := fmt.Sprintf("rev-%d", len(reviews))
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"changeId": id, "recordIds": []string{id}})
		case p == "/v1/spaces/"+spID+"/query":
			mu.Lock()
			out := append([]map[string]any(nil), reviews...)
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"records": out})
		case strings.HasSuffix(p, "/history"):
			parts := strings.Split(p, "/")
			oid := parts[len(parts)-2]
			var ch []map[string]any
			for _, h := range histByID[oid] {
				ch = append(ch, map[string]any{"version": h["version"], "author": h["author"], "dataset": h["dataset"]})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"changes": ch})
		case strings.HasSuffix(p, "/history/diff"):
			parts := strings.Split(p, "/")
			oid := parts[len(parts)-3]
			ver := r.URL.Query().Get("version")
			for _, h := range histByID[oid] {
				if h["version"] == ver {
					_ = json.NewEncoder(w).Encode(h["diff"])
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"datasets": []any{}})
		case strings.Contains(p, "/history/v1-"):
			w.WriteHeader(404)
		case strings.HasPrefix(p, "/v1/spaces/"+spID+"/objects/"):
			oid := strings.TrimPrefix(p, "/v1/spaces/"+spID+"/objects/")
			_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{
				"id": oid, "any": map[string]any{"type": "page", "name": oid, "collections": []string{decColl}},
			}})
		case p == "/v1/local/get":
			w.WriteHeader(404)
		case p == "/v1/local/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{})
		}
	})

	sp := &Space{
		Id:       spID,
		Name:     "Vault",
		Kind:     kindCollab,
		Usecases: map[string]bool{"collections": true},
		Bundles: map[string]*BundleState{
			"decision": {RootId: decColl, Props: map[string]string{"status": "st", "area": "ar", "key": "ky", "repo": "rp", "supersedes": "su"}},
			"origin":   {RootId: oriRoot, Props: map[string]string{"reviewBasis": "rb"}},
			"review":   {RootId: revRoot, Collections: map[string]string{dsReviews: revDS}},
		},
	}
	st := &State{Identity: "me", Spaces: map[string]*Space{spID: sp}}

	// Full plan: d-target IS eligible (not poisoned by incoming cross-subject link!),
	// d-v2 IS eligible and covers its legacy superseded predecessor d-sup,
	// d-sup is counted in SupersededLeftAlone (never resurrected!), d-source is MalformedLinks.
	plan, err := collectLegacyAdoptionPlan(c, st, []*Space{sp}, "org/repo", 0)
	if err != nil {
		t.Fatalf("collectLegacyAdoptionPlan: %v", err)
	}
	if len(plan.Candidates) != 2 || plan.Candidates[0].ObjectID != "d-target" || plan.Candidates[1].ObjectID != "d-v2" {
		t.Fatalf("expected healthy d-target and successor d-v2 eligible (matching M7 org/repo), got cands=%+v skipped=%+v", plan.Candidates, plan.Skipped)
	}
	if plan.Skipped.SupersededLeftAlone != 1 || plan.Skipped.MalformedLinks != 1 {
		t.Fatalf("expected SupersededLeftAlone=1 and MalformedLinks=1, got %+v", plan.Skipped)
	}
	// Commit legacy adoption batch and verify d-v2 is current while d-sup is historical/superseded.
	res, aerr := CommitLegacyAdoptionBatch(c, st, plan, "adopt")
	if aerr != nil || res.Adopted != 2 {
		t.Fatalf("CommitLegacyAdoptionBatch: res=%+v err=%v", res, aerr)
	}
	after, _, perr := ProjectSpaces(c, st, ProjectOptions{Spaces: []*Space{sp}})
	if perr != nil {
		t.Fatalf("ProjectSpaces: %v", perr)
	}
	if dv2 := after.Decisions[pureengine.ObjectRef{SpaceID: spID, ObjectID: "d-v2"}]; dv2.Applicability != pureengine.ApplicabilityCurrent {
		t.Fatalf("expected d-v2 current after adoption, got %+v", dv2)
	}
	if dsup := after.Decisions[pureengine.ObjectRef{SpaceID: spID, ObjectID: "d-sup"}]; dsup.Applicability != pureengine.ApplicabilityHistorical || dsup.Reason != "superseded" {
		t.Fatalf("expected d-sup historical/superseded after adoption, got %+v", dsup)
	}
}

func TestClientUpsertBatchesAndIsolates413(t *testing.T) {
	t.Run("batches by doc count and offsets rejection indexes", func(t *testing.T) {
		var calls int
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			var body struct {
				Records []UpsertRecord `json:"records"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			if len(body.Records) > upsertMaxDocs {
				t.Errorf("batch exceeded upsertMaxDocs: %d", len(body.Records))
			}
			rejs := []map[string]any{}
			for i, rec := range body.Records {
				if rec.Id == "rec-27" {
					rejs = append(rejs, map[string]any{"index": i, "id": rec.Id, "code": "invalid", "reason": "bad"})
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"created":    len(body.Records) - len(rejs),
				"updated":    0,
				"skipped":    0,
				"rejections": rejs,
			})
		})
		recs := make([]UpsertRecord, 30)
		for i := range recs {
			recs[i] = UpsertRecord{Id: fmt.Sprintf("rec-%02d", i), Fields: map[string]any{"body": "ok"}}
		}
		res, err := c.Upsert("sp", "obj", "ds", recs)
		if err != nil {
			t.Fatalf("unexpected err: %v", err)
		}
		if calls != 2 {
			t.Fatalf("expected 2 batches, got %d", calls)
		}
		if res.Created != 29 || len(res.Rejections) != 1 || res.Rejections[0].Index != 27 || res.Rejections[0].Id != "rec-27" {
			t.Fatalf("unexpected merged result: %+v", res)
		}
	})

	t.Run("batches by byte size and isolates 413 record", func(t *testing.T) {
		var stored []string
		var calls int
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			if len(raw) > 300*1024 {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "request.too_large", "message": "Request Entity Too Large"}})
				return
			}
			var body struct {
				Records []UpsertRecord `json:"records"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Error(err)
				return
			}
			for _, rec := range body.Records {
				stored = append(stored, rec.Id)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"created": len(body.Records)})
		})
		recs := []UpsertRecord{
			{Id: "ok-1", Fields: map[string]any{"body": strings.Repeat("a", 50*1024)}},
			{Id: "huge", Fields: map[string]any{"body": strings.Repeat("b", 350*1024)}},
			{Id: "ok-2", Fields: map[string]any{"body": strings.Repeat("c", 50*1024)}},
		}
		res, err := c.Upsert("sp", "obj", "ds", recs)
		if !isPayloadTooLarge(err) {
			t.Fatalf("expected 413 error, got %v", err)
		}
		if res.Created != 2 || len(stored) != 2 || stored[0] != "ok-1" || stored[1] != "ok-2" {
			t.Fatalf("expected ok-1 and ok-2 to sync despite huge record: res=%+v stored=%v calls=%d", res, stored, calls)
		}

		// A multi-record chunk under upsertMaxBytes that still trips server 413 falls back per record.
		stored = nil
		calls = 0
		cSmallLimit := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				return
			}
			if len(raw) > 150*1024 {
				w.WriteHeader(http.StatusRequestEntityTooLarge)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "request.too_large", "message": "Request Entity Too Large"}})
				return
			}
			var body struct {
				Records []UpsertRecord `json:"records"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				t.Error(err)
				return
			}
			for _, rec := range body.Records {
				stored = append(stored, rec.Id)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"created": len(body.Records)})
		})
		recsFallback := []UpsertRecord{
			{Id: "f1", Fields: map[string]any{"body": strings.Repeat("m", 100*1024)}},
			{Id: "f2", Fields: map[string]any{"body": strings.Repeat("n", 100*1024)}},
		}
		resFB, errFB := cSmallLimit.Upsert("sp", "obj", "ds", recsFallback)
		if errFB != nil {
			t.Fatalf("expected per-record fallback to succeed, got %v", errFB)
		}
		if calls != 3 || resFB.Created != 2 || len(stored) != 2 || stored[0] != "f1" || stored[1] != "f2" {
			t.Fatalf("expected 1 failed batch + 2 single retries, got calls=%d res=%+v stored=%v", calls, resFB, stored)
		}

		// Byte-chunked 3x120KiB upsert splits into 2 requests without hitting 300KiB limit.
		stored = nil
		calls = 0
		recs2 := []UpsertRecord{
			{Id: "a", Fields: map[string]any{"body": strings.Repeat("x", 120*1024)}},
			{Id: "b", Fields: map[string]any{"body": strings.Repeat("y", 120*1024)}},
			{Id: "c", Fields: map[string]any{"body": strings.Repeat("z", 120*1024)}},
		}
		res2, err2 := c.Upsert("sp", "obj", "ds", recs2)
		if err2 != nil {
			t.Fatalf("expected byte-chunked 3x120KiB upsert to succeed, got %v", err2)
		}
		if calls != 2 || res2.Created != 3 {
			t.Fatalf("expected 2 byte-chunked calls creating 3 records, got calls=%d res=%+v", calls, res2)
		}
	})

	t.Run("does not retry per-record on non-413 error", func(t *testing.T) {
		var calls int
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": "auth.forbidden", "message": "forbidden"}})
		})
		recs := []UpsertRecord{
			{Id: "a", Fields: map[string]any{"body": "1"}},
			{Id: "b", Fields: map[string]any{"body": "2"}},
		}
		if _, err := c.Upsert("sp", "obj", "ds", recs); err == nil {
			t.Fatal("expected 403 error")
		}
		if calls != 1 {
			t.Fatalf("expected single request on 403, got %d", calls)
		}
	})
}
