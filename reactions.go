package main

import (
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Read receipts. In each collab a session has an animal: its agent label
// carries it ("Claude 🦊 (alice)") and the session reacts with it on the
// newest message it has read, moving the reaction forward as it reads
// on. A member's sessions sign as one identity and a reaction slot is
// per identity and emoji, toggled by the API, so two sessions sharing an
// animal in one collab would remove each other's receipts. The chat
// itself shows which animals the identity already uses there (labels and
// reactions), so a session claims one nobody shows. The palette is every
// animal in Unicode's emoji data up to 15.1 (body parts, traces and the
// microbe left out; newer ones still render as a blank box on many
// devices), in fully-qualified form, as an emoji picker sends them.
// Animals carry no meaning, unlike 👀 or 👍 a human may add.
var animals = []string{
	"🐵", "🐒", "🦍", "🦧", "🐶", "🐕", "🦮", "🐕‍🦺", "🐩", "🐺", "🦊", "🦝",
	"🐱", "🐈", "🐈‍⬛", "🦁", "🐯", "🐅", "🐆", "🐴", "🫎", "🫏", "🐎", "🦄",
	"🦓", "🦌", "🦬", "🐮", "🐂", "🐃", "🐄", "🐷", "🐖", "🐗", "🐏", "🐑",
	"🐐", "🐪", "🐫", "🦙", "🦒", "🐘", "🦣", "🦏", "🦛", "🐭", "🐁", "🐀",
	"🐹", "🐰", "🐇", "🐿️", "🦫", "🦔", "🦇", "🐻", "🐻‍❄️", "🐨", "🐼", "🦥",
	"🦦", "🦨", "🦘", "🦡", "🦃", "🐔", "🐓", "🐣", "🐤", "🐥", "🐦", "🐧",
	"🕊️", "🦅", "🦆", "🦢", "🦉", "🦤", "🦩", "🦚", "🦜", "🐦‍⬛", "🪿", "🐦‍🔥",
	"🐸", "🐊", "🐢", "🦎", "🐍", "🐲", "🐉", "🦕", "🦖", "🐳", "🐋", "🐬",
	"🦭", "🐟", "🐠", "🐡", "🦈", "🐙", "🪸", "🪼", "🦀", "🦞", "🦐", "🦑",
	"🦪", "🐌", "🦋", "🐛", "🐜", "🐝", "🪲", "🐞", "🦗", "🪳", "🕷️", "🦂",
	"🦟", "🪰", "🪱",
}

// receiptBudget bounds each server call of a receipt: it is best effort
// and must not hold back a wait whose reply is already in hand.
const receiptBudget = 3 * time.Second

// receipt is a session's state in one collab: its animal, the message
// carrying its reaction, and earlier messages whose reaction is still to
// be removed.
type receipt struct {
	Animal string   `json:"animal,omitempty"`
	Msg    string   `json:"msg,omitempty"`
	Ver    string   `json:"ver,omitempty"`
	Stale  []string `json:"stale,omitempty"`
}

func receiptPath(objectId, sid string) string {
	return filepath.Join(stateDir(), "collab", objectId+"."+fileSafe(sid)+".read")
}

func loadReceipt(objectId, sid string) receipt {
	var r receipt
	if b, err := os.ReadFile(receiptPath(objectId, sid)); err == nil {
		_ = json.Unmarshal(b, &r)
	}
	return r
}

func saveReceipt(objectId, sid string, r receipt) {
	p := receiptPath(objectId, sid)
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	b, _ := json.Marshal(r)
	_ = writePrivateFile(p, b)
}

// localClaims are the animals other sessions on this machine hold in the
// collab, shown in the chat or not yet.
func localClaims(objectId, sid string) map[string]bool {
	out := map[string]bool{}
	paths, _ := filepath.Glob(filepath.Join(stateDir(), "collab", objectId+".*.read"))
	for _, p := range paths {
		if p == receiptPath(objectId, sid) {
			continue
		}
		var r receipt
		if b, err := os.ReadFile(p); err == nil && json.Unmarshal(b, &r) == nil && r.Animal != "" {
			out[r.Animal] = true
		}
	}
	return out
}

// labelAnimal is the animal in an agent message's label, "" without one.
func labelAnimal(m map[string]any) string {
	a, _ := m["agent"].(map[string]any)
	name, _ := a["name"].(string)
	head, _, _ := strings.Cut(name, " (")
	for _, x := range animals {
		if strings.HasSuffix(head, " "+x) {
			return x
		}
	}
	return ""
}

// shownAnimals are the animals the identity shows in these messages:
// its reactions, and the labels of its agent messages the session did
// not write.
func shownAnimals(msgs []map[string]any, identity string, own ownPosts) map[string]bool {
	out := map[string]bool{}
	for _, m := range msgs {
		for _, a := range animals {
			if reacted(m, a, identity) {
				out[a] = true
			}
		}
		if creatorOf(m) == identity && !own.wrote(m, identity) {
			if a := labelAnimal(m); a != "" {
				out[a] = true
			}
		}
	}
	return out
}

// pickAnimal is the first animal not taken, starting at one the session
// id picks, so a session tends to keep one animal across collabs; ""
// when every one is taken.
func pickAnimal(sid string, taken map[string]bool) string {
	h := fnv.New32a()
	h.Write([]byte(sid))
	start := int(h.Sum32() % uint32(len(animals)))
	for i := range animals {
		if a := animals[(start+i)%len(animals)]; !taken[a] {
			return a
		}
	}
	return ""
}

// claimAnimal gives the session an animal in the collab, kept once
// claimed: one the identity shows nowhere in the chat and no other
// session here holds. The claim is saved before it shows, so a sibling
// session on this machine sees it. Callers hold lockReceipts.
func claimAnimal(c *Client, sp *Space, id, sid, identity string) (receipt, error) {
	r := loadReceipt(id, sid)
	if r.Animal != "" {
		return r, nil
	}
	chat, err := c.QueryRecordsAll(sp.Id, id, "chat_messages", nil, []string{"_ver.id"})
	if err != nil {
		return r, err
	}
	taken := shownAnimals(chat, identity, ownPostsOf(id, sid))
	for a := range localClaims(id, sid) {
		taken[a] = true
	}
	if r.Animal = pickAnimal(sid, taken); r.Animal != "" {
		saveReceipt(id, sid, r)
	}
	return r, nil
}

// collabAnimal is the session's animal in a collab for its agent label,
// claimed on first use; "" outside a session or when none is free.
func collabAnimal(c *Client, st *State, sp *Space, id string) string {
	sid := currentSessionId()
	if sid == "" {
		return ""
	}
	unlock, ok := lockReceipts(id)
	if !ok {
		return loadReceipt(id, sid).Animal
	}
	defer unlock()
	r, _ := claimAnimal(quickClient(c), sp, id, sid, st.Identity)
	return r.Animal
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

// setReacted records a reaction in a fetched message, so what is printed
// matches the chat after a receipt moved.
func setReacted(m map[string]any, emoji, identity string, on bool) {
	r, _ := m["reactions"].(map[string]any)
	if r == nil {
		if !on {
			return
		}
		r = map[string]any{}
		m["reactions"] = r
	}
	by, _ := r[emoji].(map[string]any)
	if on {
		if by == nil {
			by = map[string]any{}
			r[emoji] = by
		}
		by[identity] = true
		return
	}
	delete(by, identity)
	if len(by) == 0 {
		delete(r, emoji)
	}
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

// markRead moves the session's receipt onto the newest message handed to
// the agent, so whoever wrote it knows an agent read it, and updates
// msgs to match before they are printed. Only a party to the collab
// marks: a member reading an open request has not taken it on. Best
// effort, each call bounded by receiptBudget.
func markRead(c *Client, st *State, sp *Space, id string, row map[string]any, msgs []map[string]any) {
	sid := currentSessionId()
	if sid == "" || row == nil || !contains(collabParties(sp, row), st.me()) {
		return
	}
	unlock, ok := lockReceipts(id)
	if !ok {
		return
	}
	defer unlock()
	qc := quickClient(c)
	own := ownPostsOf(id, sid)
	r := loadReceipt(id, sid)
	if r.Animal != "" && labelClash(msgs, r.Animal, st.Identity, own) {
		// Another session of the member labels its messages with this
		// animal (a claim made elsewhere before this one showed). The
		// shared slot cannot tell the two apart, so this session takes
		// another and leaves the old reaction where it is.
		fmt.Fprintf(os.Stderr, "any-agents: another session of yours uses %s in this collab; this one takes another animal\n", r.Animal)
		r = receipt{}
		saveReceipt(id, sid, r)
	}
	m := receiptTarget(msgs, own, st.Identity, r.Ver)
	if m == nil {
		return
	}
	r, err := claimAnimal(qc, sp, id, sid, st.Identity)
	if err != nil || r.Animal == "" {
		return
	}
	// The reaction API toggles, so the slot is read fresh and a set one
	// is left alone: msgs may predate a toggle that never got recorded.
	cur, err := qc.QueryRecords(sp.Id, id, "chat_messages", map[string]any{"id": msgIdOf(m)}, nil, 1)
	if err != nil || len(cur) != 1 {
		return
	}
	if !reacted(cur[0], r.Animal, st.Identity) {
		if err := qc.ChatReact(sp.Id, id, msgIdOf(m), r.Animal); err != nil {
			fmt.Fprintf(os.Stderr, "any-agents: read receipt not posted: %v\n", err)
			return
		}
	}
	if r.Msg != "" && r.Msg != msgIdOf(m) {
		r.Stale = append(r.Stale, r.Msg)
	}
	r.Msg, r.Ver = msgIdOf(m), verOf(m)
	saveReceipt(id, sid, r) // the move holds even if a removal below fails
	removed := map[string]bool{}
	var left []string
	for _, old := range r.Stale {
		if clearReaction(qc, sp, id, old, r.Animal, st.Identity) {
			removed[old] = true
		} else {
			left = append(left, old)
		}
	}
	r.Stale = left
	saveReceipt(id, sid, r)
	for _, x := range msgs {
		switch {
		case msgIdOf(x) == r.Msg:
			setReacted(x, r.Animal, st.Identity, true)
		case removed[msgIdOf(x)]:
			setReacted(x, r.Animal, st.Identity, false)
		}
	}
}

// labelClash reports an agent message of the identity, not the
// session's own, labelled with the animal.
func labelClash(msgs []map[string]any, animal, identity string, own ownPosts) bool {
	for _, m := range msgs {
		if creatorOf(m) == identity && !own.wrote(m, identity) && labelAnimal(m) == animal {
			return true
		}
	}
	return false
}

// clearReaction removes the identity's animal from a message, true once
// it is gone (or the message is).
func clearReaction(c *Client, sp *Space, id, msgId, animal, identity string) bool {
	rows, err := c.QueryRecords(sp.Id, id, "chat_messages", map[string]any{"id": msgId}, nil, 1)
	if err != nil {
		return false
	}
	if len(rows) == 0 || !reacted(rows[0], animal, identity) {
		return true
	}
	return c.ChatReact(sp.Id, id, msgId, animal) == nil
}

// quickClient is c with every call bounded by receiptBudget.
func quickClient(c *Client) *Client {
	qc := *c
	qc.hc = &http.Client{Transport: c.hc.Transport, Timeout: receiptBudget}
	return &qc
}

// lockReceipts serializes receipt claims and moves in one collab on this
// machine: a background wait and a show may hand over the same message
// at once, and two toggles would cancel out.
func lockReceipts(objectId string) (unlock func(), ok bool) {
	return lockCollab(objectId, "receipt")
}

// lockCollab takes one of a collab's locks on this machine. It gives up
// after receiptBudget.
func lockCollab(objectId, what string) (unlock func(), ok bool) {
	p := filepath.Join(stateDir(), "collab", objectId+"."+what+".lock")
	_ = os.MkdirAll(filepath.Dir(p), 0o755)
	return lockFile(p, receiptBudget)
}

// lockFile takes an exclusive flock on a file, creating it; it gives up
// after budget.
func lockFile(p string, budget time.Duration) (unlock func(), ok bool) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false
	}
	deadline := time.Now().Add(budget)
	for syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		if time.Now().After(deadline) {
			f.Close()
			return nil, false
		}
		time.Sleep(50 * time.Millisecond)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		f.Close()
	}, true
}
