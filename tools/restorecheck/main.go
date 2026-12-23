// Command restorecheck compares synthetic owner exports with a pre-loss inventory.
// It has no Connect client, credentials or ability to authorize an export.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
)

type inventory struct {
	Source   string    `json:"source"`
	Sessions []session `json:"sessions"`
}

type session struct {
	Key      string   `json:"key"`
	Harness  string   `json:"harness"`
	ID       string   `json:"id"`
	Branch   string   `json:"branch"`
	Revision int      `json:"revision"`
	Gaps     []gap    `json:"gaps,omitempty"`
	Bytes    int64    `json:"bytes,omitempty"`
	Hashes   []string `json:"sha256,omitempty"`
}

type gap struct {
	Start  int64  `json:"start"`
	End    int64  `json:"end"`
	Reason string `json:"reason"`
}

var label = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func main() {
	if err := run(os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out, log io.Writer) error {
	create := len(args) == 3 && args[0] == "inventory"
	if !create && !(len(args) == 5 && args[0] == "verify") {
		return errors.New("usage: restorecheck inventory PLAN DIR | restorecheck verify INVENTORY DIR SHA256 DESTINATION")
	}
	data, err := os.ReadFile(args[1])
	if err != nil {
		return err
	}
	if !create && args[3] != fmt.Sprintf("%x", sha256.Sum256(data)) {
		return errors.New("inventory differs from the pre-loss digest")
	}
	var inv inventory
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&inv); err != nil {
		return err
	}
	if dec.Decode(new(any)) != io.EOF || !label.MatchString(inv.Source) || len(inv.Sessions) == 0 {
		return errors.New("expected one inventory with a source label and at least one session")
	}
	if !create && (!label.MatchString(args[4]) || args[4] == inv.Source) {
		return errors.New("use a distinct destination label")
	}

	dir, err := os.OpenRoot(args[2])
	if err != nil {
		return err
	}
	defer dir.Close()
	type identity struct {
		harness, id, branch string
		revision            int
	}
	keys := make(map[string]bool)
	seen := make(map[identity]bool)
	var failures, partial int
	for i := range inv.Sessions {
		s := &inv.Sessions[i]
		id := identity{s.Harness, s.ID, s.Branch, s.Revision}
		if !label.MatchString(s.Key) || !label.MatchString(s.Harness) || strings.TrimSpace(s.ID) == "" ||
			strings.TrimSpace(s.Branch) == "" || s.Revision < 1 || keys[s.Key] || seen[id] {
			return fmt.Errorf("session %d has an invalid or duplicate key or identity", i+1)
		}
		keys[s.Key], seen[id] = true, true
		err := s.compare(dir, create)
		if create {
			if err != nil {
				return fmt.Errorf("%s: %w", s.Key, err)
			}
			continue
		}
		result := "matched"
		if err != nil {
			failures++
			result = "FAILED " + err.Error()
		} else if len(s.Gaps) > 0 {
			partial++
			result = "matched expected partial export"
		}
		fmt.Fprintf(out, "%s %s branch=%q rev=%d: %s\n", s.Key, s.Harness, s.Branch, s.Revision, result)
	}
	if create {
		b, err := json.MarshalIndent(inv, "", "  ")
		if err != nil {
			return err
		}
		b = append(b, '\n')
		if _, err := out.Write(b); err != nil {
			return err
		}
		fmt.Fprintf(log, "%d revisions, inventory sha256 %x\n", len(inv.Sessions), sha256.Sum256(b))
		return nil
	}
	fmt.Fprintf(out, "%s -> %s: %d intact, %d expected partial, %d failed. Device identity, isolation and retention require separate evidence.\n",
		inv.Source, args[4], len(inv.Sessions)-partial-failures, partial, failures)
	if failures > 0 {
		return errors.New("one or more exports failed verification")
	}
	return nil
}

// Hash independent 4 MiB blocks, splitting at every exclusion. The original
// has holes to skip. The export concatenates just the permitted ranges.
func (s *session) compare(dir *os.Root, create bool) error {
	f, err := dir.Open(s.Key + ".jsonl")
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if create {
		s.Bytes, s.Hashes = info.Size(), nil
	}
	if !info.Mode().IsRegular() || s.Bytes <= 0 {
		return errors.New("expected a regular transcript with positive source length")
	}

	var receipt strings.Builder
	var start, offset int64
	index := 0
	for i, g := range append(s.Gaps, gap{Start: s.Bytes}) {
		if g.Start < start || g.Start > s.Bytes {
			return errors.New("unordered or out-of-bounds gap")
		}
		for start < g.Start {
			size := min(int64(4<<20), g.Start-start)
			if create {
				offset = start
			}
			h := sha256.New()
			if _, err := io.CopyN(h, io.NewSectionReader(f, offset, size), size); err != nil {
				return fmt.Errorf("read [%d,%d): %w", start, start+size, err)
			}
			digest := fmt.Sprintf("%x", h.Sum(nil))
			if create {
				s.Hashes = append(s.Hashes, digest)
			} else if index >= len(s.Hashes) || s.Hashes[index] != digest {
				return fmt.Errorf("digest mismatch at source bytes [%d,%d)", start, start+size)
			}
			index++
			start += size
			offset += size
		}
		if i == len(s.Gaps) {
			break
		}
		if g.End <= g.Start || g.End > s.Bytes || !label.MatchString(g.Reason) {
			return errors.New("invalid gap extent or reason")
		}
		fmt.Fprintf(&receipt, "gap: bytes [%d, %d) (%s)\n", g.Start, g.End, g.Reason)
		start = g.End
	}
	if index == 0 || index != len(s.Hashes) {
		return errors.New("expected one digest per permitted block")
	}
	if create {
		return nil
	}
	if offset != info.Size() {
		return fmt.Errorf("expected %d exported bytes, found %d", offset, info.Size())
	}

	// Match the complete combined stderr/stdout of session transcript -o.
	// Never echo an untrusted export or its diagnostics.
	fmt.Fprintf(&receipt, "wrote %s.jsonl (%d bytes, source=Owner archive, rev=%d, gaps=%d)\n",
		s.Key, offset, s.Revision, len(s.Gaps))
	log, err := dir.Open(s.Key + ".log")
	if err != nil {
		return err
	}
	defer log.Close()
	got, err := io.ReadAll(io.LimitReader(log, int64(receipt.Len())+1))
	if err != nil || string(got) != receipt.String() {
		return errors.New("CLI output differs from expected owner source, length, revision or gaps")
	}
	return nil
}
