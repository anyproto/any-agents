package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// One copy of a session ends while another copy keeps running (the same
// conversation resumed in a second terminal, then the first one closed):
// the end marks the page ended, and the running copy's next prompt marks
// it active again. Later prompts write nothing.
func TestEndedSessionReopensOnNextPrompt(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	var mu sync.Mutex
	row := map[string]any{"p-sid": "s1", "p-status": []any{"active"}}
	sets := 0
	failQuery := false
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/objects/query") && failQuery:
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"boom"}}`))
		case strings.HasSuffix(r.URL.Path, "/objects/query"):
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{
				map[string]any{"id": "so", "any": map[string]any{"name": "session"}, "sess": row},
			}})
		case strings.Contains(r.URL.Path, "/properties/so/set/"):
			sets++
			var in struct{ Patch map[string]any }
			_ = json.Unmarshal(body, &in)
			for k, v := range in.Patch {
				row[k] = v
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	st := &State{Identity: "me", Private: "priv"}
	p := st.addSpace("priv", "Agents", kindPrivate)
	p.bundle("session").RootId = "sess"
	p.bundle("session").Props = map[string]string{"sessionId": "p-sid", "status": "p-status", "endedAt": "p-endedAt"}
	status := func() string {
		mu.Lock()
		defer mu.Unlock()
		return fmt.Sprint(row["p-status"])
	}

	// a prompt with nothing ended writes nothing
	if err := reopenIfEnded(c, st, "s1"); err != nil || sets != 0 {
		t.Fatalf("prompt before any end: %v, %d writes", err, sets)
	}
	// the closed copy's SessionEnd
	if err := endSession(c, st, "s1"); err != nil || status() != "[ended]" {
		t.Fatalf("end: %v, status %s", err, status())
	}
	// the running copy's next prompt
	if err := reopenIfEnded(c, st, "s1"); err != nil || status() != "[active]" {
		t.Fatalf("prompt after the end: %v, status %s", err, status())
	}
	before := sets
	if err := reopenIfEnded(c, st, "s1"); err != nil || sets != before {
		t.Fatalf("second prompt: %v, %d more writes", err, sets-before)
	}

	// a reopen whose lookup fails keeps the marker: the next prompt retries
	if err := endSession(c, st, "s1"); err != nil || status() != "[ended]" {
		t.Fatalf("second end: %v, status %s", err, status())
	}
	mu.Lock()
	failQuery = true
	mu.Unlock()
	if err := reopenIfEnded(c, st, "s1"); err == nil || status() != "[ended]" {
		t.Fatalf("failed lookup: %v, status %s", err, status())
	}
	mu.Lock()
	failQuery = false
	mu.Unlock()
	if err := reopenIfEnded(c, st, "s1"); err != nil || status() != "[active]" {
		t.Fatalf("retry: %v, status %s", err, status())
	}
}

// Markers SessionEnd leaves (no transcript) are pruned by the cleanup
// every tool's session start runs, once older than endedRetention; a
// recent one stays for a running copy's next prompt.
func TestSessionStartPrunesOldEndedMarkers(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/objects/query") {
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{
				map[string]any{"id": "so", "any": map[string]any{"name": "session"}, "sess": map[string]any{"p-sid": "x"}},
			}})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	st := &State{Identity: "me", Private: "priv"}
	p := st.addSpace("priv", "Agents", kindPrivate)
	p.bundle("session").RootId = "sess"
	p.bundle("session").Props = map[string]string{"sessionId": "p-sid", "status": "p-status", "endedAt": "p-endedAt"}
	for _, sid := range []string{"old", "recent"} {
		if err := endSession(c, st, sid); err != nil {
			t.Fatal(err)
		}
	}
	long := time.Now().Add(-endedRetention - time.Hour)
	if err := os.Chtimes(endedMarkerPath("old"), long, long); err != nil {
		t.Fatal(err)
	}
	flushPendingTranscripts(c, p, "current")
	if loadEndedSession("old") != nil {
		t.Error("a marker older than endedRetention was kept")
	}
	if es := loadEndedSession("recent"); es == nil || !es.Ended {
		t.Errorf("a recent marker was pruned: %+v", es)
	}
}
