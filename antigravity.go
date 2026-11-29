package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// antigravityTool adapts Google Antigravity (CLI, App, IDE): personal
// customizations live under ~/.gemini/config/ (override with
// ANTIGRAVITY_CONFIG_DIR), hooks use its named-entry hooks.json format,
// and command hooks communicate in camelCase protojson.
type antigravityTool struct{}

func (*antigravityTool) Name() string       { return "antigravity" }
func (*antigravityTool) Label() string      { return "Antigravity" }
func (*antigravityTool) SessionEnv() string { return "ANTIGRAVITY_CONVERSATION_ID" }

func (*antigravityTool) Version() string {
	if v := strings.TrimSpace(os.Getenv("ANTIGRAVITY_LS_VERSION")); v != "" {
		return v
	}
	return toolVersion("agy")
}

// Home is $ANTIGRAVITY_CONFIG_DIR, else ~/.gemini/config (shared by
// Antigravity CLI, App, and IDE).
func (*antigravityTool) Home() string {
	if h := os.Getenv("ANTIGRAVITY_CONFIG_DIR"); h != "" {
		return h
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "config")
}

func (t *antigravityTool) HookFile() string { return filepath.Join(t.Home(), "hooks.json") }

// Mirror portable user customizations only; leave machine-local hooks.json,
// mcp_config.json, config.json, projects/ and installed plugins/ on the host.
func (*antigravityTool) ConfigRoots() []string {
	return []string{"AGENTS.md", "GEMINI.md", "rules", "skills", "agents"}
}

func (*antigravityTool) ConfigSkipDirs() []string { return nil }

func (*antigravityTool) MemoryDir(projectDir string) string {
	return filepath.Join(stateDir(), "projects", "antigravity-"+resolveScope(projectDir), "memory")
}

func (*antigravityTool) ParseHookInput(r io.Reader) *hookInput {
	var in struct {
		ConversationId     string   `json:"conversationId"`
		TranscriptPath     string   `json:"transcriptPath"`
		Cwd                string   `json:"cwd"`
		WorkspacePaths     []string `json:"workspacePaths"`
		HookEventName      string   `json:"hookEventName"`
		LastUserInput      string   `json:"lastUserInput"`
		InvocationNum      int      `json:"invocationNum"`
		ContinuationActive bool     `json:"continuationActive"`
		FullyIdle          *bool    `json:"fullyIdle"`
		ToolCall           struct {
			Name string         `json:"name"`
			Args map[string]any `json:"args"`
		} `json:"toolCall"`
	}
	b, _ := io.ReadAll(r)
	_ = json.Unmarshal(b, &in)

	cwd := in.Cwd
	if cwd == "" && len(in.WorkspacePaths) > 0 {
		cwd = in.WorkspacePaths[0]
	}
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	filePath := firstArgString(in.ToolCall.Args, "Path", "TargetFile", "file_path")
	if filePath != "" && !filepath.IsAbs(filePath) && cwd != "" {
		filePath = filepath.Join(cwd, filePath)
	}
	command := firstArgString(in.ToolCall.Args, "CommandLine", "command")

	fullyIdle := true
	if in.FullyIdle != nil {
		fullyIdle = *in.FullyIdle
	}

	source := ""
	if in.HookEventName == "SessionStart" {
		source = "startup"
	}

	return &hookInput{
		SessionId:      in.ConversationId,
		TranscriptPath: in.TranscriptPath,
		Cwd:            cwd,
		Source:         source,
		ToolName:       in.ToolCall.Name,
		FilePath:       filePath,
		Command:        command,
		Prompt:         in.LastUserInput,
		StopHookActive: in.ContinuationActive,
		SkipPrompt:     in.InvocationNum > 0,
		FullyIdle:      fullyIdle,
	}
}

func firstArgString(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := args[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func (*antigravityTool) EmitContext(_, ctx string) {
	out := map[string]any{
		"injectSteps": []map[string]any{
			{"systemMessage": map[string]any{"systemMessage": ctx}},
		},
	}
	_ = json.NewEncoder(os.Stdout).Encode(out)
}

func (*antigravityTool) EmitBlock(reason string) {
	_ = json.NewEncoder(os.Stdout).Encode(map[string]any{
		"decision": "continue",
		"reason":   reason,
	})
}
