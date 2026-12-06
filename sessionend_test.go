package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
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
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		switch {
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
}
