package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
)

func TestRetiredMultimemConfigSkippedInPullAndPush(t *testing.T) {
	newEnv := func(t *testing.T, keepMultimem bool, remoteRows []map[string]any) (*Client, *Space, string, string, *[]map[string]any) {
		t.Helper()
		stateHome := t.TempDir()
		claudeHome := t.TempDir()
		t.Setenv("ANY_AGENTS_HOME", stateHome)
		t.Setenv("CLAUDE_CONFIG_DIR", claudeHome)
		t.Setenv("ANY_AGENTS_TOOL", "claude")

		if err := saveInstallReceipt(&installReceipt{
			Version:      version,
			KeepMultimem: keepMultimem,
		}); err != nil {
			t.Fatalf("saveInstallReceipt: %v", err)
		}

		var mu sync.Mutex
		var upserts []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/v1/spaces/sp1/query":
				_ = json.NewEncoder(w).Encode(map[string]any{"records": remoteRows})
			case "/v1/spaces/sp1/upsert":
				var body struct {
					Records []map[string]any `json:"records"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				mu.Lock()
				upserts = append(upserts, body.Records...)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{})
			default:
				http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			}
		}))
		t.Cleanup(srv.Close)

		c := &Client{base: srv.URL, hc: srv.Client()}
		sp := &Space{
			Id:   "sp1",
			Name: "Agents",
			Kind: kindPrivate,
			Bundles: map[string]*BundleState{
				"app": {
					RootId:      "app-root",
					Collections: map[string]string{dsConfig: "ds-config"},
				},
			},
		}
		return c, sp, stateHome, claudeHome, &upserts
	}

	makeRec := func(rel, body string, updatedAt float64) map[string]any {
		return map[string]any{
			"id":        configId(rel),
			"path":      rel,
			"tool":      "claude",
			"kind":      "text",
			"body":      body,
			"sha256":    contentHash(body),
			"updatedAt": updatedAt,
		}
	}

	t.Setenv("ANY_AGENTS_TOOL", "claude")

	t.Run("cold pull skips retired multimem skill", func(t *testing.T) {
		remote := []map[string]any{
			makeRec("skills/multimem/SKILL.md", "mm skill", 10),
			makeRec("skills/multimem/hooks.py", "mm hooks", 10),
			makeRec("skills/multimem/multimem.py", "mm py", 10),
			makeRec("skills/multimem/VERSION", "0.3.0", 10),
			makeRec("CLAUDE.md", "claude rules", 10),
			makeRec("skills/rex/SKILL.md", "rex skill", 10),
		}
		c, sp, _, claudeHome, _ := newEnv(t, false, remote)

		applied, err := pullConfig(c, sp)
		if err != nil {
			t.Fatalf("pullConfig: %v", err)
		}
		if applied != 2 {
			t.Fatalf("applied = %d, want 2", applied)
		}
		if _, err := os.Stat(filepath.Join(claudeHome, "CLAUDE.md")); err != nil {
			t.Fatalf("expected CLAUDE.md written: %v", err)
		}
		if _, err := os.Stat(filepath.Join(claudeHome, "skills", "rex", "SKILL.md")); err != nil {
			t.Fatalf("expected skills/rex/SKILL.md written: %v", err)
		}
		if _, err := os.Stat(filepath.Join(claudeHome, "skills", "multimem")); !os.IsNotExist(err) {
			t.Fatalf("expected skills/multimem absent, got err=%v", err)
		}
	})

	t.Run("push untracks retired multimem without tripping mass-delete valve or retracting remote", func(t *testing.T) {
		remote := []map[string]any{
			makeRec("skills/multimem/SKILL.md", "mm skill", 10),
			makeRec("skills/multimem/hooks.py", "mm hooks", 10),
			makeRec("skills/multimem/multimem.py", "mm py", 10),
			makeRec("skills/multimem/VERSION", "0.3.0", 10),
			makeRec("CLAUDE.md", "claude rules", 10),
			makeRec("skills/old/SKILL.md", "old skill", 10),
		}
		c, sp, _, claudeHome, upserts := newEnv(t, false, remote)

		if err := os.WriteFile(filepath.Join(claudeHome, "CLAUDE.md"), []byte("claude rules"), 0o644); err != nil {
			t.Fatalf("write CLAUDE.md: %v", err)
		}
		ss, err := loadSyncState(configStateName())
		if err != nil {
			t.Fatalf("loadSyncState: %v", err)
		}
		ss.Records = map[string]*SyncEntry{
			configId("skills/multimem/SKILL.md"):    {File: "skills/multimem/SKILL.md", Hash: contentHash("mm skill"), RemoteUpdatedAt: 10},
			configId("skills/multimem/hooks.py"):    {File: "skills/multimem/hooks.py", Hash: contentHash("mm hooks"), RemoteUpdatedAt: 10},
			configId("skills/multimem/multimem.py"): {File: "skills/multimem/multimem.py", Hash: contentHash("mm py"), RemoteUpdatedAt: 10},
			configId("skills/multimem/VERSION"):     {File: "skills/multimem/VERSION", Hash: contentHash("0.3.0"), RemoteUpdatedAt: 10},
			configId("CLAUDE.md"):                   {File: "CLAUDE.md", Hash: contentHash("claude rules"), RemoteUpdatedAt: 10},
			configId("skills/old/SKILL.md"):         {File: "skills/old/SKILL.md", Hash: contentHash("old skill"), RemoteUpdatedAt: 10},
		}
		if err := ss.save(); err != nil {
			t.Fatalf("save SyncState: %v", err)
		}

		if err := pushConfig(c, sp); err != nil {
			t.Fatalf("pushConfig: %v", err)
		}

		var retracted []string
		for _, rec := range *upserts {
			fields, _ := rec["fields"].(map[string]any)
			if fields["kind"] == kindRetracted {
				retracted = append(retracted, rec["id"].(string))
			}
		}
		wantRetracted := []string{configId("skills/old/SKILL.md")}
		if !reflect.DeepEqual(retracted, wantRetracted) {
			t.Fatalf("retracted = %v, want %v", retracted, wantRetracted)
		}

		after, err := loadSyncState(configStateName())
		if err != nil {
			t.Fatalf("loadSyncState: %v", err)
		}
		if len(after.Records) != 1 || after.Records[configId("CLAUDE.md")] == nil {
			t.Fatalf("unexpected SyncState records after push: %+v", after.Records)
		}
	})

	t.Run("keepMultimem true pulls multimem normally", func(t *testing.T) {
		remote := []map[string]any{
			makeRec("skills/multimem/SKILL.md", "mm skill", 10),
			makeRec("CLAUDE.md", "claude rules", 10),
		}
		c, sp, _, claudeHome, _ := newEnv(t, true, remote)

		applied, err := pullConfig(c, sp)
		if err != nil {
			t.Fatalf("pullConfig: %v", err)
		}
		if applied != 2 {
			t.Fatalf("applied = %d, want 2", applied)
		}
		if _, err := os.Stat(filepath.Join(claudeHome, "skills", "multimem", "SKILL.md")); err != nil {
			t.Fatalf("expected skills/multimem/SKILL.md written when keepMultimem=true: %v", err)
		}
	})
}
