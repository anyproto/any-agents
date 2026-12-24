package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// recordServer stores records and attachments per space, refuses bodies over
// the server's 1 MB cap and can drop, refuse or reject chosen writes.
type recordServer struct {
	mu      sync.Mutex
	rows    map[string]map[string]map[string]any // space → id → record
	files   map[string]bool
	nextID  int
	batches int
	breakAt int             // answer 503 from this upsert on (1-based, 0 = never)
	reject  map[string]bool // ids the dataset rules reject
	refused map[string]map[string]any
	noFiles bool // attaching fails

	onUpsert  func()
	noAnswer  bool // writes are stored, their answer is lost
	noReads   bool // reads fail
	noReadsAt int  // reads fail from this upsert on (0 = never)
}

func newRecordServer(t *testing.T) (*Client, *recordServer) {
	srv := &recordServer{rows: map[string]map[string]map[string]any{}, files: map[string]bool{}, reject: map[string]bool{}, refused: map[string]map[string]any{}}
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		srv.mu.Lock()
		defer srv.mu.Unlock()
		raw, _ := io.ReadAll(r.Body)
		fail := func(status int, code string) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": code}})
		}
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		space := strings.Split(r.URL.Path+"///", "/")[3]
		if srv.rows[space] == nil {
			srv.rows[space] = map[string]map[string]any{}
		}
		switch {
		case r.Method == "DELETE":
			delete(srv.files, filepath.Base(r.URL.Path))
			reply(map[string]any{})
		case strings.HasSuffix(r.URL.Path, "/files"):
			if srv.noFiles {
				fail(503, "unavailable")
				return
			}
			srv.nextID++
			id := fmt.Sprintf("file-%d", srv.nextID)
			srv.files[id] = true
			reply(map[string]any{"fileId": id})
		case strings.HasSuffix(r.URL.Path, "/upsert"):
			srv.batches++
			if srv.onUpsert != nil {
				srv.onUpsert()
			}
			srv.noReads = srv.noReadsAt > 0 && srv.batches >= srv.noReadsAt
			if srv.breakAt > 0 && srv.batches >= srv.breakAt {
				fail(503, "unavailable")
				return
			}
			if len(raw) > 1_000_000 {
				fail(413, "request.too_large")
				return
			}
			var body struct{ Records []UpsertRecord }
			_ = json.Unmarshal(raw, &body)
			rejections := []map[string]any{}
			for i, rec := range body.Records {
				row := map[string]any{"id": rec.Id, "author": "me", "updatedAt": float64(time.Now().UnixMilli()) / 1000}
				for k, v := range rec.Fields {
					row[k] = v
				}
				if srv.reject[rec.Id] {
					srv.refused[rec.Id] = row
					rejections = append(rejections, map[string]any{"index": i, "id": rec.Id, "code": "rule", "reason": "rejected by a rule"})
					continue
				}
				srv.rows[space][rec.Id] = row
			}
			if srv.noAnswer {
				fail(504, "timeout")
				return
			}
			reply(map[string]any{"updated": len(body.Records) - len(rejections), "rejections": rejections})
		case strings.HasSuffix(r.URL.Path, "/query"):
			if srv.noReads {
				fail(503, "unavailable")
				return
			}
			rows := []map[string]any{}
			for _, row := range srv.rows[space] {
				rows = append(rows, row)
			}
			reply(map[string]any{"records": rows})
		default:
			reply(map[string]any{})
		}
	})
	return c, srv
}

func (srv *recordServer) field(space, id, key string) string {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	v, _ := srv.rows[space][id][key].(string)
	return strings.TrimSpace(v)
}

// editElsewhere is a write by another device, some seconds from now.
func (srv *recordServer) editElsewhere(slug, body string, seconds int64) {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	for _, rows := range srv.rows {
		for id, row := range rows {
			if strings.Contains(id, slug) {
				row["body"], row["sha256"], row["updatedAt"] = body, contentHash(body), float64(time.Now().Unix()+seconds)
			}
		}
	}
}

// memoryFixture is a project with its own memory directory and a private space.
type memoryFixture struct {
	t                 *testing.T
	c                 *Client
	srv               *recordServer
	sp                *Space
	proj, dir, prefix string
}

func newMemoryFixture(t *testing.T) *memoryFixture {
	c, srv := newRecordServer(t)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	t.Setenv("ANY_AGENTS_TOOL", "claude")
	f := &memoryFixture{t: t, c: c, srv: srv, proj: t.TempDir()}
	f.dir, f.prefix = currentTool().MemoryDir(f.proj), resolveScope(f.proj)+":"
	if !strings.HasPrefix(f.dir, home) {
		t.Fatalf("memory dir %s is outside the test home", f.dir)
	}
	f.sp = &Space{Id: "private", Name: "Agents", Kind: kindPrivate, Bundles: map[string]*BundleState{
		"app": {RootId: "app", Collections: map[string]string{dsMemories: "memories", dsConfig: "config"}},
	}}
	return f
}

func (f *memoryFixture) write(dir, slug, body string) {
	f.t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	path := filepath.Join(dir, slug+".md")
	text := "---\nname: " + slug + "\ndescription: about " + slug + "\nmetadata:\n  type: project\n---\n\n" + body + "\n"
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		f.t.Fatal(err)
	}
	// Timestamps are compared in whole seconds, an edit is made after a push.
	later := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(path, later, later); err != nil {
		f.t.Fatal(err)
	}
}

func (f *memoryFixture) local(slug string) string {
	f.t.Helper()
	item, err := parseMemFile(filepath.Join(f.dir, slug+".md"), strings.TrimSuffix(f.prefix, ":"))
	if err != nil {
		f.t.Fatal(err)
	}
	return strings.TrimSpace(item.Body)
}

func (f *memoryFixture) pull() {
	f.t.Helper()
	if _, err := pullMemory(f.c, f.sp, f.proj, false, nil); err != nil {
		f.t.Fatal(err)
	}
}

var hugeNote = strings.Repeat("h", 1_100_000)

func TestUpsertReportsEveryRecord(t *testing.T) {
	outcomes := func(res *UpsertResult, recs []UpsertRecord) string {
		var out []string
		for _, r := range recs {
			switch err := res.Unconfirmed[r.Id]; {
			case res.Stored[r.Id] && err == nil:
				out = append(out, r.Id+"=stored")
			case err != nil:
				out = append(out, r.Id+"="+res.problem(r.Id))
			default:
				out = append(out, r.Id+"=rejected")
			}
		}
		return strings.Join(out, " | ")
	}
	rec := func(id string, size int) UpsertRecord {
		return UpsertRecord{Id: id, Fields: map[string]any{"body": strings.Repeat("b", size)}}
	}
	t.Run("mixed", func(t *testing.T) {
		c, srv := newRecordServer(t)
		srv.reject["ruled"] = true
		recs := []UpsertRecord{rec("a", 10), rec("ruled", 10), rec("huge", 1_100_000), rec("z", 10)}
		res, err := c.Upsert("s", "o", "d", recs)
		if got := outcomes(res, recs); !isPayloadTooLarge(err) || got != "a=stored | ruled=rejected | huge=over the server's size limit | z=stored" {
			t.Fatalf("%v: %s", err, got)
		}
	})
	t.Run("stops", func(t *testing.T) {
		c, srv := newRecordServer(t)
		srv.breakAt = 2
		recs := []UpsertRecord{rec("a", 200<<10), rec("b", 200<<10), rec("c", 200<<10)}
		res, err := c.Upsert("s", "o", "d", recs)
		if got := outcomes(res, recs); err == nil || srv.batches != 2 || got != "a=stored | b=no confirmation, the server may have stored it: server 503 unavailable: unavailable | c=not sent, an earlier write failed" {
			t.Fatalf("%v: %s", err, got)
		}
	})
	// A batch the server finds too large is retried one record at a time.
	// Outcomes and rejection indexes must still name the right record.
	t.Run("one by one", func(t *testing.T) {
		calls := 0
		c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
			calls++
			raw, _ := io.ReadAll(r.Body)
			var body struct{ Records []UpsertRecord }
			_ = json.Unmarshal(raw, &body)
			if len(raw) > 2000 {
				w.WriteHeader(413)
				return
			}
			switch id := body.Records[0].Id; id {
			case "ruled":
				_ = json.NewEncoder(w).Encode(map[string]any{"rejections": []map[string]any{{"index": 0, "id": id}}})
			case "denied":
				w.WriteHeader(403)
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"created": 1})
			}
		})
		recs := []UpsertRecord{rec("a", 900), rec("big", 3000), rec("b", 900), rec("ruled", 900)}
		res, err := c.Upsert("s", "o", "d", recs)
		if got := outcomes(res, recs); !isPayloadTooLarge(err) || calls != 5 || res.Created != 2 || got != "a=stored | big=over the server's size limit | b=stored | ruled=rejected" {
			t.Fatalf("%v after %d calls: %s", err, calls, got)
		}
		if len(res.Rejections) != 1 || res.Rejections[0].Index != 3 {
			t.Fatalf("rejections %+v", res.Rejections)
		}
		recs = []UpsertRecord{rec("a", 1500), rec("denied", 900), rec("b", 900)}
		res, err = c.Upsert("s", "o", "d", recs)
		if got := outcomes(res, recs); isPayloadTooLarge(err) || !strings.HasPrefix(got, "a=stored | denied=refused: ") || !strings.HasSuffix(got, " | b=not sent, an earlier write failed") {
			t.Fatalf("%v: %s", err, got)
		}
	})
}

// One note is over the size limit. The others must keep syncing both ways,
// and the large one must stay a pending local edit.
func TestPartialPushTracksOnlyConfirmedNotes(t *testing.T) {
	setup := func(t *testing.T) *memoryFixture {
		f := newMemoryFixture(t)
		f.write(f.dir, "note", "v1")
		f.write(f.dir, "large", "short at first")
		f.write(f.dir, "dropped", "to be deleted")
		if err := pushMemory(f.c, f.sp, f.proj); err != nil {
			t.Fatal(err)
		}
		f.write(f.dir, "note", "v2")
		f.write(f.dir, "large", hugeNote)
		if err := os.Remove(filepath.Join(f.dir, "dropped.md")); err != nil {
			t.Fatal(err)
		}
		if err := pushMemory(f.c, f.sp, f.proj); !isPayloadTooLarge(err) {
			t.Fatalf("the large note must be reported: %v", err)
		}
		if got := f.srv.field("private", f.prefix+"note", "body"); got != "v2" {
			t.Fatalf("the other note was held back: %q", got)
		}
		if got := f.srv.field("private", f.prefix+"dropped", "kind"); got != kindRetracted {
			t.Fatalf("the deletion was held back: %q", got)
		}
		return f
	}
	large := func(t *testing.T, f *memoryFixture) {
		t.Helper()
		if f.local("large") != hugeNote || f.srv.field("private", f.prefix+"large", "body") != "short at first" {
			t.Fatal("the large note must stay an unsent local edit")
		}
	}
	t.Run("local revert survives", func(t *testing.T) {
		f := setup(t)
		f.write(f.dir, "note", "v1")
		_ = pushMemory(f.c, f.sp, f.proj)
		f.pull()
		if here, there := f.local("note"), f.srv.field("private", f.prefix+"note", "body"); here != "v1" || there != "v1" {
			t.Fatalf("the revert was undone: here %q, space %q", here, there)
		}
		large(t, f)
	})
	t.Run("edit from another device survives", func(t *testing.T) {
		f := setup(t)
		f.srv.mu.Lock()
		row := f.srv.rows["private"][f.prefix+"note"]
		row["body"], row["updatedAt"] = "v3 from another device", float64(time.Now().Unix()+60)
		f.srv.mu.Unlock()
		_ = pushMemory(f.c, f.sp, f.proj)
		f.pull()
		if here, there := f.local("note"), f.srv.field("private", f.prefix+"note", "body"); here != there || !strings.HasPrefix(here, "v3") {
			t.Fatalf("the other device's edit was overwritten: here %q, space %q", here, there)
		}
		large(t, f)
	})
	t.Run("shortened note goes out", func(t *testing.T) {
		f := setup(t)
		f.write(f.dir, "large", "short again")
		if err := pushMemory(f.c, f.sp, f.proj); err != nil {
			t.Fatal(err)
		}
		if got := f.srv.field("private", f.prefix+"large", "body"); got != "short again" {
			t.Fatalf("got %q", got)
		}
	})
}

func TestRejectedNoteStaysPending(t *testing.T) {
	f := newMemoryFixture(t)
	f.write(f.dir, "note", "v1")
	if err := pushMemory(f.c, f.sp, f.proj); err != nil {
		t.Fatal(err)
	}
	f.srv.reject[f.prefix+"note"] = true
	f.write(f.dir, "note", "v2")
	if err := pushMemory(f.c, f.sp, f.proj); err != nil {
		t.Fatal(err)
	}
	f.pull()
	if got := f.local("note"); got != "v2" {
		t.Fatalf("a rejected edit was replaced by the older record: %q", got)
	}
}

func (f *memoryFixture) team() (*State, *Space, string) {
	team := &Space{Id: "team-space", Name: "Team", Kind: kindCollab, SetupVersion: setupVersion, Usecases: map[string]bool{"collections": true}, Bundles: map[string]*BundleState{
		"app": {RootId: "app", Collections: map[string]string{dsMemories: "memories"}}, "doc": {RootId: "doc"}, "project": {RootId: "project"},
	}}
	st := &State{Identity: "me", Private: f.sp.Id, Spaces: map[string]*Space{f.sp.Id: f.sp, team.Id: team}}
	f.sp.st, team.st = st, st
	return st, team, filepath.Join(f.dir, "shared", sharedDirName(team))
}

func TestPartialSharedPushTracksOnlyConfirmedNotes(t *testing.T) {
	f := newMemoryFixture(t)
	st, team, dir := f.team()
	entry := func(slug string) *SyncEntry {
		t.Helper()
		ss, err := loadSyncState(sharedStateName(f.dir, sharedDirName(team)))
		if err != nil {
			t.Fatal(err)
		}
		return ss.Records[f.prefix+slug]
	}
	f.write(dir, "note", "v1")
	f.write(dir, "large", hugeNote)
	if err := pushSharedMemory(f.c, st, f.proj); !isPayloadTooLarge(err) {
		t.Fatalf("got %v", err)
	}
	if f.srv.field(team.Id, f.prefix+"note", "body") != "v1" || entry("note") == nil || entry("large") != nil {
		t.Fatalf("note %+v, large %+v", entry("note"), entry("large"))
	}
	// An edit the space does not take stays pending, although an earlier
	// version of the note is there.
	before := *entry("note")
	f.srv.reject[f.prefix+"note"] = true
	f.write(dir, "note", "v2")
	_ = pushSharedMemory(f.c, st, f.proj)
	delete(f.srv.reject, f.prefix+"note")
	f.write(dir, "note", hugeNote)
	_ = pushSharedMemory(f.c, st, f.proj)
	f.srv.mu.Lock()
	f.srv.rows[team.Id][f.prefix+"note"]["updatedAt"] = before.RemoteUpdatedAt + 60 // touched by another member
	f.srv.mu.Unlock()
	_ = pushSharedMemory(f.c, st, f.proj)
	if got := *entry("note"); got != before {
		t.Fatalf("an unsent edit counts as synced: %+v, before %+v", got, before)
	}
}

func TestShareReportsAndMovesOnlyConfirmedNotes(t *testing.T) {
	for _, move := range []bool{false, true} {
		t.Run(fmt.Sprintf("move %t", move), func(t *testing.T) {
			f := newMemoryFixture(t)
			st, team, _ := f.team()
			var items []shareItem
			var records []UpsertRecord
			f.write(f.dir, "first", "one")
			f.write(f.dir, "large", hugeNote)
			f.write(f.dir, "ruled", "two")
			f.write(f.dir, "last", "three")
			f.srv.reject[f.prefix+"ruled"] = true
			for _, slug := range []string{"first", "large", "ruled", "last"} {
				path := filepath.Join(f.dir, slug+".md")
				item, err := parseMemFile(path, strings.TrimSuffix(f.prefix, ":"))
				if err != nil {
					t.Fatal(err)
				}
				items, records = append(items, shareItem{item, path}), append(records, item.upsertRecord("me"))
			}
			read, write, _ := os.Pipe()
			stdout := os.Stdout
			os.Stdout = write
			err := shareMemories(f.c, st, f.proj, strings.TrimSuffix(f.prefix, ":"), team, items, records, move)
			os.Stdout = stdout
			_ = write.Close()
			out, _ := io.ReadAll(read)
			verb := " shared to "
			if move {
				verb = " moved to "
			}
			for _, slug := range []string{"first", "large", "ruled", "last"} {
				published := slug == "first" || slug == "last"
				if got := strings.Contains(string(out), slug+verb); got != published {
					t.Errorf("%s: reported %t in %q", slug, got, out)
				}
				if got := f.srv.field(team.Id, f.prefix+slug, "body") != ""; got != published {
					t.Errorf("%s: published %t", slug, got)
				}
				_, serr := os.Stat(filepath.Join(f.dir, slug+".md"))
				if kept := serr == nil; kept != (!published || !move) {
					t.Errorf("%s: private copy kept %t", slug, kept)
				}
			}
			if err == nil || !strings.HasPrefix(err.Error(), "2 of 4 not shared") {
				t.Fatalf("got %v", err)
			}
		})
	}
}

// syncedFiles is one of the three kinds of files kept in step with a space.
type syncedFiles struct {
	name          string
	write         func(slug, body string)
	path          func(slug string) string
	remote        func(slug string) string
	push          func() error
	pull          func()
	deletesRecord bool // removing the file removes the record, and a push reads the space first
}

func syncedKinds(t *testing.T, f *memoryFixture) []syncedFiles {
	st, team, dir := f.team()
	conf := func(slug string) string { return filepath.Join(currentTool().Home(), "skills", "demo", slug+".md") }
	return []syncedFiles{
		{"private memory", func(slug, body string) { f.write(f.dir, slug, body) },
			func(slug string) string { return filepath.Join(f.dir, slug+".md") },
			func(slug string) string { return f.srv.field("private", f.prefix+slug, "body") },
			func() error { return pushMemory(f.c, f.sp, f.proj) }, f.pull, true},
		{"shared memory", func(slug, body string) { f.write(dir, slug, body) },
			func(slug string) string { return filepath.Join(dir, slug+".md") },
			func(slug string) string { return f.srv.field(team.Id, f.prefix+slug, "body") },
			func() error { return pushSharedMemory(f.c, st, f.proj) },
			func() { pullSharedMemory(f.c, st, f.proj) }, false},
		{"config", func(slug, body string) {
			if err := os.MkdirAll(filepath.Dir(conf(slug)), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(conf(slug), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}, conf,
			func(slug string) string { return f.srv.field("private", configId("skills/demo/"+slug+".md"), "body") },
			func() error { return pushConfig(f.c, f.sp) },
			func() {
				if _, err := pullConfig(f.c, f.sp); err != nil {
					t.Fatal(err)
				}
			}, true},
	}
}

// A push can store records without this machine learning about it. What the
// user does to those files next must survive the following pull.
func TestLostPushOutcomeKeepsLaterChanges(t *testing.T) {
	slug := func(i int) string { return fmt.Sprintf("note-%02d", i) }
	for _, failure := range []string{"no answer", "no read after it", "interrupted", "crash"} {
		files := 5
		if failure == "interrupted" {
			files = upsertMaxDocs + 5 // the first batch is stored, the second is not
		}
		for kind := range 3 {
			for step := range 6 {
				then, pushFirst := []string{"reverted", "edited", "removed"}[step/2], step%2 == 1
				f := newMemoryFixture(t)
				k := syncedKinds(t, f)[kind]
				t.Run(fmt.Sprintf("%s/%s/%s/push first %t", failure, k.name, then, pushFirst), func(t *testing.T) {
					if then == "removed" && !k.deletesRecord {
						t.Skip("removing the file does not remove the record")
					}
					// One new file has no earlier version anywhere.
					for i := range files - 1 {
						k.write(slug(i), "v1")
					}
					if err := k.push(); err != nil {
						t.Fatal(err)
					}
					for i := range files {
						k.write(slug(i), "v2")
					}
					state := map[string][]byte{}
					switch failure {
					case "no answer":
						f.srv.noAnswer = true
					case "no read after it":
						f.srv.noReadsAt = f.srv.batches + 1
					case "interrupted":
						f.srv.breakAt = f.srv.batches + 2
					case "crash": // nothing after the request happens
						f.srv.noAnswer = true
						f.srv.onUpsert = func() {
							found, _ := filepath.Glob(filepath.Join(stateDir(), "sync", "*.json"))
							for _, p := range found {
								state[p], _ = os.ReadFile(p)
							}
						}
					}
					if err := k.push(); err == nil {
						t.Fatal("the failure must be reported")
					}
					for p, b := range state {
						if err := os.WriteFile(p, b, 0o644); err != nil {
							t.Fatal(err)
						}
					}
					f.srv.noAnswer, f.srv.noReadsAt, f.srv.noReads, f.srv.breakAt, f.srv.onUpsert = false, 0, false, 0, nil

					want := map[string]string{"reverted": "v1", "edited": "v3"}[then]
					changed := files
					if then == "removed" {
						changed = 2 // removing most of them at once is refused
					}
					for i := range changed {
						if want == "" {
							if err := os.Remove(k.path(slug(i))); err != nil {
								t.Fatal(err)
							}
						} else {
							k.write(slug(i), want)
						}
					}
					if pushFirst {
						if err := k.push(); err != nil {
							t.Fatal(err)
						}
						if got := k.remote(slug(0)); k.deletesRecord && got != want {
							t.Fatalf("the change did not go out with the next push: %q", got)
						}
					}
					k.pull()
					if err := k.push(); err != nil {
						t.Fatal(err)
					}
					k.pull()
					for i := range files {
						expect := want
						if i >= changed {
							expect = "v2"
						}
						b, _ := os.ReadFile(k.path(slug(i)))
						body := string(b)
						if at := strings.LastIndex(body, "---\n"); at >= 0 {
							body = body[at+4:]
						}
						if here, there := strings.TrimSpace(body), k.remote(slug(i)); here != expect || there != expect {
							t.Fatalf("%s: here %q, space %q, want %q", slug(i), here, there, expect)
						}
						if _, err := os.Stat(k.path(slug(i)) + ".conflict"); err == nil {
							t.Fatalf("%s: this machine's own write was treated as a conflict", slug(i))
						}
					}
				})
			}
		}
	}
}

// Another device can write between two syncs here. A push that had nothing
// to send for that note must not make its version look known.
func TestPushDoesNotHideAnotherDevicesEdit(t *testing.T) {
	for kind := range 3 {
		f := newMemoryFixture(t)
		k := syncedKinds(t, f)[kind]
		t.Run(k.name, func(t *testing.T) {
			k.write("note", "v1")
			k.write("other", "v1")
			if err := k.push(); err != nil {
				t.Fatal(err)
			}
			f.srv.editElsewhere("note", "from another device", 60)
			k.write("other", "v2")
			if err := k.push(); err != nil {
				t.Fatal(err)
			}
			k.write("note", "v2 written before the pull")
			k.pull()
			b, _ := os.ReadFile(k.path("note"))
			_, err := os.Stat(k.path("note") + ".conflict")
			if !strings.Contains(string(b), "from another device") || err != nil {
				t.Fatalf("want the newer edit and a copy of this one, got %q, %v", b, err)
			}
		})
	}
}

// The note of a write only explains that one write. Once its outcome is
// known, the same content coming from another device is that device's.
func TestSettledWritesAreForgotten(t *testing.T) {
	for kind := range 3 {
		f := newMemoryFixture(t)
		k := syncedKinds(t, f)[kind]
		read := func() string { b, _ := os.ReadFile(k.path("note")); return string(b) }
		t.Run(k.name+"/stored", func(t *testing.T) {
			for _, body := range []string{"v1", "v2"} {
				k.write("note", body)
				f.srv.noAnswer = body == "v2"
				if err := k.push(); (err != nil) != f.srv.noAnswer {
					t.Fatal(err)
				}
			}
			f.srv.noAnswer = false
			for i, body := range []string{"v3", "v2"} { // another device goes on, then back
				f.srv.editElsewhere("note", body, int64(60*(i+1)))
				k.pull()
				if !strings.Contains(read(), body) {
					t.Fatalf("want %s from the other device, got %q", body, read())
				}
				_ = os.Remove(k.path("note") + ".conflict")
			}
		})
		t.Run(k.name+"/refused", func(t *testing.T) {
			if !k.deletesRecord {
				t.Skip("removing the file does not remove the record")
			}
			k.write("other", "keeps the folder")
			id := f.prefix + "fresh"
			if k.name == "config" {
				id = configId("skills/demo/fresh.md")
			}
			f.srv.reject[id] = true
			k.write("fresh", "same text")
			if err := k.push(); err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(k.path("fresh")); err != nil {
				t.Fatal(err)
			}
			delete(f.srv.reject, id)
			f.srv.rows["private"][id] = f.srv.refused[id] // another device adds it
			k.pull()
			if err := k.push(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(k.path("fresh")); err != nil || k.remote("fresh") != "same text" {
				t.Fatalf("another device's file was removed: %v, space %q", err, k.remote("fresh"))
			}
		})
	}
}

func TestShareReportsAFinishedMoveOnce(t *testing.T) {
	f := newMemoryFixture(t)
	st, team, _ := f.team()
	f.write(f.dir, "note", "text")
	path := filepath.Join(f.dir, "note.md")
	item, err := parseMemFile(path, strings.TrimSuffix(f.prefix, ":"))
	if err != nil {
		t.Fatal(err)
	}
	// A folder in the way of the index file makes only the last step fail.
	if err := os.MkdirAll(filepath.Join(f.dir, "MEMORY.md", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	read, write, _ := os.Pipe()
	stdout := os.Stdout
	os.Stdout = write
	err = shareMemories(f.c, st, f.proj, strings.TrimSuffix(f.prefix, ":"), team, []shareItem{{item, path}}, []UpsertRecord{item.upsertRecord("me")}, true)
	os.Stdout = stdout
	_ = write.Close()
	out, _ := io.ReadAll(read)
	if err == nil || !strings.HasPrefix(err.Error(), "moved, but") || strings.Count(string(out), "\n") != 1 || !strings.Contains(string(out), "note moved to Team") {
		t.Fatalf("%v, printed %q", err, out)
	}
}

// Config attachments are uploaded before their records.
func TestConfigPushKeepsUnconfirmedFiles(t *testing.T) {
	f := newMemoryFixture(t)
	path := filepath.Join(currentTool().Home(), "skills", "demo", "logo.png")
	id := configId("skills/demo/logo.png")
	write := func(data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files := func() string {
		f.srv.mu.Lock()
		defer f.srv.mu.Unlock()
		var out []string
		for id := range f.srv.files {
			out = append(out, id)
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	tracked := func() string {
		t.Helper()
		ss, err := loadSyncState(configStateName())
		if err != nil {
			t.Fatal(err)
		}
		return ss.Records[id].Hash
	}
	write("one")
	if err := pushConfig(f.c, f.sp); err != nil || files() != "file-1" || tracked() != contentHash("one") {
		t.Fatalf("%v, files %q", err, files())
	}
	// Rejected: the stored record still names the first file.
	write("two")
	f.srv.reject[id] = true
	if err := pushConfig(f.c, f.sp); err != nil || files() != "file-1" || tracked() != contentHash("one") {
		t.Fatalf("rejected: %v, files %q", err, files())
	}
	// No answer: the space may name either file.
	f.srv.reject[id], f.srv.breakAt = false, 1
	if err := pushConfig(f.c, f.sp); err == nil || files() != "file-1 file-3" || tracked() != contentHash("one") {
		t.Fatalf("no answer: %v, files %q", err, files())
	}
	// The attachment itself fails: the edit must not count as synced.
	f.srv.breakAt, f.srv.noFiles = 0, true
	if err := pushConfig(f.c, f.sp); err != nil || tracked() != contentHash("one") {
		t.Fatalf("attachment failed: %v", err)
	}
	f.srv.noFiles = false
	if err := pushConfig(f.c, f.sp); err != nil || files() != "file-3 file-4" || tracked() != contentHash("two") {
		t.Fatalf("stored: %v, files %q", err, files())
	}
}
