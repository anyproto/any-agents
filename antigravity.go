package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// antigravityTool adapts Google Antigravity (CLI, App, IDE): personal
// customizations live under ~/.gemini/config/, hooks use its named-entry
// hooks.json format, and command hooks communicate in camelCase protojson.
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

// Home is ~/.gemini/config (shared by Antigravity CLI, App, and IDE).
func (*antigravityTool) Home() string {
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
		ConversationId       string   `json:"conversationId"`
		ParentConversationId string   `json:"parentConversationId"`
		RootConversationId   string   `json:"rootConversationId"`
		TranscriptPath       string   `json:"transcriptPath"`
		Cwd                  string   `json:"cwd"`
		WorkspacePaths       []string `json:"workspacePaths"`
		HookEventName        string   `json:"hookEventName"`
		LastUserInput        *string  `json:"lastUserInput"`
		InvocationNum        int      `json:"invocationNum"`
		ExecutionNum         int      `json:"executionNum"`
		ContinuationActive   bool     `json:"continuationActive"`
		FullyIdle            *bool    `json:"fullyIdle"`
		ToolCall             struct {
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

	prompt := ""
	if in.LastUserInput != nil {
		prompt = *in.LastUserInput
	}

	// Antigravity subagents fire SessionStart, PreInvocation and Stop under
	// their own conversationId. Match both explicit parent/root linkage and
	// agy 1.5.20's current payload where those fields are omitted and
	// subagents carry an explicit empty lastUserInput. (Trade-off: a top-level
	// conversation whose first message has no text, e.g. image-only, is also
	// skipped until agy populates parentConversationId.)
	subagent := in.ParentConversationId != "" ||
		(in.RootConversationId != "" && in.RootConversationId != in.ConversationId) ||
		(in.LastUserInput != nil && *in.LastUserInput == "")

	source := ""
	if in.HookEventName == "SessionStart" {
		source = "startup"
	}

	// Connect adapter rule (03-harness-adapters.md §2):
	// On subagent hooks, put rootConversationId in SessionId (empty if absent)
	// and conversationId in ChildId.
	sessionID := in.ConversationId
	childID := ""
	if subagent {
		sessionID = in.RootConversationId
		childID = in.ConversationId
	}

	// agy can occasionally send PreInvocation with the previous turn's
	// lastUserInput after that message already has a MODEL reply in the
	// transcript. Skip prompt recall when the tail shows it was already answered.
	skipPrompt := in.InvocationNum > 0
	if !skipPrompt && !subagent && in.HookEventName == "PreInvocation" && prompt != "" && in.TranscriptPath != "" {
		if antigravityPromptAlreadyAnswered(in.TranscriptPath, prompt) {
			skipPrompt = true
		}
	}

	return &hookInput{
		SessionId:      sessionID,
		ChildId:        childID,
		TranscriptPath: in.TranscriptPath,
		Cwd:            cwd,
		Source:         source,
		ToolName:       in.ToolCall.Name,
		FilePath:       filePath,
		Command:        command,
		Prompt:         prompt,
		// agy 1.5.20 keeps continuationActive=false on repeated Stops while
		// incrementing executionNum (0 -> 1 -> ...); check both so Stop holds
		// at most once per turn.
		StopHookActive: in.ContinuationActive || in.ExecutionNum > 0,
		SkipPrompt:     skipPrompt,
		FullyIdle:      fullyIdle,
		Subagent:       subagent,
	}
}

func antigravityExtractUserRequest(content string) string {
	const startTag = "<USER_REQUEST>"
	const endTag = "</USER_REQUEST>"
	if i := strings.Index(content, startTag); i >= 0 {
		rest := content[i+len(startTag):]
		if j := strings.Index(rest, endTag); j >= 0 {
			return strings.TrimSpace(rest[:j])
		}
	}
	return strings.TrimSpace(content)
}

func antigravityPromptAlreadyAnswered(transcriptPath, prompt string) bool {
	want := strings.TrimSpace(prompt)
	if want == "" {
		return false
	}
	f, err := os.Open(transcriptPath)
	if err != nil {
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() == 0 {
		return false
	}
	const tailLimit = 64 << 10
	offset := int64(0)
	if fi.Size() > tailLimit {
		offset = fi.Size() - tailLimit
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return false
		}
	}
	b, err := io.ReadAll(f)
	if err != nil {
		return false
	}
	lines := strings.Split(string(b), "\n")
	if offset > 0 && len(lines) > 0 {
		lines = lines[1:] // drop possibly truncated first line
	}
	lastUserText := ""
	answeredAfterLastUser := false
	for _, raw := range lines {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		var step struct {
			Source  string `json:"source"`
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if json.Unmarshal([]byte(raw), &step) != nil {
			continue
		}
		if step.Type == "USER_INPUT" && step.Source == "USER_EXPLICIT" {
			lastUserText = antigravityExtractUserRequest(step.Content)
			answeredAfterLastUser = false
		} else if lastUserText != "" && step.Source == "MODEL" {
			answeredAfterLastUser = true
		}
	}
	return lastUserText != "" && answeredAfterLastUser && lastUserText == want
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
