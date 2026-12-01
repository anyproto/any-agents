package main

import (
	"fmt"
	"hash/fnv"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
)

// Each harness session has an animal. It marks the session's agent label
// in collab chats ("Claude 🦊 (alice)") and is the reaction the session
// puts on the newest message it has read: a read receipt. A member's
// sessions sign as one identity and a reaction slot is per identity and
// emoji, so a shared emoji would let one session's toggle remove
// another's. Animals carry no meaning, unlike 👀 or 👍 a human may add.
var animals = []string{
	"🦊", "🐙", "🦉", "🐝", "🦀", "🐢", "🐬", "🦁", "🐼", "🐨", "🐸", "🐧", "🦄", "🐳", "🦋", "🐌",
	"🦔", "🦒", "🦓", "🐘", "🦘", "🦩", "🦦", "🦥", "🦜", "🦚", "🐞", "🦈", "🐊", "🦇", "🐺", "🦌",
}

// animalPath caches a session's animal on this machine.
func animalPath(sid string) string {
	return filepath.Join(stateDir(), "animal", fileSafe(sid))
}

// sessionAnimal is the session's animal, chosen on first use and kept on
// the session object, where the member's other sessions see it taken.
// "" outside a session.
func sessionAnimal(c *Client, st *State, sid string) string {
	if sid == "" {
		return ""
	}
	if b, err := os.ReadFile(animalPath(sid)); err == nil {
		if a := strings.TrimSpace(string(b)); a != "" {
			return a
		}
	}
	a := allocateAnimal(c, st, sid)
	p := animalPath(sid)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = writePrivateFile(p, []byte(a))
	return a
}

// allocateAnimal takes the session object's animal (a resumed session, or
// one whose cache is gone), else one no other active session of the
// member holds.
func allocateAnimal(c *Client, st *State, sid string) string {
	sp := st.private()
	if sp == nil || !sp.has("session") || sp.prop("session", "animal") == "" {
		return pickAnimal(sid, nil)
	}
	t, prop := sp.owner("session"), sp.prop("session", "animal")
	row := sessionById(c, sp, sid)
	if row != nil {
		if a := strOf(row, t, prop); a != "" {
			return a
		}
	}
	// The most recently touched active sessions: one that crashed stays
	// active and sinks out of this window instead of holding its animal.
	taken := map[string]bool{}
	rows, _ := c.QueryObjects(sp.Id, Query{
		Filter: bundleFilter(sp, "session", map[string]any{propPath(sp, "session", "status"): map[string]any{"$in": []string{"active"}}}),
		Sort:   []string{"-modifiedAt"}, Limit: len(animals),
	})
	for _, r := range rows {
		if strOf(r, t, sp.prop("session", "sessionId")) != sid {
			taken[strOf(r, t, prop)] = true
		}
	}
	a := pickAnimal(sid, taken)
	if row != nil {
		id, _ := row["id"].(string)
		_ = c.SetProperties(sp.Id, id, t, props(sp, "session", map[string]any{"animal": a}))
	}
	return a
}

// pickAnimal is the first animal not taken, starting at one the session
// id picks; when every one is taken, that one.
func pickAnimal(sid string, taken map[string]bool) string {
	h := fnv.New32a()
	h.Write([]byte(sid))
	start := int(h.Sum32() % uint32(len(animals)))
	for i := range animals {
		if a := animals[(start+i)%len(animals)]; !taken[a] {
			return a
		}
	}
	return animals[start]
}

// reactors lists the identities that reacted to m with emoji.
func reactors(m map[string]any, emoji string) []string {
	r, _ := m["reactions"].(map[string]any)
	by, _ := r[emoji].(map[string]any)
	var out []string
	for id := range by {
		out = append(out, id)
	}
	sort.Strings(out)
	return out
}

func reacted(m map[string]any, emoji, identity string) bool {
	return contains(reactors(m, emoji), identity)
}

// reactionLine renders m's reactions as "🦊 [A1b2c3d4]; 👍 [A1b2c3d4] [B…]",
// "" without any. Emoji keys are free text another member chose, so they
// lose newlines and brackets like names do.
func reactionLine(m map[string]any, tag func(string) string) string {
	r, _ := m["reactions"].(map[string]any)
	var emojis []string
	for e := range r {
		emojis = append(emojis, e)
	}
	sort.Strings(emojis)
	var parts []string
	for _, e := range emojis {
		ids := reactors(m, e)
		if len(ids) == 0 {
			continue
		}
		s := plainName(e)
		for _, id := range ids {
			s += " " + tag(id)
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "; ")
}

// Read receipt: the message carrying the session's animal in a collab,
// "<message id>\t<creation version>".
func receiptPath(objectId, sid string) string {
	return filepath.Join(stateDir(), "collab", objectId+"."+fileSafe(sid)+".read")
}

func loadReceipt(objectId, sid string) (msgId, ver string) {
	b, err := os.ReadFile(receiptPath(objectId, sid))
	if err != nil {
		return "", ""
	}
	f := strings.SplitN(strings.TrimSpace(string(b)), "\t", 2)
	if len(f) < 2 {
		return "", ""
	}
	return f[0], f[1]
}

func saveReceipt(objectId, sid, msgId, ver string) {
	p := receiptPath(objectId, sid)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	_ = writePrivateFile(p, []byte(msgId+"\t"+ver))
}

// receiptTarget is the newest message the session did not write, when it
// is newer than the one carrying the receipt: an edit of an older
// message never moves the receipt back. Messages are in creation order.
func receiptTarget(msgs []map[string]any, own ownPosts, identity, receiptVer string) map[string]any {
	for i := len(msgs) - 1; i >= 0; i-- {
		if own.wrote(msgs[i], identity) {
			continue
		}
		if verOf(msgs[i]) > receiptVer {
			return msgs[i]
		}
		return nil
	}
	return nil
}

// markRead moves the session's animal onto the newest message the agent
// was shown, so whoever wrote it knows an agent read it. Only a party to
// the collab marks: a member reading an open request has not taken it
// on. Best effort: a failure leaves the chat as it was.
func markRead(c *Client, st *State, sp *Space, id string, row map[string]any, msgs []map[string]any) {
	sid := currentSessionId()
	if sid == "" || row == nil || !contains(collabParties(sp, row), st.me()) {
		return
	}
	defer lockReceipts(id)()
	prevId, prevVer := loadReceipt(id, sid)
	m := receiptTarget(msgs, ownPostsOf(id, sid), st.Identity, prevVer)
	if m == nil {
		return
	}
	animal := sessionAnimal(c, st, sid)
	// The reaction API toggles, so the slot is read fresh and a set one
	// is left alone: msgs may predate a toggle that never got recorded.
	cur, err := c.QueryRecords(sp.Id, id, "chat_messages", map[string]any{"id": msgIdOf(m)}, nil, 1)
	if err != nil || len(cur) != 1 {
		return
	}
	if !reacted(cur[0], animal, st.Identity) {
		if err := c.ChatReact(sp.Id, id, msgIdOf(m), animal); err != nil {
			fmt.Fprintf(os.Stderr, "any-agents: read receipt not posted: %v\n", err)
			return
		}
	}
	saveReceipt(id, sid, msgIdOf(m), verOf(m))
	if prevId == "" || prevId == msgIdOf(m) {
		return
	}
	prev, err := c.QueryRecords(sp.Id, id, "chat_messages", map[string]any{"id": prevId}, nil, 1)
	if err == nil && len(prev) == 1 && reacted(prev[0], animal, st.Identity) {
		_ = c.ChatReact(sp.Id, id, prevId, animal)
	}
}

// lockReceipts serializes receipt moves in one collab on this machine: a
// background wait and a show may hand over the same message at once, and
// two toggles would cancel out. No lock (an error) runs unserialized.
func lockReceipts(objectId string) (unlock func()) {
	p := filepath.Join(stateDir(), "collab", objectId+".receipt.lock")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return func() {}
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return func() {}
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}
}
