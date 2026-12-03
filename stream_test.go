package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// sse writes raw frames of an event stream and flushes them.
func sse(w http.ResponseWriter, frames ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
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

// kick sends a changes payload after d, giving up once the test is long
// over.
func kick(ch chan<- string, d time.Duration, payload string) {
	go func() {
		time.Sleep(d)
		select {
		case ch <- payload:
		case <-time.After(10 * time.Second):
		}
	}()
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
	markSeen("obj", "s1", seenSet{})
	idleReads := make(chan int32, 1)
	go func() {
		time.Sleep(2500 * time.Millisecond)
		idleReads <- cs.reads.Load()
		posted.Store(true)
	}()
	kick(cs.chatKick, 2600*time.Millisecond, chatChange)
	start := time.Now()
	out, closed, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", time.Minute, false, nil)
	if err != nil || closed != "" || len(out) != 1 || out[0]["text"] != "reply" {
		t.Fatalf("wait = %v, %q, %v; want the reply", out, closed, err)
	}
	if d := time.Since(start); d > 20*time.Second {
		t.Fatalf("woke after %v", d)
	}
	if n := <-idleReads; n > 1 {
		t.Fatalf("an idle wait read the chat %d times in 2.5s, want at most 1", n)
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
			markSeen("obj", "s1", seenSet{})
			want := tc.at
			if tc.change != "" {
				want = "done"
				kick(cs.statusKick, 300*time.Millisecond, tc.change)
			}
			out, closed, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", time.Minute, false, nil)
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
		{"unreadable status reads as open", snap(`[{"id":"obj"}]`), "", "", false},
		{"malformed changes", changes(`{`), "done", "", true},
		{"malformed snapshot", sseFrame{"snapshot", []byte(`{"records":{}}`)}, "", "", true},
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
	markSeen("obj", "s1", seenSet{})
	start := time.Now()
	_, _, err := collabWait(c, &State{}, waitSpace, "obj", 2*time.Second, false, nil)
	var down *serverDownError
	if err != nil && !errors.As(err, &down) {
		t.Fatalf("wait = %v; want a timeout or the app reported down", err)
	}
	// A hung open is bounded by what the wait has left.
	if d := time.Since(start); d > 10*time.Second {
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
	markSeen("obj", "s1", seenSet{})
	if out, closed, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", time.Second, false, nil); err != nil || closed != "" || len(out) != 0 {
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
	markSeen("obj", "s1", seenSet{})
	if _, _, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", 2*time.Second, false, nil); err != nil {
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
	markSeen("obj", "s1", seenSet{})
	_, _, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", time.Minute, false, nil)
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
		{"open_failed 500", "event: closed\ndata: {\"reason\":\"open_failed\",\"status\":500,\"code\":\"internal\"}\n\n", transient},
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

// A short id resolves to the full one: filters and cursor files match
// full ids only.
func TestResolveCollabFullId(t *testing.T) {
	const full = "bafyreiab3xqdzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"
	if len(full) != 59 {
		t.Fatalf("fixture id has %d characters", len(full))
	}
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{"id": full}})
	})
	st := &State{Spaces: map[string]*Space{"sp": {Id: "sp", Name: "Team", Kind: kindCollab, SetupVersion: setupVersion}}}
	for _, ref := range []string{"any://o/sp/ab3xqd", "ab3xqd", full} {
		flag := ""
		if !strings.HasPrefix(ref, "any://") {
			flag = "Team"
		}
		if _, id, err := resolveCollab(c, st, ref, flag, false); err != nil || id != full {
			t.Errorf("%s: = %q, %v; want the full id", ref, id, err)
		}
	}
	if _, id, err := resolveCollab(c, st, "ab3xqd", "", false); err != nil || id != full {
		t.Errorf("searched: = %q, %v; want the full id", id, err)
	}
}

// A stream the server ends soon after it opens, a change or not, is
// reopened ever more slowly.
func TestWaitBacksOffStreamEnds(t *testing.T) {
	old := retryBase
	retryBase = 50 * time.Millisecond
	defer func() { retryBase = old }()
	var opens atomic.Int32
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/objects/query/subscribe"):
			serveStream(w, r, "[]", nil)
		case strings.HasSuffix(p, "/query/subscribe"):
			opens.Add(1)
			sse(w, openFrames, "event: changes\ndata: "+chatChange+"\n\n", "event: closed\ndata: {\"reason\":\"drifted\"}\n\n")
		case strings.HasSuffix(p, "/query"):
			_, _ = w.Write([]byte(`{"records":[]}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	inSession(t, "s1")
	markSeen("obj", "s1", seenSet{})
	if _, _, err := collabWait(c, &State{}, waitSpace, "obj", 2*time.Second, false, nil); err != nil {
		t.Fatal(err)
	}
	// 50ms doubling: opens at about 0, 0.05, 0.15, 0.35, 0.75 and 1.55s;
	// a backoff that resets on every reopen opens one every 50ms.
	if n := opens.Load(); n > 10 {
		t.Fatalf("chat stream opened %d times in 2s, want the backoff to grow", n)
	}
}

// A reaction or a read mark on a message already handed over reaches the
// chat stream but wakes no read.
func TestWaitReactionDoesNotRead(t *testing.T) {
	msg := chatMsg("m1", "v1", "handed")
	msg["modifiedAt"] = map[string]any{"$date": "2026-12-03T10:00:00.000Z"}
	cs := &collabServer{
		msgs:     func() []map[string]any { return []map[string]any{msg} },
		status:   func() string { return "in_progress" },
		chatKick: make(chan string),
	}
	// an edited message: the version of modifiedAt is not the creation one
	msg["_ver"] = map[string]any{"id": "v1", "text": "v3", "modifiedAt": "v3"}
	c := cs.client(t)
	inSession(t, "s1")
	markSeen("obj", "s1", seenOf([]map[string]any{msg}))
	kick(cs.chatKick, 300*time.Millisecond, `[{"versionId":"v","updated":[{"id":"m1","doc":{"id":"m1","modifiedAt":{"$date":"2026-12-03T10:00:00.000Z"},"_ver":{"id":"v1","*":"v3","reactions":{"🦊":{"acc":"v9"}}}}}]}]`)
	out, _, err := collabWait(c, &State{Identity: "other"}, waitSpace, "obj", 1500*time.Millisecond, false, nil)
	if err != nil || len(out) != 0 {
		t.Fatalf("wait = %v, %v; want a timeout", out, err)
	}
	if n := cs.reads.Load(); n != 1 {
		t.Fatalf("read the chat %d times, want only the first read", n)
	}
}

// More than a page of the session's own messages is marked seen in one
// wake, without waking the wait.
func TestWaitDrainsOwnMessages(t *testing.T) {
	var page []map[string]any
	cs := &collabServer{msgs: func() []map[string]any { return page }, status: func() string { return "in_progress" }}
	c := cs.client(t) // first: it moves the state home to a temp dir
	for i := range waitPage + 10 {
		id := "m" + strconv.Itoa(i)
		recordPosted("obj", "s1", id)
		page = append(page, map[string]any{"id": id, "text": "mine", "creator": "me"})
	}
	inSession(t, "s1")
	markSeen("obj", "s1", seenSet{})
	start := time.Now()
	if _, _, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", time.Second, false, nil); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 900*time.Millisecond {
		t.Fatalf("returned after %v: the own messages woke the wait", d)
	}
	if s, _, _ := loadSeen(nil, waitSpace, "obj", "s1"); len(s) != waitPage+10 {
		t.Fatalf("%d messages marked seen, want %d", len(s), waitPage+10)
	}
	// an index read and two pages of bodies
	if n := cs.reads.Load(); n != 3 {
		t.Fatalf("read the chat %d times, want 3", n)
	}
}

// A short id the server was away for at the start is resolved once it is
// back, and the wait goes on with the full id.
func TestWaitResolvesShortIdAfterRestart(t *testing.T) {
	const full = "bafyreiab3xqdzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"
	back := time.Now().Add(1500 * time.Millisecond)
	var chatObject atomic.Value
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if time.Now().Before(back) {
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":{"code":"server.unavailable","message":"x"}}`))
			return
		}
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/objects/query/subscribe"):
			serveStream(w, r, "["+strings.Replace(closedRow("done"), `"obj"`, `"`+full+`"`, 1)+"]", nil)
		case strings.HasSuffix(p, "/query/subscribe"):
			var q Query
			_ = json.NewDecoder(r.Body).Decode(&q)
			chatObject.Store(q.ObjectId)
			serveStream(w, r, "[]", nil)
		case strings.HasSuffix(p, "/query"):
			_, _ = w.Write([]byte(`{"records":[]}`))
		case strings.HasSuffix(p, "/objects/ab3xqd"):
			_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{"id": full}})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	inSession(t, "s1")
	markSeen(full, "s1", seenSet{})
	old := retryBase
	retryBase = 200 * time.Millisecond
	defer func() { retryBase = old }()
	var engaged []string
	_, closed, err := collabWait(c, &State{}, waitSpace, "ab3xqd", 10*time.Second, false, func(id string) { engaged = append(engaged, id) })
	if err != nil || closed != "done" {
		t.Fatalf("wait = %q, %v; want the close seen through the full id", closed, err)
	}
	if len(engaged) != 1 || engaged[0] != full {
		t.Fatalf("ready got %q; want the full id once", engaged)
	}
	if got, _ := chatObject.Load().(string); got != full {
		t.Fatalf("chat stream opened on %q, want the full id", got)
	}
}

// The chat stream holds the whole chat, opened once: a read that hands
// a message over does not reopen it.
func TestWaitChatStreamHoldsWholeChat(t *testing.T) {
	var filters []string
	var mu sync.Mutex
	own := chatMsg("m1", "v1", "my own")
	var posted atomic.Bool
	kickCh := make(chan string)
	cs := &collabServer{
		msgs: func() []map[string]any {
			if posted.Load() {
				return []map[string]any{own}
			}
			return nil
		},
		status:   func() string { return "in_progress" },
		chatKick: kickCh,
	}
	inner := cs.client(t)
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/query/subscribe") && !strings.Contains(r.URL.Path, "/objects/") {
			var q Query
			b, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(b, &q)
			mu.Lock()
			filters = append(filters, fmtFilter(q.Filter))
			mu.Unlock()
			r.Body = io.NopCloser(strings.NewReader(string(b)))
		}
		proxy(w, r, inner)
	})
	recordPosted("obj", "s1", "m1")
	inSession(t, "s1")
	markSeen("obj", "s1", seenSet{})
	go func() {
		time.Sleep(300 * time.Millisecond)
		posted.Store(true)
		select {
		case kickCh <- chatChange:
		case <-time.After(10 * time.Second):
		}
	}()
	if _, _, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", 1500*time.Millisecond, false, nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(filters) != 1 || filters[0] != "" {
		t.Fatalf("chat stream filters = %q; want one stream on the whole chat", filters)
	}
	if s, _, _ := loadSeen(nil, waitSpace, "obj", "s1"); len(s) != 1 {
		t.Fatalf("seen = %v, want the own message marked", s)
	}
}

// A collab gone while waited on ends the wait, whichever frame wakes the
// read first. The read answers 404 either way; the row's 410 means
// deleted, its 404 a wrong --space.
func TestWaitGoneOnRead(t *testing.T) {
	for _, tc := range []struct{ status, code, want string }{
		{"410", "object.deleted", "was deleted"},
		{"404", "object.not_found", "is not in"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			var gone atomic.Bool
			cs := &collabServer{status: func() string { return "in_progress" }, chatKick: make(chan string)}
			inner := cs.client(t)
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case gone.Load() && strings.HasSuffix(r.URL.Path, "/query"):
					w.WriteHeader(404)
					_, _ = w.Write([]byte(`{"error":{"code":"object.not_found","message":"unknown or deleted"}}`))
					return
				case gone.Load() && strings.HasSuffix(r.URL.Path, "/objects/obj"):
					code, _ := strconv.Atoi(tc.status)
					w.WriteHeader(code)
					_, _ = w.Write([]byte(`{"error":{"code":"` + tc.code + `","message":"no"}}`))
					return
				}
				proxy(w, r, inner)
			})
			cs.msgs = func() []map[string]any { return nil }
			inSession(t, "s1")
			markSeen("obj", "s1", seenSet{})
			go func() {
				time.Sleep(300 * time.Millisecond)
				gone.Store(true)
				select {
				case cs.chatKick <- chatChange:
				case <-time.After(10 * time.Second):
				}
			}()
			_, _, err := collabWait(c, &State{Identity: "me"}, waitSpace, "obj", time.Minute, false, nil)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want %q, got %v", tc.want, err)
			}
		})
	}
}

// Streams that open while every read fails are still an outage: the wait
// reports the server down, not a timeout.
func TestWaitReadOutageWithLiveStreams(t *testing.T) {
	old := maxOutage
	maxOutage = 2 * time.Second
	defer func() { maxOutage = old }()
	oldBase := retryBase
	retryBase = 100 * time.Millisecond
	defer func() { retryBase = oldBase }()
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/subscribe"):
			serveStream(w, r, "[]", nil)
		case strings.HasSuffix(p, "/query"):
			w.WriteHeader(503)
			_, _ = w.Write([]byte(`{"error":{"code":"server.unavailable","message":"x"}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	inSession(t, "s1")
	markSeen("obj", "s1", seenSet{})
	_, _, err := collabWait(c, &State{}, waitSpace, "obj", time.Minute, false, nil)
	var down *serverDownError
	if !errors.As(err, &down) {
		t.Fatalf("want serverDownError, got %v", err)
	}
}

// A short id ambiguous in one collab space is still found in another.
func TestResolveCollabAmbiguousMovesOn(t *testing.T) {
	const full = "bafyreiab3xqdzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/spaces/a/") {
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"error":{"code":"object.ambiguous_id","message":"two"}}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{"id": full}})
	})
	st := &State{Spaces: map[string]*Space{
		"a": {Id: "a", Name: "A", Kind: kindCollab, SetupVersion: setupVersion},
		"b": {Id: "b", Name: "B", Kind: kindCollab, SetupVersion: setupVersion},
	}}
	sp, id, err := resolveCollab(c, st, "ab3xqd", "", false)
	if err != nil || sp.Id != "b" || id != full {
		t.Fatalf("= %v, %q, %v; want the collab in B", sp, id, err)
	}
	delete(st.Spaces, "b")
	if _, _, err := resolveCollab(c, st, "ab3xqd", "", false); !isCode(err, "object.ambiguous_id") {
		t.Fatalf("only A: %v; want the ambiguity", err)
	}
}

// A server that is away is no reason to call a collab missing.
func TestResolveCollabServerAway(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(503)
		_, _ = w.Write([]byte(`{"error":{"code":"server.unavailable","message":"x"}}`))
	})
	st := &State{Spaces: map[string]*Space{"sp": {Id: "sp", Name: "Team", Kind: kindCollab, SetupVersion: setupVersion}}}
	if _, _, err := resolveCollab(c, st, "ab3xqd", "", false); !transient(err) {
		t.Fatalf("search = %v; want the server's own error", err)
	}
	if _, _, err := resolveCollab(c, st, "ab3xqd", "Team", false); !transient(err) {
		t.Fatalf("--space = %v; want the server's own error", err)
	}
	// Lazy (a wait), a short id in a known space stays as given.
	if _, id, err := resolveCollab(c, st, "any://o/sp/ab3xqd", "", true); err != nil || id != "ab3xqd" {
		t.Fatalf("lazy = %q, %v; want the short id kept", id, err)
	}
}

// proxy hands a request to the fake behind c.
func proxy(w http.ResponseWriter, r *http.Request, c *Client) {
	req, _ := http.NewRequestWithContext(r.Context(), r.Method, c.base+r.URL.Path, r.Body)
	req.Header = r.Header.Clone()
	resp, err := c.hc.Do(req)
	if err != nil {
		w.WriteHeader(502)
		return
	}
	defer resp.Body.Close()
	for k, v := range resp.Header {
		w.Header()[k] = v
	}
	w.WriteHeader(resp.StatusCode)
	buf := make([]byte, 32<<10)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			_, _ = w.Write(buf[:n])
			w.(http.Flusher).Flush()
		}
		if err != nil {
			return
		}
	}
}

// fmtFilter renders a chat filter for comparison ("" for none).
func fmtFilter(f map[string]any) string {
	if f == nil {
		return ""
	}
	b, _ := json.Marshal(f)
	return string(b)
}

// A reply that is no event stream is an error of its own, not an outage.
func TestSubscribeNotAStream(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	if _, err := c.Subscribe("/v1/spaces/sp/query/subscribe", Query{}, time.Second); err == nil || transient(err) {
		t.Fatalf("open = %v; want a permanent error", err)
	}
}

// An error reply whose body stalls is bounded by the open timeout.
func TestSubscribeStalledErrorBody(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(503)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	start := time.Now()
	if _, err := c.Subscribe("/v1/spaces/sp/query/subscribe", Query{}, 300*time.Millisecond); !transient(err) {
		t.Fatalf("open = %v; want a transient error", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("open took %v", d)
	}
}

// A subscribe refused with a 5xx is reopened; a 4xx is the request's fault.
func TestSubscribeOpenStatus(t *testing.T) {
	for status, want := range map[int]bool{500: true, 503: true, 400: false, 404: false} {
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":"x","message":"y"}}`))
		})
		if _, err := c.Subscribe("/v1/spaces/sp/query/subscribe", Query{}, time.Second); transient(err) != want {
			t.Errorf("%d: %v, transient %v; want %v", status, err, transient(err), want)
		}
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

// A chat stream that commits, then fails its open on a deleted collab,
// ends the wait as deleted, the same as a refused open.
func TestWaitDeletedOnLateOpenFailure(t *testing.T) {
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case strings.HasSuffix(p, "/objects/query/subscribe"):
			serveStream(w, r, "[]", nil)
		case strings.HasSuffix(p, "/query/subscribe"):
			sse(w, "event: ready\ndata: {}\n\n", "event: closed\ndata: {\"reason\":\"open_failed\",\"status\":404,\"code\":\"object.not_found\"}\n\n")
		case strings.HasSuffix(p, "/objects/obj"):
			w.WriteHeader(410)
			_, _ = w.Write([]byte(`{"error":{"code":"object.deleted","message":"no"}}`))
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	inSession(t, "s1")
	markSeen("obj", "s1", seenSet{})
	_, _, err := collabWait(c, &State{}, waitSpace, "obj", 10*time.Second, false, nil)
	if err == nil || !strings.Contains(err.Error(), "was deleted") {
		t.Fatalf("want a deleted-collab error, got %v", err)
	}
}
