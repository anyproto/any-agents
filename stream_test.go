package main

import (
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

// serveStream answers a subscribe with an empty live view, then sends a
// change each time kick fires, until the client goes away.
func serveStream(w http.ResponseWriter, r *http.Request, kick <-chan struct{}) {
	w.Header().Set("Content-Type", "text/event-stream")
	sse(w, openFrames)
	for {
		select {
		case <-kick:
			sse(w, "event: changes\ndata: [{\"versionId\":\"v\",\"added\":[{\"id\":\"x\",\"doc\":{}}]}]\n\n")
		case <-r.Context().Done():
			return
		}
	}
}

// collabServer fakes a collab: chat reads return msgs(), object reads
// status(), and each stream sends a change when its kick fires. reads
// counts chat reads.
type collabServer struct {
	msgs       func() []map[string]any
	status     func() string
	chatKick   chan struct{}
	statusKick chan struct{}
	reads      atomic.Int32
}

func (cs *collabServer) client(t *testing.T) *Client {
	return newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/objects/query/subscribe"):
			serveStream(w, r, cs.statusKick)
		case strings.HasSuffix(p, "/query/subscribe"):
			serveStream(w, r, cs.chatKick)
		case strings.HasSuffix(p, "/query"):
			cs.reads.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{"records": cs.msgs()})
		case strings.Contains(p, "/objects/"):
			_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{"T": map[string]any{"S": []any{cs.status()}}}})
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
		chatKick: make(chan struct{}),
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
		cs.chatKick <- struct{}{}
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

// A close wakes the wait through the status stream.
func TestWaitWakesOnClose(t *testing.T) {
	var done atomic.Bool
	cs := &collabServer{
		msgs: func() []map[string]any { return nil },
		status: func() string {
			if done.Load() {
				return "done"
			}
			return "in_progress"
		},
		statusKick: make(chan struct{}),
	}
	c := cs.client(t)
	inSession(t, "s1")
	saveCursor("obj", "s1", "")
	go func() {
		time.Sleep(300 * time.Millisecond)
		done.Store(true)
		cs.statusKick <- struct{}{}
	}()
	out, closed, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", time.Minute, false)
	if err != nil || closed != "done" || len(out) != 0 {
		t.Fatalf("wait = %v, %q, %v; want closed done", out, closed, err)
	}
}

// A deleted collab ends the wait at once.
func TestWaitEndsOnDeletedCollab(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/objects/query/subscribe"):
			serveStream(w, r, nil)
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
	old := streamStall
	streamStall = 300 * time.Millisecond
	defer func() { streamStall = old }()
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
