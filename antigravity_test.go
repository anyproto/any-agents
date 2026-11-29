package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAntigravityInstallMergesOnlyItsEntry(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	tool := &antigravityTool{}
	if err := os.MkdirAll(filepath.Dir(tool.HookFile()), 0o755); err != nil {
		t.Fatal(err)
	}
	const original = `{"lint-checker":{"PostToolUse":[{"matcher":"run_command","hooks":[{"type":"command","command":"./lint.sh"}]}]},"any-agents":{"SessionStart":[{"type":"command","command":"/old/any-agents hook --tool antigravity session-start"}]}}`
	if err := os.WriteFile(tool.HookFile(), []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	const bin = "/home/Pat's Tools/bin/any-agents"
	install := func() string {
		t.Helper()
		if err := installHooks(tool, bin); err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(tool.HookFile())
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	got := install()
	if install() != got {
		t.Fatal("reinstall changed hooks.json")
	}
	backup, err := os.ReadFile(tool.HookFile() + ".bak-any-agents")
	if err != nil || string(backup) != original {
		t.Fatalf("backup of original hooks.json: %v", err)
	}

	type handler struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Timeout int    `json:"timeout"`
	}
	type matcherGroup struct {
		Matcher string    `json:"matcher"`
		Hooks   []handler `json:"hooks"`
	}
	type entry struct {
		SessionStart  []handler      `json:"SessionStart"`
		PostToolUse   []matcherGroup `json:"PostToolUse"`
		PreInvocation []handler      `json:"PreInvocation"`
		Stop          []handler      `json:"Stop"`
	}
	var parsed map[string]entry
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 2 || len(parsed["lint-checker"].PostToolUse) != 1 || parsed["lint-checker"].PostToolUse[0].Hooks[0].Command != "./lint.sh" {
		t.Fatalf("existing user hook altered: %s", got)
	}
	ours := parsed["any-agents"]
	const wantPrefix = `'/home/Pat'\''s Tools/bin/any-agents' hook --tool antigravity `
	if len(ours.SessionStart) != 1 || ours.SessionStart[0].Command != wantPrefix+"session-start" || ours.SessionStart[0].Timeout != 60 {
		t.Fatalf("unexpected SessionStart: %+v", ours.SessionStart)
	}
	if len(ours.PreInvocation) != 1 || ours.PreInvocation[0].Command != wantPrefix+"prompt" || ours.PreInvocation[0].Timeout != 30 {
		t.Fatalf("unexpected PreInvocation: %+v", ours.PreInvocation)
	}
	if len(ours.Stop) != 1 || ours.Stop[0].Command != wantPrefix+"stop" || ours.Stop[0].Timeout != 120 {
		t.Fatalf("unexpected Stop: %+v", ours.Stop)
	}
	if len(ours.PostToolUse) != 1 || !strings.Contains(ours.PostToolUse[0].Matcher, "write_file") || !strings.Contains(ours.PostToolUse[0].Matcher, "write_to_file") ||
		len(ours.PostToolUse[0].Hooks) != 1 || ours.PostToolUse[0].Hooks[0].Command != wantPrefix+"post-tool" {
		t.Fatalf("unexpected PostToolUse: %+v", ours.PostToolUse)
	}

	for _, invalid := range []string{"{", "null", "[]"} {
		if err := os.WriteFile(tool.HookFile(), []byte(invalid), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := installHooks(tool, bin); err == nil {
			t.Fatalf("accepted invalid hooks.json: %s", invalid)
		}
		b, _ := os.ReadFile(tool.HookFile())
		if string(b) != invalid {
			t.Fatal("invalid hooks.json overwritten")
		}
	}
}

func TestAntigravityHookInstallKeepsSymlink(t *testing.T) {
	tool := &antigravityTool{}
	t.Setenv("HOME", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(tool.HookFile()), 0o755); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "dotfiles-hooks.json")
	if err := os.WriteFile(target, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, tool.HookFile()); err != nil {
		t.Fatal(err)
	}
	if err := installHooks(tool, "/bin/any-agents"); err != nil {
		t.Fatal(err)
	}
	if link, err := os.Readlink(tool.HookFile()); err != nil || link != target {
		t.Fatalf("lost symlink: %q %v", link, err)
	}
	if b, err := os.ReadFile(target); err != nil || !strings.Contains(string(b), "any-agents") {
		t.Fatalf("target missing hooks: %v", err)
	}
}

func TestAntigravityConfigScope(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("ANY_AGENTS_TOOL", "antigravity")
	home := currentTool().Home()
	for _, path := range []string{
		"AGENTS.md",
		"GEMINI.md",
		"rules/style.md",
		"skills/personal/SKILL.md",
		"agents/reviewer.md",
		"hooks.json",
		"mcp_config.json",
		"config.json",
		"projects/default-cli-project.json",
		"plugins/demo/plugin.json",
	} {
		file := filepath.Join(home, path)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(path), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(home, "mcp_config.json"), filepath.Join(home, "skills/personal/secret-link")); err != nil {
		t.Fatal(err)
	}
	bundle, err := scanConfigBundle()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"antigravity:AGENTS.md",
		"antigravity:GEMINI.md",
		"antigravity:rules:style.md",
		"antigravity:skills:personal:SKILL.md",
		"antigravity:agents:reviewer.md",
	}
	if len(bundle) != len(want) {
		t.Fatalf("unexpected bundle size %d: %v", len(bundle), bundle)
	}
	for _, id := range want {
		if bundle[id] == nil {
			t.Fatalf("missing config id %q in %v", id, bundle)
		}
	}
	if configPathAllowed(currentTool(), "mcp_config.json") || configPathAllowed(currentTool(), "hooks.json") || configPathAllowed(currentTool(), "skills/../mcp_config.json") {
		t.Fatal("accepted out-of-scope config")
	}
	if configStateName() != "config-antigravity" {
		t.Fatalf("unexpected config state name: %s", configStateName())
	}
}

func TestAntigravitySelectionAndHookPayloads(t *testing.T) {
	t.Setenv("ANY_AGENTS_TOOL", "")
	t.Setenv("CLAUDE_CODE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "agy-conv-123")
	t.Setenv("ANTIGRAVITY_AGENT", "1")
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())

	tool := currentTool()
	if tool.Name() != "antigravity" || tool.Label() != "Antigravity" {
		t.Fatalf("unexpected tool: %s / %s", tool.Name(), tool.Label())
	}
	if sid, exact := resolveSession(&State{LastSessionId: "claude-sid"}, ""); !exact || sid != "agy-conv-123" {
		t.Fatalf("unexpected session: %q exact=%v", sid, exact)
	}

	// SessionStart with workspacePaths fallback when cwd is omitted.
	in := tool.ParseHookInput(strings.NewReader(`{
		"conversationId": "agy-conv-123",
		"workspacePaths": ["/repo/project"],
		"transcriptPath": "/tmp/transcript_full.jsonl",
		"hookEventName": "SessionStart",
		"lastUserInput": "Start working"
	}`))
	if in.SessionId != "agy-conv-123" || in.Cwd != "/repo/project" || in.Source != "startup" || in.TranscriptPath != "/tmp/transcript_full.jsonl" || in.Subagent {
		t.Fatalf("unexpected SessionStart parse: %+v", in)
	}

	// Subagent detection: parentConversationId, rootConversationId mismatch, and explicit empty lastUserInput.
	if !tool.ParseHookInput(strings.NewReader(`{"conversationId":"sub-1","parentConversationId":"agy-conv-123","lastUserInput":"task"}`)).Subagent {
		t.Fatal("expected Subagent when parentConversationId is set")
	}
	if !tool.ParseHookInput(strings.NewReader(`{"conversationId":"sub-1","rootConversationId":"agy-conv-123","lastUserInput":"task"}`)).Subagent {
		t.Fatal("expected Subagent when rootConversationId != conversationId")
	}
	if !tool.ParseHookInput(strings.NewReader(`{"conversationId":"sub-1","hookEventName":"SessionStart","lastUserInput":""}`)).Subagent {
		t.Fatal("expected Subagent when lastUserInput is explicitly empty")
	}
	if tool.ParseHookInput(strings.NewReader(`{"conversationId":"agy-conv-123","hookEventName":"SessionStart"}`)).Subagent {
		t.Fatal("omitted lastUserInput should not mark Subagent")
	}

	// PreInvocation: invocationNum 0 runs prompt recall; invocationNum > 0 skips.
	p0 := tool.ParseHookInput(strings.NewReader(`{"conversationId":"agy-conv-123","cwd":"/repo","hookEventName":"PreInvocation","invocationNum":0,"lastUserInput":"How do we deploy?"}`))
	if p0.SkipPrompt || p0.Prompt != "How do we deploy?" {
		t.Fatalf("unexpected PreInvocation(0): %+v", p0)
	}
	p1 := tool.ParseHookInput(strings.NewReader(`{"conversationId":"agy-conv-123","cwd":"/repo","hookEventName":"PreInvocation","invocationNum":1,"lastUserInput":"How do we deploy?"}`))
	if !p1.SkipPrompt {
		t.Fatalf("expected SkipPrompt for invocationNum=1: %+v", p1)
	}

	// PostToolUse across CLI (Path), IDE/App (TargetFile), and shell (CommandLine).
	pt1 := tool.ParseHookInput(strings.NewReader(`{"conversationId":"agy-conv-123","cwd":"/repo","toolCall":{"name":"write_file","args":{"Path":"/home/u/.gemini/config/GEMINI.md"}}}`))
	if pt1.ToolName != "write_file" || pt1.FilePath != "/home/u/.gemini/config/GEMINI.md" {
		t.Fatalf("unexpected write_file parse: %+v", pt1)
	}
	pt2 := tool.ParseHookInput(strings.NewReader(`{"conversationId":"agy-conv-123","cwd":"/repo","toolCall":{"name":"replace_file_content","args":{"TargetFile":"/home/u/.gemini/config/rules/go.md"}}}`))
	if pt2.FilePath != "/home/u/.gemini/config/rules/go.md" {
		t.Fatalf("unexpected replace_file_content parse: %+v", pt2)
	}
	pt3 := tool.ParseHookInput(strings.NewReader(`{"conversationId":"agy-conv-123","cwd":"/repo","toolCall":{"name":"run_command","args":{"CommandLine":"echo hi > ~/.gemini/config/AGENTS.md"}}}`))
	if pt3.Command != "echo hi > ~/.gemini/config/AGENTS.md" || pt3.FilePath != "" {
		t.Fatalf("unexpected run_command parse: %+v", pt3)
	}

	// Stop: continuationActive, executionNum > 0 (agy 1.5.20), and fullyIdle flags.
	sBusy := tool.ParseHookInput(strings.NewReader(`{"conversationId":"agy-conv-123","continuationActive":true,"fullyIdle":false}`))
	if !sBusy.StopHookActive || sBusy.FullyIdle {
		t.Fatalf("unexpected busy Stop parse: %+v", sBusy)
	}
	sCont := tool.ParseHookInput(strings.NewReader(`{"conversationId":"agy-conv-123","continuationActive":false,"executionNum":1,"fullyIdle":true}`))
	if !sCont.StopHookActive || !sCont.FullyIdle {
		t.Fatalf("expected StopHookActive when executionNum=1: %+v", sCont)
	}
	sIdle := tool.ParseHookInput(strings.NewReader(`{"conversationId":"agy-conv-123","continuationActive":false,"executionNum":0,"fullyIdle":true}`))
	if sIdle.StopHookActive || !sIdle.FullyIdle {
		t.Fatalf("unexpected idle Stop parse: %+v", sIdle)
	}

	// Without conversation id env, Antigravity must not pick Claude's LastSessionId.
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "")
	t.Setenv("ANY_AGENTS_TOOL", "antigravity")
	if sid, _ := resolveSession(&State{LastSessionId: "claude-sid"}, ""); sid != "" {
		t.Fatalf("Antigravity picked Claude session: %q", sid)
	}

	// Explicit Claude selection overrides Antigravity env vars.
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "agy-conv-123")
	t.Setenv("ANY_AGENTS_TOOL", "claude")
	if currentTool().Name() != "claude" {
		t.Fatal("explicit ANY_AGENTS_TOOL=claude did not win")
	}
}

func TestAntigravityHookOutputs(t *testing.T) {
	tool := &antigravityTool{}
	capture := func(fn func()) string {
		t.Helper()
		old := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		fn()
		_ = w.Close()
		os.Stdout = old
		var buf bytes.Buffer
		_, _ = io.Copy(&buf, r)
		_ = r.Close()
		return buf.String()
	}

	ctxOut := capture(func() { tool.EmitContext("SessionStart", "hello context") })
	var ctxEnv struct {
		InjectSteps []struct {
			SystemMessage struct {
				SystemMessage string `json:"systemMessage"`
			} `json:"systemMessage"`
		} `json:"injectSteps"`
	}
	if err := json.Unmarshal([]byte(ctxOut), &ctxEnv); err != nil || len(ctxEnv.InjectSteps) != 1 || ctxEnv.InjectSteps[0].SystemMessage.SystemMessage != "hello context" {
		t.Fatalf("unexpected EmitContext output: %s (%v)", ctxOut, err)
	}

	blockOut := capture(func() { tool.EmitBlock("unread reply") })
	var blockEnv struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(blockOut), &blockEnv); err != nil || blockEnv.Decision != "continue" || blockEnv.Reason != "unread reply" {
		t.Fatalf("unexpected EmitBlock output: %s (%v)", blockOut, err)
	}
}

func TestReadMemoryIndexAndEndedSessionMarker(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	memDir := t.TempDir()
	if got := readMemoryIndex(memDir); got != "" {
		t.Fatalf("expected empty when missing: %q", got)
	}
	if err := os.WriteFile(filepath.Join(memDir, "MEMORY.md"), []byte("# Memory index\n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readMemoryIndex(memDir); got != "" {
		t.Fatalf("expected empty for header-only MEMORY.md: %q", got)
	}
	if err := os.WriteFile(filepath.Join(memDir, "MEMORY.md"), []byte("# Memory index\n\n- [foo](foo.md) — Foo memory\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readMemoryIndex(memDir); !strings.Contains(got, "foo.md") {
		t.Fatalf("expected memory entry, got: %q", got)
	}

	const sid = "1cc0358d-2a58-4394-bb8b-c3c334ac12fc"
	if consumeEndedMarker(sid) {
		t.Fatal("marker should not exist initially")
	}
	saveEndedSession(&endedSession{
		SessionId:      sid,
		Ended:          true,
		TranscriptPath: "/tmp/t.jsonl",
		UploadedAt:     1700000000,
		UploadedMtime:  123456,
	})
	if !consumeEndedMarker(sid) {
		t.Fatal("expected marker to be consumed")
	}
	if consumeEndedMarker(sid) {
		t.Fatal("marker should only consume once")
	}
	// Consuming keeps upload timestamps intact for throttling subsequent Stops.
	es := loadEndedSession(sid)
	if es == nil || es.Ended || es.UploadedAt != 1700000000 || es.UploadedMtime != 123456 || es.TranscriptPath != "/tmp/t.jsonl" {
		t.Fatalf("unexpected state after consume: %+v", es)
	}
	clearEndedMarker(sid)
	if loadEndedSession(sid) != nil {
		t.Fatal("cleared marker should be removed")
	}

	// Stale caught-up markers older than endedRetention are pruned by flushPendingTranscripts.
	const staleSid = "stale-ended-session"
	transcript := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(transcript, []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(transcript)
	if err != nil {
		t.Fatal(err)
	}
	saveEndedSession(&endedSession{
		SessionId:      staleSid,
		Ended:          true,
		TranscriptPath: transcript,
		UploadedAt:     time.Now().Add(-8 * 24 * time.Hour).Unix(),
		UploadedMtime:  fi.ModTime().UnixNano(),
	})
	flushPendingTranscripts(nil, nil, "other-session")
	if loadEndedSession(staleSid) != nil {
		t.Fatal("stale caught-up marker was not pruned")
	}
}
