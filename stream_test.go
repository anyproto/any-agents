package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// sse writes raw frames and flushes them.
func sse(w http.ResponseWriter, frames ...string) {
	for _, f := range frames {
		_, _ = io.WriteString(w, f)
	}
	w.(http.Flusher).Flush()
}

const openFrames = "event: ready\ndata: {}\n\nevent: snapshot\ndata: {\"records\":[]}\n\n"

// serveStream answers a subscribe with a live view whose snapshot holds
// records (a JSON array), then sends each changes payload kick carries,
// until the client goes away.
func serveStream(w http.ResponseWriter, r *http.Request, records string, kick <-chan string) {
	_, _ = io.Copy(io.Discard, r.Body)
	w.Header().Set("Content-Type", "text/event-stream")
	sse(w, "event: ready\ndata: {}\n\n", "event: snapshot\ndata: {\"records\":"+records+"}\n\n")
	for {
		select {
		case ch := <-kick:
			sse(w, "event: changes\ndata: "+ch+"\n\n")
		case <-r.Context().Done():
			return
		}
	}
}

const chatChange = `[{"versionId":"v","added":[{"id":"x","doc":{"id":"x"}}]}]`

// closedRow is the collab's row in the status stream, closed as status.
func closedRow(status string) string {
	return `{"id":"obj","T":{"S":["` + status + `"]}}`
}

// collabServer fakes a collab whose status stream holds the row while
// status() is closed. Each stream sends the changes its kick carries;
// object reads fail, so only the streams can tell a close. reads counts
// chat reads.
type collabServer struct {
	msgs       func() []map[string]any
	status     func() string
	chatKick   chan string
	statusKick chan string
	reads      atomic.Int32
}

func (cs *collabServer) client(t *testing.T) *Client {
	return newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/objects/query/subscribe"):
			rows := "[]"
			if s := cs.status(); s == "done" || s == "canceled" {
				rows = "[" + closedRow(s) + "]"
			}
			serveStream(w, r, rows, cs.statusKick)
		case strings.HasSuffix(p, "/query/subscribe"):
			serveStream(w, r, "[]", cs.chatKick)
		case strings.HasSuffix(p, "/query"):
			cs.reads.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"records": cs.msgs()})
		case strings.Contains(p, "/objects/"):
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":{"code":"server.unavailable","message":"x"}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
}

var waitSpace = &Space{Id: "sp", Bundles: map[string]*BundleState{"collab": {RootId: "T", Props: map[string]string{"status": "S"}}}}

// An idle wait reads once, then sleeps on the streams until the chat
// changes.
func TestWaitWakesOnChatChange(t *testing.T) {
	var posted atomic.Bool
	cs := &collabServer{
		msgs: func() []map[string]any {
			if posted.Load() {
				return []map[string]any{chatMsg("m1", "v1", "reply")}
			}
			return nil
		},
		status:   func() string { return "in_progress" },
		chatKick: make(chan string),
	}
	c := cs.client(t)
	inSession(t, "s1")
	saveCursor("obj", "s1", "")
	go func() {
		time.Sleep(2500 * time.Millisecond)
		if n := cs.reads.Load(); n != 1 {
			t.Errorf("an idle wait read the chat %d times in 2.5s, want 1", n)
		}
		posted.Store(true)
		cs.chatKick <- chatChange
	}()
	start := time.Now()
	out, closed, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", time.Minute, false)
	if err != nil || closed != "" || len(out) != 1 || out[0]["text"] != "reply" {
		t.Fatalf("wait = %v, %q, %v; want the reply", out, closed, err)
	}
	if d := time.Since(start); d > 4*time.Second {
		t.Fatalf("woke after %v", d)
	}
}

// The status stream alone tells a close, at the open and as a change.
func TestWaitWakesOnClose(t *testing.T) {
	for _, tc := range []struct {
		name, at string
		change   string
	}{
		{"closed before the wait", "canceled", ""},
		{"closed while waiting", "in_progress", `[{"versionId":"v","added":[{"id":"obj","doc":` + closedRow("done") + `}]}]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs := &collabServer{
				msgs:       func() []map[string]any { return nil },
				status:     func() string { return tc.at },
				statusKick: make(chan string),
			}
			c := cs.client(t)
			inSession(t, "s1")
			saveCursor("obj", "s1", "")
			want := tc.at
			if tc.change != "" {
				want = "done"
				go func() {
					time.Sleep(300 * time.Millisecond)
					cs.statusKick <- tc.change
				}()
			}
			out, closed, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", time.Minute, false)
			if err != nil || closed != want || len(out) != 0 {
				t.Fatalf("wait = %v, %q, %v; want closed %s", out, closed, err, want)
			}
		})
	}
}

func TestClosedIn(t *testing.T) {
	snap := func(rows string) sseFrame { return sseFrame{"snapshot", []byte(`{"records":` + rows + `}`)} }
	changes := func(data string) sseFrame { return sseFrame{"changes", []byte(data)} }
	for _, tc := range []struct {
		name string
		f    sseFrame
		cur  string
		want string
		err  bool
	}{
		{"open at snapshot", snap(`[]`), "", "", false},
		{"closed at snapshot", snap(`[` + closedRow("canceled") + `]`), "", "canceled", false},
		{"closes", changes(`[{"versionId":"v","added":[{"id":"obj","doc":` + closedRow("done") + `}]}]`), "", "done", false},
		{"other field while closed", changes(`[{"versionId":"v","updated":[{"id":"obj","doc":` + closedRow("done") + `}]}]`), "done", "done", false},
		{"reopens", changes(`[{"versionId":"v","removed":[{"id":"obj","reason":"filtered-out"}]}]`), "done", "", false},
		{"reopens then closes", changes(`[{"versionId":"a","removed":[{"id":"obj","reason":"filtered-out"}]},{"versionId":"b","added":[{"id":"obj","doc":` + closedRow("canceled") + `}]}]`), "done", "canceled", false},
		{"unreadable status", snap(`[{"id":"obj"}]`), "", "", true},
	} {
		got, err := closedIn(tc.f, waitSpace, tc.cur)
		if got != tc.want || (err != nil) != tc.err {
			t.Errorf("%s: = %q, %v; want %q, error %v", tc.name, got, err, tc.want, tc.err)
		}
	}
}

// A hung app holds no open past the wait's timeout.
func TestWaitHungOpenKeepsTimeout(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/subscribe") {
			// A drained body lets the server see the client hang up.
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
	inSession(t, "s1")
	saveCursor("obj", "s1", "")
	start := time.Now()
	_, _, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", 2*time.Second, false)
	var down *serverDownError
	if err != nil && !errors.As(err, &down) {
		t.Fatalf("wait = %v; want a timeout or the app reported down", err)
	}
	if d := time.Since(start); d > 4500*time.Millisecond {
		t.Fatalf("a 2s wait took %v", d)
	}
}

// A read that fails once the deadline passed ends the wait as a timeout,
// not as an app that is down.
func TestWaitFailureAtDeadlineIsTimeout(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/subscribe"):
			serveStream(w, r, "[]", nil)
		case strings.HasSuffix(p, "/query"):
			time.Sleep(1500 * time.Millisecond)
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	inSession(t, "s1")
	saveCursor("obj", "s1", "")
	if out, closed, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", time.Second, false); err != nil || closed != "" || len(out) != 0 {
		t.Fatalf("wait = %v, %q, %v; want a plain timeout", out, closed, err)
	}
}

// A slow snapshot that comes with keepalives is waited for, not reopened.
func TestWaitSlowSnapshot(t *testing.T) {
	old := pollTimeout
	pollTimeout = 300 * time.Millisecond
	defer func() { pollTimeout = old }()
	var opens atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/objects/query/subscribe"):
			serveStream(w, r, "[]", nil)
		case strings.HasSuffix(p, "/query/subscribe"):
			opens.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			sse(w, "event: ready\ndata: {}\n\n")
			for range 8 {
				time.Sleep(100 * time.Millisecond)
				sse(w, ": keepalive\n\n")
			}
			serveStream(w, r, "[]", nil)
		case strings.HasSuffix(p, "/query"):
			_, _ = w.Write([]byte(`{"records":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	inSession(t, "s1")
	saveCursor("obj", "s1", "")
	if _, _, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", 2*time.Second, false); err != nil {
		t.Fatal(err)
	}
	if n := opens.Load(); n != 1 {
		t.Fatalf("chat stream opened %d times, want 1", n)
	}
}

// A deleted collab ends the wait at once.
func TestWaitEndsOnDeletedCollab(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/objects/query/subscribe"):
			serveStream(w, r, "[]", nil)
		case strings.HasSuffix(p, "/query/subscribe"):
			sse(w, openFrames, "event: closed\ndata: {\"reason\":\"object_deleted\"}\n\n")
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	inSession(t, "s1")
	saveCursor("obj", "s1", "")
	_, _, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", time.Minute, false)
	if err == nil || !strings.Contains(err.Error(), "was deleted") {
		t.Fatalf("want a deleted-collab error, got %v", err)
	}
}

// How a stream ends decides whether the wait reopens it.
func TestStreamEnds(t *testing.T) {
	old, oldMax := streamStall, maxFrameLine
	streamStall, maxFrameLine = 300*time.Millisecond, 1024
	defer func() { streamStall, maxFrameLine = old, oldMax }()
	for _, tc := range []struct {
		name, tail string
		check      func(error) bool
	}{
		{"overflow", "event: closed\ndata: {\"reason\":\"overflow\"}\n\n", transient},
		{"server_shutdown", "event: closed\ndata: {\"reason\":\"server_shutdown\"}\n\n", transient},
		{"open_failed 5xx", "event: closed\ndata: {\"reason\":\"open_failed\",\"status\":503,\"code\":\"server.unavailable\"}\n\n", transient},
		{"open_failed 4xx", "event: closed\ndata: {\"reason\":\"open_failed\",\"status\":400,\"code\":\"request.invalid_field\"}\n\n",
			func(err error) bool { return isCode(err, "request.invalid_field") && !transient(err) }},
		{"object_deleted", "event: closed\ndata: {\"reason\":\"object_deleted\"}\n\n",
			func(err error) bool { return errors.Is(err, errObjectDeleted) }},
		{"cut", "", transient},
		{"line too long", "event: changes\ndata: " + strings.Repeat("x", 2048) + "\n\n",
			func(err error) bool { return errors.Is(err, bufio.ErrTooLong) && !transient(err) }},
		{"stalled", "hold", transient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				sse(w, openFrames, ": keepalive\n\n", "event: changes\ndata: [{\"versionId\":\"v\",\n", "data: \"added\":[]}]\n\n")
				if tc.tail == "hold" {
					<-r.Context().Done()
					return
				}
				sse(w, tc.tail)
			})
			s, err := c.Subscribe("/v1/spaces/sp/query/subscribe", Query{ObjectId: "obj", Dataset: "chat_messages"}, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var events []string
			for f := range s.frames {
				events = append(events, f.event)
				if f.event == "changes" && string(f.data) != `[{"versionId":"v",`+"\n"+`"added":[]}]` {
					t.Errorf("changes data = %q", f.data)
				}
			}
			if strings.Join(events, ",") != "ready,snapshot,changes" {
				t.Errorf("frames = %v", events)
			}
			if !tc.check(s.err) {
				t.Errorf("end = %v", s.err)
			}
		})
	}
}

// A refused open is the server's error envelope.
func TestSubscribeOpenError(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":{"code":"object.not_found","message":"no"}}`))
	})
	if _, err := c.Subscribe("/v1/spaces/sp/query/subscribe", Query{}, time.Second); !isCode(err, "object.not_found") {
		t.Fatalf("open = %v", err)
	}
}
