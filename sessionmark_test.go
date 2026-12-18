package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// privateState is a state with a private space "priv" and a collab space
// "team", both with a Session collection; only the private one has the
// terminal and collabs properties.
func privateState() *State {
	st := &State{Identity: "me", Private: "priv"}
	p := st.addSpace("priv", "Agents", kindPrivate)
	p.bundle("session").RootId = "sess"
	p.bundle("session").Props = map[string]string{"sessionId": "p-sid", "status": "p-status", "machine": "p-machine",
		"summary": "p-summary", "host": "p-host", "cwd": "p-cwd", "sharedTo": "p-sharedTo",
		"terminal": "p-terminal", "collabs": "p-collabs"}
	team := st.addSpace("team", "Team", kindCollab)
	team.bundle("session").RootId = "tsess"
	team.bundle("session").Props = map[string]string{"sessionId": "t-sid", "status": "t-status", "summary": "t-summary",
		"host": "t-host", "sharedFrom": "t-sharedFrom", "owner": "t-owner", "tool": "t-tool"}
	team.bundle("collab").RootId = "tcollab"
	team.bundle("collab").Props = map[string]string{"assignees": "c-assignees", "status": "c-status"}
	return st
}

// sessionServer serves one session page (object "so") in the private
// space and records every request that is not a read. row is the page's
// Session property group; a set patch is merged into it. failQuery makes
// the session lookup fail.
type sessionServer struct {
	mu        sync.Mutex
	row       map[string]any
	writes    []string // "METHOD path body"
	queries   int
	failQuery bool
	slowQuery time.Duration // how long a query takes, before it reads the row
}

func (s *sessionServer) client(t *testing.T) *Client {
	return newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/objects/query") {
			time.Sleep(s.slowQuery)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		page := map[string]any{"id": "so", "any": map[string]any{"name": "sess page", "collections": []any{"sess"}}, "sess": s.row}
		switch {
		case strings.HasSuffix(r.URL.Path, "/objects/query"):
			s.queries++
			if s.failQuery {
				w.WriteHeader(500)
				_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"boom"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"records": []any{page}})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/markdown"):
			_, _ = w.Write([]byte(`{"content":"notes"}`))
		case r.Method == "GET":
			_ = json.NewEncoder(w).Encode(map[string]any{"record": map[string]any{"id": "c1",
				"any": map[string]any{"name": "Fix the cursor", "type": "tcollab"}}})
		default:
			s.writes = append(s.writes, r.Method+" "+r.URL.Path+" "+string(body))
			if strings.Contains(r.URL.Path, "/properties/so/set/") {
				var in struct{ Patch map[string]any }
				_ = json.Unmarshal(body, &in)
				for k, v := range in.Patch {
					s.row[k] = v
				}
			}
			_, _ = w.Write([]byte(`{"objectId":"new","recordIds":["m1"]}`))
		}
	})
}

func (s *sessionServer) written(substr string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.writes {
		if strings.Contains(w, substr) {
			n++
		}
	}
	return n
}

// collabsAre reports whether the page's collabs value is exactly the
// array of want.
func collabsAre(row map[string]any, want ...string) bool {
	arr, ok := row["p-collabs"].([]any)
	if !ok || len(arr) != len(want) {
		return false
	}
	for i, v := range arr {
		if v != want[i] {
			return false
		}
	}
	return true
}

// The collabs draft is an array marked for the link index.
func TestCollabsDraftIsALinksArray(t *testing.T) {
	for _, p := range bundleDrafts(kindPrivate)["session"].Properties {
		if p.XKey != "collabs" {
			continue
		}
		if p.Kind != "array" || p.XFormat["type"] != "links" || p.XFormat["links"] != "links" || p.XFormat["pos"] == nil || p.Meta["index"] != "none" {
			t.Fatalf("collabs draft = %+v", p)
		}
		return
	}
	t.Fatal("no collabs property")
}

// A private property is declared for the private space only, and leaving
// it out moves no other property.
func TestPrivatePropsStayOutOfCollabSpaces(t *testing.T) {
	keys := func(kind string) (out []string) {
		for _, p := range bundleDrafts(kind)["session"].Properties {
			out = append(out, p.XKey+"@"+p.XFormat["pos"].(string))
		}
		return out
	}
	priv, team := keys(kindPrivate), keys(kindCollab)
	if len(priv) != len(team)+2 {
		t.Fatalf("private session has %d properties, collab %d; want two more", len(priv), len(team))
	}
	for _, k := range priv {
		private := strings.HasPrefix(k, "terminal@") || strings.HasPrefix(k, "collabs@")
		if slices.Contains(team, k) == private {
			t.Errorf("%s: in a collab space = %v", k, !private)
		}
	}
	for name := range bundleDrafts(kindCollab) {
		if name != "session" && len(bundleDrafts(kindCollab)[name].Properties) != len(bundleDrafts(kindPrivate)[name].Properties) {
			t.Errorf("%s differs between the private and a collab space", name)
		}
	}
}

// Install adds the two properties to the private space's Session
// collection and caches their ids; in a collab space it asks for neither
// and the schema is complete without them.
func TestEnsureBundlesAddsPrivatePropsOnlyInPrivateSpace(t *testing.T) {
	var mu sync.Mutex
	added := map[string][]string{} // space → xKeys added to its Session collection
	requests := 0
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		requests++
		body, _ := io.ReadAll(r.Body)
		parts := strings.Split(r.URL.Path, "/") // "", v1, spaces, <space>, …
		space := parts[3]
		switch {
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/bundles"):
			var in BundleEnsure
			_ = json.Unmarshal(body, &in)
			_ = json.NewEncoder(w).Encode(map[string]any{"bundle": map[string]any{"id": in.Id, "rootId": "root-" + in.XKey}})
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/bundles"):
			_, _ = w.Write([]byte(`{"bundles":[],"synced":true}`))
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/properties"):
			var d PropertyDraft
			_ = json.Unmarshal(body, &d)
			if strings.Contains(r.URL.Path, "/collections/root-agent_session/") {
				added[space] = append(added[space], d.XKey)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"propId": "id-" + d.XKey})
		default:
			_, _ = w.Write([]byte(`{}`))
		}
	})
	st := &State{}
	for _, kind := range []string{kindPrivate, kindCollab} {
		sp := st.addSpace(kind, kind, kind)
		complete, err := ensureBundles(c, sp)
		if err != nil || !complete {
			t.Fatalf("%s: ensureBundles = %v, %v", kind, complete, err)
		}
		has := func(x string) bool { return slices.Contains(added[kind], x) }
		if !has("host") {
			t.Fatalf("%s: host was not added; the fake server is off (%v)", kind, added[kind])
		}
		if want := kind == kindPrivate; has("terminal") != want || has("collabs") != want {
			t.Errorf("%s: added %v; terminal and collabs wanted = %v", kind, added[kind], want)
		}
		if want := kind == kindPrivate; (sp.prop("session", "terminal") != "") != want || (sp.prop("session", "collabs") != "") != want {
			t.Errorf("%s: state has terminal %q, collabs %q", kind, sp.prop("session", "terminal"), sp.prop("session", "collabs"))
		}
	}
	// state.json carries the ids, and a second run asks for nothing: a
	// collab space is complete without the private properties
	st2, err := loadState()
	if err != nil || st2.space(kindPrivate).prop("session", "terminal") != "id-terminal" || st2.space(kindPrivate).prop("session", "collabs") != "id-collabs" {
		t.Fatalf("state.json: %v, %v", st2.space(kindPrivate).lookup("session").Props, err)
	}
	mu.Lock()
	before := requests
	mu.Unlock()
	for _, kind := range []string{kindPrivate, kindCollab} {
		sp := st2.space(kind)
		sp.SetupVersion = setupVersion // what a complete first run records
		if complete, err := ensureBundles(c, sp); err != nil || !complete {
			t.Fatalf("%s: second run = %v, %v", kind, complete, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if requests != before {
		t.Fatalf("the second run made %d requests", requests-before)
	}
}

// inHerdr makes the test run in herdr terminal id ("" for none), with
// the other sources of terminalId cleared, so the terminal the tests run
// in does not count.
func inHerdr(t *testing.T, id string) {
	t.Helper()
	t.Setenv("ANY_AGENTS_TERMINAL", "")
	t.Setenv("TMUX_PANE", "")
	t.Setenv("HC_TERMINAL_ID", id)
}

func TestTerminalId(t *testing.T) {
	for _, c := range []struct{ own, herdr, tmux, want string }{
		{"", "", "", ""},
		{"", "t3", "", "herdr:t3"},
		{"", " t3\n", "", "herdr:t3"},
		{"", "", "%5", "tmux:%5"},
		{"", "t3", "%5", "herdr:t3"},
		{"wezterm:12", "t3", "%5", "wezterm:12"},
		{" ", "", "%5", "tmux:%5"},
	} {
		t.Setenv("ANY_AGENTS_TERMINAL", c.own)
		t.Setenv("HC_TERMINAL_ID", c.herdr)
		t.Setenv("TMUX_PANE", c.tmux)
		if got := terminalId(); got != c.want {
			t.Errorf("ANY_AGENTS_TERMINAL=%q HC_TERMINAL_ID=%q TMUX_PANE=%q: %q, want %q", c.own, c.herdr, c.tmux, got, c.want)
		}
	}
}

// The prompt hook writes the terminal once per change, and nothing for a
// session outside a terminal it knows: the terminal recorded stays.
func TestSyncSessionTerminal(t *testing.T) {
	srv := &sessionServer{row: map[string]any{}}
	c := srv.client(t)
	st := privateState()
	sync := func() {
		t.Helper()
		if err := syncSessionTerminal(c, st, "s1"); err != nil {
			t.Fatal(err)
		}
	}
	inHerdr(t, "")
	sync()
	if srv.queries != 0 || len(srv.writes) != 0 {
		t.Fatalf("outside a terminal: %d queries, writes %v", srv.queries, srv.writes)
	}
	inHerdr(t, "t3")
	sync()
	sync()
	if n := srv.written(`"p-terminal":"herdr:t3"`); n != 1 || len(srv.writes) != 1 {
		t.Fatalf("t3 written %d times, writes %v", n, srv.writes)
	}
	inHerdr(t, "t7")
	sync()
	if srv.row["p-terminal"] != "herdr:t7" {
		t.Fatalf("after a move: %v", srv.row)
	}
	// a hook that names no terminal (Codex's app-server daemon runs the
	// hooks of a thread whose TUI is still in t7) keeps it
	inHerdr(t, "")
	sync()
	sync()
	if srv.row["p-terminal"] != "herdr:t7" || len(srv.writes) != 2 || lastTerminal("s1") != "herdr:t7" {
		t.Fatalf("no terminal named: row %v, writes %v, recorded %q", srv.row, srv.writes, lastTerminal("s1"))
	}
	// another session has its own record
	inHerdr(t, "t7")
	if err := syncSessionTerminal(c, st, "s2"); err != nil || len(srv.writes) != 3 {
		t.Fatalf("s2: %v, writes %v", err, srv.writes)
	}
	// a failed write is retried
	srv.failQuery = true
	inHerdr(t, "t9")
	sync()
	srv.failQuery = false
	sync()
	if srv.row["p-terminal"] != "herdr:t9" {
		t.Fatalf("after a failed lookup: %v", srv.row)
	}
	// a space set up before the property existed takes no write
	delete(st.private().bundle("session").Props, "terminal")
	inHerdr(t, "t1")
	before := len(srv.writes)
	sync()
	if len(srv.writes) != before || lastTerminal("s1") != "herdr:t9" {
		t.Fatalf("without the property: writes %v, recorded %q", srv.writes, lastTerminal("s1"))
	}
}

// A collab command adds its collab to the session's list once, keeps
// what is there, and leaves the list alone when it cannot read it.
func TestNoteSessionCollab(t *testing.T) {
	other := globalLink("team", "c0")
	srv := &sessionServer{row: map[string]any{"p-collabs": []any{other}}}
	c := srv.client(t)
	st := privateState()
	team := st.space("team")

	noteSessionCollab(c, st, team, "c1", "")
	if srv.queries != 0 || len(srv.writes) != 0 {
		t.Fatalf("outside a session: %d queries, writes %v", srv.queries, srv.writes)
	}

	// the session given, not the one the command runs in (collab open -s)
	inSession(t, "elsewhere")
	srv.failQuery = true
	noteSessionCollab(c, st, team, "c1", "s1")
	if len(srv.writes) != 0 || !collabsAre(srv.row, other) {
		t.Fatalf("a failed read wrote: %v, row %v", srv.writes, srv.row)
	}
	srv.failQuery = false

	noteSessionCollab(c, st, team, "c1", "s1")
	want := []string{other, globalLink("team", "c1")}
	if !collabsAre(srv.row, want...) || len(srv.writes) != 1 {
		t.Fatalf("collabs = %v, writes %v; want %v", srv.row["p-collabs"], srv.writes, want)
	}
	if !listed(sessionFile("s1", ".collabs"), want[1]) || listed(sessionFile("elsewhere", ".collabs"), want[1]) {
		t.Fatal("recorded under the wrong session")
	}
	queries := srv.queries
	noteSessionCollab(c, st, team, "c1", "s1")
	if srv.queries != queries || len(srv.writes) != 1 {
		t.Fatalf("a known collab cost %d queries, writes %v", srv.queries-queries, srv.writes)
	}

	// a link already on the page (written from another machine's state)
	// is recorded, not written again
	noteSessionCollab(c, st, team, "c0", "s1")
	noteSessionCollab(c, st, team, "c0", "s1")
	if !collabsAre(srv.row, want...) || len(srv.writes) != 1 || srv.queries != queries+1 {
		t.Fatalf("a listed collab: row %v, writes %v, %d queries", srv.row["p-collabs"], srv.writes, srv.queries-queries)
	}

	// another session starts its own list record
	noteSessionCollab(c, st, team, "c1", "s2")
	if srv.queries != queries+2 || len(srv.writes) != 1 {
		t.Fatalf("s2: %d queries, writes %v", srv.queries-queries, srv.writes)
	}
}

// Collab commands of one session running at once (a background wait and
// a say) each add their link: neither write replaces the other's list.
func TestNoteSessionCollabConcurrent(t *testing.T) {
	srv := &sessionServer{row: map[string]any{}, slowQuery: 100 * time.Millisecond}
	c := srv.client(t)
	st := privateState()
	team := st.space("team")
	ids := []string{"c1", "c2", "c3", "c4"}
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() { noteSessionCollab(c, st, team, id, "s1") })
	}
	wg.Wait()
	got, _ := srv.row["p-collabs"].([]any)
	for _, id := range ids {
		if !slices.Contains(got, any(globalLink("team", id))) {
			t.Errorf("%s lost: collabs = %v, writes %v", id, got, srv.writes)
		}
	}
}

// Joining leaves a line on the session page once per session and collab,
// whatever the session did with the collab before; joining again does
// not.
func TestJoinNotesSessionPage(t *testing.T) {
	srv := &sessionServer{row: map[string]any{}}
	c := srv.client(t)
	st := privateState()
	team := st.space("team")
	line := `Joined collab [Fix the cursor](any://o/team/c1) in Team.`
	join := func(sid string) {
		t.Helper()
		inSession(t, sid)
		out := capture(t, &os.Stdout, func() {
			if err := collabJoin(c, st, team, "c1"); err != nil {
				t.Error(err)
			}
		})
		if !strings.Contains(out, "joined") {
			t.Fatalf("%s: join printed %q", sid, out)
		}
	}
	markSeen("c1", "s1", seenSet{})
	join("s1")
	join("s1")
	if srv.written(line) != 1 || srv.written("/objects/so/editor/editor_blocks/markdown/append") != 1 {
		t.Fatalf("two joins: writes %v", srv.writes)
	}
	if srv.written(`"c-assignees":["any://u/me"]`) != 2 {
		t.Fatalf("join did not assign: %v", srv.writes)
	}

	// a wait listed the collab before the session joined
	markSeen("c1", "s2", seenSet{})
	noteSessionCollab(c, st, team, "c1", "s2")
	join("s2")
	join("s2")
	if srv.written(line) != 2 {
		t.Fatalf("join after a wait: writes %v", srv.writes)
	}

	// a space set up before the collabs property existed
	delete(st.private().bundle("session").Props, "collabs")
	markSeen("c1", "s3", seenSet{})
	join("s3")
	join("s3")
	if srv.written(line) != 3 {
		t.Fatalf("join without the property: writes %v", srv.writes)
	}
}

// A shared copy carries neither the terminal nor the collabs.
func TestShareSessionKeepsTerminalAndCollabsPrivate(t *testing.T) {
	srv := &sessionServer{}
	c := srv.client(t)
	st := privateState()
	row := map[string]any{"id": "so", "any": map[string]any{"name": "sess page"}, "sess": map[string]any{
		"p-sid": "s1", "p-host": "mac", "p-summary": "did things", "p-cwd": "/w",
		"p-terminal": "herdr:t3", "p-collabs": []any{globalLink("team", "c1")},
	}}
	srv.row = map[string]any{}
	id, err := shareSession(c, st, row, st.space("team"), false)
	if err != nil || id != "new" {
		t.Fatalf("share = %q, %v", id, err)
	}
	if srv.written(`"t-host":"mac"`) != 1 || srv.written(`"p-sharedTo":"any://o/team/new"`) != 1 {
		t.Fatalf("the copy was not made as expected: %v", srv.writes)
	}
	for _, leak := range []string{"herdr:t3", "any://o/team/c1", "terminal", "collabs"} {
		if n := srv.written(leak); n != 0 {
			t.Errorf("%q reached the server in %d write(s): %v", leak, n, srv.writes)
		}
	}
}

// A resumed session writes the terminal it now sits in and records it,
// so the next prompt writes nothing.
func TestSessionStartWritesTerminalOnResume(t *testing.T) {
	srv := &sessionServer{row: map[string]any{"p-terminal": "herdr:t1"}}
	c := srv.client(t)
	st := privateState()
	inHerdr(t, "t3")
	if _, err := sessionStart(c, st, &claudeTool{}, "s1", t.TempDir(), "resume"); err != nil {
		t.Fatal(err)
	}
	if srv.row["p-terminal"] != "herdr:t3" || lastTerminal("s1") != "herdr:t3" {
		t.Fatalf("resume: row %v, recorded %q", srv.row, lastTerminal("s1"))
	}
	before := len(srv.writes)
	if err := syncSessionTerminal(c, st, "s1"); err != nil || len(srv.writes) != before {
		t.Fatalf("prompt after resume: %v, writes %v", err, srv.writes[before:])
	}
	// resumed where no terminal is named (Codex's app-server daemon): the
	// terminal it had stays, on the page and in the record
	inHerdr(t, "")
	if _, err := sessionStart(c, st, &claudeTool{}, "s1", t.TempDir(), "resume"); err != nil {
		t.Fatal(err)
	}
	if srv.row["p-terminal"] != "herdr:t3" || lastTerminal("s1") != "herdr:t3" {
		t.Fatalf("resume naming no terminal: row %v, recorded %q", srv.row, lastTerminal("s1"))
	}
	if srv.written(`"p-terminal":null`) != 0 {
		t.Fatalf("the terminal was cleared: %v", srv.writes)
	}
}
