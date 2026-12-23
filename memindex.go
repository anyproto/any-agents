package main

import (
	"cmp"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

// Claude Code loads the first 200 lines or 25KB of MEMORY.md, whichever
// comes first, and drops the rest. The index stays under both.
const (
	indexMaxBytes = 24000
	indexMaxLines = 195
	indexMinTitle = 40 // shortest cut of a description, in characters
)

var (
	// kindOrder is the order entries are listed in.
	kindOrder = map[string]int{"user": 0, "feedback": 1, "project": 2, "reference": 3}
	// kindKeepOrder is the order entries are kept in when some must be hidden.
	kindKeepOrder = map[string]int{"user": 0, "feedback": 1, "reference": 2}
)

// kindRank is a kind's place in order; a kind it lacks comes last.
func kindRank(order map[string]int, kind string) int {
	if v, ok := order[kind]; ok {
		return v
	}
	return len(order)
}

// indexForm is how entries are written: as links with full descriptions,
// or compact, as names with descriptions cut to titleMax characters.
type indexForm struct {
	compact  bool
	titleMax int
}

// indexEntry is one memory's line in the index.
type indexEntry struct {
	item   *MemItem
	name   string
	file   string // relative to the memory dir
	hidden bool
}

// isRule reports whether the entry instructs the agent. The instruction
// is often at the end of the description, so it is never cut.
func (e *indexEntry) isRule() bool {
	return e.item.Kind == "user" || e.item.Kind == "feedback"
}

func (e *indexEntry) line(f indexForm) string {
	title := e.item.Title
	if f.compact && !e.isRule() {
		title = trunc(title, f.titleMax)
	}
	if f.compact && path.Base(e.file) == e.name+".md" {
		return fmt.Sprintf("- %s — %s\n", e.name, title)
	}
	return fmt.Sprintf("- [%s](%s) — %s\n", e.name, e.file, title)
}

// indexSection is the private entries, or those of one collab space.
type indexSection struct {
	head        string
	compactHead string
	entries     []*indexEntry
}

func (s *indexSection) sortEntries() {
	slices.SortFunc(s.entries, func(a, b *indexEntry) int {
		return cmp.Or(
			cmp.Compare(kindRank(kindOrder, a.item.Kind), kindRank(kindOrder, b.item.Kind)),
			cmp.Compare(a.name, b.name))
	})
}

func (s *indexSection) headFor(f indexForm) string {
	if f.compact {
		return s.compactHead
	}
	return s.head
}

// memoryIndex is the content of MEMORY.md, the private section first.
type memoryIndex []*indexSection

func newMemoryIndex(items []*MemItem, files map[string]string, shared []SharedSet) memoryIndex {
	private := &indexSection{
		head: "# Memory index\n\n",
		compactHead: "# Memory index\n\nEach entry is a file, `<name>.md`, in this directory or in the one its section names. " +
			"A description ending in … is cut; the file has the rest.\n\n",
	}
	for _, m := range items {
		private.entries = append(private.entries, &indexEntry{item: m, name: m.Slug, file: cmp.Or(files[m.Id()], m.Slug+".md")})
	}
	private.sortEntries()
	ix := memoryIndex{private}
	for _, ss := range shared {
		if len(ss.Items) == 0 {
			continue
		}
		const access = "your own entries are editable and sync on push; other members' are read-only"
		space := foldLines(ss.Space)
		s := &indexSection{
			head:        fmt.Sprintf("\n## Shared by %s (%s)\n\n", space, access),
			compactHead: fmt.Sprintf("\n## Shared by %s (in `shared/%s/`; %s)\n\n", space, ss.Dir, access),
		}
		for _, m := range ss.Items {
			file := safeFile(m.Slug)
			s.entries = append(s.entries, &indexEntry{
				item: m, name: strings.TrimSuffix(file, ".md"), file: path.Join("shared", ss.Dir, file),
			})
		}
		s.sortEntries()
		ix = append(ix, s)
	}
	return ix
}

func (ix memoryIndex) render(f indexForm) string {
	var b strings.Builder
	hidden := 0
	for _, s := range ix {
		b.WriteString(s.headFor(f))
		for _, e := range s.entries {
			if e.hidden {
				hidden++
				continue
			}
			b.WriteString(e.line(f))
		}
	}
	if hidden > 0 {
		b.WriteString(hiddenNote(hidden))
	}
	return b.String()
}

// hideOverflow hides the entries that do not fit even with descriptions
// cut to indexMinTitle. Rules are kept first, then references, then the
// most recently updated entries.
func (ix memoryIndex) hideOverflow() {
	f := indexForm{compact: true, titleMax: indexMinTitle}
	var entries []*indexEntry
	var heads strings.Builder
	for _, s := range ix {
		heads.WriteString(s.headFor(f))
		entries = append(entries, s.entries...)
	}
	heads.WriteString(hiddenNote(len(entries)))
	slices.SortFunc(entries, func(a, b *indexEntry) int {
		return cmp.Or(
			cmp.Compare(kindRank(kindKeepOrder, a.item.Kind), kindRank(kindKeepOrder, b.item.Kind)),
			cmp.Compare(b.item.UpdatedAt, a.item.UpdatedAt),
			cmp.Compare(a.file, b.file))
	})
	size, lines := heads.Len(), strings.Count(heads.String(), "\n")
	for _, e := range entries {
		n := len(e.line(f))
		if size+n > indexMaxBytes || lines+1 > indexMaxLines {
			e.hidden = true
			continue
		}
		size += n
		lines++
	}
}

// longestTitle is the length in characters of the longest description.
func (ix memoryIndex) longestTitle() int {
	n := 0
	for _, s := range ix {
		for _, e := range s.entries {
			n = max(n, utf8.RuneCountInString(e.item.Title))
		}
	}
	return n
}

// renderMemoryIndex regenerates MEMORY.md from the synced set and the
// shared sets. An index over the limits is written compact, with the
// longest descriptions that fit.
func renderMemoryIndex(items []*MemItem, files map[string]string, shared []SharedSet) string {
	ix := newMemoryIndex(items, files, shared)
	if full := ix.render(indexForm{}); indexFits(full) {
		return full
	}
	ix.hideOverflow()
	compact := func(extra int) string {
		return ix.render(indexForm{compact: true, titleMax: indexMinTitle + extra})
	}
	return compact(sort.Search(max(0, ix.longestTitle()-indexMinTitle), func(extra int) bool {
		return !indexFits(compact(extra + 1))
	}))
}

func indexFits(s string) bool {
	return len(s) <= indexMaxBytes && strings.Count(s, "\n") <= indexMaxLines
}

func hiddenNote(n int) string {
	return fmt.Sprintf("\n(%d more memories are not listed; `any-agents search \"<topic>\"` finds them.)\n", n)
}
