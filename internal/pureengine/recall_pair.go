package pureengine

import (
	"regexp"
	"strings"
)

// Compound tasks can have two well-supported answers even when neither
// record clears the semantic threshold for the entire prompt.
var taskClause = regexp.MustCompile(`(?i)(?:[.,?!;]|\b(?:and|including|with|plus))\s+\S`)

func compoundTask(prompt string) bool {
	return !strings.HasSuffix(strings.TrimSpace(prompt), "?") && taskClause.MatchString(prompt)
}

type taskMatch struct {
	doc            *RecallDoc
	title, summary []string
	hit            RecallServerHit
	candidate      RecallCandidate
}

// Use the server only for corroboration. Both the title and summary must
// independently support the task. Never count routing keys or search text.
func (m taskMatch) matches(words []string) bool {
	title := sortedIntersectionCount(m.title, words)
	summary := sortedIntersectionCount(m.summary, words)
	if title == 0 || summary == 0 {
		return false
	}
	if title == 1 {
		return summary >= 3 && m.candidate.Cosine >= recallCosFloor
	}
	// An incomplete title repeated verbatim in the summary can be
	// incidental (for example, two words naming the project).
	if 2*title < len(m.title) || title+summary < 4 {
		return false
	}
	if title < len(m.title) && title == 2 && summary == 2 {
		for _, w := range words {
			if sortedContains(m.summary, w) && !sortedContains(m.title, w) {
				return true
			}
		}
		return false
	}
	return true
}

// If a record is already accepted, only look for its counterpart.
// Otherwise require a single unambiguous pair among the server hits.
func (idx *RecallCorpusIndex) taskPair(prompt string, words []string, matches []taskMatch, accepted []RecallScoredHit) []taskMatch {
	if len(accepted) > 2 || len(matches) < 2 {
		return nil
	}
	var pair []taskMatch
	for _, m := range matches {
		conflict := false
		for _, h := range accepted {
			if h.Kind == m.doc.Kind && h.ObjectID != m.doc.ObjectID {
				conflict = true
				break
			}
		}
		if !conflict {
			pair = append(pair, m)
		}
	}
	if len(pair) != 2 {
		return nil
	}
	a, b := pair[0], pair[1]
	if a.doc.Kind == b.doc.Kind || a.doc.Repo != b.doc.Repo {
		return nil
	}
	// A shared subject may be in the summary of the second record.
	// Each title must also independently name a different requested
	// term, unless one names the exact detail of the other.
	var common, first, second bool
	for _, w := range words {
		x, y := sortedContains(a.title, w), sortedContains(b.title, w)
		common = common || (x || sortedContains(a.summary, w)) && (y || sortedContains(b.summary, w))
		first = first || (x && !y)
		second = second || (y && !x)
	}
	if common && ((first && second) || idx.CoversDetail(prompt, a.doc.ObjectID, b.doc.ObjectID) ||
		idx.CoversDetail(prompt, b.doc.ObjectID, a.doc.ObjectID)) {
		return pair
	}
	return nil
}
