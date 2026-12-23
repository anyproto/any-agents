package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A device whose spaces arrive one by one. Every request that is not a read
// is recorded, because looking up a transcript must change nothing.
type arrivingSpaces struct {
	visible []SpaceInfo
	synced  map[string]bool   // spaces whose schema has arrived
	broken  map[string]bool   // spaces that cannot be read
	bare    map[string]bool   // synced spaces that never held a session
	opened  map[string]string // role a space reports once it has been read
	writes  []string
}

const (
	arrivingSession = "session-arriving"
	arrivingPage    = "bafy-archived-page"
	arrivingBytes   = `{"role":"user","text":"original"}` + "\n"
)

func newArrivingSpaces(t *testing.T) (*Client, *arrivingSpaces) {
	t.Helper()
	srv := &arrivingSpaces{synced: map[string]bool{}, broken: map[string]bool{}, bare: map[string]bool{}, opened: map[string]string{}}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	_, _ = zw.Write([]byte(arrivingBytes))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	page := func(space, id string) map[string]any {
		return map[string]any{"id": id, "any": map[string]any{"collections": []string{"root"}},
			"root": map[string]any{"p-sid": arrivingSession, "p-tx": fileLink(space, "tx")}}
	}
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/spaces"), "/")
		space, rest := "", ""
		if len(parts) > 1 {
			space, rest = parts[1], strings.Join(parts[2:], "/")
		}
		if r.Method != "GET" && !strings.HasSuffix(rest, "query") {
			srv.writes = append(srv.writes, r.Method+" "+r.URL.Path)
		}
		switch {
		case srv.broken[space]:
			w.WriteHeader(503)
		case r.URL.Path == "/v1/spaces" && r.Method == "GET":
			reply(map[string]any{"spaces": srv.visible})
		case r.URL.Path == "/v1/spaces":
			reply(map[string]any{"id": "created-by-mistake"})
		case rest == "" && r.Method == "GET":
			role := srv.opened[space]
			for i := range srv.visible {
				if srv.visible[i].Id == space {
					if role != "" {
						srv.visible[i].OwnRole = role
					} else if srv.visible[i].OwnRole != "" {
						role = srv.visible[i].OwnRole
					}
				}
			}
			reply(map[string]any{"id": space, "ownRole": cmp.Or(role, "none")})
		case rest == "members" && r.Method == "GET":
			reply(map[string]any{"members": []map[string]any{{"identity": "me", "permission": "owner", "status": "active"}}})
		case rest == "bundles" && r.Method == "GET":
			bundles := []map[string]any{}
			if srv.synced[space] && !srv.bare[space] {
				bundles = append(bundles, map[string]any{"id": bundleIds["session"], "rootId": "root"}, map[string]any{"id": bundleIds["app"], "rootId": "app"})
			}
			reply(map[string]any{"bundles": bundles, "synced": srv.synced[space]})
		case rest == "collections/root/properties":
			reply(map[string]any{"properties": []map[string]any{{"id": "p-sid", "xKey": "sessionId"}, {"id": "p-tx", "xKey": "transcript"}}})
		case rest == "objects/"+arrivingPage && space == "archive":
			reply(map[string]any{"record": page(space, arrivingPage)})
		case strings.HasPrefix(rest, "objects/") && r.Method == "GET":
			w.WriteHeader(404)
			reply(map[string]any{"error": map[string]any{"code": "object.not_found"}})
		case rest == "objects/query" && (space == "archive" || space == "agents-with-copy"):
			reply(map[string]any{"records": []any{page(space, arrivingPage)}})
		case rest == "files/tx/content":
			_, _ = w.Write(gz.Bytes())
		default:
			reply(map[string]any{"records": []any{}})
		}
	})
	return c, srv
}

func TestTranscriptLookupWaitsForArchive(t *testing.T) {
	agents := SpaceInfo{Id: "agents", Name: "Agents", OwnRole: "owner"}
	archive := SpaceInfo{Id: "archive", Name: ownerArchiveSpaceName, OwnRole: "owner"}
	link := globalLink("archive", arrivingPage)
	privateState := func(id string) *State {
		st := &State{Identity: "me", Private: id}
		st.addSpace(id, "Agents", kindPrivate).Bundles = map[string]*BundleState{
			"session": {RootId: "root", Props: map[string]string{"sessionId": "p-sid", "transcript": "p-tx"}},
		}
		return st
	}
	run := func(t *testing.T, c *Client, st *State, ref string) (string, error) {
		t.Helper()
		if err := st.save(); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(statePath())
		if err != nil {
			t.Fatal(err)
		}
		// The export itself, below the check for a human terminal.
		out := filepath.Join(t.TempDir(), "export.jsonl")
		xerr := exportTranscript(c, ref, out, false)
		if after, err := os.ReadFile(statePath()); err != nil || string(after) != string(before) {
			t.Fatalf("the lookup changed what this device remembers: %v\n%s", err, after)
		}
		data, _ := os.ReadFile(out)
		return string(data), xerr
	}
	quiet := func(t *testing.T, srv *arrivingSpaces) {
		t.Helper()
		if len(srv.writes) != 0 {
			t.Fatalf("the lookup wrote to the server: %v", srv.writes)
		}
	}

	t.Run("early attempt, then the same reference after sync", func(t *testing.T) {
		for _, ref := range []string{link, arrivingPage, arrivingSession} {
			c, srv := newArrivingSpaces(t)
			st := privateState("agents")
			srv.visible = []SpaceInfo{agents}
			if data, err := run(t, c, st, ref); err == nil || data != "" || !strings.Contains(err.Error(), "wait for sync") {
				t.Fatalf("%s without an archive: %q, %v", ref, data, err)
			}
			// The space is listed before its schema can be read.
			srv.visible = append(srv.visible, archive)
			if data, err := run(t, c, st, ref); err == nil || data != "" || !strings.Contains(err.Error(), "still syncing") {
				t.Fatalf("%s before the schema: %q, %v", ref, data, err)
			}
			srv.synced["archive"] = true
			if data, err := run(t, c, st, ref); err != nil || data != arrivingBytes {
				t.Fatalf("%s after sync: %q, %v", ref, data, err)
			}
			quiet(t, srv)
		}
	})
	t.Run("a wrong archive is remembered", func(t *testing.T) {
		for _, ref := range []string{link, arrivingPage, arrivingSession} {
			c, srv := newArrivingSpaces(t)
			st := privateState("agents")
			st.OwnerArchive = "empty-archive"
			st.addSpace(st.OwnerArchive, ownerArchiveSpaceName, kindOwnerArchive).Bundles = st.private().Bundles
			srv.visible = []SpaceInfo{{Id: "empty-archive", Name: ownerArchiveSpaceName, OwnRole: "owner"}, agents, archive}
			srv.synced["archive"], srv.synced["empty-archive"] = true, true
			if data, err := run(t, c, st, ref); err != nil || data != arrivingBytes {
				t.Fatalf("%s: %q, %v", ref, data, err)
			}
			quiet(t, srv)
		}
	})
	t.Run("another archive cannot be read", func(t *testing.T) {
		second := SpaceInfo{Id: "second", Name: ownerArchiveSpaceName, OwnRole: "owner"}
		// It does not hold back a transcript that is there.
		c, srv := newArrivingSpaces(t)
		srv.visible, srv.synced["archive"], srv.broken["second"] = []SpaceInfo{agents, second, archive}, true, true
		if data, err := run(t, c, privateState("agents"), arrivingSession); err != nil || data != arrivingBytes {
			t.Fatalf("%q, %v", data, err)
		}
		// Without one, an older copy must not pass for the latest.
		srv.visible = []SpaceInfo{{Id: "agents-with-copy", Name: "Agents", OwnRole: "owner"}, second}
		if data, err := run(t, c, privateState("agents-with-copy"), arrivingSession); err == nil || data != "" {
			t.Fatalf("%q, %v", data, err)
		}
		// An archive that synced and never held a session has nothing newer.
		srv.broken["second"], srv.synced["second"], srv.bare["second"] = false, true, true
		if data, err := run(t, c, privateState("agents-with-copy"), arrivingSession); err != nil || data != arrivingBytes {
			t.Fatalf("%q, %v", data, err)
		}
		quiet(t, srv)
	})
	t.Run("an archive this device has not opened yet", func(t *testing.T) {
		unopened := SpaceInfo{Id: "archive", Name: ownerArchiveSpaceName, OwnRole: "none"}
		copyHere := SpaceInfo{Id: "agents-with-copy", Name: "Agents", OwnRole: "owner"}
		empty := SpaceInfo{Id: "second", Name: ownerArchiveSpaceName, OwnRole: "owner"}
		for _, others := range [][]SpaceInfo{{copyHere}, {copyHere, empty}} {
			c, srv := newArrivingSpaces(t)
			srv.visible = append(others, unopened)
			srv.synced["archive"], srv.synced["second"] = true, true
			// It cannot be opened: the older copy must not pass for the latest.
			if data, err := run(t, c, privateState("agents-with-copy"), arrivingSession); err == nil || data != "" || !strings.Contains(err.Error(), "still syncing") {
				t.Fatalf("%q, %v", data, err)
			}
			srv.opened["archive"] = "owner"
			for _, ref := range []string{link, arrivingPage, arrivingSession} {
				if data, err := run(t, c, privateState("agents-with-copy"), ref); err != nil || data != arrivingBytes {
					t.Fatalf("%s: %q, %v", ref, data, err)
				}
			}
			quiet(t, srv)
		}
		// Agents is found the same way.
		c, srv := newArrivingSpaces(t)
		srv.visible, srv.opened["agents"] = []SpaceInfo{{Id: "agents", Name: "Agents", OwnRole: "none"}}, "owner"
		srv.synced["agents"] = true
		if id, _, err := resolvePrivateSpace(c, false); err != nil || id != "agents" {
			t.Fatalf("%q, %v", id, err)
		}
	})
	t.Run("the remembered archive is gone", func(t *testing.T) {
		c, srv := newArrivingSpaces(t)
		st := privateState("agents")
		st.OwnerArchive = "deleted"
		st.addSpace(st.OwnerArchive, ownerArchiveSpaceName, kindOwnerArchive).Bundles = st.private().Bundles
		srv.visible, srv.synced["archive"], srv.broken["deleted"] = []SpaceInfo{agents, archive}, true, true
		if data, err := run(t, c, st, arrivingSession); err != nil || data != arrivingBytes {
			t.Fatalf("%q, %v", data, err)
		}
		quiet(t, srv)
	})
	t.Run("only the archive has arrived", func(t *testing.T) {
		for _, ref := range []string{link, arrivingPage, arrivingSession} {
			c, srv := newArrivingSpaces(t)
			srv.visible, srv.synced["archive"] = []SpaceInfo{archive}, true
			if data, err := run(t, c, &State{}, ref); err != nil || data != arrivingBytes {
				t.Fatalf("%s: %q, %v", ref, data, err)
			}
			quiet(t, srv)
		}
	})
	t.Run("nothing has arrived", func(t *testing.T) {
		c, srv := newArrivingSpaces(t)
		if data, err := run(t, c, &State{}, link); err == nil || data != "" {
			t.Fatalf("%q, %v", data, err)
		}
		quiet(t, srv)
	})
	t.Run("a space someone else shares is not my archive", func(t *testing.T) {
		c, srv := newArrivingSpaces(t)
		shared := archive
		shared.OwnRole = "writer"
		srv.visible, srv.synced["archive"] = []SpaceInfo{agents, shared}, true
		if data, err := run(t, c, privateState("agents"), link); err == nil || data != "" {
			t.Fatalf("%q, %v", data, err)
		}
		quiet(t, srv)
	})
	t.Run("an older copy says so", func(t *testing.T) {
		c, srv := newArrivingSpaces(t)
		srv.visible = []SpaceInfo{{Id: "agents-with-copy", Name: "Agents", OwnRole: "owner"}, {Id: "second", Name: ownerArchiveSpaceName, OwnRole: "owner"}}
		srv.synced["second"] = true
		read, write, _ := os.Pipe()
		stderr := os.Stderr
		os.Stderr = write
		data, err := run(t, c, privateState("agents-with-copy"), arrivingSession)
		os.Stderr = stderr
		_ = write.Close()
		said, _ := io.ReadAll(read)
		if err != nil || data != arrivingBytes || !strings.Contains(string(said), "may not be the latest") {
			t.Fatalf("%q, %v, said %q", data, err, said)
		}
		quiet(t, srv)
	})
}

// Writing to the archive may create it, but not next to one that is loading.
func TestOwnerArchiveIsNotDuplicatedWhileLoading(t *testing.T) {
	for _, role := range []string{"", "none"} {
		c, srv := newArrivingSpaces(t)
		srv.visible = []SpaceInfo{{Id: "archive", Name: ownerArchiveSpaceName, OwnRole: role}}
		st := &State{Identity: "me"}
		if sp, err := ensureOwnerArchive(c, st); err == nil || sp != nil || st.OwnerArchive != "" || len(srv.writes) != 0 {
			t.Fatalf("role %q: %+v, %v, writes %v", role, sp, err, srv.writes)
		}
		// Reading the space opens it. From then on it is used.
		srv.opened["archive"], srv.synced["archive"] = "owner", true
		_, _ = ensureOwnerArchive(c, st)
		if st.OwnerArchive != "archive" || slices.Contains(srv.writes, "POST /v1/spaces") {
			t.Fatalf("role %q: remembered %q, writes %v", role, st.OwnerArchive, srv.writes)
		}
	}
}
