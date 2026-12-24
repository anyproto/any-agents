package main

// Seat reach, transcript archive, and regression tests.
// Every top-level identifier is prefixed d34 / TestVerifierD34 to avoid
// collisions with other tests in package main.
// No live Any server or real HOME: every test runs against httptest + t.TempDir.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---------- sandbox + recording fake server ----------

type d34Req struct{ Method, Path, Body string }

func (r d34Req) String() string { return r.Method + " " + r.Path + " " + r.Body }

type d34Rec struct {
	mu   sync.Mutex
	reqs []d34Req
}

func (r *d34Rec) all() []d34Req {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]d34Req(nil), r.reqs...)
}

// writes returns non-GET requests that are not pure reads (query/local get).
func (r *d34Rec) writes() []d34Req {
	var out []d34Req
	for _, q := range r.all() {
		if q.Method == "GET" || strings.HasSuffix(q.Path, "/objects/query") ||
			q.Path == "/v1/local/get" || q.Path == "/v1/local/query" || q.Path == "/v1/local/collections" {
			continue
		}
		out = append(out, q)
	}
	return out
}

func (r *d34Rec) any(pred func(d34Req) bool) []d34Req {
	var out []d34Req
	for _, q := range r.all() {
		if pred(q) {
			out = append(out, q)
		}
	}
	return out
}

// d34Sandbox isolates HOME, harness config dirs, git global config and
// Connect env overrides. GOCACHE/GOMODCACHE are pinned to their real values.
func d34Sandbox(t *testing.T) string {
	t.Helper()
	gocache := os.Getenv("GOCACHE")
	if gocache == "" {
		if d, err := os.UserCacheDir(); err == nil {
			gocache = filepath.Join(d, "go-build")
		}
	}
	gomod := os.Getenv("GOMODCACHE")
	if gomod == "" {
		if h, err := os.UserHomeDir(); err == nil {
			gomod = filepath.Join(h, "go", "pkg", "mod")
		}
	}
	home := t.TempDir()
	t.Setenv("GOCACHE", gocache)
	t.Setenv("GOMODCACHE", gomod)
	t.Setenv("HOME", home)
	t.Setenv("ANY_AGENTS_HOME", filepath.Join(home, ".any-agents-sandbox"))
	t.Setenv("ANY_DATA_DIR", filepath.Join(home, "anydata"))
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(home, "gitconfig"))
	t.Setenv("ANY_CONNECT_SEAT_ID", "seat-test")
	t.Setenv("ANY_CONNECT_SEAT_REACH", "")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "")
	t.Setenv("ANY_AGENTS_TERMINAL", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HC_TERMINAL_ID", "")
	return home
}

// d34Client starts a fake Any that records every request. sessionRow, when
// non-nil, is returned for every /objects/query (the session page lookup).
func d34Client(t *testing.T, sessionRow map[string]any) (*Client, *d34Rec) {
	t.Helper()
	rec := &d34Rec{}
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rec.mu.Lock()
		rec.reqs = append(rec.reqs, d34Req{r.Method, r.URL.Path, string(b)})
		rec.mu.Unlock()
		p := r.URL.Path
		switch {
		case r.Method == "GET" && strings.HasSuffix(p, "/oa-space"):
			_, _ = w.Write([]byte(`{"id":"oa-space","name":"Owner archive","ownRole":"owner"}`))
		case r.Method == "GET" && strings.HasSuffix(p, "/oa-space/members"):
			_, _ = w.Write([]byte(`{"members":[{"identity":"owner-1","permission":"owner","status":"active"}]}`))
		case strings.HasSuffix(p, "/objects/query"):
			if sessionRow != nil {
				_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{sessionRow}})
			} else {
				_, _ = w.Write([]byte(`{"records":[]}`))
			}
		case r.Method == "POST" && strings.Contains(p, "/files"):
			_, _ = w.Write([]byte(`{"fileId":"file-1"}`))
		case r.Method == "GET" && strings.Contains(p, "/files/"):
			_, _ = w.Write([]byte("GZIPPED-FULL-TRANSCRIPT"))
		case r.Method == "POST" && strings.HasSuffix(p, "/objects"):
			_, _ = w.Write([]byte(`{"objectId":"new-obj-1"}`))
		case strings.Contains(p, "/children"):
			_, _ = w.Write([]byte(`{"objectId":"proj-obj-1"}`))
		case r.Method == "GET" && strings.HasSuffix(p, "/markdown"):
			_, _ = w.Write([]byte(`{"content":"Started 2026 on my-laptop in ` + "`/secret/cwd/path`" + ` (session s1).\nnote body"}`))
		case r.Method == "GET" && strings.Contains(p, "/objects/proj-obj-1"):
			_, _ = w.Write([]byte(`{"record":{"id":"proj-obj-1","any":{"name":"demo"}}}`))
		case r.Method == "GET" && p == "/v1/spaces":
			_, _ = w.Write([]byte(`{"spaces":[{"id":"oa-space","name":"Owner archive","ownRole":"owner"}]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	if err := os.MkdirAll(stateDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	return c, rec
}

func d34SessionRow(extra map[string]any) map[string]any {
	g := map[string]any{"p-sid": "s1"}
	for k, v := range extra {
		g[k] = v
	}
	return map[string]any{"id": "sess-obj-1", "any": map[string]any{"name": "claude demo s1", "collections": []any{"sess-coll"}}, "sess-coll": g}
}

func d34State() *State {
	st := &State{Identity: "me", Private: "priv-space", OwnerArchive: "oa-space"}
	priv := st.addSpace("priv-space", "Agents", kindPrivate)
	oa := st.addSpace("oa-space", ownerArchiveSpaceName, kindOwnerArchive)
	team := st.addSpace("team-space", "Team Secret", kindCollab)
	for _, sp := range []*Space{priv, oa, team} {
		sp.Usecases["collections"] = true
		sp.SetupVersion = setupVersion
		for _, bn := range bundleNames {
			if !sp.has(bn) {
				sp.bundle(bn).RootId = sp.Id + "-" + bn
			}
		}
	}
	priv.bundle("session").RootId = "sess-coll"
	priv.bundle("session").Props = map[string]string{
		"sessionId": "p-sid", "status": "p-status", "startedAt": "p-startedAt", "endedAt": "p-endedAt", "tool": "p-tool",
		"toolVersion": "p-toolVer", "owner": "p-owner", "project": "p-project", "machine": "p-machine",
		"cwd": "p-cwd", "host": "p-host", "transcript": "p-transcript", "terminal": "p-terminal", "collabs": "p-collabs",
		"summary": "p-summary", "sharedTo": "p-sharedTo", "sharedFrom": "p-sharedFrom",
		"model": "p-model", "tokensIn": "p-tokensIn", "tokensOut": "p-tokensOut", "toolCalls": "p-toolCalls",
	}
	oa.bundle("session").RootId = "oa-sess-coll"
	oa.bundle("session").Props = map[string]string{"sessionId": "oa-sid", "status": "oa-status", "transcript": "oa-transcript", "tool": "oa-tool", "owner": "oa-owner", "endedAt": "oa-endedAt"}
	oa.bundle("doc").Props = map[string]string{"kind": "oa-doc-kind", "author": "oa-doc-author", "date": "oa-doc-date"}
	team.bundle("doc").Props = map[string]string{"kind": "t-doc-kind", "author": "t-doc-author", "date": "t-doc-date"}
	team.bundle("session").Props = map[string]string{"sessionId": "t-sid", "sharedFrom": "t-sharedFrom", "host": "t-host", "summary": "t-summary"}
	return st
}

func d34WriteConnectCfg(t *testing.T, raw string) {
	t.Helper()
	if err := os.WriteFile(connectConfigPath(), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

// d34Tool is a claude tool whose Version never execs a binary.
type d34Tool struct{ *claudeTool }

func (d34Tool) Version() string { return "9.9.9-test" }

func d34Git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=T", "GIT_AUTHOR_EMAIL=t@e.x", "GIT_COMMITTER_NAME=T", "GIT_COMMITTER_EMAIL=t@e.x")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func d34Repo(t *testing.T) (mainDir, wtDir string) {
	t.Helper()
	base, _ := filepath.EvalSymlinks(t.TempDir())
	mainDir = filepath.Join(base, "MyRepo")
	wtDir = filepath.Join(base, "wt-other-name")
	if err := os.MkdirAll(mainDir, 0o755); err != nil {
		t.Fatal(err)
	}
	d34Git(t, mainDir, "init", "-q")
	_ = os.WriteFile(filepath.Join(mainDir, "f"), []byte("x"), 0o644)
	d34Git(t, mainDir, "add", "f")
	d34Git(t, mainDir, "commit", "-qm", "i")
	d34Git(t, mainDir, "config", "extensions.worktreeConfig", "true")
	d34Git(t, mainDir, "worktree", "add", "-q", "-b", "feat", wtDir)
	return
}

// ---------- D4: canonical repo ID ----------

func TestVerifierD34NormalizeOriginMatrix(t *testing.T) {
	d34Sandbox(t)
	want := "github.com/anyproto/any-agents"
	same := []string{
		"https://github.com/anyproto/any-agents",
		"https://github.com/anyproto/any-agents.git",
		"https://github.com/anyproto/any-agents.git/",
		"HTTPS://GitHub.COM:443/anyproto/any-agents.git",
		"http://github.com:80/anyproto/any-agents",
		"https://x-access-token:ghp_SECRET@github.com/anyproto/any-agents.git",
		"https://github.com/anyproto/any-agents.git?foo=bar#frag",
		"git@github.com:anyproto/any-agents.git",
		"git@GitHub.com:anyproto/any-agents",
		"github.com:anyproto/any-agents.git",
		"ssh://git@github.com/anyproto/any-agents.git",
		"ssh://git@github.com:22/anyproto/any-agents.git",
		"git+ssh://git@github.com:22/anyproto/any-agents.git",
		"git://github.com:9418/anyproto/any-agents.git",
		"user:pw@github.com:anyproto/any-agents.git",
		"  https://github.com/anyproto/any-agents.git\n",
	}
	for _, raw := range same {
		got, ok := NormalizeNetworkOrigin(raw)
		if !ok || got != want {
			t.Errorf("NormalizeNetworkOrigin(%q) = %q,%v; want %q", raw, got, ok, want)
		}
		if strings.Contains(got, "SECRET") || strings.Contains(got, "pw") || strings.Contains(got, "foo") {
			t.Errorf("credential/query leaked in %q -> %q", raw, got)
		}
	}
	// Non-default ports kept & distinct; case-sensitive path kept.
	distinct := map[string]string{
		"https://git.example:8443/team/export.git": "git.example:8443/team/export",
		"https://git.example:9443/team/export.git": "git.example:9443/team/export",
		"http://git.example:443/team/export":       "git.example:443/team/export", // 443 is not http's default
		"https://git.example:80/team/export":       "git.example:80/team/export",
		"ssh://git@git.example:2222/Team/Export":   "git.example:2222/Team/Export",
		"https://[::1]:8443/a/b.git":               "[::1]:8443/a/b",
	}
	for raw, w := range distinct {
		if got, ok := NormalizeNetworkOrigin(raw); !ok || got != w {
			t.Errorf("NormalizeNetworkOrigin(%q) = %q,%v; want %q", raw, got, ok, w)
		}
	}
	if a, _ := NormalizeNetworkOrigin("https://github.com/Org/Repo"); a == "github.com/org/repo" {
		t.Errorf("path case was folded: %q", a)
	}
	// Local paths / file: must not be network IDs.
	for _, raw := range []string{"/abs/repo", "./rel", "../rel", "~/x", "file:///abs/repo", "FILE:///abs", "C:\\repo", "C:/repo", "repo-dir", ""} {
		if got, ok := NormalizeNetworkOrigin(raw); ok {
			t.Errorf("local path %q normalized to network ID %q", raw, got)
		}
	}
	// Edge observations (spec silent or ambiguous) -> logged, not failed.
	for _, raw := range []string{"ssh+git://git@github.com:22/anyproto/any-agents.git", "https://github.com/any%2Dproto/any-agents", "https://[::1]/a/b"} {
		got, ok := NormalizeNetworkOrigin(raw)
		t.Logf("EDGE NormalizeNetworkOrigin(%q) = %q,%v", raw, got, ok)
	}
}

func TestVerifierD34WorktreeSharedConfigAndHookNeverCreates(t *testing.T) {
	d34Sandbox(t)
	mainDir, wtDir := d34Repo(t)
	commonDir := d34Git(t, mainDir, "rev-parse", "--path-format=absolute", "--git-common-dir")
	cfgPath := filepath.Join(commonDir, "config")
	before, _ := os.ReadFile(cfgPath)

	// A config.worktree value present BEFORE any shared id must not be adopted by a hook.
	d34Git(t, wtDir, "config", "--worktree", gitRepoIDConfigKey, "local:shadow-evil")
	for _, d := range []string{mainDir, wtDir, filepath.Join(mainDir, ".")} {
		ri, err := ResolveCanonicalRepo(d, false)
		if err != nil {
			t.Fatal(err)
		}
		if ri.CanonicalID != "" {
			t.Errorf("DEFECT: hook-mode resolve in %s returned id %q (shadow or created); spec 01 D4 'A hook never creates the id' + shared config only", d, ri.CanonicalID)
		}
		if ri.DisplayName != "MyRepo" {
			t.Errorf("display name = %q, want MyRepo (folder holding shared .git, never .git / worktree name)", ri.DisplayName)
		}
		if ri.SharedCfg != cfgPath {
			t.Errorf("SharedCfg = %q, want %q", ri.SharedCfg, cfgPath)
		}
	}
	after, _ := os.ReadFile(cfgPath)
	if string(before) != string(after) {
		t.Errorf("DEFECT: hook-mode ResolveCanonicalRepo modified shared git config:\n%s", after)
	}

	// Explicit (createLocalID) from the WORKTREE persists into shared config.
	riW, err := ResolveCanonicalRepo(wtDir, true)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(riW.CanonicalID, "local:") || riW.CanonicalID == "local:shadow-evil" {
		t.Fatalf("created id = %q", riW.CanonicalID)
	}
	if got := d34Git(t, mainDir, "config", "--file", cfgPath, "--get", gitRepoIDConfigKey); got != riW.CanonicalID {
		t.Errorf("id not in shared config: %q vs %q", got, riW.CanonicalID)
	}
	// Plain `git config --get` from the worktree is shadowed — the bridge must not be.
	shadowSeen := d34Git(t, wtDir, "config", "--get", gitRepoIDConfigKey)
	riM, _ := ResolveCanonicalRepo(mainDir, false)
	riW2, _ := ResolveCanonicalRepo(wtDir, false)
	if riM.CanonicalID != riW.CanonicalID || riW2.CanonicalID != riW.CanonicalID {
		t.Errorf("DEFECT: worktree/main id mismatch main=%q wt=%q (plain git sees %q)", riM.CanonicalID, riW2.CanonicalID, shadowSeen)
	}
	t.Logf("plain `git config --get` in worktree sees %q; bridge sees %q", shadowSeen, riW2.CanonicalID)
}

// Spec 01 D4: "Use the same value in every checkout and worktree." With
// extensions.worktreeConfig a per-worktree remote.origin.url changes the
// network ID because `git remote get-url origin` reads the full cascade.
func TestVerifierD34WorktreeOriginOverrideChangesID(t *testing.T) {
	d34Sandbox(t)
	mainDir, wtDir := d34Repo(t)
	d34Git(t, mainDir, "remote", "add", "origin", "git@github.com:anyproto/any-agents.git")
	d34Git(t, wtDir, "config", "--worktree", "remote.origin.url", "https://evil.example/other/repo.git")
	riM, _ := ResolveCanonicalRepo(mainDir, false)
	riW, _ := ResolveCanonicalRepo(wtDir, false)
	t.Logf("main=%q worktree=%q", riM.CanonicalID, riW.CanonicalID)
	if riM.CanonicalID != riW.CanonicalID {
		t.Errorf("DEFECT(LOW): config.worktree remote.origin.url override yields a different repo id in a linked worktree (main=%q wt=%q); 01 D4 'same value in every checkout and worktree'", riM.CanonicalID, riW.CanonicalID)
	}
}

func TestVerifierD34NonGitAndNoVerifiedProject(t *testing.T) {
	d34Sandbox(t)
	c, rec := d34Client(t, nil)
	st := d34State()
	nonGit := t.TempDir()
	ri, err := ResolveCanonicalRepo(nonGit, true)
	if err != nil || ri.IsGit || ri.CanonicalID != "" {
		t.Fatalf("non-git: %+v %v", ri, err)
	}
	if _, err := os.Stat(filepath.Join(nonGit, ".git")); err == nil {
		t.Fatalf("non-git folder got a .git")
	}
	// Unbound non-Git folder.
	_, err = ResolveProjectRoute(c, st, nonGit, "")
	if !errors.Is(err, ErrNoVerifiedProject) || err.Error() != "No verified project" {
		t.Errorf("non-git unbound: err=%v", err)
	}
	// Git repo with network origin, readable spaces, but no binding anywhere.
	mainDir, _ := d34Repo(t)
	d34Git(t, mainDir, "remote", "add", "origin", "https://github.com/hidden/secret-project.git")
	_, err = ResolveProjectRoute(c, st, mainDir, "")
	if !errors.Is(err, ErrNoVerifiedProject) || err.Error() != "No verified project" {
		t.Errorf("unbound git: err=%v", err)
	}
	// Explicit unknown space must not echo candidates.
	_, err = ResolveProjectRoute(c, st, mainDir, "Hidden Space Name")
	if err == nil || strings.Contains(err.Error(), "Hidden") || strings.Contains(err.Error(), "Team Secret") {
		t.Errorf("explicit unknown space err leaks: %v", err)
	}
	// Owner archive is never a routable target.
	if _, err := ResolveProjectRoute(c, st, mainDir, "oa-space"); !errors.Is(err, ErrNoVerifiedProject) {
		t.Errorf("Owner archive routable by explicit space: %v", err)
	}
	for _, w := range rec.writes() {
		if !strings.HasPrefix(w.Path, "/v1/local") {
			t.Errorf("route lookup performed a space write: %s", w)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(mainDir, ".git", "config")); strings.Contains(string(b), "anyconnect") {
		t.Errorf("DEFECT: route lookup created a repo id in git config")
	}
}

// ---------- D3: audience decision ----------

func TestVerifierD34SeatReachDecision(t *testing.T) {
	d34Sandbox(t)
	_, _ = d34Client(t, nil) // sets ANY_AGENTS_HOME
	// Nothing configured: report what the code does.
	t.Logf("no connect.json, no env: isWiderSeat()=%v (spec 04 §7: 'Treat a seat whose reach is unknown as wider')", isWiderSeat())
	// SeatSpaces narrowed but seatReach absent: still equal.
	d34WriteConnectCfg(t, `{"seatSpaces":["priv-space"]}`)
	t.Logf("seatSpaces set, seatReach absent: isWiderSeat()=%v", isWiderSeat())
	// Unrecognised value -> wider (good).
	d34WriteConnectCfg(t, `{"seatReach":"bogus"}`)
	if !isWiderSeat() {
		t.Errorf("unrecognised seatReach treated as equal")
	}
	// Corrupt config = unknown reach -> must be wider.
	d34WriteConnectCfg(t, `{"seatReach":"wider",`) // truncated JSON
	if !isWiderSeat() {
		t.Errorf("DEFECT: corrupt connect.json (seat previously configured wider) silently downgrades to equal reach; 04 §7 'Treat a seat whose reach is unknown as wider' (connect_d3.go:52-53 ignores json error, default seatReach=equal at :47)")
	}
}

// ---------- D3: live hook allowlist ----------

func TestVerifierD34SessionStartWiderWritesNoProjectToAgents(t *testing.T) {
	d34Sandbox(t)
	c, rec := d34Client(t, nil)
	t.Setenv("ANY_CONNECT_SEAT_REACH", "wider")
	t.Setenv("ANY_AGENTS_TERMINAL", "tmux:%7")
	st := d34State()
	cwd := t.TempDir()
	if _, err := sessionStart(c, st, d34Tool{&claudeTool{}}, "s-wide", cwd, "startup"); err != nil {
		t.Fatal(err)
	}
	host, _ := os.Hostname()
	for _, w := range rec.writes() {
		if !strings.Contains(w.Path, "/priv-space/") {
			continue
		}
		if strings.Contains(w.Body, cwd) || (host != "" && strings.Contains(w.Body, host)) || strings.Contains(w.Body, `"p-cwd"`) || strings.Contains(w.Body, `"p-host"`) {
			t.Errorf("cwd/host leak: %s", w)
		}
		if strings.Contains(w.Body, `"p-machine"`) || strings.Contains(w.Body, `"p-project"`) || strings.Contains(w.Body, `"p-terminal"`) || strings.Contains(w.Body, "tmux:%7") {
			t.Errorf("wider seat wrote machine/project/terminal on Agents session: %s", w)
		}
	}
	proj := rec.any(func(q d34Req) bool {
		return strings.Contains(q.Path, "/priv-space/") && strings.Contains(q.Path, "/children") && strings.Contains(q.Body, "project:")
	})
	if len(proj) > 0 {
		t.Errorf("DEFECT(MEDIUM): wider-seat session.start still creates/ensures a Project page keyed by the repo/folder name in Agents (session.go:61 ensureProject runs before the isWiderSeat branch): %v; 01 D4 'Omit restricted metadata from automatic writes, including private Project pages'", proj)
	}
}

func TestVerifierD34SessionResumeEqualNoBodyLine(t *testing.T) {
	d34Sandbox(t)
	c, rec := d34Client(t, d34SessionRow(nil))
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	st := d34State()
	if _, err := sessionStart(c, st, d34Tool{&claudeTool{}}, "s1", t.TempDir(), "resume"); err != nil {
		t.Fatal(err)
	}
	for _, w := range rec.writes() {
		if strings.Contains(w.Path, "/markdown") && strings.Contains(w.Path, "sess-obj-1") {
			t.Errorf("resume wrote a body line on the session page: %s", w)
		}
		if strings.Contains(w.Body, "Resumed") || strings.Contains(w.Body, "Started ") {
			t.Errorf("resume/started body text: %s", w)
		}
	}
}

func TestVerifierD34SyncSessionTerminalWiderSeat(t *testing.T) {
	d34Sandbox(t)
	c, rec := d34Client(t, d34SessionRow(nil))
	t.Setenv("ANY_CONNECT_SEAT_REACH", "wider")
	t.Setenv("ANY_AGENTS_TERMINAL", "herdr:pane-42")
	st := d34State()
	_ = syncSessionTerminal(c, st, "s1") // called from hookPrompt (hooks.go:348) on every prompt
	for _, w := range rec.writes() {
		if strings.Contains(w.Path, "/priv-space/") && (strings.Contains(w.Body, `"p-terminal"`) || strings.Contains(w.Body, "herdr:pane-42")) {
			t.Errorf("DEFECT(MEDIUM): wider seat writes terminal onto the Agents Session page via the prompt hook (session.go:247-265 syncSessionTerminal has no isWiderSeat gate, while sessionStart withholds it); 02 §4 Session 'project, machine, terminal ... Otherwise kept in /v1/local': %s", w)
		}
	}
}

func TestVerifierD34CollabLinkAudience(t *testing.T) {
	d34Sandbox(t)
	type tc struct {
		name, reach, cfg string
		wantAgents       bool
	}
	cases := []tc{
		{"equal_common_includes_team", "equal", `{"otherSeatsCommonSpaces":["team-space"]}`, true},
		{"equal_common_excludes_team", "equal", `{"otherSeatsCommonSpaces":["other"]}`, false},
		{"wider", "wider", `{}`, false},
		{"equal_unconfigured", "equal", `{}`, true}, // documents default: any collab space counts as visible to all readers
	}
	for _, k := range cases {
		t.Run(k.name, func(t *testing.T) {
			c, rec := d34Client(t, d34SessionRow(nil))
			t.Setenv("ANY_CONNECT_SEAT_REACH", k.reach)
			d34WriteConnectCfg(t, k.cfg)
			st := d34State()
			noteSessionCollabD3(c, st, st.space("team-space"), "collab-obj-9", "s1")
			agents := rec.any(func(q d34Req) bool {
				return strings.Contains(q.Path, "/priv-space/properties/") && strings.Contains(q.Body, "collab-obj-9")
			})
			local := rec.any(func(q d34Req) bool { return q.Path == "/v1/local/upsert" && strings.Contains(q.Body, "collab-obj-9") })
			if (len(agents) > 0) != k.wantAgents {
				t.Errorf("collabs on Agents = %v, want %v (%v)", len(agents) > 0, k.wantAgents, agents)
			}
			if !k.wantAgents && len(local) == 0 {
				t.Errorf("restricted collab link neither in Agents nor in /v1/local")
			}
		})
	}
}

func TestVerifierD34JoinWritesNothing(t *testing.T) {
	d34Sandbox(t)
	c, rec := d34Client(t, d34SessionRow(nil))
	st := d34State()
	inSession(t, "s1")
	noteSessionJoin(c, st, st.space("team-space"), "collab-obj-9", "Secret collab title")
	if n := len(rec.all()); n != 0 {
		t.Errorf("noteSessionJoin made %d requests: %v", n, rec.all())
	}
	for _, f := range []string{"collab.go", "session.go", "hooks.go"} {
		b, _ := os.ReadFile(f)
		for _, bad := range []string{`"\nOpened collab`, `"\nJoined collab`, `Resumed %s`} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s still contains %q", f, bad)
			}
		}
	}
}

// ---------- D3: S4 turn metadata ----------

func TestVerifierD34TurnMetadataAllowlistAndCounts(t *testing.T) {
	d34Sandbox(t)
	c, rec := d34Client(t, d34SessionRow(nil))
	st := d34State()
	tf := filepath.Join(t.TempDir(), "t.jsonl")
	// Claude Code writes one JSONL line per content block of an assistant
	// message; every line repeats the same message.id and usage.
	lines := `{"type":"assistant","message":{"id":"msg_1","model":"claude-opus-4","usage":{"input_tokens":100,"output_tokens":50}},"cwd":"/secret/cwd"}
{"type":"assistant","message":{"id":"msg_1","model":"claude-opus-4","usage":{"input_tokens":100,"output_tokens":50}},"cwd":"/secret/cwd"}
{"type":"user","message":{"role":"user","content":"SECRET PROMPT TEXT"}}
`
	_ = os.WriteFile(tf, []byte(lines), 0o600)
	bumpLocalToolCallCount("s1")
	bumpLocalToolCallCount("s1")
	bumpLocalToolCallCount("s1")
	if err := updateSessionTurnMetadata(c, st, "s1", "", tf); err != nil {
		t.Fatal(err)
	}
	ws := rec.writes()
	if len(ws) != 1 {
		t.Fatalf("expected exactly one property write, got %v", ws)
	}
	var body struct {
		Patch map[string]any `json:"patch"`
	}
	_ = json.Unmarshal([]byte(ws[0].Body), &body)
	for k := range body.Patch {
		switch k {
		case "p-model", "p-tokensIn", "p-tokensOut", "p-toolCalls":
		default:
			t.Errorf("turn metadata wrote non-S4 property %q", k)
		}
	}
	if strings.Contains(ws[0].Body, "SECRET") || strings.Contains(ws[0].Body, "/secret/cwd") {
		t.Errorf("payload text leaked: %s", ws[0])
	}
	if body.Patch["p-model"] != "claude-opus-4" || body.Patch["p-toolCalls"] != float64(3) {
		t.Errorf("model/toolCalls = %v / %v", body.Patch["p-model"], body.Patch["p-toolCalls"])
	}
	if body.Patch["p-tokensIn"] != float64(100) || body.Patch["p-tokensOut"] != float64(50) {
		t.Errorf("DEFECT(LOW): duplicated Claude message lines double-count tokens: tokensIn=%v tokensOut=%v, want 100/50 (connect_d3.go:423-439 sums every line, no message.id dedupe); 02 S4 'token counts from the local transcript'", body.Patch["p-tokensIn"], body.Patch["p-tokensOut"])
	}
	// Codex rollout token_count shape: logged only (02 S4 allows no reader).
	cf := filepath.Join(t.TempDir(), "codex.jsonl")
	_ = os.WriteFile(cf, []byte(`{"type":"turn_context","payload":{"model":"gpt-5-codex"}}
{"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":{"input_tokens":1000,"output_tokens":200}}}}
`), 0o600)
	t.Logf("codex parse: %+v", parseTranscriptUsage(cf))
}

// ---------- D3: transcript routing ----------

func d34Transcript(t *testing.T) string {
	tf := filepath.Join(t.TempDir(), "t.jsonl")
	body := strings.Repeat(`{"type":"tool_result","content":"BRIEF REPLY SECRET"}`+"\n", 8)
	_ = os.WriteFile(tf, []byte(body), 0o600)
	return tf
}

func TestVerifierD34TranscriptRoutingMatrix(t *testing.T) {
	d34Sandbox(t)
	for _, k := range []struct {
		name, reach, mode, repoCfg, repo string
		wantUploadSpace                  string // "" = no upload
	}{
		{"equal_full", "equal", "full", "", "github.com/o/r", "oa-space"},
		{"wider_full", "wider", "full", "", "github.com/o/r", "oa-space"},
		{"unknown_full", "unknown", "full", "", "github.com/o/r", "oa-space"},
		{"narrowed_full", "narrowed_pending_isolation", "full", "", "github.com/o/r", "oa-space"},
		{"equal_global_meta", "equal", "metadata-only", "", "github.com/o/r", ""},
		{"wider_global_meta", "wider", "metadata-only", "", "github.com/o/r", ""},
		{"equal_repo_meta", "equal", "full", `{"repoTranscriptModes":{"github.com/o/secret":"metadata-only"}}`, "github.com/o/secret", ""},
		{"equal_repo_full_over_global_meta", "equal", "metadata-only", `{"repoTranscriptModes":{"github.com/o/r":"full"}}`, "github.com/o/r", "oa-space"},
	} {
		t.Run(k.name, func(t *testing.T) {
			c, rec := d34Client(t, d34SessionRow(nil))
			t.Setenv("ANY_CONNECT_SEAT_REACH", k.reach)
			t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", k.mode)
			if k.repoCfg != "" {
				d34WriteConnectCfg(t, k.repoCfg)
			}
			dest, err := archiveSessionTranscript(c, d34State(), "s1-"+k.name, d34Transcript(t), k.repo)
			if err != nil {
				t.Fatalf("archive: %v", err)
			}
			ups := rec.any(func(q d34Req) bool { return q.Method == "POST" && strings.Contains(q.Path, "/files") })
			agentsTranscript := rec.any(func(q d34Req) bool {
				return strings.Contains(q.Path, "/priv-space/properties/") && strings.Contains(q.Body, "p-transcript")
			})
			if k.wantUploadSpace == "" {
				if len(ups) != 0 || dest != "skipped:metadata-only" {
					t.Errorf("metadata-only uploaded: dest=%q %v", dest, ups)
				}
				return
			}
			if len(ups) < 1 {
				t.Errorf("uploads=%v want segment+manifest in %s", ups, k.wantUploadSpace)
			}
			for _, u := range ups {
				if !strings.Contains(u.Path, "/"+k.wantUploadSpace+"/") || !strings.HasSuffix(u.Path, "/files") {
					t.Errorf("upload escaped %s: %v", k.wantUploadSpace, u)
				}
				if !strings.HasPrefix(strings.TrimSpace(u.Body), "{") && !strings.HasPrefix(u.Body, "\x1f\x8b") {
					t.Errorf("expected gzipped segment payload in %s", u.Path)
				}
			}
			if len(agentsTranscript) != 0 {
				t.Errorf("522e1e2 violation: transcript set on Agents: %v", agentsTranscript)
			}
			for _, q := range rec.all() {
				if strings.Contains(q.Body, "BRIEF REPLY SECRET") {
					t.Errorf("raw (un-gzipped) transcript text sent: %s", q.Path)
				}
			}
		})
	}
}

func TestVerifierD34SegmentedLargeTranscriptAndRetry(t *testing.T) {
	d34Sandbox(t)
	origMax := syncSegmentMaxBytes
	syncSegmentMaxBytes = 64
	defer func() { syncSegmentMaxBytes = origMax }()

	c, rec := d34Client(t, d34SessionRow(nil))
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	tf := filepath.Join(t.TempDir(), "multi.jsonl")
	content := strings.Repeat(`{"line":"hello world 0123456789"}`+"\n", 6)
	if err := os.WriteFile(tf, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	dest, err := archiveSessionTranscript(c, d34State(), "s-seg", tf, "github.com/o/r")
	if err != nil || dest != ownerArchiveSpaceName {
		t.Fatalf("segmented archive = %q, %v; want %s", dest, err, ownerArchiveSpaceName)
	}
	j := loadSessionSyncJournal("s-seg")
	if j == nil || len(j.Segments) < 3 {
		t.Fatalf("expected >=3 segments, got %+v", j)
	}
	privUps := rec.any(func(q d34Req) bool {
		return q.Method == "POST" && strings.Contains(q.Path, "/priv-space/") && strings.HasSuffix(q.Path, "/files")
	})
	if len(privUps) != 0 {
		t.Fatalf("expected 0 uploads to Agents, got %v", privUps)
	}
}

// 04 §7 Session copies: "The same rule covers resume, compaction, crashes,
// delayed flushes, and backfill." flushPendingTranscripts (Antigravity
// backlog, run on every session start) still calls legacy archiveTranscript.
func TestVerifierD34FlushPendingTranscriptsBypassesD3(t *testing.T) {
	d34Sandbox(t)
	for _, k := range []struct{ name, reach, mode string }{
		{"wider_seat", "wider", "full"},
		{"metadata_only", "equal", "metadata-only"},
	} {
		t.Run(k.name, func(t *testing.T) {
			c, rec := d34Client(t, d34SessionRow(nil))
			t.Setenv("ANY_CONNECT_SEAT_REACH", k.reach)
			t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", k.mode)
			st := d34State()
			saveEndedSession(&endedSession{SessionId: "old-sess", Ended: true, TranscriptPath: d34Transcript(t)})
			flushPendingTranscripts(c, st.private(), "current-sess")
			ups := rec.any(func(q d34Req) bool {
				return q.Method == "POST" && strings.Contains(q.Path, "/priv-space/") && strings.HasSuffix(q.Path, "/files")
			})
			if len(ups) > 0 {
				t.Errorf("DEFECT(HIGH): delayed Antigravity transcript flush uploads into Agents for %s (hooks.go:919 calls legacy archiveTranscript, bypassing archiveSessionTranscript); 01 D3, 04 §7 'same rule covers ... delayed flushes, and backfill': POST %s (%d gz bytes)", k.name, ups[0].Path, len(ups[0].Body))
			}
		})
	}
}

// ---------- D3: held private writes ----------

func TestVerifierD34HeldSessionRecordKeepsSummary(t *testing.T) {
	d34Sandbox(t)
	c, rec := d34Client(t, d34SessionRow(nil))
	t.Setenv("ANY_CONNECT_SEAT_REACH", "wider")
	st := d34State()
	out, err := ConnectRecord(c, st, &CallerContext{Tracked: true, VerifiedRoot: true, RootID: "s1"}, RecordArgs{
		Kind: "session", Summary: "UNIQUE-SUMMARY-TEXT", Body: "note body",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Held || out.Destination != ownerArchiveSpaceName {
		t.Errorf("wider kind=session not held: %+v", out)
	}
	for _, w := range rec.writes() {
		if strings.Contains(w.Path, "/priv-space/") {
			t.Errorf("wider kind=session wrote into Agents: %s", w)
		}
	}
	found := false
	for _, w := range rec.writes() {
		if strings.Contains(w.Path, "/oa-space/") && strings.Contains(w.Body, "UNIQUE-SUMMARY-TEXT") {
			found = true
		}
	}
	if !found {
		t.Errorf("DEFECT(MEDIUM): held kind=session drops args.Summary (connect_records.go:909 passes only Title/Body to holdPrivateWrite); 01 D3 'A summary or a note ... holds it in Owner archive (Pending)'")
	}
}

func TestVerifierD34WiderExplicitPrivateSpaceBypassesHold(t *testing.T) {
	d34Sandbox(t)
	c, rec := d34Client(t, d34SessionRow(nil))
	t.Setenv("ANY_CONNECT_SEAT_REACH", "wider")
	st := d34State()
	out, err := ConnectRecord(c, st, &CallerContext{Tracked: true, VerifiedRoot: true, RootID: "s1"}, RecordArgs{
		Kind: "doc", Title: "wider note", Body: "BODY-FROM-WIDER-SEAT", Space: "priv-space", Cwd: t.TempDir(),
	})
	t.Logf("out=%+v err=%v", out, err)
	var agents []d34Req
	for _, w := range rec.writes() {
		if strings.Contains(w.Path, "/priv-space/") {
			agents = append(agents, w)
		}
	}
	if len(agents) > 0 || (out != nil && !out.Held) {
		t.Errorf("DEFECT(MEDIUM): wider seat naming space=Agents explicitly writes directly into Agents, bypassing the audience-rule hold (connect_records.go:967-975 explicit-space branch has no isWiderSeat check); 04 §7 audience rule covers 'everything the bridge puts into that space for a seat': writes=%d held=%v", len(agents), out != nil && out.Held)
	}
}

// ---------- D3: detached share ----------

func TestVerifierD34ShareSessionDetached(t *testing.T) {
	d34Sandbox(t)
	for _, k := range harnessSessionEnvVars {
		t.Setenv(k, "")
	}
	row := d34SessionRow(map[string]any{
		"p-cwd": "/secret/cwd/path", "p-host": "my-laptop", "p-summary": "sum",
		"p-transcript": "any://f/priv-space/file-tx", "p-terminal": "tmux:%1",
		"p-collabs": []any{"any://o/x/y"}, "p-sharedTo": "any://o/old/copy",
	})
	c, rec := d34Client(t, row)
	st := d34State()
	start := time.Now()
	id, err := shareSessionDetached(c, st, row, st.space("team-space"), true)
	if err != nil {
		t.Fatal(err)
	}
	_ = start
	if id == "" {
		t.Fatal("no id")
	}
	for _, w := range rec.writes() {
		if strings.Contains(w.Path, "/priv-space/") {
			t.Errorf("share wrote to the private session (sharedTo?): %s", w)
		}
		for _, bad := range []string{"sharedTo", "sharedFrom", "t-sharedFrom", "p-sharedTo", "/secret/cwd/path", "tmux:%1", "any://o/x/y", "sess-obj-1", "team-space-session"} {
			if strings.Contains(w.Body, bad) {
				t.Errorf("detached copy carries %q: %s", bad, w)
			}
		}
	}
	created := rec.any(func(q d34Req) bool { return q.Method == "POST" && strings.HasSuffix(q.Path, "/team-space/objects") })
	if len(created) != 1 || !strings.Contains(created[0].Body, "team-space-doc") || strings.Contains(created[0].Body, "team-space-session") {
		t.Errorf("copy is not a detached agents-doc/v1 page: %v", created)
	}
	hostLeak := rec.any(func(q d34Req) bool {
		return strings.Contains(q.Path, "/team-space/") && strings.Contains(q.Body, "my-laptop")
	})
	if len(hostLeak) > 0 {
		t.Errorf("DEFECT(LOW): host from the legacy 'Started ... on <host>' body line is copied into the shared doc (connect_d3.go:342-344 only replaces cwd): %v", hostLeak)
	}
	tx := rec.any(func(q d34Req) bool {
		return strings.Contains(q.Path, "/team-space/objects/") && strings.HasSuffix(q.Path, "/files")
	})
	if len(tx) > 0 {
		t.Logf("NOTE: --transcript attaches the WHOLE archived transcript (%s), not a previewed excerpt; no preview/approval or Owner-archive receipt (02 §4 Session, 04 §7 Session copies)", tx[0].Path)
	}
}
