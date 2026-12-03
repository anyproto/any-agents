package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Seen messages: what each harness session was handed in a collab, so one
// session reading a collab never hides a message from another. A message
// is new to a session while its id is missing from the session's set, and
// edited once its modifiedAt differs from the one handed.
//
// There is no cursor. A message that syncs in after newer ones is ordered
// by _ver.id between messages already read, so an "after the cursor" read
// never returns it; the SDK's _applySeq is peer-local and restarts with a
// rebuilt store. modifiedAt is stamped from the change's clock on a text
// or attachments edit only, so reactions, read marks and reindexes leave
// it alone. Its resolution is a second: an edit in the same second as the
// version handed is not seen as an edit.

// seenSet maps a message id to its modifiedAt (modOf) when it was handed.
type seenSet map[string]string

// waitPage is about how many messages one wait hands over.
const waitPage = 50

// seenPath is a session's set in a collab; outside a session, the
// collab's plain one. Each one lives beside the version cursor earlier
// releases kept (cursorPath), which a wait still running an earlier
// binary goes on writing; that file is read only while no set exists.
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

func readSeenFile(path string) (seenSet, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var f struct {
		Seen seenSet `json:"seen"`
	}
	_ = json.Unmarshal(b, &f)
	if f.Seen == nil {
		f.Seen = seenSet{}
	}
	return f.Seen, true
}

func writeSeen(path string, s seenSet) {
	if s == nil {
		s = seenSet{}
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	b, _ := json.Marshal(map[string]seenSet{"seen": s})
	_ = writePrivateFile(path, b) // a rename: a concurrent reader never sees half a file
}

// modOf is a message's modifiedAt in unix milliseconds, however the
// instant is written; "" without one.
func modOf(m map[string]any) string {
	var ms int64
	switch v := m["modifiedAt"].(type) {
	case float64:
		ms = int64(v * 1000) // legacy unix seconds
	case map[string]any:
		switch d := v["$date"].(type) {
		case float64:
			ms = int64(d)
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

func seenOf(msgs []map[string]any) seenSet {
	s := seenSet{}
	for _, m := range msgs {
		if id := msgIdOf(m); id != "" {
			s[id] = modOf(m)
		}
	}
	return s
}

// merge takes o's entries over s's: o was handed later, and a concurrent
// edit can leave a message at an earlier modifiedAt than one handed.
func (s seenSet) merge(o seenSet) {
	for id, mod := range o {
		s[id] = mod
	}
}

// mergeNewest keeps the later modifiedAt of the two, for sets handed by
// different sessions at their own times.
func (s seenSet) mergeNewest(o seenSet) {
	for id, mod := range o {
		if cur, ok := s[id]; !ok || later(mod, cur) {
			s[id] = mod
		}
	}
}

func later(a, b string) bool {
	x, errA := strconv.ParseInt(a, 10, 64)
	y, errB := strconv.ParseInt(b, 10, 64)
	if errA != nil || errB != nil {
		return a > b
	}
	return x > y
}

// fresh lists the ids in idx the set does not hold, or holds at another
// modifiedAt, in idx's order.
func (s seenSet) fresh(idx []map[string]any) []string {
	var out []string
	for _, m := range idx {
		id := msgIdOf(m)
		if mod, ok := s[id]; !ok || mod != modOf(m) {
			out = append(out, id)
		}
	}
	return out
}

// chatWakes reports whether a frame of the chat stream can carry
// something to hand over: a message that entered the chat, or one whose
// modifiedAt the set does not hold. A reaction or a read mark changes
// neither and wakes nothing. A frame it cannot read wakes the read.
func chatWakes(f sseFrame, seen seenSet) bool {
	if f.event != "changes" {
		return true
	}
	var events []struct {
		Added   []json.RawMessage `json:"added"`
		Updated []struct {
			Doc map[string]any `json:"doc"`
		} `json:"updated"`
	}
	if err := json.Unmarshal(f.data, &events); err != nil {
		return true
	}
	for _, e := range events {
		if len(e.Added) > 0 {
			return true
		}
		for _, u := range e.Updated {
			if mod, ok := seen[msgIdOf(u.Doc)]; !ok || mod != modOf(u.Doc) {
				return true
			}
		}
	}
	return false
}

// lockSeen serializes changes to the seen files of one collab on this
// machine: a background wait and a show may hand over messages at once.
func lockSeen(objectId string) (unlock func(), ok bool) {
	return lockCollab(objectId, "seen")
}

// markSeen adds what the session was handed to its set. Without the lock
// it still writes: a lost entry only hands a message over twice.
func markSeen(objectId, sid string, add seenSet) {
	if unlock, ok := lockSeen(objectId); ok {
		defer unlock()
	}
	p := seenPath(objectId, sid)
	cur, _ := readSeenFile(p)
	if cur == nil {
		cur = seenSet{}
	}
	cur.merge(add)
	writeSeen(p, cur)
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

// chatOnce reads a chat in full at most once, for the cursors of earlier
// releases.
func chatOnce(c *Client, sp *Space, objectId string) func() ([]map[string]any, error) {
	var msgs []map[string]any
	done := false
	return func() ([]map[string]any, error) {
		if done {
			return msgs, nil
		}
		m, err := c.QueryWhole(sp.Id, Query{ObjectId: objectId, Dataset: "chat_messages", Sort: []string{"_ver.id", "id"}})
		if err != nil {
			return nil, err
		}
		msgs, done = m, true
		return msgs, nil
	}
}

// loadSlot reads one session's set (sid "" the plain one); ok is false
// when it has none. Without a set, a cursor of an earlier release becomes
// every message at or below it, saved as the set.
func loadSlot(objectId, sid string, chat func() ([]map[string]any, error)) (seenSet, bool, error) {
	if s, ok := readSeenFile(seenPath(objectId, sid)); ok {
		return s, true, nil
	}
	b, err := os.ReadFile(cursorPath(objectId, sid))
	if err != nil {
		return nil, false, nil
	}
	var cur struct {
		Last string `json:"last"`
	}
	_ = json.Unmarshal(b, &cur)
	s := seenSet{}
	if cur.Last != "" {
		msgs, err := chat()
		if err != nil {
			return nil, true, err
		}
		for _, m := range msgs {
			if maxVerOf(m) <= cur.Last {
				s[msgIdOf(m)] = modOf(m)
			}
		}
	}
	if unlock, ok := lockSeen(objectId); ok {
		defer unlock()
	}
	if now, ok := readSeenFile(seenPath(objectId, sid)); ok {
		return now, true, nil // converted meanwhile
	}
	writeSeen(seenPath(objectId, sid), s)
	return s, true, nil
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
	idx, err := chatIndex(c, sp, objectId)
	if err != nil {
		return err
	}
	markSeen(objectId, sid, seenOf(idx))
	own := ownPostsOf(objectId, sid)
	n := 0
	for _, m := range idx {
		if !own.ids[msgIdOf(m)] {
			n++
		}
	}
	if n > 0 {
		fmt.Fprintf(os.Stderr, "any-agents: this machine had not read this collab: %d earlier message(s) are not shown here — `any-agents collab show %s` prints them\n", n, globalLink(sp.Id, objectId))
	}
	return nil
}

// indexProjection keeps a message's id and modifiedAt.
var indexProjection = map[string]any{"modifiedAt": 1, "_ver": -1, "_traces": -1}

// chatIndex lists every message of a chat as its id and modifiedAt, in
// chat order: enough to tell what is new or edited without the bodies.
func chatIndex(c *Client, sp *Space, objectId string) ([]map[string]any, error) {
	return c.QueryWhole(sp.Id, Query{ObjectId: objectId, Dataset: "chat_messages", Sort: []string{"_ver.id", "id"}, Projection: indexProjection})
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
