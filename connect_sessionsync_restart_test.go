package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Persist only the mock service's object directory and attachments. A new
// client and a new service must reconstruct the session without the original
// server, Agents page, source transcript, journal, spool or session cache.
func TestSessionSyncRestoreAfterRestart(t *testing.T) {
	const sid = "eval-probe-restore-restart"
	type archive struct {
		Objects     map[string]string
		Attachments map[string][]FileInfo
		Contents    map[string][]byte
	}
	isolate := func(t *testing.T) string {
		home := t.TempDir()
		t.Setenv("HOME", home)
		t.Setenv("ANY_AGENTS_HOME", filepath.Join(home, ".any-agents"))
		t.Setenv("ANY_DATA_DIR", filepath.Join(home, ".any"))
		t.Setenv("ANY_CONNECT_SEAT_ID", "eval-probe-seat")
		return home
	}
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "full")
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	image := filepath.Join(t.TempDir(), "archive.json")
	var source string
	var wanted int64
	digest := sha256.New()
	if !t.Run("upload", func(t *testing.T) {
		source = isolate(t)
		c, st, srv := newSyncTestServer(t)
		tx := filepath.Join(source, "chat.jsonl")
		f, err := os.Create(tx)
		if err != nil {
			t.Fatal(err)
		}
		dst := io.MultiWriter(f, digest)
		// Include failed calls, non-ASCII text and output spanning real segment boundaries.
		target := int64(5 << 20)
		if os.Getenv("ANY_CONNECT_TEST_LARGE_SESSION") == "1" {
			target = 201 << 20
		}
		log := strings.Repeat("retry: file busy … ", 4096)
		const exchange = `{"role":"user","text":"Run %d"}
{"role":"tool","exit":1,"output":"%s"}
{"role":"assistant","text":"Retry %d"}
`
		for turn := 0; wanted < target; turn++ {
			n, err := fmt.Fprintf(dst, exchange, turn, log, turn)
			if err != nil {
				t.Fatal(err)
			}
			wanted += int64(n)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		j, err := captureTranscriptCheckpoint(sid, tx, "github.com/team/repo", true)
		if err != nil {
			t.Fatal(err)
		}
		if j.SavedOffset != wanted || len(j.Segments) < 2 {
			t.Fatalf("captured %d/%d bytes in %d segments", j.SavedOffset, wanted, len(j.Segments))
		}
		if _, err := syncSessionJournalToOwnerArchive(c, st, j); err != nil {
			t.Fatal(err)
		}
		srv.mu.Lock()
		defer srv.mu.Unlock()
		for _, name := range srv.uploads {
			if !strings.HasPrefix(name, st.OwnerArchive+"/") {
				t.Fatalf("unexpected destination %q", name)
			}
		}
		b, err := json.Marshal(archive{srv.sidByObj, srv.objectFiles, srv.filesByID})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(image, b, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("uploaded %d bytes in %d segments", wanted, len(j.Segments))
	}) || source == "" {
		return
	}
	// The subtest's cleanup has now closed its server and removed its entire home.
	if _, err := os.Stat(source); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("source still present: %v", err)
	}
	isolate(t)
	c, st, srv := newSyncTestServer(t)
	if loadSessionSyncJournal(sid) != nil {
		t.Fatal("unexpected local journal")
	}
	b, err := os.ReadFile(image)
	if err != nil {
		t.Fatal(err)
	}
	var saved archive
	if err := json.Unmarshal(b, &saved); err != nil {
		t.Fatal(err)
	}
	srv.mu.Lock()
	srv.sidByObj, srv.objectFiles, srv.filesByID = saved.Objects, saved.Attachments, saved.Contents
	for oid, id := range saved.Objects {
		srv.sessBySID[id] = oid
	}
	ref := globalLink(st.OwnerArchive, srv.sessBySID[sid])
	srv.mu.Unlock()
	if row, err := lookupSession(c, st.private(), ref); err != nil || row != nil {
		t.Fatalf("expected no Agents page for owner link: %v, %v", row, err)
	}
	got, err := downloadSessionTranscript(c, st, ref, false)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(got.Data)
	if got.SourceSpace != ownerArchiveSpaceName || got.Revision != 1 || len(got.Gaps) != 0 || int64(len(got.Data)) != wanted || !bytes.Equal(sum[:], digest.Sum(nil)) {
		t.Fatalf("restore from %s revision %d with %d gaps and %d/%d bytes, sha256 %x", got.SourceSpace, got.Revision, len(got.Gaps), len(got.Data), wanted, sum)
	}

	// Exercise actual command routing where terminal exports are permitted.
	// Keep the large run to one full download.
	if wanted <= maxTranscriptArchiveBytes {
		t.Run("owner-link-cli", func(t *testing.T) {
			if err := checkReviewEnv(); err != nil {
				t.Skip("raw CLI export requires a human terminal")
			}
			st.private().MachineObjectId = "eval-probe-replacement"
			if err := st.save(); err != nil {
				t.Fatal(err)
			}
			previous := resolvedAddr
			resolvedAddr = strings.TrimPrefix(c.base, "http://")
			defer func() { resolvedAddr = previous }()
			out := filepath.Join(t.TempDir(), "export.jsonl")
			cmdSession([]string{"transcript", "-s", ref, "-o", out})
			data, err := os.ReadFile(out)
			if err != nil || !bytes.Equal(data, got.Data) {
				t.Fatalf("owner-only CLI export: %d bytes, %v", len(data), err)
			}
		})
	}
}
