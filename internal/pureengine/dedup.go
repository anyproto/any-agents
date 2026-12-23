package pureengine

import (
	"math"
	"regexp"
	"slices"
	"strings"
)

var (
	topicWordRe  = regexp.MustCompile(`[a-z0-9]+`)
	topicQuoteRe = regexp.MustCompile(`['"]([^'"]{8,80})['"]`)
	topicNegRe   = regexp.MustCompile(`(?i)\b(?:never|must\s+not|mustn't|do\s+not|don't|cannot|can't|forbid|forbidden|prohibit|prohibited|disable|disabled|disallow|disallowed|avoid|without)\b`)
	topicPosRe   = regexp.MustCompile(`(?i)\b(?:always|must|require|required|enable|enabled|enforce|enforced)\b`)
	topicEnvRe   = regexp.MustCompile(`(?i)\b(staging|stage|production|prod|development|dev|testing|test)\b`)
)

var topicStopWords = map[string]bool{
	"a": true, "an": true, "the": true, "and": true, "or": true, "but": true,
	"if": true, "then": true, "else": true, "when": true, "while": true,
	"for": true, "to": true, "of": true, "in": true, "on": true, "at": true,
	"by": true, "from": true, "with": true, "without": true, "into": true,
	"onto": true, "as": true, "is": true, "are": true, "was": true, "were": true,
	"be": true, "been": true, "being": true, "it": true, "its": true,
	"this": true, "that": true, "these": true, "those": true, "do": true,
	"does": true, "did": true, "not": true, "no": true, "only": true, "so": true,
	"can": true, "should": true, "must": true, "will": true, "would": true,
	"may": true, "might": true, "let": true, "lets": true,
	"owner": true, "owners": true, "user": true, "users": true,
	"agent": true, "agents": true, "assistant": true, "session": true,
	"sessions": true, "always": true, "never": true, "use": true, "using": true,
	"used": true, "make": true, "makes": true, "made": true, "keep": true,
	"keeps": true, "before": true, "after": true, "first": true, "also": true,
	"than": true, "rather": true, "instead": true, "work": true, "works": true,
	"end": true, "ends": true, "wait": true, "waits": true, "until": true,
	"ask": true, "asks": true, "asked": true, "say": true, "says": true,
	"said": true, "send": true, "sends": true, "happen": true, "happens": true,
	"through": true, "follow": true, "follows": true, "step": true, "steps": true,
	"new": true, "old": true, "one": true, "two": true,
}

var topicKeepTwoLetter = map[string]bool{
	"pr": true, "ui": true, "ci": true, "dm": true, "go": true,
	"db": true, "id": true, "js": true, "ts": true, "os": true, "ai": true,
}

// TopicSig holds normalized, deterministic features for near-duplicate topic detection.
type TopicSig struct {
	Key           string
	Quotes        []string // sorted unique normalized >=3-word quoted phrases from Title
	TitleTokens   []string // sorted unique normalized content tokens from Title
	SummaryTokens []string // sorted unique normalized content tokens from Title + Summary
	Polarity      int8     // +1 affirmative directive, -1 negative/prohibitive directive, 0 neutral/mixed
	Envs          uint8    // bitmask: 1=staging, 2=production, 4=dev, 8=test
}

func topicPolarity(title string) int8 {
	if title == "" {
		return 0
	}
	hasNeg := topicNegRe.MatchString(title)
	// Strip "must not" before checking positive "must" so "must not X" reads as negative.
	cleaned := regexp.MustCompile(`(?i)\bmust\s+not\b`).ReplaceAllString(title, "")
	hasPos := topicPosRe.MatchString(cleaned)
	switch {
	case hasNeg && !hasPos:
		return -1
	case hasPos && !hasNeg:
		return 1
	default:
		return 0
	}
}

func topicEnvs(text string) uint8 {
	var mask uint8
	for _, m := range topicEnvRe.FindAllString(strings.ToLower(text), -1) {
		switch m {
		case "staging", "stage":
			mask |= 1
		case "production", "prod":
			mask |= 2
		case "development", "dev":
			mask |= 4
		case "testing", "test":
			mask |= 8
		}
	}
	return mask
}

func topicConflicts(a, b TopicSig) bool {
	if a.Polarity != 0 && b.Polarity != 0 && a.Polarity != b.Polarity {
		return true
	}
	if a.Envs != 0 && b.Envs != 0 && (a.Envs&b.Envs) == 0 {
		return true
	}
	return false
}

func lightStem(w string) string {
	if strings.HasSuffix(w, "lly") && len(w) > 5 {
		w = w[:len(w)-2]
	} else if strings.HasSuffix(w, "ly") && len(w) > 5 {
		w = w[:len(w)-2]
	}
	for _, suf := range []string{"ing", "ed", "es", "s"} {
		if len(w) > len(suf)+2 && strings.HasSuffix(w, suf) {
			return w[:len(w)-len(suf)]
		}
	}
	return w
}

func normalizedTokenSet(text string) []string {
	if text == "" {
		return nil
	}
	raw := topicWordRe.FindAllString(strings.ToLower(text), -1)
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, w := range raw {
		if topicStopWords[w] {
			continue
		}
		if len(w) < 3 && !topicKeepTwoLetter[w] {
			continue
		}
		s := lightStem(w)
		if topicStopWords[s] {
			continue
		}
		if len(s) < 3 && !topicKeepTwoLetter[s] {
			continue
		}
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
}

func normalizedQuotes(title string) []string {
	if title == "" {
		return nil
	}
	matches := topicQuoteRe.FindAllStringSubmatch(strings.ToLower(title), -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(matches))
	var out []string
	for _, m := range matches {
		words := topicWordRe.FindAllString(m[1], -1)
		filtered := make([]string, 0, len(words))
		for _, w := range words {
			if len(w) >= 2 {
				filtered = append(filtered, w)
			}
		}
		if len(filtered) >= 3 {
			phrase := strings.Join(filtered, " ")
			if !seen[phrase] {
				seen[phrase] = true
				out = append(out, phrase)
			}
		}
	}
	slices.Sort(out)
	return out
}

// PrecomputeTopicSig builds a deterministic TopicSig from a record's key, title, and summary.
func PrecomputeTopicSig(key, title, summary string) TopicSig {
	combined := title
	if summary != "" {
		if combined != "" {
			combined = title + " " + summary
		} else {
			combined = summary
		}
	}
	envs := topicEnvs(title)
	if envs == 0 && summary != "" {
		envs = topicEnvs(summary)
	}
	return TopicSig{
		Key:           strings.ToLower(strings.TrimSpace(key)),
		Quotes:        normalizedQuotes(title),
		TitleTokens:   normalizedTokenSet(title),
		SummaryTokens: normalizedTokenSet(combined),
		Polarity:      topicPolarity(title),
		Envs:          envs,
	}
}

func sortedIntersectionCount(a, b []string) int {
	i, j, n := 0, 0, 0
	for i < len(a) && j < len(b) {
		if a[i] == b[j] {
			n++
			i++
			j++
		} else if a[i] < b[j] {
			i++
		} else {
			j++
		}
	}
	return n
}

func sortedHasOverlap(a, b []string) bool {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		if a[i] == b[j] {
			return true
		}
		if a[i] < b[j] {
			i++
		} else {
			j++
		}
	}
	return false
}

// IsNearDuplicateTopic reports whether two TopicSigs represent the same underlying rule/lesson.
func IsNearDuplicateTopic(a, b TopicSig) bool {
	if topicConflicts(a, b) {
		return false
	}
	if a.Key != "" && a.Key == b.Key {
		return true
	}
	if len(a.Quotes) > 0 && len(b.Quotes) > 0 && sortedHasOverlap(a.Quotes, b.Quotes) {
		return true
	}
	if len(a.TitleTokens) >= 3 && len(b.TitleTokens) >= 3 {
		inter := sortedIntersectionCount(a.TitleTokens, b.TitleTokens)
		if inter >= 3 {
			union := len(a.TitleTokens) + len(b.TitleTokens) - inter
			jacc := float64(inter) / float64(union)
			cov := float64(inter) / float64(min(len(a.TitleTokens), len(b.TitleTokens)))
			if jacc >= 0.45 || (inter >= 4 && cov >= 0.65) {
				return true
			}
		}
	}
	if len(a.SummaryTokens) >= 4 && len(b.SummaryTokens) >= 4 {
		inter := sortedIntersectionCount(a.SummaryTokens, b.SummaryTokens)
		if inter >= 4 {
			union := len(a.SummaryTokens) + len(b.SummaryTokens) - inter
			jacc := float64(inter) / float64(union)
			cov := float64(inter) / float64(min(len(a.SummaryTokens), len(b.SummaryTokens)))
			if jacc >= 0.42 || (inter >= 5 && cov >= 0.62) {
				return true
			}
		}
	}
	return false
}

// IsNearDuplicateDocs extends IsNearDuplicateTopic with corpus-IDF-weighted overlap for
// sibling Learnings in the same space. Two Learnings describing the same diagnosis with
// different phrasing often fall below unweighted 0.45 Jaccard, while still sharing rare
// topic-defining terms (e.g. a config key with a script name, or two product names).
// Approved Decisions stay gated by strict IsNearDuplicateTopic so distinct rules never collapse.
func IsNearDuplicateDocs(idx *RecallCorpusIndex, aID, bID string, a, b TopicSig) bool {
	if topicConflicts(a, b) {
		return false
	}
	if IsNearDuplicateTopic(a, b) {
		// A policy and an implementation note can name the same feature.
		// Collapse them only when their evidence is also interchangeable.
		if idx != nil {
			left, right := idx.Docs[aID], idx.Docs[bID]
			if left != nil && right != nil && left.Kind != right.Kind {
				return left.Summary != "" && left.Summary == right.Summary
			}
		}
		return true
	}
	if idx == nil || len(idx.Docs) < 16 || aID == "" || bID == "" {
		return false
	}
	docA := idx.Docs[aID]
	docB := idx.Docs[bID]
	if docA == nil || docB == nil || docA.Kind != "learning" || docB.Kind != "learning" {
		return false
	}

	var interCount int
	var wInter, normA, normB float64
	scoreList := func(la, lb []string, filterStop bool) {
		for _, t := range la {
			if filterStop && topicStopWords[t] {
				continue
			}
			w := idx.idf(t)
			normA += w * w
		}
		for _, t := range lb {
			if filterStop && topicStopWords[t] {
				continue
			}
			w := idx.idf(t)
			normB += w * w
		}
		i, j := 0, 0
		for i < len(la) && j < len(lb) {
			if la[i] == lb[j] {
				t := la[i]
				if !filterStop || !topicStopWords[t] {
					w := idx.idf(t)
					wInter += w * w
					interCount++
				}
				i++
				j++
			} else if la[i] < lb[j] {
				i++
			} else {
				j++
			}
		}
	}
	scoreList(docA.Words, docB.Words, true)
	scoreList(docA.IDs, docB.IDs, false)

	if interCount < 5 || normA <= 0 || normB <= 0 {
		return false
	}
	idfCos := wInter / math.Sqrt(normA*normB)
	idfOv := wInter / min(normA, normB)
	return idfCos >= 0.255 || (idfOv >= 0.35 && idfCos >= 0.21)
}

// RecallDocRichness estimates how informative a record's title+summary is so near-duplicate
// collapsing keeps the single richest sibling when relevance scores are nearly tied.
func RecallDocRichness(doc *RecallDoc) int {
	if doc == nil {
		return 0
	}
	r := len(doc.Words)*4 + len(doc.IDs)*8
	sumLen := len(strings.TrimSpace(doc.Summary))
	if sumLen > 0 {
		r += 80 + min(sumLen, 420)
	}
	return r
}

// MatchesQuotedTrigger reports whether prompt contains all tokens of any >=3-word
// quoted trigger phrase (length 12..80) in title, in order, with a max gap of
// <= 4 prompt tokens between consecutive trigger tokens.
func MatchesQuotedTrigger(prompt, title string) bool {
	if prompt == "" || title == "" {
		return false
	}
	pWords := topicWordRe.FindAllString(strings.ToLower(prompt), -1)
	if len(pWords) < 3 {
		return false
	}
	matches := topicQuoteRe.FindAllStringSubmatch(strings.ToLower(title), -1)
	for _, m := range matches {
		if len(m[1]) < 12 {
			continue
		}
		qWords := topicWordRe.FindAllString(m[1], -1)
		if len(qWords) < 3 {
			continue
		}
		pos := -1
		ok := true
		for _, qw := range qWords {
			found := -1
			start := pos + 1
			end := len(pWords)
			if pos >= 0 && pos+5 < end {
				end = pos + 5
			}
			for idx := start; idx < end; idx++ {
				if pWords[idx] == qw {
					found = idx
					break
				}
			}
			if found < 0 {
				ok = false
				break
			}
			pos = found
		}
		if ok {
			return true
		}
	}
	return false
}

// IsStandingWorkflowLearning reports whether a Learning describes a standing
// preference or workflow/process rule that should be prioritized in bounded digests.
func IsStandingWorkflowLearning(lv LearningView) bool {
	switch strings.ToLower(strings.TrimSpace(lv.Kind)) {
	case "preference", "user", "feedback":
		return true
	}
	for _, a := range lv.Areas {
		if strings.EqualFold(strings.TrimSpace(a), "process") {
			return true
		}
	}
	return false
}
