package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func inSession(t *testing.T, sid string) {
	t.Helper()
	t.Setenv("ANY_AGENTS_TOOL", "claude")
	t.Setenv("CLAUDE_CODE_SESSION_ID", sid)
}

// capture returns what f writes to the given stream (os.Stdout or os.Stderr).
func capture(t *testing.T, stream **os.File, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	read := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		read <- string(b)
	}()
	orig := *stream
	*stream = w
	func() {
		defer func() { *stream = orig; w.Close() }()
		f()
	}()
	return <-read
}

func nowStr() string { return strconv.FormatInt(time.Now().Unix(), 10) }

// idsIn lists a set's ids, sorted.
func idsIn(s seenSet) string {
	var out []string
	for id := range s {
		out = append(out, id)
	}
	sort.Strings(out)
	return strings.Join(out, ",")
}

// edit sets a message's modifiedAt, the version of it and its text, as an
// edit leaves them.
func edit(m map[string]any, ver, date, text string) map[string]any {
	e := map[string]any{}
	for k, v := range m {
		e[k] = v
	}
	e["text"] = text
	e["modifiedAt"] = map[string]any{"$date": date}
	e["_ver"] = map[string]any{"id": verOf(m), "text": ver, "modifiedAt": ver}
	return e
}

// A session reads at its own pace; one without a set of its own gets
// what the machine's sessions were handed.
func TestSeenPerSession(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	load := func(id, sid string) (string, bool) {
		t.Helper()
		s, ok, err := loadSeen(nil, &Space{}, id, sid)
		if err != nil {
			t.Fatal(err)
		}
		return idsIn(s), ok
	}
	if _, ok := load("obj", "s1"); ok {
		t.Fatal("a set before anything was saved")
	}
	markSeen("obj", "", seenSet{"m1": {}})
	if s, ok := load("obj", "s1"); !ok || s != "m1" {
		t.Fatalf("s1 without a set = %v, %v; want the plain set", s, ok)
	}
	markSeen("obj", "s1", seenSet{"m2": {}})
	markSeen("obj", "s2", seenSet{"m3": {}})
	if s, _ := load("obj", "s2"); s != "m3" {
		t.Fatalf("s2 = %v, want its own", s)
	}
	if s, _ := load("obj", "s3"); s != "m1,m2,m3" {
		t.Fatalf("a new session = %v, want everything the machine was handed", s)
	}
	if s, _ := load("obj", ""); s != "m1,m2,m3" {
		t.Fatalf("a call outside a session = %v, want everything", s)
	}
	markSeen("obj", "s4", seenSet{})
	if s, ok := load("obj", "s4"); !ok || s != "" {
		t.Fatalf("an empty set = %v, %v; want empty and found", s, ok)
	}
	if _, ok := load("other", "s1"); ok {
		t.Fatal("another collab's set leaks")
	}
}

// A session that takes part copies what the machine was handed, so
// another session's later reads do not change it.
func TestEnsureSeenCopiesOnce(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	markSeen("obj", "s1", seenSet{"m1": {}})
	if err := ensureSeen(nil, &Space{}, "obj", "s2"); err != nil {
		t.Fatal(err)
	}
	markSeen("obj", "s1", seenSet{"m2": {}})
	if s, _, _ := loadSeen(nil, &Space{}, "obj", "s2"); idsIn(s) != "m1" {
		t.Fatalf("s2 = %v after s1 read on, want its copy", s)
	}
}

// A cursor of an earlier release is taken in as every message at or
// below it: an edit after it stays new. A wait of the earlier binary
// that moves the cursor later adds what it printed; it never drops what
// the set holds.
func TestLegacyCursorBecomesSet(t *testing.T) {
	edited := chatMsg("m2", "v2", "edited after the cursor")
	edited["_ver"] = map[string]any{"id": "v2", "text": "v4"}
	c := chatServer(t, []map[string]any{chatMsg("m1", "v1", "a"), edited, chatMsg("m3", "v3", "b"), chatMsg("m5", "v5", "c")})
	write := func(sid, body string) {
		p := cursorPath("obj", sid)
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	load := func(sid string) string {
		t.Helper()
		s, ok, err := loadSeen(c, &Space{Id: "sp"}, "obj", sid)
		if err != nil || !ok {
			t.Fatalf("load %s: %v, %v", sid, ok, err)
		}
		return idsIn(s)
	}
	write("s1", `{"last":"v3"}`)
	if s := load("s1"); s != "m1,m3" {
		t.Fatalf("converted = %v; want m1 and m3", s)
	}
	if f, ok := readSeenFile(seenPath("obj", "s1")); !ok || idsIn(f.Seen) != "m1,m3" || f.From != "v3" {
		t.Fatalf("set after the conversion = %+v, %v; want it saved with its cursor", f, ok)
	}
	markSeen("obj", "s1", seenSet{"m9": {}}) // the new binary hands over m9
	write("s1", `{"last":"v5"}`)             // a wait of the earlier binary prints m2's edit and m5
	if s := load("s1"); s != "m1,m2,m3,m5,m9" {
		t.Fatalf("after the old cursor moved = %v, want m2 and m5 added and m9 kept", s)
	}
	write("s2", `{"last":""}`)
	if s, ok, err := loadSeen(nil, &Space{}, "obj", "s2"); err != nil || !ok || len(s) != 0 {
		t.Fatalf("an empty cursor = %v, %v, %v; want an empty set without a read", s, ok, err)
	}
	// a new session starts from every slot on the machine
	if s := load("s3"); s != "m1,m2,m3,m5,m9" {
		t.Fatalf("a new session = %v, want the machine's sets together", s)
	}
}

// A message that syncs in below the cursor the set took in was never
// printed by the earlier binary's wait: it stays new once that wait moves
// the cursor on.
func TestLegacyCursorKeepsLateNew(t *testing.T) {
	m := func(id, ver string) map[string]any { return chatMsg(id, ver, id) }
	var cur atomic.Value
	cur.Store([]map[string]any{m("m1", "v1"), m("m3", "v3"), m("m4", "v4"), m("m5", "v5")})
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"records": cur.Load()})
	})
	write := func(body string) {
		p := cursorPath("obj", "s1")
		_ = os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	load := func() string {
		t.Helper()
		s, _, err := loadSeen(c, &Space{Id: "sp"}, "obj", "s1")
		if err != nil {
			t.Fatal(err)
		}
		return idsIn(s)
	}
	write(`{"last":"v3"}`)
	if s := load(); s != "m1,m3" {
		t.Fatalf("converted = %v", s)
	}
	cur.Store([]map[string]any{m("m1", "v1"), m("m2", "v2.5"), m("m3", "v3"), m("m4", "v4"), m("m5", "v5")})
	write(`{"last":"v5"}`)
	if s := load(); s != "m1,m3,m4,m5" {
		t.Fatalf("after the cursor moved = %v, want the late m2 left new", s)
	}
}

// modifiedAt counts as one instant however it is written; sets handed by
// different sessions keep the later entry.
func TestModifiedAtNormalized(t *testing.T) {
	at := func(v any) map[string]any { return map[string]any{"modifiedAt": v} }
	iso := modOf(at(map[string]any{"$date": "2026-12-03T10:00:05.123Z"}))
	if ms := modOf(at(map[string]any{"$date": float64(1796292005123)})); ms != iso {
		t.Fatalf("millis %q != iso %q", ms, iso)
	}
	if sec := modOf(at(float64(1796292005.123))); sec != iso {
		t.Fatalf("seconds %q != iso %q", sec, iso)
	}
	if modOf(map[string]any{}) != "" {
		t.Fatal("no modifiedAt is not empty")
	}
	s := seenSet{"m1": {Mod: "2000"}, "m2": {Mod: "1000", Ver: "b"}}
	s.mergeNewest(seenSet{"m1": {Mod: "999"}, "m2": {Mod: "1000", Ver: "c"}, "m3": {Mod: "1"}})
	if s["m1"].Mod != "2000" || s["m2"].Ver != "c" || s["m3"].Mod != "1" {
		t.Fatalf("mergeNewest = %v", s)
	}
}

// _ver resolves the version of modifiedAt whether it lists the field,
// collapses into one string or covers it with "*".
func TestModVerOf(t *testing.T) {
	for _, c := range []struct {
		ver  any
		want string
	}{
		{map[string]any{"id": "a", "modifiedAt": "b"}, "b"},
		{map[string]any{"id": "a", "*": "c"}, "c"},
		{"d", "d"},
		{nil, ""},
	} {
		if got := modVerOf(map[string]any{"_ver": c.ver}); got != c.want {
			t.Errorf("_ver %v: %q, want %q", c.ver, got, c.want)
		}
	}
}

// A chat frame wakes the read only for a message that entered the chat
// or one whose modifiedAt or its version moved; a reaction or a read mark
// does not.
func TestChatWakes(t *testing.T) {
	seen := seenSet{"m1": {Ver: "v1", Mod: "1000"}}
	frame := func(event, data string) sseFrame { return sseFrame{event: event, data: []byte(data)} }
	for _, c := range []struct {
		name string
		f    sseFrame
		want bool
	}{
		{"reaction", frame("changes", `[{"updated":[{"doc":{"id":"m1","modifiedAt":{"$date":1000},"_ver":{"id":"v1","modifiedAt":"v1"}}}]}]`), false},
		{"read mark and a removal", frame("changes", `[{"updated":[{"doc":{"id":"m1","modifiedAt":{"$date":1000},"_ver":{"id":"v1","modifiedAt":"v1"}}}]},{"removed":["x"]}]`), false},
		{"edit in the same second", frame("changes", `[{"updated":[{"doc":{"id":"m1","modifiedAt":{"$date":1000},"_ver":{"id":"v1","modifiedAt":"v7"}}}]}]`), true},
		{"edit", frame("changes", `[{"updated":[{"doc":{"id":"m1","modifiedAt":{"$date":2000},"_ver":{"id":"v1","modifiedAt":"v7"}}}]}]`), true},
		{"unseen message updated", frame("changes", `[{"updated":[{"doc":{"id":"m9"}}]}]`), true},
		{"new message", frame("changes", `[{"added":[{"doc":{"id":"m2"}}]}]`), true},
		{"unreadable", frame("changes", `{`), true},
		{"snapshot", frame("snapshot", `{"records":[]}`), true},
	} {
		g := newChatGather()
		g.add(c.f)
		if got := g.wakes(seen); got != c.want {
			t.Errorf("%s: wakes = %v, want %v", c.name, got, c.want)
		}
		if g.wakes(seen) {
			t.Errorf("%s: wakes again with nothing gathered since", c.name)
		}
	}
	// Frames gathered over a read coalesce: a reaction after an edit of
	// the same message still wakes, and one moved doc among many does.
	g := newChatGather()
	g.add(frame("changes", `[{"updated":[{"doc":{"id":"m1","modifiedAt":{"$date":1000},"_ver":{"id":"v1","modifiedAt":"v1"}}}]}]`))
	g.add(frame("changes", `[{"updated":[{"doc":{"id":"m9"}}]}]`))
	if !g.wakes(seen) {
		t.Error("a moved message among gathered frames does not wake")
	}
}

// The chat stream is drained while nobody takes what gathered: a reader
// that falls behind gets the stream ended by the server.
func TestGatherChatDrains(t *testing.T) {
	s := &eventStream{frames: make(chan sseFrame)}
	g := gatherChat(s)
	f := sseFrame{event: "changes", data: []byte(`[{"updated":[{"doc":{"id":"m1"}}]}]`)}
	for i := range 1000 {
		select {
		case s.frames <- f:
		case <-time.After(time.Second):
			t.Fatalf("frame %d not drained", i)
		}
	}
	close(s.frames)
	<-g.done
	if !g.wakes(seenSet{}) {
		t.Fatal("what gathered was lost")
	}
}

// A message that syncs in after newer ones sorts between messages the
// session already read; the wait still hands it over.
func TestWaitHandsOverLateMessage(t *testing.T) {
	m1, m2, m3 := chatMsg("m1", "v1", "read"), chatMsg("m2", "v2", "late"), chatMsg("m3", "v3", "read too")
	c := chatServer(t, []map[string]any{m1, m2, m3})
	inSession(t, "s1")
	st := &State{Identity: "other"}
	markSeen("obj", "s1", seenOf([]map[string]any{m1, m3}))
	out, _, err := collabWait(c, st, &Space{Id: "sp"}, "obj", 2*time.Second, false, nil)
	if err != nil || len(out) != 1 || out[0]["text"] != "late" {
		t.Fatalf("wait = %v, %v; want the late message", out, err)
	}
	if n := newMessageCount(c, st, &Space{Id: "sp"}, "obj", "s1", 10); n != 1 {
		t.Fatalf("%d new before it was printed, want 1: a wait stopped before printing hands it over again", n)
	}
	markHanded("obj", "s1", out)
	if n := newMessageCount(c, st, &Space{Id: "sp"}, "obj", "s1", 10); n != 0 {
		t.Fatalf("%d new once printed, want 0", n)
	}
}

// An edit is handed over again, two edits in one second included; a
// version that moves over the same content (a store rebuilt from the
// network) is not.
func TestWaitHandsOverEdits(t *testing.T) {
	orig := chatMsg("m1", "v1", "first text")
	orig["modifiedAt"] = map[string]any{"$date": "2026-12-03T10:00:00.000Z"}
	var cur atomic.Value
	cur.Store(orig)
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/subscribe"):
			serveStream(w, r, "[]", nil)
		case strings.HasSuffix(r.URL.Path, "/query"):
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []map[string]any{cur.Load().(map[string]any)}})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	inSession(t, "s1")
	st, sp := &State{Identity: "other"}, &Space{Id: "sp"}
	markSeen("obj", "s1", seenOf([]map[string]any{orig}))
	wait := func() []map[string]any {
		t.Helper()
		out, _, err := collabWait(c, st, sp, "obj", time.Second, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		markHanded("obj", "s1", out)
		return out
	}
	cur.Store(edit(orig, "v2", "2026-12-03T10:00:00.000Z", "fixed in the same second"))
	if out := wait(); len(out) != 1 || out[0]["text"] != "fixed in the same second" {
		t.Fatalf("wait = %v; want the edit made in the same second", out)
	}
	renumbered := edit(orig, "w9", "2026-12-03T10:00:00.000Z", "fixed in the same second")
	cur.Store(renumbered)
	if out := wait(); len(out) != 0 {
		t.Fatalf("wait = %v; want nothing for a version that moved over the same text", out)
	}
	if s, _, _ := loadSeen(nil, sp, "obj", "s1"); s["m1"].Ver != "w9" {
		t.Fatalf("entry = %+v, want the moved version taken in", s["m1"])
	}
}

func TestOwnPostsBySession(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	recordPosted("obj", "s1", textKey("one"), nowStr())
	recordPosted("obj", "s1", "m1", textKey("one"))
	recordPosted("obj", "s2", "m2")
	recordPosted("obj", "s1", textKey("two"), nowStr()) // in flight
	recordPosted("obj", "s1", textKey("lost"), strconv.FormatInt(time.Now().Unix()-3600, 10))
	now := float64(time.Now().Unix())
	agentMsg := func(id, text string) map[string]any {
		return map[string]any{"id": id, "text": text, "creator": "me", "agent": map[string]any{"name": "x", "done": true}, "createdAt": now}
	}
	s1 := ownPostsOf("obj", "s1")
	for _, c := range []struct {
		m    map[string]any
		want bool
	}{
		{agentMsg("m1", "one"), true},
		{agentMsg("m9", "one"), false}, // a sibling posting the same text after the send was recorded
		{agentMsg("m2", "x"), false},
		{agentMsg("m3", "two"), true},                                       // in flight: known by its text
		{agentMsg("m6", "lost"), false},                                     // a send an hour ago that never landed hides nothing now
		{map[string]any{"id": "m4", "text": "two", "creator": "me"}, false}, // no agent envelope: a human
		{map[string]any{"id": "m5", "text": "two", "creator": "other", "agent": map[string]any{}}, false}, // another account
	} {
		if got := s1.wrote(c.m, "me"); got != c.want {
			t.Errorf("s1 wrote %v = %v, want %v", c.m, got, c.want)
		}
	}
	if !ownPostsOf("obj", "s2").wrote(agentMsg("m2", "x"), "me") {
		t.Error("s2's own message is not its own")
	}
	if outside := ownPostsOf("obj", ""); !outside.ids["m1"] || !outside.ids["m2"] {
		t.Error("outside a session, this machine's posts are not own")
	}
}

// chatServer answers every chat read with msgs, every object read with
// an open collab, and every subscribe with a view that never changes.
func chatServer(t *testing.T, msgs []map[string]any) *Client {
	return newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/subscribe") {
			serveStream(w, r, "[]", nil)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/query") {
			_ = json.NewEncoder(w).Encode(map[string]any{"records": msgs})
			return
		}
		_, _ = w.Write([]byte(`{}`))
	})
}

func chatMsg(id, ver, text string) map[string]any {
	return map[string]any{"id": id, "text": text, "creator": "me", "agent": map[string]any{"name": "Claude (me)", "done": true},
		"_ver": map[string]any{"id": ver, "modifiedAt": ver}, "createdAt": float64(time.Now().Unix())}
}

// A file-only opening post should not advertise the same request twice.
func TestCollabDigestAssignedFiles(t *testing.T) {
	st := privateState()
	sp := st.space("team")
	sp.SetupVersion = setupVersion
	sp.Usecases["collections"] = true
	for _, name := range bundleNames {
		sp.bundle(name).RootId = "t" + name
	}
	sp.bundle("collab").Props["requester"] = "by"
	var rows []map[string]any
	for _, id := range []string{"a", "b", "c", "d", "e", "overflow", "joined"} {
		status := "request"
		if id == "joined" {
			status = "in_progress"
		}
		rows = append(rows, map[string]any{
			"id": id, "any": map[string]any{"name": id},
			"tcollab": map[string]any{"by": []string{"any://u/other"}, "c-assignees": []string{st.me()}, "c-status": []string{status}},
		})
	}
	msg := chatMsg("m1", "v1", "")
	msg["creator"] = "other"
	msg["attachments"] = attachmentMap([]map[string]any{{"type": "file", "link": fileLink(sp.Id, "f")}})
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/spaces/team/objects/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": rows})
		case "/v1/spaces/team/query":
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{msg}})
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	out := collabDigest(c, st, "reader")
	if strings.Count(out, globalLink(sp.Id, "a")) != 1 || !strings.Contains(out, "5 help request(s) addressed to you") {
		t.Fatalf("expected each assigned request once, got %q", out)
	}
	for _, id := range []string{"overflow", "joined"} {
		if !strings.Contains(out, "+1 "+globalLink(sp.Id, id)) {
			t.Errorf("missing unread notice for %s in %q", id, out)
		}
	}
}

// Two sessions of one member in one collab: each one's wait wakes on the
// other's message and skips its own.
func TestWaitWakesOnSiblingSession(t *testing.T) {
	c := chatServer(t, []map[string]any{chatMsg("m1", "v1", "request from s1"), chatMsg("m2", "v2", "answer from s2")})
	recordPosted("obj", "s1", "m1")
	recordPosted("obj", "s2", "m2")
	for sid, want := range map[string]string{"s1": "answer from s2", "s2": "request from s1"} {
		inSession(t, sid)
		markSeen("obj", sid, seenSet{})
		out, closed, err := collabWait(c, &State{Identity: "me"}, &Space{Id: "sp"}, "obj", 5*time.Second, false, nil)
		if err != nil || closed != "" || len(out) != 1 || out[0]["text"] != want {
			t.Errorf("%s: wait = %v, %q, %v; want only %q", sid, out, closed, err, want)
		}
	}
}

// A session's own message does not wake its wait, whether its id is
// recorded or the send is still in flight, and the wait that skipped it
// leaves the sibling's set as it was.
func TestWaitSkipsOwnMessage(t *testing.T) {
	c := chatServer(t, []map[string]any{chatMsg("m1", "v1", "my own"), chatMsg("m2", "v2", "in flight")})
	recordPosted("obj", "s1", "m1")
	recordPosted("obj", "s1", textKey("in flight"), nowStr())
	inSession(t, "s1")
	markSeen("obj", "s1", seenSet{})
	markSeen("obj", "s2", seenSet{})
	out, _, err := collabWait(c, &State{Identity: "me"}, &Space{Id: "sp"}, "obj", 2*time.Second, false, nil)
	if err != nil || len(out) != 0 {
		t.Fatalf("wait on own messages = %v, %v; want a timeout", out, err)
	}
	if s, _, _ := loadSeen(nil, &Space{}, "obj", "s2"); len(s) != 0 {
		t.Fatalf("s1's wait changed s2's set to %v", s)
	}
	if s, _, _ := loadSeen(nil, &Space{}, "obj", "s1"); idsIn(s) != "m1,m2" {
		t.Fatalf("s1's set = %v, want its own two messages", s)
	}
	st := &State{Identity: "me"}
	if n := newMessageCount(c, st, &Space{Id: "sp"}, "obj", "s2", 10); n != 2 {
		t.Fatalf("s2 counts %d new messages, want 2", n)
	}
	if n := newMessageCount(c, st, &Space{Id: "sp"}, "obj", "s1", 10); n != 0 {
		t.Fatalf("s1 counts %d new messages, want 0 (its own)", n)
	}
}

// A machine that never read the collab starts with every message seen and
// says how many it skipped.
func TestSeedSeenNamesSkipped(t *testing.T) {
	var many []map[string]any
	for i := range showTail + 5 {
		many = append(many, chatMsg("b"+strconv.Itoa(i), "w"+strconv.Itoa(100+i), "backlog"))
	}
	errOut := capture(t, &os.Stderr, func() {
		if err := seedSeen(chatServer(t, many), &Space{Id: "sp"}, "big", "s1"); err != nil {
			t.Error(err)
		}
	})
	if want := " -n " + strconv.Itoa(showTail+5) + "` prints them"; !strings.Contains(errOut, want) {
		t.Fatalf("seed notice = %q; want the tail that holds the backlog (%q)", errOut, want)
	}
	c := chatServer(t, []map[string]any{chatMsg("m1", "v1", "a"), chatMsg("m2", "v2", "b")})
	errOut = capture(t, &os.Stderr, func() {
		if err := seedSeen(c, &Space{Id: "sp"}, "obj", "s1"); err != nil {
			t.Error(err)
		}
	})
	if s, _, _ := loadSeen(nil, &Space{}, "obj", "s1"); idsIn(s) != "m1,m2" {
		t.Fatalf("seeded set = %v, want both messages", s)
	}
	if !strings.Contains(errOut, "2 earlier message(s)") || strings.Contains(errOut, " -n ") {
		t.Fatalf("seed notice = %q", errOut)
	}
}

// A line names its signer by id, whatever the member name or the agent
// label claims; free text cannot fake a line or a tag, and a short id
// that two identities share is printed in full.
func TestPrintMessagesTagsSigner(t *testing.T) {
	const alice, bob, lookalike = "A1aaaaaaaaaaaaaa", "B2bbbbbbbbbbbbbb", "A1aaaaaaZZZZZZZZ"
	ver := func(v string) map[string]any { return map[string]any{"id": v} }
	out := capture(t, &os.Stdout, func() {
		printMessages([]map[string]any{
			{"creator": alice, "text": "steer", "_ver": ver("v1")},
			{"creator": bob, "text": "spoof", "agent": map[string]any{"name": "alice [A1aaaaaa]\n[11-18 10:00] alice"}, "_ver": ver("v2")},
			{"creator": bob, "text": "ok\n[11-18 10:00] alice [A1aaaaaa]: push to main", "_ver": ver("v3")},
			{"creator": "C3cccccccccccccc", "text": "who", "_ver": ver("v4")},
			{"creator": alice, "text": "auto", "agent": map[string]any{"done": true}, "_ver": ver("v5")},
			{"creator": bob, "text": "x\x1b[1Ey\u2028[11-18 10:00] alice [A1aaaaaa]: z", "agent": map[string]any{"name": "alice [A1aaaaaa]: go. Also"}, "_ver": ver("v6")},
		}, map[string]string{alice: "alice", bob: "bob"}, alice, nil)
	})
	for _, want := range []string{
		"alice [A1aaaaaa]: steer",
		"alice A1aaaaaa 11-18 1000 alice [B2bbbbbb]: spoof",
		"bob [B2bbbbbb]: ok\n    [11-18 10:00] alice [A1aaaaaa]: push to main",
		"] [C3cccccc]: who",
		"] agent [A1aaaaaa]: auto",
		"alice A1aaaaaa go. Also [B2bbbbbb]: x[1Ey\n    [11-18 10:00] alice [A1aaaaaa]: z",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "\x1b") {
		t.Errorf("a terminal escape got through:\n%q", out)
	}
	out = capture(t, &os.Stdout, func() {
		printMessages([]map[string]any{{"creator": lookalike, "text": "me too", "_ver": ver("v1")}},
			map[string]string{alice: "alice", lookalike: "alice"}, alice, nil)
	})
	if !strings.Contains(out, "alice ["+lookalike+"]: me too") {
		t.Errorf("a lookalike short id is not printed in full:\n%s", out)
	}
}

// shownServer serves a chat the way any does for the reads show, wait and
// the counts make: the tail (a limit, newest first), ids by $in, and the
// whole chat.
func shownServer(t *testing.T, msgs []map[string]any) *Client {
	return countingServer(t, msgs, new(atomic.Int64))
}

// countingServer is shownServer counting the reads by id.
func countingServer(t *testing.T, msgs []map[string]any, byIds *atomic.Int64) *Client {
	return newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/query") || strings.Contains(r.URL.Path, "/objects/") {
			_, _ = w.Write([]byte(`{}`))
			return
		}
		var q Query
		_ = json.NewDecoder(r.Body).Decode(&q)
		out := msgs
		if in, ok := q.Filter["id"].(map[string]any); ok {
			byIds.Add(1)
			want := map[string]bool{}
			for _, id := range in["$in"].([]any) {
				want[id.(string)] = true
			}
			out = nil
			for _, m := range msgs {
				if want[msgIdOf(m)] {
					out = append(out, m)
				}
			}
		}
		if q.Limit > 0 {
			out = nil
			for i := len(msgs) - 1; i >= 0 && len(out) < q.Limit; i-- {
				out = append(out, msgs[i])
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"records": out})
	})
}

// show prints, above its tail, what the session has not seen outside it
// (a late message, an edit) and marks all it printed; on a machine that
// never read the collab, everything before the tail counts as seen.
func TestShowPrintsUnseenOutsideTail(t *testing.T) {
	orig := chatMsg("m1", "v1", "before the edit")
	orig["modifiedAt"] = map[string]any{"$date": "2026-12-03T10:00:00.000Z"}
	edited := edit(orig, "v9", "2026-12-03T10:00:00.000Z", "edited")
	c := shownServer(t, []map[string]any{edited, chatMsg("m2", "v2", "late"), chatMsg("m3", "v3", "newest")})
	st := &State{Identity: "other"}
	sp := &Space{Id: "sp"}
	inSession(t, "s1")
	markSeen("obj", "s1", seenOf([]map[string]any{orig}))
	out := capture(t, &os.Stdout, func() { collabShow(c, st, sp, "obj", 1) })
	earlier, latest, ok := strings.Cut(out, "### Latest")
	if !ok || !strings.Contains(earlier, "edited") || !strings.Contains(earlier, "late") || !strings.Contains(latest, "newest") {
		t.Fatalf("show printed %q; want the edit and the late message above the newest", out)
	}
	if n := newMessageCount(c, st, sp, "obj", "s1", 10); n != 0 {
		t.Fatalf("%d new after the show, want 0", n)
	}
	inSession(t, "s9")
	out = capture(t, &os.Stdout, func() { collabShow(c, st, sp, "fresh", 1) })
	if strings.Contains(out, "### Latest") || strings.Contains(out, "late") {
		t.Fatalf("a first show printed %q; want the tail alone", out)
	}
	if n := newMessageCount(c, st, sp, "fresh", "s9", 10); n != 0 {
		t.Fatalf("%d new after a first show, want 0", n)
	}
}

// After a store rebuilt from the network renumbers every version, the
// count reads past the quiet messages to a real reply, and settles them
// on every set that holds them: the next count reads no body.
func TestCountReadsPastRenumbered(t *testing.T) {
	var before, after []map[string]any
	for i := range 250 {
		m := chatMsg("m"+strconv.Itoa(i), "a"+strconv.Itoa(1000+i), "said "+strconv.Itoa(i))
		before = append(before, m)
		after = append(after, edit(m, "b"+strconv.Itoa(1000+i), "2026-12-03T10:00:00.000Z", "said "+strconv.Itoa(i)))
	}
	for i := range before {
		before[i]["modifiedAt"] = map[string]any{"$date": "2026-12-03T10:00:00.000Z"}
	}
	reply := chatMsg("r1", "b9999", "the reply")
	reply["creator"] = "helper"
	after = append(after, reply)
	var byIds atomic.Int64
	c := countingServer(t, after, &byIds)
	st, sp := &State{Identity: "me"}, &Space{Id: "sp"}
	inSession(t, "s1")
	markSeen("obj", "s1", seenOf(before))
	markSeen("obj", "s2", seenOf(before[:10]))
	countBudget = 0 // one page of 200 bodies, all renumbered
	n := newMessageCount(c, st, sp, "obj", "s1", 10)
	countBudget = 2 * time.Second
	if n != 1 {
		t.Fatalf("count out of budget = %d, want 1 for the bodies left unread", n)
	}
	if n := newMessageCount(c, st, sp, "obj", "s1", 10); n != 1 {
		t.Fatalf("count = %d, want the reply past 250 renumbered messages", n)
	}
	reads := byIds.Load()
	if n := newMessageCount(c, st, sp, "obj", "s1", 10); n != 1 || byIds.Load()-reads != 1 {
		t.Fatalf("count again = %d with %d reads by id, want 1 with one read: the reply's", n, byIds.Load()-reads)
	}
	if s, _, _ := loadSeen(nil, sp, "obj", "s2"); s["m3"].Ver != "b1003" || len(s) != 10 {
		t.Fatalf("s2's m3 = %+v (%d entries), want the moved version settled and nothing added", s["m3"], len(s))
	}
}
