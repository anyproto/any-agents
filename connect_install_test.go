package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConnectInstallAllDryRunApplyAndUninstall(t *testing.T) {
	home := t.TempDir()
	agHome := filepath.Join(home, ".any-agents")
	claudeDir := filepath.Join(home, ".claude")
	codexDir := filepath.Join(home, ".codex")
	geminiCfg := filepath.Join(home, ".gemini", "config")
	for _, d := range []string{
		agHome,
		filepath.Join(claudeDir, "skills", "multimem"),
		codexDir,
		filepath.Join(geminiCfg, "plugins", "multimem"),
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Fake Any server answering health, account, spaces, bundles, and objects minimally.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case r.Method == "GET" && p == "/v1/health":
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == "GET" && p == "/v1/account":
			_, _ = w.Write([]byte(`{"id":"acct-1","techSpaceId":"tech-1"}`))
		case r.Method == "GET" && p == "/v1/spaces":
			_, _ = w.Write([]byte(`{"spaces":[{"id":"priv-1","name":"Agents","ownRole":"owner"},{"id":"oa-1","name":"Owner archive","ownRole":"owner"}]}`))
		case r.Method == "GET" && p == "/v1/spaces/oa-1":
			_, _ = w.Write([]byte(`{"id":"oa-1","name":"Owner archive","ownRole":"owner"}`))
		case r.Method == "GET" && p == "/v1/spaces/oa-1/members":
			_, _ = w.Write([]byte(`{"members":[{"identity":"acct-1","permission":"owner","status":"active"}]}`))
		case strings.HasSuffix(p, "/bundles") && r.Method == "GET":
			_, _ = w.Write([]byte(`{"bundles":[{"id":"agents/v1","rootId":"t-app"}],"synced":true}`))
		case strings.HasSuffix(p, "/bundles") && r.Method == "POST":
			_, _ = w.Write([]byte(`{"bundle":{"id":"x","rootId":"t-x"},"installed":false}`))
		case strings.Contains(p, "/catalog/setup"):
			_, _ = w.Write([]byte(`{"ok":true}`))
		case strings.HasSuffix(p, "/properties") && r.Method == "GET":
			_, _ = w.Write([]byte(`{"properties":[]}`))
		case strings.HasSuffix(p, "/parts") && r.Method == "GET":
			_, _ = w.Write([]byte(`{"parts":[]}`))
		case strings.HasSuffix(p, "/query") && r.Method == "POST":
			_, _ = w.Write([]byte(`{"records":[{"id":"mach-1"}]}`))
		case strings.HasSuffix(p, "/objects") && r.Method == "POST":
			_, _ = w.Write([]byte(`{"id":"obj-1"}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer ts.Close()

	t.Setenv("HOME", home)
	t.Setenv("ANY_AGENTS_HOME", agHome)
	t.Setenv("CLAUDE_CONFIG_DIR", claudeDir)
	t.Setenv("CODEX_HOME", codexDir)
	t.Setenv("ANY_AGENTS_ADDR", strings.TrimPrefix(ts.URL, "http://"))
	t.Setenv("MULTIMEM_CONFIG", filepath.Join(home, ".multimem", "missing.json"))

	// Seed Claude settings.json with any-agents + multimem + rex.
	claudeSettings := filepath.Join(claudeDir, "settings.json")
	origClaudeSettings := `{
  "hooks": {
    "SessionStart": [
      {"hooks": [{"type": "command", "command": "/opt/bin/any-agents hook --tool claude session-start", "timeout": 60}]},
      {"hooks": [{"type": "command", "command": "/bin/sh -c 'rex __internal session-start'"}]},
      {"hooks": [{"type": "command", "command": "python3 /home/u/.claude/skills/multimem/hooks.py session-start"}]}
    ]
  }
}
`
	if err := os.WriteFile(claudeSettings, []byte(origClaudeSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	claudeMCP := filepath.Join(claudeDir, ".claude.json")
	if err := os.WriteFile(claudeMCP, []byte(`{"mcpServers":{"figma-desktop":{"type":"http","url":"http://127.0.0.1:3845/mcp"},"multimem":{"command":"python3","args":["m.py"]}}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(claudeDir, "skills", "multimem", "SKILL.md"), []byte("# multimem"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Seed Codex hooks.json, config.toml, and AGENTS.md.
	codexHooks := filepath.Join(codexDir, "hooks.json")
	origCodexHooks := `{
  "hooks": {
    "SessionStart": [
      {"hooks": [{"type": "command", "command": "/opt/bin/any-agents hook --tool codex session-start", "timeout": 60}]},
      {"hooks": [{"type": "command", "command": "/bin/sh -c 'rex __internal session-start'"}]},
      {"hooks": [{"type": "command", "command": "python3 /home/u/.multimem/kit/hooks.py --harness codex session-start"}]}
    ]
  }
}
`
	if err := os.WriteFile(codexHooks, []byte(origCodexHooks), 0o600); err != nil {
		t.Fatal(err)
	}
	codexToml := filepath.Join(codexDir, "config.toml")
	origCodexToml := "[features]\nfoo = true\n\n[mcp_servers.multimem]\ncommand = \"python3\"\nargs = [\"/home/u/.multimem/kit/mcp_server.py\"]\n\n[tui]\ndone = true\n"
	if err := os.WriteFile(codexToml, []byte(origCodexToml), 0o600); err != nil {
		t.Fatal(err)
	}
	codexAgents := filepath.Join(codexDir, "AGENTS.md")
	origAgents := "# My Rules\n\n<!-- multimem:begin -->\n# Multimem\n<!-- multimem:end -->\n"
	if err := os.WriteFile(codexAgents, []byte(origAgents), 0o644); err != nil {
		t.Fatal(err)
	}

	// Seed Antigravity multimem plugin.
	mmPlugin := filepath.Join(geminiCfg, "plugins", "multimem")
	if err := os.WriteFile(filepath.Join(mmPlugin, multimemAntigravityMark), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mmPlugin, "plugin.json"), []byte(`{"name":"multimem"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run must mutate ZERO files.
	selected := []Tool{&claudeTool{}, &codexTool{}, &antigravityTool{}}
	if err := runConnectInstall(selected, installOptions{DryRun: true}); err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}
	if got, _ := os.ReadFile(claudeSettings); string(got) != origClaudeSettings {
		t.Fatalf("dry-run mutated claude settings.json")
	}
	if got, _ := os.ReadFile(codexToml); string(got) != origCodexToml {
		t.Fatalf("dry-run mutated codex config.toml")
	}
	if _, err := os.Stat(filepath.Join(geminiCfg, "plugins", "any-connect")); err == nil {
		t.Fatalf("dry-run created antigravity any-connect plugin")
	}

	// 2. Apply install --all.
	if err := runConnectInstall(selected, installOptions{}); err != nil {
		t.Fatalf("install failed: %v", err)
	}
	// Check Claude hooks & MCP.
	csBytes, _ := os.ReadFile(claudeSettings)
	csStr := string(csBytes)
	if !strings.Contains(csStr, "any-connect hook --tool claude session-start") || !strings.Contains(csStr, "rex __internal session-start") || strings.Contains(csStr, "multimem/hooks.py") {
		t.Fatalf("unexpected claude settings after install:\n%s", csStr)
	}
	cmBytes, _ := os.ReadFile(claudeMCP)
	var cm map[string]map[string]any
	if err := json.Unmarshal(cmBytes, &cm); err != nil {
		t.Fatal(err)
	}
	if cm["mcpServers"]["any-connect"] == nil || cm["mcpServers"]["figma-desktop"] == nil || cm["mcpServers"]["multimem"] != nil {
		t.Fatalf("unexpected claude mcpServers: %+v", cm["mcpServers"])
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "skills", "multimem")); !os.IsNotExist(err) {
		t.Fatalf("expected claude multimem skill retired")
	}

	// Check Codex hooks, config.toml, AGENTS.md.
	cxHooksBytes, _ := os.ReadFile(codexHooks)
	cxHooksStr := string(cxHooksBytes)
	if !strings.Contains(cxHooksStr, "any-connect hook --tool codex session-start") || !strings.Contains(cxHooksStr, "rex __internal session-start") || strings.Contains(cxHooksStr, "multimem/kit/hooks.py") {
		t.Fatalf("unexpected codex hooks after install:\n%s", cxHooksStr)
	}
	cxTomlBytes, _ := os.ReadFile(codexToml)
	cxTomlStr := string(cxTomlBytes)
	if !strings.Contains(cxTomlStr, "[mcp_servers.any-connect]") || strings.Contains(cxTomlStr, "[mcp_servers.multimem]") || !strings.Contains(cxTomlStr, "[features]\nfoo = true") || !strings.Contains(cxTomlStr, "[tui]\ndone = true") {
		t.Fatalf("unexpected codex config.toml after install:\n%s", cxTomlStr)
	}
	agentsBytes, _ := os.ReadFile(codexAgents)
	if !strings.Contains(string(agentsBytes), connectRulesBegin) || strings.Contains(string(agentsBytes), multimemRulesBegin) {
		t.Fatalf("unexpected AGENTS.md after install:\n%s", string(agentsBytes))
	}

	// Check Antigravity plugin.
	if _, err := os.Stat(filepath.Join(geminiCfg, "plugins", "any-connect", "mcp_config.json")); err != nil {
		t.Fatalf("expected antigravity any-connect plugin mcp_config.json: %v", err)
	}
	if _, err := os.Stat(mmPlugin); !os.IsNotExist(err) {
		t.Fatalf("expected antigravity multimem plugin retired")
	}

	// Inject an unrelated user edit in config.toml before uninstall to ensure rollback preserves it.
	if err := os.WriteFile(codexToml, append(cxTomlBytes, []byte("\n[user_added]\nkeep = true\n")...), 0o600); err != nil {
		t.Fatal(err)
	}

	// 3. Uninstall --all restores everything cleanly and preserves user edits!
	if err := runConnectUninstall(selected, false); err != nil {
		t.Fatalf("uninstall failed: %v", err)
	}
	csAfter, _ := os.ReadFile(claudeSettings)
	if strings.Contains(string(csAfter), "any-connect hook") || !strings.Contains(string(csAfter), "any-agents hook --tool claude session-start") || !strings.Contains(string(csAfter), "multimem/hooks.py") || !strings.Contains(string(csAfter), "rex __internal session-start") {
		t.Fatalf("unexpected claude settings after uninstall:\n%s", string(csAfter))
	}
	cmAfter, _ := os.ReadFile(claudeMCP)
	if strings.Contains(string(cmAfter), "any-connect") || !strings.Contains(string(cmAfter), "multimem") || !strings.Contains(string(cmAfter), "figma-desktop") {
		t.Fatalf("unexpected claude mcp after uninstall:\n%s", string(cmAfter))
	}
	if _, err := os.Stat(filepath.Join(claudeDir, "skills", "multimem", "SKILL.md")); err != nil {
		t.Fatalf("expected claude multimem skill restored: %v", err)
	}
	cxTomlAfter, _ := os.ReadFile(codexToml)
	if strings.Contains(string(cxTomlAfter), "any-connect") || !strings.Contains(string(cxTomlAfter), "[mcp_servers.multimem]") || !strings.Contains(string(cxTomlAfter), "[user_added]\nkeep = true") {
		t.Fatalf("unexpected codex config.toml after uninstall:\n%s", string(cxTomlAfter))
	}
	agentsAfter, _ := os.ReadFile(codexAgents)
	if strings.Contains(string(agentsAfter), connectRulesBegin) || !strings.Contains(string(agentsAfter), multimemRulesBegin) || !strings.Contains(string(agentsAfter), "# My Rules") {
		t.Fatalf("unexpected AGENTS.md after uninstall:\n%s", string(agentsAfter))
	}
	if _, err := os.Stat(filepath.Join(geminiCfg, "plugins", "any-connect")); !os.IsNotExist(err) {
		t.Fatalf("expected antigravity any-connect plugin removed")
	}
	if _, err := os.Stat(filepath.Join(mmPlugin, "plugin.json")); err != nil {
		t.Fatalf("expected antigravity multimem plugin restored: %v", err)
	}
}

func TestAdoptMultimemSpaceOnlyInstallsHiddenCompanions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("ANY_AGENTS_HOME", filepath.Join(home, ".any-agents"))
	mmCfg := filepath.Join(home, "mm.json")
	if err := os.WriteFile(mmCfg, []byte(`{"space":{"id":"mp-space-1"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MULTIMEM_CONFIG", mmCfg)

	var ensuredIDs []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case r.Method == "GET" && p == "/v1/spaces":
			_, _ = w.Write([]byte(`{"spaces":[{"id":"mp-space-1","name":"Shared vault","ownRole":"owner"}]}`))
		case r.Method == "POST" && strings.Contains(p, "/catalog/setup"):
			_, _ = w.Write([]byte(`{"ok":true}`))
		case r.Method == "GET" && strings.HasSuffix(p, "/bundles"):
			_, _ = w.Write([]byte(`{"bundles":[{"id":"mp.decision/v1","rootId":"r-dec"},{"id":"mp.learning/v1","rootId":"r-lrn"}],"synced":true}`))
		case r.Method == "POST" && strings.HasSuffix(p, "/bundles"):
			var req struct{ Id string }
			_ = json.NewDecoder(r.Body).Decode(&req)
			ensuredIDs = append(ensuredIDs, req.Id)
			_, _ = w.Write([]byte(`{"bundle":{"id":"` + req.Id + `","rootId":"r-` + req.Id + `"},"installed":true}`))
		case r.Method == "GET" && strings.HasSuffix(p, "/properties"):
			_, _ = w.Write([]byte(`{"properties":[]}`))
		case r.Method == "GET" && strings.HasSuffix(p, "/parts"):
			_, _ = w.Write([]byte(`{"parts":[{"key":"reviews","datasets":[{"collection":"c-rev"}]}]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer ts.Close()

	c := NewClient()
	c.base = ts.URL
	st := &State{Private: "priv-1", Spaces: map[string]*Space{}}
	sp := maybeAdoptMultimemSpace(c, st)
	if sp == nil {
		t.Fatalf("expected Shared vault space adopted")
	}
	if !sp.ready() || !sp.has("decision") || !sp.has("learning") || !sp.has("origin") || !sp.has("review") {
		t.Fatalf("adopted space missing expected bundles: %+v", sp.Bundles)
	}
	if sp.has("app") || sp.has("doc") || sp.has("session") {
		t.Fatalf("mp.*-only space must NOT receive agents-* bundles: %+v", sp.Bundles)
	}
	if len(ensuredIDs) != 2 || ensuredIDs[0] != "connect-origin/v1" || ensuredIDs[1] != "connect-review/v1" {
		t.Fatalf("expected only hidden companions ensured, got %v", ensuredIDs)
	}
}
