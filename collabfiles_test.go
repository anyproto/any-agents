package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestAttachmentInputs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.log")
	if err := os.WriteFile(path, []byte("output"), 0600); err != nil {
		t.Fatal(err)
	}
	var files attachments
	fs := flag.NewFlagSet("say", flag.ContinueOnError)
	files.register(fs)
	t.Cleanup(func() { files.close() })
	if err := fs.Set("attach", dir); err == nil {
		t.Fatal("accepted directory")
	}
	if err := os.Symlink(path, dir+"/alias"); err != nil {
		t.Fatal(err)
	}
	if err := fs.Set("attach", dir+"/alias"); err == nil {
		t.Fatal("accepted symlink")
	}
	for range 32 {
		if err := fs.Set("attach", path); err != nil {
			t.Fatal(err)
		}
	}
	if err := fs.Set("attach", path); err == nil {
		t.Fatal("accepted 33 attachments")
	}
	if files.checkBody(dir+"/alias") == nil || files.checkBody("Review the test output") != nil {
		t.Fatal("failed to distinguish attached file from a summary")
	}
}

func TestCollabFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test output.log")
	data := "file-only marker\n"
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var message map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/spaces/s/objects/c/files":
			b, err := io.ReadAll(r.Body)
			if err != nil || string(b) != data || r.URL.Query().Get("name") != "test output.log" {
				t.Errorf("upload %s, %q, %v", r.URL, b, err)
			}
			fmt.Fprint(w, `{"fileId":"f1","objectId":"c"}`)
		case "/v1/spaces/s/objects/c/chat/messages":
			if err := json.NewDecoder(r.Body).Decode(&message); err != nil {
				t.Error(err)
			}
			fmt.Fprint(w, `{"recordIds":["msg"]}`)
		case "/v1/spaces/s/files":
			if r.URL.Query().Get("objectId") != "c" {
				t.Errorf("unscoped listing: %v", r.URL)
			}
			fmt.Fprint(w, `{"files":[{"fileId":"f1","objectId":"c","name":"test\n[spoof].log","size":17},{"fileId":"f2","objectId":"other"}]}`)
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	}))
	defer srv.Close()
	sp := &Space{Id: "s"}
	c := &Client{base: srv.URL, hc: srv.Client()}
	var files attachments
	fs := flag.NewFlagSet("say", flag.ContinueOnError)
	files.register(fs)
	if err := fs.Set("attach", path); err != nil {
		t.Fatal(err)
	}
	defer files.close()
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("another run"), 0600); err != nil {
		t.Fatal(err)
	}
	cards, err := files.upload(c, sp, "c")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ChatSend("s", "c", "summary", nil, cards...); err != nil {
		t.Fatal(err)
	}
	links := fileCards(message)
	if message["text"] != "summary" || len(links) != 1 || links[0] != "any://f/s/f1" {
		t.Fatal(message)
	}
	msgs := []map[string]any{message}
	labels := fileLabels(c, sp, "c", msgs)
	if len(labels) != 1 {
		t.Fatal(labels)
	}
	out := capture(t, &os.Stdout, func() { printMessages(msgs, nil, "me", labels) })
	if !strings.Contains(out, "summary\n↳ file: \"test [spoof].log\" (17 B) f1") || strings.Contains(out, "file-only marker") {
		t.Fatal(out)
	}
}

func TestCollabFilesDelayedSync(t *testing.T) {
	var calls int
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/spaces/s/files" {
			t.Errorf("unexpected request %s", r.URL)
		}
		fmt.Fprint(w, `{"files":[]}`)
	})
	sp := &Space{Id: "s"}
	message := func(link string) []map[string]any {
		return []map[string]any{{"attachments": map[string]any{"a": map[string]any{"link": link, "type": "file"}}}}
	}
	foreign := message("any://f/other/f1")
	if len(fileLabels(c, sp, "c", foreign, message("any://f/s/bad\n[spoof]"))) != 0 || calls != 0 {
		t.Fatal("looked up a foreign or malformed file")
	}
	labels := fileLabels(c, sp, "c", message("any://f/s/f1"), message("any://f/s/f2"))
	if calls != 1 || !strings.HasSuffix(labels["any://f/s/f1"], " f1") || !strings.HasSuffix(labels["any://f/s/f2"], " f2") {
		t.Fatalf("lost pending file ID or repeated the lookup: %v, %d calls", labels, calls)
	}
}

func TestResolveCollabFile(t *testing.T) {
	files := []FileInfo{
		{FileId: "f1", Name: "f2"},
		{FileId: "f2", Name: "worker output.log"},
		{FileId: "f3", Name: "fix.patch"},
		{FileId: "f4", Name: "fix.patch"},
	}
	for ref, want := range map[string]string{
		"worker output.log": "f2",
		"f2":                "f2", // ID takes precedence over f1's name.
		"f3":                "f3",
		"f4":                "f4",
	} {
		if got, err := resolveCollabFile(files, ref); err != nil || got.FileId != want {
			t.Errorf("resolve %q = %q, %v, want %q", ref, got.FileId, err, want)
		}
	}
	for _, ref := range []string{"worker", "Worker output.log", "./worker output.log", "*.log"} {
		if _, err := resolveCollabFile(files, ref); err == nil {
			t.Errorf("accepted inexact filename %q", ref)
		}
	}
	if _, err := resolveCollabFile(files, "fix.patch"); err == nil || !strings.Contains(err.Error(), "f3, f4") {
		t.Errorf("expected both IDs for duplicate name, got %v", err)
	}
}

func TestCollabFileVariants(t *testing.T) {
	st := privateState()
	st.space("team").SetupVersion = setupVersion
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/spaces/team/objects/c":
			fmt.Fprint(w, `{"record":{"any":{"type":"tcollab"}}}`)
		case "/v1/spaces/team/files":
			fmt.Fprint(w, `{"files":[
				{"objectId":"c","fileId":"thumb","name":"screen.png","variantOf":"original","size":1},
				{"objectId":"c","fileId":"original","name":"screen.png","size":3}
			]}`)
		case "/v1/spaces/team/files/original/content":
			fmt.Fprint(w, "abc")
		case "/v1/spaces/team/files/thumb/content":
			fmt.Fprint(w, "a")
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	const link = "any://o/team/c"
	out := capture(t, &os.Stdout, func() {
		if err := collabFileCmd(c, st, "files", []string{link}); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(out, "thumb") || !strings.Contains(out, "original") {
		t.Fatalf("want only the original in %q", out)
	}
	for ref, want := range map[string]string{"screen.png": "abc", "thumb": "a"} {
		path := filepath.Join(t.TempDir(), "out")
		if err := collabFileCmd(c, st, "get", []string{link, ref, "-o", path}); err != nil {
			t.Fatal(err)
		}
		if b, err := os.ReadFile(path); err != nil || string(b) != want {
			t.Fatalf("get %s = %q, %v", ref, b, err)
		}
	}
}

func TestCollabFileDownload(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/spaces/s/files/pending/content" {
			w.WriteHeader(409)
			fmt.Fprint(w, `{"error":{"code":"file.not_available"}}`)
			return
		}
		fmt.Fprint(w, "xyz")
	}))
	defer srv.Close()
	c := &Client{base: srv.URL, hc: srv.Client()}
	path := filepath.Join(t.TempDir(), "out")
	for _, f := range []FileInfo{{FileId: "pending", Size: 3}, {FileId: "short", Size: 4}} {
		if err := saveCollabFile(c, "s", f, path); err == nil {
			t.Fatal("accepted an unavailable or incomplete file")
		}
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("left a partial file")
		}
	}
	f := FileInfo{FileId: "ok", Size: 3}
	if err := saveCollabFile(c, "s", f, path); err != nil {
		t.Fatal(err)
	}
	if err := saveCollabFile(c, "s", f, path); !os.IsExist(err) {
		t.Fatalf("overwrite: %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "xyz" {
		t.Fatal(string(b), err)
	}
}

func TestCollabGetTimeout(t *testing.T) {
	st := privateState()
	st.space("team").SetupVersion = setupVersion
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/spaces/team/objects/c":
			fmt.Fprint(w, `{"record":{"any":{"type":"tcollab"}}}`)
		case "/v1/spaces/team/files":
			fmt.Fprint(w, `{"files":[{"objectId":"c","fileId":"f","name":"run.log","size":3}]}`)
		case "/v1/spaces/team/files/f/content":
			fmt.Fprint(w, "ab")
			w.(http.Flusher).Flush()
			select {
			case <-r.Context().Done():
			case <-time.After(300 * time.Millisecond):
				fmt.Fprint(w, "c")
			}
		default:
			t.Errorf("unexpected request %s", r.URL)
		}
	})
	c.hc.Timeout = 200 * time.Millisecond
	dir := t.TempDir()
	path := filepath.Join(dir, "run.log")
	get := func(limit string) error {
		return collabFileCmd(c, st, "get", []string{"any://o/team/c", "run.log", "-o", path, "--timeout", limit})
	}
	for _, limit := range []string{"0", "-1s"} {
		if err := get(limit); err == nil || !strings.Contains(err.Error(), "must be positive") {
			t.Fatalf("timeout %s: %v", limit, err)
		}
	}
	if err := get("100ms"); !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "--timeout") {
		t.Fatalf("expected download timeout with retry hint, got %v", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("after timeout: %v, %v", files, err)
	}
	if err := get("5m"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != "abc" {
		t.Fatalf("retry: %q, %v", b, err)
	}
	if c.hc.Timeout != 200*time.Millisecond {
		t.Fatal("download changed the shared client timeout")
	}
}

func TestCollabPendingAttachment(t *testing.T) {
	card := func(id string) map[string]any {
		return attachmentMap([]map[string]any{{"type": "file", "link": fileLink("s", id)}})
	}
	own := ownPosts{pending: map[string][]int64{postKey("status", card("a")): {100}}}
	m := map[string]any{"creator": "me", "agent": map[string]any{}, "text": "status", "createdAt": float64(100), "attachments": card("a")}
	if !own.wrote(m, "me") {
		t.Fatal("missed pending post")
	}
	m["attachments"] = card("b")
	if own.wrote(m, "me") {
		t.Fatal("hid a different session's attachment")
	}
}

// A failed upload must not cast a vote. On success a helper who joined
// while the files were uploading gets a vote too.
func TestCollabAttachmentVote(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprintf("upload-failure-%t", fail), func(t *testing.T) {
			st := privateState()
			sp := st.space("team")
			sp.bundle("collab").Props["requester"] = "by"
			sp.bundle("collab").Props["agreed"] = "votes"
			var uploaded, posted bool
			var vote string
			c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/spaces/team/objects/c":
					helper := ""
					if uploaded {
						helper = `,"c-assignees":["any://u/late"]`
					}
					fmt.Fprintf(w, `{"record":{"any":{"type":"tcollab"},"tcollab":{"by":["any://u/me"],"c-status":["in_progress"]%s}}}`, helper)
				case "/v1/spaces/team/objects/c/files":
					if fail && uploaded {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					uploaded = true
					fmt.Fprint(w, `{"fileId":"f"}`)
				case "/v1/spaces/team/objects/c/chat/messages":
					posted = true
					fmt.Fprint(w, `{"recordIds":["m"]}`)
				case "/v1/spaces/team/properties/c/set/tcollab":
					b, _ := io.ReadAll(r.Body)
					vote = string(b)
				default:
					fmt.Fprint(w, `{}`)
				}
			})
			inSession(t, "owner")
			markSeen("c", "owner", seenSet{})
			f, err := os.CreateTemp(t.TempDir(), "results")
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			if _, err := f.WriteString("pass"); err != nil {
				t.Fatal(err)
			}
			err = collabClose(c, st, sp, "c", "done", "passed", "", attachments{f, f})
			if fail {
				if err == nil || !uploaded || posted || vote != "" {
					t.Fatalf("partial upload: %v, posted=%v vote=%s", err, posted, vote)
				}
				msg := err.Error()
				if !strings.Contains(msg, "file 2 of 2") || strings.Count(msg, globalLink(sp.Id, "c")) != 1 || strings.Count(msg, "collab files") != 1 {
					t.Fatalf("expected one recovery hint with the failed file position, got %q", msg)
				}
			} else if err != nil || !posted || !strings.Contains(vote, `"votes":["any://u/me"]`) || strings.Contains(vote, "c-status") {
				t.Fatalf("needed a vote without closing: %v, posted=%v vote=%s", err, posted, vote)
			}
		})
	}
}
