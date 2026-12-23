package pureengine

import (
	"regexp"
	"strings"
)

// When a worktree describes a location, projects also call it a checkout.
// Preserve git commands, path names and literal identifiers.
var worktreeLocation = regexp.MustCompile(`(?i)\b((?:in|within|from|inside|sharing) (?:a|one|the|the same|a single|my|our) )worktree([ ?.!,]|$)`)

// PromptSearchQuery expands conversational terms only in automatic recall.
// Direct searches retain the terms requested by the caller.
func PromptSearchQuery(prompt string) string {
	return NormalizeRecallQuery(locationTerms(ExtractPrimaryPromptIntent(prompt)))
}

func locationTerms(text string) string {
	if !containsASCIIFold(text, "worktree") {
		return text
	}
	return worktreeLocation.ReplaceAllString(text, "${1}checkout${2}")
}

// Only a project-specific question with matching lexical and vector chunks
// can use rank credit at the evidence gate. Neither rank alone nor a near
// match below the cosine floor substitutes for independent evidence.
func (c RecallCandidate) supportedByBothLegs(floor float64, headShared int) bool {
	return c.SameRepo && c.Cosine >= recallCosFloor && headShared >= 2 &&
		c.SharedWords >= 3 && c.Coverage >= recallCovFull &&
		c.Score+recallServerBonus*c.ServerScore >= max(floor, recallEvidenceMin)
}

// "Instead of" and "rather than" introduce what was replaced or what went
// wrong. A symptom report is not a comparison of two subjects.
var comparison = regexp.MustCompile(`(?i)\b(?:versus|vs\.?|as for|compared (?:to|with)|different from)\s+`)

// Prefer a title that explicitly addresses both sides of a comparison.
// Require two different concepts on the left and a distinct one on the right.
func comparesBoth(prompt, title string) bool {
	split := comparison.FindStringIndex(prompt)
	if split == nil {
		return false
	}
	a, _, _ := TokenizeRecall(prompt[:split[0]])
	b, _, _ := TokenizeRecall(prompt[split[1]:])
	if len(a) < 2 || len(b) == 0 {
		return false
	}
	words, _, _ := TokenizeRecall(title)
	// The left-hand action itself must occur in the title. Shared nouns
	// alone often describe the opposite action.
	focus := ""
	forEachRecallRawWord(prompt[:split[0]], func(w string) {
		if focus == "" {
			t := recallStem(strings.ToLower(w))
			if sortedContains(a, t) {
				focus = t
			}
		}
	})
	if !sortedContains(words, focus) || sortedIntersectionCount(a, words) < 2 {
		return false
	}
	for _, w := range b {
		if !sortedContains(a, w) && sortedContains(words, w) {
			return true
		}
	}
	return false
}

// AddsPromptEvidence compares query coverage using only verified metadata.
func (idx *RecallCorpusIndex) AddsPromptEvidence(prompt, first, next string) bool {
	if idx == nil {
		return false
	}
	a, b := idx.Docs[first], idx.Docs[next]
	if a == nil || b == nil {
		return false
	}
	words, ids, _ := TokenizeRecall(prompt)
	coverage := func(d *RecallDoc) int {
		return sortedIntersectionCount(words, d.Words) + sortedIntersectionCount(ids, d.IDs)
	}
	return coverage(b) > coverage(a)
}

// Bind an explicit detail to its subject. Both verified titles must name
// the subject. Only the second must cover the entire requested detail.
// This also handles a detail-first title, with the subject at the end.
var detailClause = regexp.MustCompile(`(?i)\b(?:including|accounting for|with)\s+`)

func (idx *RecallCorpusIndex) CoversDetail(prompt, first, next string) bool {
	a, b := idx.Docs[first], idx.Docs[next]
	if a == nil || b == nil || a.Repo != b.Repo {
		return false
	}
	split := detailClause.FindStringIndex(prompt)
	if split == nil {
		return false
	}
	extra, _, _ := TokenizeRecall(prompt[split[1]:])
	if len(extra) < 2 {
		return false
	}
	detail, _, _ := TokenizeRecall(b.Title)
	subject, _, _ := TokenizeRecall(a.Title)
	if sortedIntersectionCount(extra, detail) != len(extra) || sortedIntersectionCount(extra, subject) == len(extra) {
		return false
	}
	main, _, _ := TokenizeRecall(prompt[:split[0]])
	shared := 0
	for _, w := range main {
		if sortedContains(subject, w) && sortedContains(detail, w) {
			shared++
		}
	}
	return shared >= 2
}

// An independent match in the approved summary must corroborate the title
// with at least one more requested term. Ignore unverified search snippets.
func (idx *RecallCorpusIndex) governingDecision(rule, detail *RecallDoc, words []string, prompt string) bool {
	if rule.Kind != "decision" || rule.Summary == "" || !idx.CoversDetail(prompt, rule.ObjectID, detail.ObjectID) {
		return false
	}
	summary, _, _ := TokenizeRecall(rule.Summary)
	return sortedIntersectionCount(summary, words) >= 3
}
