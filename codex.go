package main

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type codexTool struct{ commandHooks }

func (*codexTool) Name() string       { return "codex" }
func (*codexTool) Label() string      { return "Codex" }
func (*codexTool) Version() string    { return toolVersion("codex") }
func (*codexTool) SessionEnv() string { return "CODEX_THREAD_ID" }

func (*codexTool) Home() string {
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".codex")
}

func (t *codexTool) HookFile() string { return filepath.Join(t.Home(), "hooks.json") }

func (*codexTool) ConfigRoots() []string {
	return []string{"AGENTS.md", "AGENTS.override.md", "skills"}
}

func (*codexTool) ConfigSkipDirs() []string { return []string{"skills/.system"} }

// Keep the bridge's per-project Markdown out of Codex's native memory store.
// The prefix also keeps its local fingerprints apart from Claude's folded paths.
func (*codexTool) MemoryDir(projectDir string) string {
	return filepath.Join(stateDir(), "projects", "codex-"+resolveScope(projectDir), "memory")
}

func (t *codexTool) ParseHookInput(r io.Reader) *hookInput {
	h := t.commandHooks.ParseHookInput(r)
	if strings.EqualFold(h.Source, "exec") || strings.EqualFold(h.Source, "mcp") || os.Getenv("CODEX_EXEC") != "" {
		h.NonInteractive = true
		h.SkipPrompt = true
	}
	if h.TranscriptPath != "" {
		isSub, isNonInt := inspectCodexSessionMeta(h.TranscriptPath)
		if isSub {
			h.Subagent = true
		}
		if isNonInt {
			h.NonInteractive = true
			h.SkipPrompt = true
		}
	}
	return h
}

func inspectCodexSessionMeta(path string) (isSubagent, isNonInteractive bool) {
	f, err := os.Open(path)
	if err != nil {
		return false, false
	}
	defer f.Close()
	// Real Codex rollout session_meta lines embed base_instructions (~19-30 KiB).
	rd := bufio.NewReaderSize(io.LimitReader(f, 256*1024), 64*1024)
	line, err := rd.ReadBytes('\n')
	if err != nil && len(line) == 0 {
		return false, false
	}
	return parseCodexSessionMetaLine(line)
}

func parseCodexSessionMetaLine(line []byte) (isSubagent, isNonInteractive bool) {
	var o struct {
		Type    string `json:"type"`
		Payload struct {
			Originator string          `json:"originator"`
			Source     json.RawMessage `json:"source"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &o) != nil || o.Type != "session_meta" {
		return false, false
	}
	if strings.Contains(strings.ToLower(o.Payload.Originator), "exec") {
		isNonInteractive = true
	}
	src := strings.TrimSpace(string(o.Payload.Source))
	if src == "" {
		return isSubagent, isNonInteractive
	}
	var srcStr string
	if json.Unmarshal(o.Payload.Source, &srcStr) == nil {
		if strings.EqualFold(srcStr, "exec") || strings.EqualFold(srcStr, "mcp") {
			isNonInteractive = true
		}
		return isSubagent, isNonInteractive
	}
	var srcObj map[string]json.RawMessage
	if json.Unmarshal(o.Payload.Source, &srcObj) == nil {
		if _, ok := srcObj["subagent"]; ok {
			isSubagent = true
		}
		if _, ok := srcObj["exec"]; ok {
			isNonInteractive = true
		}
	}
	return isSubagent, isNonInteractive
}
