package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Seen messages: what each harness session was handed in a collab, so one
// session reading a collab never hides a message from another. A message
// is new to a session while its id is missing from the session's set. A
// message that syncs in after newer ones is ordered by _ver.id between
// messages already read, so membership, not a position in the chat, tells
// what is new; the SDK's _applySeq is peer-local and restarts with a
// rebuilt store.
//
// An edit moves the message's modifiedAt and the version of that field.
// The version is what tells an edit: modifiedAt has a resolution of a
// second, and two edits in one second keep it. Reactions and read marks
// move neither. A version that moves while the text and attachments stay
// (a store rebuilt from the network renumbers versions) is not an edit.

// seenEntry is one message as the session was handed it.
type seenEntry struct {
	Ver  string `json:"v,omitempty"` // version of modifiedAt
	Mod  string `json:"m,omitempty"` // modifiedAt, unix millis
	Body string `json:"b,omitempty"` // contentKey of text and attachments
}

// seenSet maps a message id to how the session was handed it.
type seenSet map[string]seenEntry

// waitPage is about how many messages one wait or show hands over.
const waitPage = 50

// seenPath is a session's set in a collab; outside a session, the
// collab's plain one. Each one lives beside the version cursor earlier
// releases kept (cursorPath), which a wait still running an earlier
// binary goes on moving; see loadSlot.
func seenPath(objectId, sid string) string {
	return filepath.Join(stateDir(), "collab", slotName(objectId, sid)+".seen")
}

func cursorPath(objectId, sid string) string {
	return filepath.Join(stateDir(), "collab", slotName(objectId, sid)+".json")
}

func slotName(objectId, sid string) string {
	if sid == "" {
		return objectId
	}
	return objectId + "." + fileSafe(sid)
}

// seenFile is a set on disk. From is the earlier release's cursor the set
// took in last.
type seenFile struct {
	Seen seenSet `json:"seen"`
	From string  `json:"from,omitempty"`
}

func readSeenFile(path string) (seenFile, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return seenFile{}, false
	}
	var f seenFile
	_ = json.Unmarshal(b, &f)
	if f.Seen == nil {
		f.Seen = seenSet{}
	}
	return f, true
}

func writeSeenFile(path string, f seenFile) {
	if f.Seen == nil {
		f.Seen = seenSet{}
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	b, _ := json.Marshal(f)
	_ = writePrivateFile(path, b) // a rename: a concurrent reader never sees half a file
}

// modOf is a message's modifiedAt in unix milliseconds, however the
// instant is written; "" without one.
func modOf(m map[string]any) string {
	var ms int64
	switch v := m["modifiedAt"].(type) {
	case float64:
		ms = int64(math.Round(v * 1000)) // legacy unix seconds
	case map[string]any:
		switch d := v["$date"].(type) {
		case float64:
			ms = int64(math.Round(d))
		case string:
			t, err := time.Parse(time.RFC3339Nano, d)
			if err != nil {
				return d
			}
			ms = t.UnixMilli()
		default:
			return ""
		}
	default:
		return ""
	}
	return strconv.FormatInt(ms, 10)
}

// modVerOf is the version of a message's modifiedAt. _ver may be narrowed
// to a projection, collapse a subtree into one version string, or carry
// "*" for the fields it does not list; each resolves the same way.
func modVerOf(m map[string]any) string {
	switch v := m["_ver"].(type) {
	case string:
		return v
	case map[string]any:
		switch f := v["modifiedAt"].(type) {
		case string:
			return f
		case map[string]any:
			s, _ := f["*"].(string)
			return s
		}
		s, _ := v["*"].(string)
		return s
	}
	return ""
}

// contentKey identifies what a message says: its text and attachments.
func contentKey(m map[string]any) string {
	att, _ := json.Marshal(m["attachments"])
	text, _ := m["text"].(string)
	sum := sha256.Sum256([]byte(text + "\x00" + string(att)))
	return hex.EncodeToString(sum[:12])
}

// entryOf is how a fetched message is handed.
func entryOf(m map[string]any) seenEntry {
	return seenEntry{Ver: modVerOf(m), Mod: modOf(m), Body: contentKey(m)}
}

func seenOf(msgs []map[string]any) seenSet {
	s := seenSet{}
	for _, m := range msgs {
		if id := msgIdOf(m); id != "" {
			s[id] = entryOf(m)
		}
	}
	return s
}

// moved reports whether m (an index row or a frame's doc) may differ from
// the entry: an id the set lacks, or a moved modifiedAt or version.
func (s seenSet) moved(m map[string]any) bool {
	e, ok := s[msgIdOf(m)]
	return !ok || e.Ver != modVerOf(m) || e.Mod != modOf(m)
}

// news reports whether a fetched message is new to the set or says
// something else than the version handed.
func (s seenSet) news(m map[string]any) bool {
	e, ok := s[msgIdOf(m)]
	return !ok || e.Body == "" || e.Body != contentKey(m)
}

// fresh lists the ids in idx that may be new or edited, in idx's order.
func (s seenSet) fresh(idx []map[string]any) []string {
	var out []string
	for _, m := range idx {
		if s.moved(m) {
			out = append(out, msgIdOf(m))
		}
	}
	return out
}

// merge takes o's entries over s's: o was fetched later.
func (s seenSet) merge(o seenSet) {
	for id, e := range o {
		s[id] = e
	}
}

// mergeNewest keeps the later of two entries, for sets handed by
// different sessions at their own times.
func (s seenSet) mergeNewest(o seenSet) {
	for id, e := range o {
		if cur, ok := s[id]; !ok || later(e, cur) {
			s[id] = e
		}
	}
}

func later(a, b seenEntry) bool {
	if a.Mod != b.Mod {
		x, errA := strconv.ParseInt(a.Mod, 10, 64)
		y, errB := strconv.ParseInt(b.Mod, 10, 64)
		if errA == nil && errB == nil {
			return x > y
		}
	}
	return a.Ver > b.Ver
}

// chatGather drains the chat stream while the wait reads: the server
// ends a stream whose reader falls behind (closed{overflow}). Frames
// gather into one pending change, updated messages by id.
type chatGather struct {
	mu      sync.Mutex
	entered bool                      // a message entered the chat, or a frame was not read
	docs    map[string]map[string]any // updated messages, the latest frame's
	ready   chan struct{}             // something came since the last take
	done    chan struct{}             // the stream ended
}

func newChatGather() *chatGather {
	return &chatGather{docs: map[string]map[string]any{}, ready: make(chan struct{}, 1), done: make(chan struct{})}
}

func gatherChat(s *eventStream) *chatGather {
	g := newChatGather()
	go func() {
		defer close(g.done)
		for f := range s.frames {
			g.add(f)
			select {
			case g.ready <- struct{}{}:
			default:
			}
		}
	}()
	return g
}

func (g *chatGather) add(f sseFrame) {
	var events []struct {
		Added   []json.RawMessage `json:"added"`
		Updated []struct {
			Doc map[string]any `json:"doc"`
		} `json:"updated"`
	}
	unread := f.event != "changes" || json.Unmarshal(f.data, &events) != nil
	g.mu.Lock()
	defer g.mu.Unlock()
	if unread {
		g.entered = true
		return
	}
	for _, e := range events {
		if len(e.Added) > 0 {
			g.entered = true
		}
		for _, u := range e.Updated {
			g.docs[msgIdOf(u.Doc)] = u.Doc
		}
	}
}

// wakes takes what gathered and reports whether it can carry something to
// hand over: a message that entered the chat, or one whose modifiedAt or
// its version moved. A reaction or a read mark moves neither and wakes
// nothing. A frame it cannot read wakes the read.
func (g *chatGather) wakes(seen seenSet) bool {
	g.mu.Lock()
	entered, docs := g.entered, g.docs
	g.entered, g.docs = false, map[string]map[string]any{}
	g.mu.Unlock()
	if entered {
		return true
	}
	for _, d := range docs {
		if seen.moved(d) {
			return true
		}
	}
	return false
}

// lockSeen serializes changes to the seen files of one collab on this
// machine: a background wait and a show may hand over messages at once.
func lockSeen(objectId string) (unlock func(), ok bool) {
	return lockCollab(objectId, "seen")
}

// markSeen adds entries just fetched to the session's set. Without the
// lock it still writes: a lost entry only hands a message over twice.
func markSeen(objectId, sid string, add seenSet) {
	if unlock, ok := lockSeen(objectId); ok {
		defer unlock()
	}
	p := seenPath(objectId, sid)
	f, _ := readSeenFile(p)
	if f.Seen == nil {
		f.Seen = seenSet{}
	}
	f.Seen.merge(add)
	writeSeenFile(p, f)
}

// markHanded records what was printed: a wait marks its messages seen only
// once they are out, so a wait stopped before then hands them over again.
func markHanded(objectId, sid string, msgs []map[string]any) {
	if len(msgs) > 0 {
		markSeen(objectId, sid, seenOf(msgs))
	}
}

// maxVerOf is the newest version of a message: its creation version or,
// after an edit, the version of its text. Cursors of earlier releases are
// on this axis.
func maxVerOf(m map[string]any) string {
	v := verOf(m)
	if ver, ok := m["_ver"].(map[string]any); ok {
		if t, _ := ver["text"].(string); t > v {
			v = t
		}
	}
	return v
}

// chatOnce reads a chat in full at most once.
func chatOnce(c *Client, sp *Space, objectId string) func() ([]map[string]any, error) {
	var msgs []map[string]any
	done := false
	return func() ([]map[string]any, error) {
		if done {
			return msgs, nil
		}
		m, err := chatAll(c, sp, objectId)
		if err != nil {
			return nil, err
		}
		msgs, done = m, true
		return msgs, nil
	}
}

// loadSlot reads one session's set (sid "" the plain one); ok is false
// when it has neither a set nor a cursor of an earlier release. Such a
// cursor is taken in as every message at or below it; once a wait of the
// earlier binary moves it, the messages it passed since are taken in as
// they are now: that wait printed them. A message that synced in below
// the cursor the set took in stays new; one that synced in below the
// cursor before the upgrade was never printed and counts as handed.
func loadSlot(objectId, sid string, chat func() ([]map[string]any, error)) (seenSet, bool, error) {
	f, ok := readSeenFile(seenPath(objectId, sid))
	b, err := os.ReadFile(cursorPath(objectId, sid))
	if err != nil {
		return f.Seen, ok, nil
	}
	var cur struct {
		Last string `json:"last"`
	}
	_ = json.Unmarshal(b, &cur)
	if ok && cur.Last == f.From {
		return f.Seen, true, nil
	}
	add := seenSet{}
	if cur.Last != "" {
		msgs, err := chat()
		if err != nil {
			return nil, true, err
		}
		for _, m := range msgs {
			if v := maxVerOf(m); v <= cur.Last && (!ok || v > f.From) {
				add[msgIdOf(m)] = entryOf(m)
			}
		}
	}
	if unlock, ok := lockSeen(objectId); ok {
		defer unlock()
	}
	f, _ = readSeenFile(seenPath(objectId, sid))
	if f.Seen == nil {
		f.Seen = seenSet{}
	}
	f.Seen.merge(add)
	f.From = cur.Last
	writeSeenFile(seenPath(objectId, sid), f)
	return f.Seen, true, nil
}

// loadOwnSeen is the session's own set; ok is false when it has none.
func loadOwnSeen(c *Client, sp *Space, objectId, sid string) (seenSet, bool, error) {
	return loadSlot(objectId, sid, chatOnce(c, sp, objectId))
}

// loadSeen is the session's set. A session without one (a new one, or one
// that took over) and a call outside a session get what this machine's
// sessions were handed, together: the member saw those. found is false on
// a machine that never read the collab.
func loadSeen(c *Client, sp *Space, objectId, sid string) (seenSet, bool, error) {
	chat := chatOnce(c, sp, objectId)
	if sid != "" {
		if s, ok, err := loadSlot(objectId, sid, chat); ok || err != nil {
			return s, ok, err
		}
	}
	all, found := seenSet{}, false
	for _, slot := range slots(objectId) {
		s, ok, err := loadSlot(objectId, slot, chat)
		if err != nil {
			return nil, false, err
		}
		if ok {
			all.mergeNewest(s)
			found = true
		}
	}
	return all, found, nil
}

// slots lists the sessions on this machine with a set or a cursor in the
// collab, and "" for the plain one.
func slots(objectId string) []string {
	dir := filepath.Join(stateDir(), "collab")
	seen := map[string]bool{"": true}
	out := []string{""}
	for _, ext := range []string{".seen", ".json"} {
		paths, _ := filepath.Glob(filepath.Join(dir, objectId+".*"+ext))
		for _, p := range paths {
			sid := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(p), objectId+"."), ext)
			if !seen[sid] {
				seen[sid] = true
				out = append(out, sid)
			}
		}
	}
	return out
}

// ensureSeen gives a session that takes part in a collab a set of its
// own: a copy of what this machine was handed (so another session's reads
// no longer change it), or on a machine that never read the collab a
// seed.
func ensureSeen(c *Client, sp *Space, objectId, sid string) error {
	if _, own := readSeenFile(seenPath(objectId, sid)); own {
		return nil
	}
	s, found, err := loadSeen(c, sp, objectId, sid)
	if err != nil {
		return err
	}
	if found {
		markSeen(objectId, sid, s)
		return nil
	}
	return seedSeen(c, sp, objectId, sid)
}

// seedSeen starts the set of a collab this machine never read with every
// message in it. Every message counts for the agent (its user may be
// steering it from the app), so the skipped ones are named with the
// command that prints them.
func seedSeen(c *Client, sp *Space, objectId, sid string) error {
	all, err := chatAll(c, sp, objectId)
	if err != nil {
		return err
	}
	markSeen(objectId, sid, seenOf(all))
	own := ownPostsOf(objectId, sid)
	n := 0
	for _, m := range all {
		if !own.ids[msgIdOf(m)] {
			n++
		}
	}
	if n > 0 {
		show := "any-agents collab show " + globalLink(sp.Id, objectId)
		if len(all) > showTail {
			show += " -n " + strconv.Itoa(len(all))
		}
		fmt.Fprintf(os.Stderr, "any-agents: this machine had not read this collab: %d earlier message(s) are not shown here — `%s` prints them\n", n, show)
	}
	return nil
}

// indexProjection keeps a message's id, modifiedAt and, in _ver, the
// version of modifiedAt.
var indexProjection = map[string]any{"modifiedAt": 1, "_traces": -1}

// chatIndex lists every message of a chat by id, modifiedAt and its
// version, in chat order: enough to tell what may be new or edited
// without the bodies.
func chatIndex(c *Client, sp *Space, objectId string) ([]map[string]any, error) {
	return c.QueryWhole(sp.Id, Query{ObjectId: objectId, Dataset: "chat_messages", Sort: []string{"_ver.id", "id"}, Projection: indexProjection})
}

// chatAll reads every message of a chat, in chat order.
func chatAll(c *Client, sp *Space, objectId string) ([]map[string]any, error) {
	return c.QueryWhole(sp.Id, Query{ObjectId: objectId, Dataset: "chat_messages", Sort: []string{"_ver.id", "id"}})
}

// chatByIds reads the messages with the given ids, in chat order.
func chatByIds(c *Client, sp *Space, objectId string, ids []string) ([]map[string]any, error) {
	rows, err := c.QueryWhole(sp.Id, Query{ObjectId: objectId, Dataset: "chat_messages",
		Filter: map[string]any{"id": map[string]any{"$in": ids}}, Sort: []string{"_ver.id", "id"}})
	if err != nil {
		return nil, err
	}
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	var out []map[string]any
	for _, m := range rows {
		if want[msgIdOf(m)] {
			out = append(out, m)
		}
	}
	return out, nil
}

// unseenBodies reads the messages of ids and splits them: news (new to
// the set or saying something else) and quiet (a version that moved over
// the same content), each with its entry.
func unseenBodies(c *Client, sp *Space, objectId string, seen seenSet, ids []string) (news []map[string]any, quiet seenSet, err error) {
	msgs, err := chatByIds(c, sp, objectId, ids)
	if err != nil {
		return nil, nil, err
	}
	quiet = seenSet{}
	for _, m := range msgs {
		if seen.news(m) {
			news = append(news, m)
		} else {
			quiet[msgIdOf(m)] = entryOf(m)
		}
	}
	return news, quiet, nil
}

// settleQuiet takes versions that moved over the same content into every
// set on this machine that holds the message with that content: no
// session hands it over, and no read fetches its body again.
func settleQuiet(objectId string, quiet seenSet) {
	if len(quiet) == 0 {
		return
	}
	if unlock, ok := lockSeen(objectId); ok {
		defer unlock()
	}
	for _, sid := range slots(objectId) {
		p := seenPath(objectId, sid)
		f, ok := readSeenFile(p)
		if !ok {
			continue
		}
		changed := false
		for id, e := range quiet {
			if cur, has := f.Seen[id]; has && cur.Body == e.Body && cur != e {
				f.Seen[id] = e
				changed = true
			}
		}
		if changed {
			writeSeenFile(p, f)
		}
	}
}

// sifted is what sift found.
type sifted struct {
	out  []map[string]any // news to hand over, in chat order
	held seenSet          // news kept back
	rest int              // ids not taken: unread, or past want
}

// sift reads the bodies of ids a page at a time until want messages are
// news to hand over, the ids run out or until passes (after the first
// page). Versions that moved over the same content are settled as each
// page comes (settleQuiet) and taken into seen; hold keeps news back from
// out.
func sift(c func() *Client, sp *Space, objectId string, seen seenSet, ids []string, page, want int, until time.Time, hold func(map[string]any) bool) (sifted, error) {
	r := sifted{held: seenSet{}}
	for first := true; len(ids) > 0 && len(r.out) < want && (first || time.Now().Before(until)); first = false {
		n := min(len(ids), page)
		news, quiet, err := unseenBodies(c(), sp, objectId, seen, ids[:n])
		if err != nil {
			return r, err
		}
		ids = ids[n:]
		settleQuiet(objectId, quiet)
		seen.merge(quiet)
		for _, m := range news {
			switch {
			case hold != nil && hold(m):
				r.held[msgIdOf(m)] = entryOf(m)
			case len(r.out) < want:
				r.out = append(r.out, m)
			default:
				r.rest++
			}
		}
	}
	r.rest += len(ids)
	return r, nil
}
