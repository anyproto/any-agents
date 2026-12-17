package main

import (
	"os"
	"strings"
	"testing"
)

// Every animal is distinct, fits the server's 64-byte emoji limit and
// is read back from an agent label as itself.
func TestAnimalsPalette(t *testing.T) {
	seen := map[string]bool{}
	for _, a := range animals {
		if a == "" || len(a) > 64 || strings.ContainsAny(a, " ()") {
			t.Errorf("%q is not a usable reaction", a)
		}
		if seen[a] {
			t.Errorf("%q twice", a)
		}
		seen[a] = true
		if got := labelAnimal(agentMsg("m", "v", "me", "Claude "+a+" (alice)")); got != a {
			t.Errorf("label with %q reads back %q", a, got)
		}
	}
}

// A session keeps its animal across collabs where it is free; a taken
// one is skipped; with every one taken there is none.
func TestPickAnimal(t *testing.T) {
	a := pickAnimal("s1", nil)
	if a == "" || pickAnimal("s1", nil) != a {
		t.Fatal("pick is not stable for one session id")
	}
	if b := pickAnimal("s1", map[string]bool{a: true}); b == a || b == "" {
		t.Fatalf("picked %q with %s taken", b, a)
	}
	all := map[string]bool{}
	for _, x := range animals {
		all[x] = true
	}
	if got := pickAnimal("s1", all); got != "" {
		t.Fatalf("all taken: %q, want none", got)
	}
}

func agentMsg(id, ver, creator, label string) map[string]any {
	m := msg(id, ver, creator, "t", nil)
	m["agent"] = map[string]any{"name": label, "done": true}
	return m
}

func TestLabelAnimal(t *testing.T) {
	for label, want := range map[string]string{
		"Claude 🦊 (alice)":   "🦊",
		"Claude (alice)":     "",
		"Codex (🦊 fan)":      "",
		"Claude 🐙 (🦊 alice)": "🐙",
	} {
		if got := labelAnimal(agentMsg("m", "v", "me", label)); got != want {
			t.Errorf("%q: %q, want %q", label, got, want)
		}
	}
	if labelAnimal(msg("m", "v", "me", "t", nil)) != "" {
		t.Error("an animal on a message without a label")
	}
}

// Taken in a collab: the identity's reactions and the labels of its
// agent messages the session did not write; other members do not count.
func TestShownAnimals(t *testing.T) {
	own := ownPosts{ids: map[string]bool{"m2": true}}
	chat := []map[string]any{
		agentMsg("m1", "v1", "me", "Claude 🐙 (alice)"),
		agentMsg("m2", "v2", "me", "Claude 🦊 (alice)"),
		agentMsg("m3", "v3", "bob", "Claude 🦉 (bob)"),
		msg("m4", "v4", "bob", "x", map[string]any{"🐢": map[string]any{"me": 1.0}, "🐝": map[string]any{"bob": 1.0}}),
	}
	got := shownAnimals(chat, "me", own)
	if !got["🐙"] || !got["🐢"] || got["🦊"] || got["🦉"] || got["🐝"] || len(got) != 2 {
		t.Fatalf("shown = %v, want 🐙 (a sibling's label) and 🐢 (my reaction)", got)
	}
	if !labelClash(chat, "🐙", "me", own) || labelClash(chat, "🦊", "me", own) {
		t.Fatal("labelClash: a sibling's label clashes, the session's own does not")
	}
}

// Sessions on one machine see each other's claims before they show.
func TestLocalClaims(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	saveReceipt("obj", "s1", receipt{Animal: "🦊"})
	saveReceipt("obj", "s2", receipt{Animal: "🐙", Msg: "m1", Ver: "v1", Stale: []string{"m0"}})
	saveReceipt("other", "s3", receipt{Animal: "🦉"})
	if got := localClaims("obj", "s1"); len(got) != 1 || !got["🐙"] {
		t.Fatalf("claims for s1 = %v, want only s2's 🐙", got)
	}
	if r := loadReceipt("obj", "s2"); r.Msg != "m1" || r.Ver != "v1" || len(r.Stale) != 1 {
		t.Fatalf("receipt round trip = %+v", r)
	}
}

func TestSetReacted(t *testing.T) {
	m := msg("m1", "v1", "bob", "a", nil)
	setReacted(m, "🦊", "me", false)
	setReacted(m, "🦊", "me", true)
	if !reacted(m, "🦊", "me") {
		t.Fatal("not set")
	}
	setReacted(m, "🦊", "me", false)
	if reacted(m, "🦊", "me") || len(m["reactions"].(map[string]any)) != 0 {
		t.Fatal("not cleared")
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
	out := capture(t, &os.Stdout, func() { printMessages(msgs, map[string]string{bob: "Bob"}, me, nil) })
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

// The e2e receipts test relies on its two owner sessions picking the
// same animal first; a palette change needs new ids there.
func TestE2ESessionsShareFirstPick(t *testing.T) {
	a := pickAnimal("e2e00004-4444-4444-8444-dddddddddddd", nil)
	if b := pickAnimal("e2e00005-5555-4555-8555-000000000257", nil); a != b {
		t.Fatalf("recS1 picks %s, recS2 %s: update recS2 in e2e/e2e_test.go", a, b)
	}
}
