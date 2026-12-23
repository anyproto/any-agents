package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAntigravitySkipsStaleAnsweredLastUserInput(t *testing.T) {
	dir := t.TempDir()
	tp := filepath.Join(dir, "transcript.jsonl")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(tp, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tool := &antigravityTool{}

	// Case 1: user prompt has already been answered by a MODEL step -> SkipPrompt = true.
	write(`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<USER_REQUEST>\nwhy is any-connect better\n</USER_REQUEST>\n"}
{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","content":"Here is why..."}
`)
	in := tool.ParseHookInput(strings.NewReader(`{"hookEventName":"PreInvocation","conversationId":"c1","invocationNum":0,"transcriptPath":"` + tp + `","lastUserInput":"why is any-connect better"}`))
	if !in.SkipPrompt {
		t.Fatal("expected stale answered lastUserInput to set SkipPrompt=true")
	}

	// Case 2: fresh user prompt not yet answered -> SkipPrompt = false.
	write(`{"step_index":1,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<USER_REQUEST>\nwhy is any-connect better\n</USER_REQUEST>\n"}
{"step_index":2,"source":"MODEL","type":"PLANNER_RESPONSE","content":"Here is why..."}
{"step_index":3,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"<USER_REQUEST>\nhow helpful this recall was\n</USER_REQUEST>\n"}
`)
	in2 := tool.ParseHookInput(strings.NewReader(`{"hookEventName":"PreInvocation","conversationId":"c1","invocationNum":0,"transcriptPath":"` + tp + `","lastUserInput":"how helpful this recall was"}`))
	if in2.SkipPrompt {
		t.Fatal("expected unanswered current prompt to keep SkipPrompt=false")
	}
}

func TestRecallCollectionFilterIncludesAppRootForMemories(t *testing.T) {
	sp := &Space{
		Id: "sp1",
		Bundles: map[string]*BundleState{
			"app":      {RootId: "app_root_1", Collections: map[string]string{"memories": "app_root_1_memories"}},
			"decision": {RootId: "dec_coll_1"},
			"learning": {RootId: "lrn_coll_1"},
		},
	}
	flt := recallCollectionFilter(sp)
	orClauses, ok := flt["$or"].([]map[string]any)
	if !ok || len(orClauses) != 2 {
		t.Fatalf("expected 2-branch $or filter, got %#v", flt)
	}
	if orClauses[1]["id"] != "app_root_1" {
		t.Fatalf("expected second branch to match id==appRoot, got %#v", orClauses[1])
	}
}
