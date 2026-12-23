package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, file, content string) string {
	t.Helper()
	name := filepath.Join(dir, file)
	if err := os.WriteFile(name, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	return name
}

func snapshot(t *testing.T, src, dst, plan string) []string {
	t.Helper()
	var inv, log bytes.Buffer
	if err := run([]string{"inventory", write(t, src, "plan", plan), src}, &inv, &log); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(inv.Bytes()))
	if !strings.Contains(log.String(), digest) {
		t.Fatal("wrong inventory digest")
	}
	return []string{"verify", write(t, dst, "inventory", inv.String()), dst, digest, "replacement"}
}

const plan = `{"source":"origin","sessions":[
	{"key":"complete","harness":"codex","id":"a","branch":"main","revision":2},
	{"key":"partial","harness":"codex","id":"a","branch":"fork","revision":2,
	 "gaps":[{"start":3,"end":9,"reason":"metadata-only"}]}
]}`

func TestVerify(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	write(t, src, "complete.jsonl", "abcdef")
	write(t, src, "partial.jsonl", "abcHIDDENdef")
	args := snapshot(t, src, dst, plan)
	write(t, src, "partial.jsonl", "abcSECRETdef")
	if again := snapshot(t, src, dst, plan); again[3] != args[3] {
		t.Fatal("excluded bytes influenced inventory")
	}
	var out bytes.Buffer
	if err := run(args, &out, io.Discard); err == nil || !strings.Contains(out.String(), "2 failed") {
		t.Fatal("must count even sessions missing from the index", out.String())
	}

	const complete = "wrote complete.jsonl (6 bytes, source=Owner archive, rev=2, gaps=0)\n"
	const partial = "gap: bytes [3, 9) (metadata-only)\nwrote partial.jsonl (6 bytes, source=Owner archive, rev=2, gaps=1)\n"
	write(t, dst, "complete.jsonl", "abcdef")
	write(t, dst, "complete.log", complete)
	write(t, dst, "partial.jsonl", "abcdef")
	write(t, dst, "partial.log", partial)
	out.Reset()
	if err := run(args, &out, io.Discard); err != nil || !strings.Contains(out.String(), "1 intact, 1 expected partial, 0 failed") {
		t.Fatal(err, out.String())
	}
	for _, tc := range []struct{ file, bad, good, want string }{
		{"complete.log", strings.ReplaceAll(complete, "Owner archive", "Agents"), complete, "CLI output"},
		{"complete.log", strings.ReplaceAll(complete, "rev=2", "rev=1"), complete, "CLI output"},
		{"partial.log", strings.ReplaceAll(partial, "[3, 9)", "[2, 8)"), partial, "CLI output"},
		{"partial.log", strings.ReplaceAll(partial, "metadata-only", "missing_segment"), partial, "CLI output"},
		{"partial.jsonl", "abcdefEXTRA", "abcdef", "expected 6"},
		{"partial.jsonl", "abcd", "abcdef", "read [9,12)"},
		{"partial.jsonl", "abcdeg", "abcdef", "digest mismatch at source bytes [9,12)"},
	} {
		write(t, dst, tc.file, tc.bad)
		out.Reset()
		if err := run(args, &out, io.Discard); err == nil || !strings.Contains(out.String(), tc.want) {
			t.Errorf("expected %q, got %v and %q", tc.want, err, out.String())
		}
		write(t, dst, tc.file, tc.good)
	}
	args[4] = "origin"
	if err := run(args, io.Discard, io.Discard); err == nil {
		t.Fatal("accepted the same declared device")
	}
	args[4] = "replacement"
	write(t, dst, "inventory", plan)
	if err := run(args, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "pre-loss digest") {
		t.Fatal("accepted modified inventory", err)
	}
}

func TestRejectInvalidPlans(t *testing.T) {
	src := t.TempDir()
	write(t, src, "complete.jsonl", "abcdef")
	write(t, src, "partial.jsonl", "abcHIDDENdef")
	for _, input := range []string{
		`{"source":"origin","sessions":[]}`,
		plan + plan,
		strings.Replace(plan, "fork", "main", 1),
		strings.Replace(plan, "partial", "complete", 1),
		strings.Replace(plan, "partial", "../outside", 1),
		strings.Replace(plan, `"end":9`, `"end":13`, 1),
		strings.Replace(plan, `"end":9`, `"end":3`, 1),
		strings.Replace(plan, `"gaps":[`, `"gaps":[{"start":1,"end":4,"reason":"metadata-only"},`, 1),
	} {
		if err := run([]string{"inventory", write(t, src, "plan", input), src}, io.Discard, io.Discard); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}

func TestLeadingAndTrailingGaps(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	write(t, src, "edges.jsonl", "xxabczz")
	args := snapshot(t, src, dst, `{"source":"origin","sessions":[
		{"key":"edges","harness":"claude","id":"edges","branch":"main","revision":1,
		 "gaps":[{"start":0,"end":2,"reason":"metadata-only"},{"start":5,"end":7,"reason":"metadata-only"}]}]}`)
	write(t, dst, "edges.jsonl", "abc")
	write(t, dst, "edges.log", "gap: bytes [0, 2) (metadata-only)\n"+
		"gap: bytes [5, 7) (metadata-only)\n"+
		"wrote edges.jsonl (3 bytes, source=Owner archive, rev=1, gaps=2)\n")
	var out bytes.Buffer
	if err := run(args, &out, io.Discard); err != nil {
		t.Fatal(err, out.String())
	}
}

func TestLargeRestore(t *testing.T) {
	if os.Getenv("ANY_CONNECT_TEST_LARGE_SESSION") != "1" {
		t.Skip("set ANY_CONNECT_TEST_LARGE_SESSION=1 for the 201 MiB case")
	}
	const size = 201 << 20
	src, dst := t.TempDir(), t.TempDir()
	for _, dir := range []string{src, dst} {
		if err := os.Truncate(write(t, dir, "large.jsonl", "synthetic"), size); err != nil {
			t.Fatal(err)
		}
	}
	args := snapshot(t, src, dst, `{"source":"origin","sessions":[
		{"key":"large","harness":"codex","id":"big","branch":"main","revision":1}]}`)
	write(t, dst, "large.log", fmt.Sprintf("wrote large.jsonl (%d bytes, source=Owner archive, rev=1, gaps=0)\n", size))
	var out bytes.Buffer
	if err := run(args, &out, io.Discard); err != nil {
		t.Fatal(err, out.String())
	}
	f, err := os.OpenFile(filepath.Join(dst, "large.jsonl"), os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("X"), size-1); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run(args, &out, io.Discard); err == nil || !strings.Contains(out.String(), "[209715200,210763776)") {
		t.Fatal("expected mismatch in block 51", err, out.String())
	}
}
