package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/anyproto/any-agents/internal/pureengine"
)

func TestScoreMemoryCandidateNoConceptualPenaltyAndCrossScript(t *testing.T) {
	// 1. Project questions phrased as "How does..." / "Which..." pass at normal raw cosine (~0.56-0.65).
	score, ok := pureengine.ScoreMemoryCandidate(
		"How does the sync retry backoff handle offline peers?",
		"any-sync:retry-backoff",
		"sync retry backoff sleeps exponentially for offline peers before reconnecting",
		0.57, 0.41, true, true, 0.90,
	)
	if !ok {
		t.Fatalf("expected 'How does...' project question to pass ScoreMemoryCandidate (score=%.3f)", score)
	}
	_, ok = pureengine.ScoreMemoryCandidate(
		"Which flag controls the local store cache timeout?",
		"any-agents:local-cache-flag",
		"local store cache timeout is controlled by --cache-timeout flag",
		0.59, 0.42, true, false, 0.90,
	)
	if !ok {
		t.Fatalf("expected 'Which...' project question to pass ScoreMemoryCandidate")
	}

	// 2. Mixed Russian + ASCII identifiers match English memory without Cyrillic diluting coverage.
	_, ok = pureengine.ScoreMemoryCandidate(
		"почему падает TestReconnect в any-sync при timeout?",
		"any-sync:reconnect-timeout",
		"TestReconnect fails under short timeout when peer handshake retries",
		0.48, 0.39, true, false, 0.90,
	)
	if !ok {
		t.Fatalf("expected mixed Russian+ASCII identifier prompt to pass ScoreMemoryCandidate")
	}

	// 3. Pure Russian prompt passes at 0.50 cosine or 0.44 with >=0.06 margin over runner-up.
	_, ok = pureengine.ScoreMemoryCandidate(
		"как настроить резервное копирование транскриптов сессий",
		"any-agents:transcript-archive",
		"owner archive transcript backup uploads segmented journals",
		0.50, 0.45, true, false, 0.90,
	)
	if !ok {
		t.Fatalf("expected pure Russian prompt at cos=0.50 to pass ScoreMemoryCandidate")
	}
	_, ok = pureengine.ScoreMemoryCandidate(
		"как настроить резервное копирование транскриптов сессий",
		"any-agents:transcript-archive",
		"owner archive transcript backup uploads segmented journals",
		0.45, 0.38, true, false, 0.90,
	)
	if !ok {
		t.Fatalf("expected pure Russian prompt at cos=0.45 with 0.07 margin to pass")
	}

	// 4. Multilingual EN/RU/DE general-knowledge and same-stack textbook traps stay silent.
	traps := []struct {
		prompt, id, text string
		cos, runner      float64
	}{
		{"What is the difference between TCP and UDP?", "any-sync:retry-backoff", "sync retry backoff uses exponential delay", 0.32, 0.28},
		{"Was ist der Unterschied zwischen TCP und UDP?", "any-sync:retry-backoff", "sync retry backoff uses exponential delay", 0.31, 0.27},
		{"В чём разница между TCP и UDP?", "any-sync:retry-backoff", "sync retry backoff uses exponential delay", 0.30, 0.26},
		{"How does Go sync.Pool reduce allocations in general?", "any-agents:sqlite-pool", "sqlite connection pool size is 4", 0.43, 0.40},
		{"How do React hooks differ from class components?", "any-ui:editor-focus", "editor focus hook runs after mount", 0.46, 0.44},
		{"Как работает сборщик мусора в Go?", "any-sync:retry-backoff", "retry backoff limits goroutines", 0.38, 0.36},
		{"Was macht SQLite WAL-Modus für parallele Leser?", "any-agents:sqlite-pool", "sqlite wal pool size is 4", 0.48, 0.45},
		{"What's the difference between Go's slices.Sort and slices.SortStable?", "any:go-style-libs-signatures-comments", "funcs or >2 returns, slices.Sort", 0.5319, 0.5319},
	}
	for _, tr := range traps {
		if sc, got := pureengine.ScoreMemoryCandidate(tr.prompt, tr.id, tr.text, tr.cos, tr.runner, true, false, 0.90); got {
			t.Errorf("trap falsely passed: %q (score=%.3f)", tr.prompt, sc)
		}
	}
	// Verify "How does..." on a real project memory still passes at normal cosine (~0.56).
	if sc, ok := pureengine.ScoreMemoryCandidate(
		"How does stream pool retry backoff work?",
		"any-sync:stream-pool-retry",
		"stream pool retry backoff uses exponential delay between attempts",
		0.56, 0.40, true, true, 0.90,
	); !ok {
		t.Errorf("expected 'How does...' project question to pass at cos=0.56 (score=%.3f)", sc)
	}
	// Verify short 5-7 word "Which..." / "How does..." dual-leg corroborated memories clear the bothLegs cliff.
	if sc, ok := pureengine.ScoreMemoryCandidate(
		"Which space is gardened by the owner Bao agent?",
		"dreamy-bouman-4d0e57:owner-bao-gardens-space",
		"a space is gardened by its owner Bao agent in the design docs",
		0.4517, 0.0, true, true, 0.90,
	); !ok {
		t.Errorf("expected dual-leg corroborated 'Which space...' memory to pass at cos=0.4517 (score=%.3f)", sc)
	}
	if sc, ok := pureengine.ScoreMemoryCandidate(
		"How does testing bridge hooks affect read paths on disk?",
		"dreamy-bouman-4d0e57:bridge-hooks-write-on-read-paths",
		"testing bridge hooks write on read paths on this machine",
		0.4899, 0.3695, true, true, 0.90,
	); !ok {
		t.Errorf("expected dual-leg corroborated 'How does...' memory to pass at cos=0.4899 (score=%.3f)", sc)
	}
}

func TestStripRecallHarnessWrappersAndPromptSearchQuery(t *testing.T) {
	figmaReminder := "<system-reminder>An MCP server did not start: `Figma`. Its tools are unavailable.</system-reminder>\nHow does select-all escalate in any-ui?"
	if got := pureengine.PromptSearchQuery(figmaReminder); strings.Contains(got, "Figma") || !strings.Contains(got, "select-all") {
		t.Fatalf("expected PromptSearchQuery to strip system-reminder, got %q", got)
	}
	interAgent := "Another Claude session sent a message: <agent-message from=\"abc\">[Subagent hand-back] check Figma</agent-message>"
	if pureengine.IsEligibleRecallPrompt(interAgent) || pureengine.StripRecallHarnessWrappers(interAgent) != "" {
		t.Fatalf("expected inter-agent message to be skipped")
	}
	if got := cleanEvalUserText(interAgent); got != "" {
		t.Fatalf("expected cleanEvalUserText to skip inter-agent message, got %q", got)
	}
}

func TestIsEligibleRecallPromptSkipsNotifications(t *testing.T) {
	skip := []string{
		"<task-notification>\n<task-id>abc</task-id>\n<summary>Command finished</summary>\n</task-notification>",
		"<bash-notification>\n<status>completed</status>\n</bash-notification>",
		"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-24T00:00:00Z sender=bg\n</SYSTEM_MESSAGE>",
		"[Message] timestamp=2026-12-24T00:00:00Z sender=task-1 content=done",
		"Stop hook blocked termination: any-agents: unread replies on collab",
		"The following is a <SYSTEM_MESSAGE> not actually sent by the user.",
	}
	for _, s := range skip {
		if pureengine.IsEligibleRecallPrompt(s) {
			t.Errorf("expected notification prompt to be skipped: %q", s)
		}
		if got := cleanEvalUserText(s); got != "" {
			t.Errorf("expected cleanEvalUserText to skip notification prompt, got %q", got)
		}
	}
	if !pureengine.IsEligibleRecallPrompt("How does any-connect handle duplicate memory IDs?") {
		t.Errorf("expected normal question to remain eligible")
	}
}

func TestCodexParseHookInputDetectsExecAndSubagent(t *testing.T) {
	dir := t.TempDir()
	subPath := filepath.Join(dir, "sub.jsonl")
	execPath := filepath.Join(dir, "exec.jsonl")
	humanPath := filepath.Join(dir, "human.jsonl")
	_ = os.WriteFile(subPath, []byte(`{"type":"session_meta","payload":{"originator":"Codex Desktop","source":{"subagent":{"other":"guardian"}},"base_instructions":"`+strings.Repeat("x", 24000)+`"}}`+"\n"), 0o600)
	_ = os.WriteFile(execPath, []byte(`{"type":"session_meta","payload":{"originator":"codex_exec","source":"exec"}}`+"\n"), 0o600)
	_ = os.WriteFile(humanPath, []byte(`{"type":"session_meta","payload":{"originator":"Codex Desktop","source":"vscode"}}`+"\n"), 0o600)

	tool := &codexTool{}
	parse := func(payload string) *hookInput {
		return tool.ParseHookInput(strings.NewReader(payload))
	}

	hSub := parse(fmt.Sprintf(`{"session_id":"s1","transcript_path":%q,"prompt":"check diff"}`, subPath))
	if !hSub.Subagent {
		t.Errorf("expected subagent=true for Codex guardian/subagent transcript")
	}

	hExec := parse(fmt.Sprintf(`{"session_id":"s2","transcript_path":%q,"prompt":"review this PR"}`, execPath))
	if !hExec.NonInteractive || !hExec.SkipPrompt {
		t.Errorf("expected NonInteractive=true and SkipPrompt=true for codex exec, got %+v", hExec)
	}

	hHuman := parse(fmt.Sprintf(`{"session_id":"s3","transcript_path":%q,"prompt":"fix the flaky test"}`, humanPath))
	if hHuman.Subagent || hHuman.NonInteractive || hHuman.SkipPrompt {
		t.Errorf("expected interactive Codex session to stay eligible, got %+v", hHuman)
	}
}

func TestClientReadOnlyBlocksLocalAndSpaceWrites(t *testing.T) {
	var writes atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "PUT" || strings.HasSuffix(r.URL.Path, "/upsert") || strings.HasSuffix(r.URL.Path, "/delete") {
			writes.Add(1)
			http.Error(w, "write forbidden", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"records":[]}`))
	}))
	defer srv.Close()

	c := &Client{base: srv.URL, hc: srv.Client(), readOnly: true}
	if err := c.LocalEnsureCollection("space", "sp1", "connect_row_cache", nil); err != nil {
		t.Fatalf("LocalEnsureCollection readOnly returned error: %v", err)
	}
	if err := c.LocalUpsert("space", "sp1", "connect_row_cache", []map[string]any{{"id": "1"}}); err != nil {
		t.Fatalf("LocalUpsert readOnly returned error: %v", err)
	}
	if err := c.LocalDelete("space", "sp1", "connect_row_cache", []string{"1"}); err != nil {
		t.Fatalf("LocalDelete readOnly returned error: %v", err)
	}
	if err := c.do("POST", "/v1/spaces/sp1/upsert", map[string]any{}, nil); err == nil {
		t.Fatalf("expected readOnly Client.do to reject POST /upsert")
	}
	if _, _, err := c.LocalQuery("space", "sp1", "connect_row_cache", nil, 10, 0); err != nil {
		t.Fatalf("expected readOnly LocalQuery to succeed: %v", err)
	}
	if got := writes.Load(); got != 0 {
		t.Fatalf("expected 0 write requests, got %d", got)
	}
}

func TestMemoryCrossRepoBatchedOwnVsTeammateAndRank1Cap(t *testing.T) {
	var queryCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/query") {
			queryCalls.Add(1)
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"records": []map[string]any{
					{"id": "other-repo:team-rule", "kind": "feedback", "author": "teammate-id"},
					{"id": "other-repo:own-rule", "kind": "feedback", "author": "me-id"},
					{"id": "other-repo:own-project", "kind": "project", "author": "me-id"},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	st := &State{Identity: "me-id"}
	sp := &Space{
		Id:   "sp-team",
		Name: "Team Agents",
		Kind: kindCollab,
		st:   st,
		Bundles: map[string]*BundleState{
			"app": {RootId: "app-root", Collections: map[string]string{dsMemories: "mem-coll"}},
		},
	}
	c := &Client{base: srv.URL, hc: srv.Client()}
	prompt := "How do we handle retry backoff delays when offline peers reconnect?"
	hits := []SearchHit{
		{Dataset: "mem-coll", RecordId: "other-repo:team-rule", Score: 0.99, bothLegs: true, Data: "retry backoff delays for offline peers reconnect after 5s"},
		{Dataset: "mem-coll", RecordId: "other-repo:own-rule", Score: 0.98, bothLegs: true, Data: "retry backoff delays for offline peers reconnect after 5s"},
		{Dataset: "mem-coll", RecordId: "other-repo:own-project", Score: 0.97, bothLegs: true, Data: "retry backoff delays for offline peers reconnect after 5s"},
	}
	vec := &SearchResult{
		Mode:         searchModeVector,
		VectorStatus: "used",
		Hits: []SearchHit{
			{Dataset: "mem-coll", RecordId: "other-repo:team-rule", Score: 0.62},
			{Dataset: "mem-coll", RecordId: "other-repo:own-rule", Score: 0.62},
			{Dataset: "mem-coll", RecordId: "other-repo:own-project", Score: 0.62}, // < 0.67 for non-portable cross-repo
		},
	}
	picked, _, _ := recallPickWithRelated(c, sp, "my-repo", "", "", prompt, false, hits, 0.90, map[string]bool{}, 6, nil, nil, vec)
	if calls := queryCalls.Load(); calls != 1 {
		t.Fatalf("expected exactly 1 batched QueryRecords call, got %d", calls)
	}
	if len(picked) != 1 || picked[0].RecordId != "other-repo:own-rule" {
		t.Fatalf("expected only own portable cross-repo memory to pass, got %+v", picked)
	}

	// Teammate shared memory IS allowed when prompt explicitly names its repo scope.
	namedPicked, _, _ := recallPickWithRelated(c, sp, "my-repo", "", "", "In other-repo, how do we handle retry backoff delays when offline peers reconnect?", false, hits[:1], 0.90, map[string]bool{}, 6, nil, nil, vec)
	if len(namedPicked) != 1 || namedPicked[0].RecordId != "other-repo:team-rule" {
		t.Fatalf("expected teammate memory to pass when prompt names its repo, got %+v", namedPicked)
	}

	// Rank-1 .md memory cap drops weak 2nd memory.
	d := pureengine.DerivedState{}
	twoWeak := []promptHit{
		{sp: sp, h: SearchHit{Dataset: "mem-coll", RecordId: "my-repo:first", Score: 0.91, Data: "First memory rule about retry backoff."}, question: prompt},
		{sp: sp, h: SearchHit{Dataset: "mem-coll", RecordId: "my-repo:second", Score: 0.80, Data: "Second weaker memory note."}, question: prompt},
	}
	chosen, _ := promptPassagesFor(twoWeak, &d, nil, map[string]bool{}, prompt)
	if len(chosen) != 1 || chosen[0].h.RecordId != "my-repo:first" {
		t.Fatalf("expected weak 2nd .md memory to be dropped, got %d items", len(chosen))
	}
	twoStrong := []promptHit{
		{sp: sp, h: SearchHit{Dataset: "mem-coll", RecordId: "my-repo:first", Score: 0.95, Data: "First memory rule."}, question: prompt},
		{sp: sp, h: SearchHit{Dataset: "mem-coll", RecordId: "my-repo:second", Score: 0.92, Data: "Second equally strong memory rule."}, question: prompt},
	}
	chosen2, _ := promptPassagesFor(twoStrong, &d, nil, map[string]bool{}, prompt)
	if len(chosen2) != 2 {
		t.Fatalf("expected very strong 2nd .md memory (>=0.88 within 0.04) to be kept, got %d items", len(chosen2))
	}
}

func TestRenderMemoryIndexPrioritizesSharedAndCapsLines(t *testing.T) {
	items := make([]*MemItem, 0, 220)
	files := map[string]string{}
	for i := 0; i < 220; i++ {
		slug := fmt.Sprintf("proj-%03d", i)
		m := &MemItem{Scope: "repo", Slug: slug, Kind: "project", Title: strings.Repeat("note ", 30), UpdatedAt: float64(i)}
		items = append(items, m)
		files[m.Id()] = slug + ".md"
	}
	shared := []SharedSet{{Space: "Team Agents", Dir: "team-agents", Items: []*MemItem{
		{Scope: "repo", Slug: "shared-rule", Kind: "feedback", Title: "Always verify before pushing"},
	}}}
	idx := renderMemoryIndex(items, files, shared)
	if !strings.Contains(idx, "## Shared by Team Agents") || !strings.Contains(idx, "shared-rule.md") {
		t.Fatalf("expected shared section to survive 220-item personal tail:\n%s", idx)
	}
	if lines := strings.Count(idx, "\n"); lines > 200 {
		t.Fatalf("expected MEMORY.md <= 200 lines, got %d", lines)
	}
	if len(idx) > 24576 {
		t.Fatalf("expected MEMORY.md <= 24576 bytes, got %d", len(idx))
	}
	if !strings.Contains(idx, "older entries in this folder") {
		t.Fatalf("expected truncation summary line")
	}
	// Verify newer personal entries appear before older ones.
	posNewest := strings.Index(idx, "proj-219")
	posOlder := strings.Index(idx, "proj-150")
	if posNewest < 0 || posOlder < 0 || posNewest > posOlder {
		t.Fatalf("expected newer personal project items before older ones (219=%d, 150=%d)", posNewest, posOlder)
	}
}
