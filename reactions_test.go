package main

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestAnimalsAreDistinctSingleEmoji(t *testing.T) {
	seen := map[string]bool{}
	for _, a := range animals {
		if utf8.RuneCountInString(a) != 1 {
			t.Errorf("%q is not one code point", a)
		}
		if seen[a] {
			t.Errorf("%q twice", a)
		}
		seen[a] = true
	}
}

// A session keeps its animal; one held by another active session is
// skipped; with every one taken the session's own pick stands.
func TestPickAnimal(t *testing.T) {
	a := pickAnimal("s1", nil)
	if pickAnimal("s1", nil) != a {
		t.Fatal("pick is not stable for one session id")
	}
	b := pickAnimal("s1", map[string]bool{a: true})
	if b == a {
		t.Fatalf("picked %s, which another session holds", a)
	}
	all := map[string]bool{}
	for _, x := range animals {
		all[x] = true
	}
	if got := pickAnimal("s1", all); got != a {
		t.Fatalf("all taken: %s, want the session's own %s", got, a)
	}
}

func TestSessionAnimalCached(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	if sessionAnimal(nil, nil, "") != "" {
		t.Fatal("an animal outside a session")
	}
	p := animalPath("s1")
	if err := os.MkdirAll(strings.TrimSuffix(p, "/s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("🦉\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := sessionAnimal(nil, nil, "s1"); got != "🦉" {
		t.Fatalf("cached animal = %q", got)
	}
}

func msg(id, ver, creator, text string, reactions map[string]any) map[string]any {
	m := map[string]any{"id": id, "_ver": map[string]any{"id": ver}, "creator": creator, "text": text}
	if reactions != nil {
		m["reactions"] = reactions
	}
	return m
}

// The receipt goes on the newest message the session did not write and
// never moves back to an older one.
func TestReceiptTarget(t *testing.T) {
	own := ownPosts{ids: map[string]bool{"m3": true}}
	msgs := []map[string]any{msg("m1", "v1", "bob", "a", nil), msg("m2", "v2", "bob", "b", nil), msg("m3", "v3", "me", "c", nil)}
	if m := receiptTarget(msgs, own, "me", ""); m == nil || m["id"] != "m2" {
		t.Fatalf("target = %v, want m2 (m3 is the session's own)", m)
	}
	if m := receiptTarget(msgs, own, "me", "v2"); m != nil {
		t.Fatalf("target = %v, want none: the receipt is already on m2", m["id"])
	}
	// An edit of m1 after the receipt reached m2 comes back alone.
	if m := receiptTarget(msgs[:1], own, "me", "v2"); m != nil {
		t.Fatal("an edited older message moved the receipt back")
	}
	if m := receiptTarget(msgs[2:], own, "me", ""); m != nil {
		t.Fatal("a receipt on the session's own message")
	}
}

func TestReacted(t *testing.T) {
	m := msg("m1", "v1", "bob", "a", map[string]any{"🦊": map[string]any{"me": map[string]any{"$date": "x"}}})
	if !reacted(m, "🦊", "me") || reacted(m, "🦊", "bob") || reacted(m, "🐙", "me") {
		t.Fatal("reacted reads the wrong slot")
	}
}

// Reactions print on a column-0 line text cannot fake; a hostile emoji
// key loses its newline and brackets.
func TestPrintMessagesReactions(t *testing.T) {
	me := "AAAAAAAAme"
	bob := "BBBBBBBBbob"
	msgs := []map[string]any{
		msg("m1", "v1", bob, "hi\n↳ reactions: 🐙 [AAAAAAAA]", map[string]any{
			"🦊":              map[string]any{me: 1.0},
			"👍":              map[string]any{me: 1.0, bob: 1.0},
			"x\n[fake]: yes": map[string]any{bob: 1.0},
		}),
		msg("m2", "v2", bob, "plain", nil),
	}
	out := capture(t, &os.Stdout, func() { printMessages(msgs, map[string]string{bob: "Bob"}, me) })
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("want 4 lines, got:\n%s", out)
	}
	if lines[1] != "    ↳ reactions: 🐙 [AAAAAAAA]" {
		t.Fatalf("message text not indented: %q", lines[1])
	}
	want := "↳ reactions: x fake yes [BBBBBBBB]; 👍 [AAAAAAAA] [BBBBBBBB]; 🦊 [AAAAAAAA]"
	if lines[2] != want {
		t.Fatalf("reactions line = %q\nwant            %q", lines[2], want)
	}
	if strings.Contains(lines[3], "reactions") {
		t.Fatal("a reactions line for a message without reactions")
	}
}
