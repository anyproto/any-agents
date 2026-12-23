package pureengine

import (
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

type snippetSectionRole int

const (
	snippetRolePreamble  snippetSectionRole = -1
	snippetRoleBody      snippetSectionRole = 0
	snippetRoleSecondary snippetSectionRole = 1
	snippetRoleOperative snippetSectionRole = 2
)

type snippetSection struct {
	role  snippetSectionRole
	lead  int
	text  string
	index int
}

var (
	// Distinguish restrictions on the rule from independent consequences
	// ("a background job must run before cleanup"). Every shortened passage
	// still requires reading the source, even if no restriction is detected.
	reScope            = regexp.MustCompile(`(?i)\b(scope|caveats?|exceptions?|conditions?|restrictions?|timing|except|unless|if|when|until|never|must not|applies to)\b`)
	reLimit            = regexp.MustCompile(`(?im)(^|[.!?:*]\s+)(only|do not|before|after)\b|\bonly (on|in|for|to|with|during|after|before|while|once)\b|\bonly[.!?]?$`)
	reRuleCondition    = regexp.MustCompile(`(?i)\b(before|after|must|do not)\b`)
	reSentenceBoundary = regexp.MustCompile(`[.!?]\s+`)
	// ATX markdown heading: "# Heading", "## Decision", "### Root Cause".
	reATXHeading = regexp.MustCompile(`^#{1,6}\s+(.+?)\s*#*$`)
	// Bold inline or standalone label at line start:
	// "**Decision:** ...", "**Decision**: ...", "**Decision.** ...", "**Decision** — ...".
	reBoldLabel = regexp.MustCompile(`^\*\*([A-Za-z][A-Za-z0-9 /_-]{1,36}?)[.:]?\*\*(?:\s*[:.\x{2014}\x{2013}-]+)?(?:\s+|$)(.*)$`)
	// Plain inline label at line start: "Context: ...", "Decision — ...", "Root cause: ...".
	rePlainInlineLabel = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9 /_-]{1,30}?)\s*(?::|\x{2014}|\x{2013}|--)\s+(.*)$`)
)

var snippetOperativeLabels = map[string]bool{
	"decision": true, "decisions": true,
	"rule": true, "rules": true,
	"policy": true, "convention": true, "conventions": true,
	"resolution": true, "fix": true, "solution": true, "workaround": true,
	"remediation": true, "recommendation": true, "recommendations": true,
	"mitigation": true, "guidance": true, "action": true, "pattern": true,
	"invariant": true, "invariants": true, "contract": true,
	"requirement": true, "requirements": true, "spec": true, "specification": true,
	"behavior": true, "behaviour": true, "approach": true, "design": true,
	"takeaway": true, "takeaways": true, "answer": true, "lesson": true,
	"finding": true, "findings": true, "conclusion": true,
	"root cause": true, "cause": true, "why": true, "what to do": true,
}

var snippetSecondaryLabels = map[string]bool{
	"consequence": true, "consequences": true,
	"tradeoff": true, "tradeoffs": true, "trade-off": true, "trade-offs": true,
	"rationale": true, "note": true, "notes": true,
	"caveat": true, "caveats": true, "exception": true, "exceptions": true,
	"detail": true, "details": true, "implementation": true,
	"verification": true, "example": true, "examples": true,
	"condition": true, "conditions": true, "restriction": true, "restrictions": true, "timing": true,
	"scope": true, "follow-up": true, "followup": true, "impact": true,
	"alternatives": true, "alternatives considered": true,
}

var snippetPreambleLabels = map[string]bool{
	"context": true, "background": true, "problem": true, "motivation": true,
	"overview": true, "symptom": true, "symptoms": true, "situation": true,
	"history": true, "preamble": true, "setup": true, "incident": true,
	"trigger": true, "summary": true,
}

func classifySectionLabel(raw string) (snippetSectionRole, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	norm = strings.TrimRight(norm, ".:—–- ")
	norm = strings.Join(strings.Fields(norm), " ")
	if norm == "" {
		return snippetRoleBody, false
	}
	if snippetOperativeLabels[norm] {
		return snippetRoleOperative, true
	}
	if snippetPreambleLabels[norm] {
		return snippetRolePreamble, true
	}
	if snippetSecondaryLabels[norm] {
		return snippetRoleSecondary, true
	}
	// Handle compound headings like "Decision & Policy", "Fix / Workaround", "Root Cause Analysis".
	for _, prefix := range []string{"decision", "rule", "fix", "solution", "workaround", "resolution", "root cause", "recommendation", "invariant", "contract"} {
		if strings.HasPrefix(norm, prefix+" ") || strings.HasPrefix(norm, prefix+"/") || strings.HasPrefix(norm, prefix+"&") {
			return snippetRoleOperative, true
		}
	}
	for _, prefix := range []string{"context", "background", "problem", "symptom", "motivation", "overview"} {
		if strings.HasPrefix(norm, prefix+" ") || strings.HasPrefix(norm, prefix+"/") || strings.HasPrefix(norm, prefix+"&") {
			return snippetRolePreamble, true
		}
	}
	for _, prefix := range []string{"consequence", "rationale", "trade-off", "tradeoff", "caveat", "verification", "implementation"} {
		if strings.HasPrefix(norm, prefix+" ") || strings.HasPrefix(norm, prefix+"/") || strings.HasPrefix(norm, prefix+"&") {
			return snippetRoleSecondary, true
		}
	}
	return snippetRoleBody, false
}

// detectLineSectionHeader checks whether a single line starts a structured section.
// It returns (role, label, isHeader).
func detectLineSectionHeader(line string) (snippetSectionRole, string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return snippetRoleBody, "", false
	}
	if m := reATXHeading.FindStringSubmatch(trimmed); m != nil {
		label := strings.TrimSpace(m[1])
		role, _ := classifySectionLabel(label)
		return role, label, true
	}
	if m := reBoldLabel.FindStringSubmatch(trimmed); m != nil {
		label := strings.TrimSpace(m[1])
		if role, known := classifySectionLabel(label); known {
			return role, label, true
		}
	}
	if m := rePlainInlineLabel.FindStringSubmatch(trimmed); m != nil {
		label := strings.TrimSpace(m[1])
		if role, known := classifySectionLabel(label); known {
			return role, label, true
		}
	}
	// Standalone plain section heading (common in editor_blocks chunks where "## " was stripped).
	if len(trimmed) <= 32 && !strings.ContainsAny(trimmed, ".,;!?()[]{}") {
		if role, known := classifySectionLabel(trimmed); known {
			return role, trimmed, true
		}
	}
	return snippetRoleBody, "", false
}

func qualifiesRule(role snippetSectionRole, text string) bool {
	return reScope.MatchString(text) || reLimit.MatchString(text) ||
		(role != snippetRoleSecondary && reRuleCondition.MatchString(text))
}

func parseSnippetSections(body string, budget int) []snippetSection {
	lines := strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	structured := false
	for _, line := range lines {
		if _, _, ok := detectLineSectionHeader(line); ok {
			structured = true
			break
		}
	}

	var sections []snippetSection
	var role snippetSectionRole
	var label string
	var cur []string
	flush := func() {
		txt := compactSnippetWhitespace(strings.Join(cur, "\n"))
		cur = nil
		if txt == "" {
			return
		}

		// Scope and exception sections stay atomic. Elsewhere rank complete
		// sentences when a section is long or contains a qualifying clause.
		// A selected operative sentence brings its opening rule with it.
		sec := snippetSection{role: role, text: txt, lead: len(sections)}
		add := func(text string) {
			sec.index = len(sections)
			sec.text = text
			sections = append(sections, sec)
		}
		if !reScope.MatchString(label) && (utf8.RuneCountInString(txt) > budget || qualifiesRule(sec.role, sec.text)) {
			start := 0
			for _, end := range reSentenceBoundary.FindAllStringIndex(txt, -1) {
				add(txt[start : end[0]+1])
				start = end[1]
			}
			txt = txt[start:]
		}
		add(txt)
	}

	for _, line := range lines {
		if !structured {
			if strings.TrimSpace(line) == "" {
				flush()
				continue
			}
		} else if r, l, ok := detectLineSectionHeader(line); ok {
			flush()
			role, label = r, l
		}
		cur = append(cur, line)
	}
	flush()
	return sections
}

// compactSnippetWhitespace collapses repeated blank lines inside a section so
// compact snippets don't waste character budget on empty lines.
func compactSnippetWhitespace(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	out := make([]string, 0, len(lines))
	for _, ln := range lines {
		t := strings.TrimSpace(ln)
		if t == "" {
			continue
		}
		out = append(out, t)
	}
	return strings.Join(out, "\n")
}

// RecallReadNotice prefixes every abbreviated passage. Returning this notice
// alone means the rule could not fit with its restrictions.
const RecallReadNotice = "[Read source before use]"

// SelectRecallSnippet preserves the full text whenever it fits. A shorter
// preview always requires reading the source before applying the rule.
func SelectRecallSnippet(summary, body, prompt, kind string, maxChars int) string {
	if maxChars <= 0 {
		maxChars = 500
	}
	s, b := strings.TrimSpace(summary), strings.TrimSpace(body)
	if full := combineSummaryAndBody(s, b); utf8.RuneCountInString(full) <= maxChars {
		return full
	}
	s, compact := compactSnippetWhitespace(s), compactSnippetWhitespace(b)
	if full := combineSummaryAndBody(s, compact); utf8.RuneCountInString(full) <= maxChars {
		return full
	}

	remaining := maxChars - utf8.RuneCountInString(RecallReadNotice)
	if remaining < 0 {
		return "…"
	}
	if remaining <= 1 {
		return RecallReadNotice
	}
	if b == "" {
		b, s = s, ""
	}
	sections := parseSnippetSections(b, remaining-1)

	// Score sections by structural role + prompt query token overlap.
	qWords, qIDs, _ := TokenizeRecall(prompt)
	qWordSet := make(map[string]bool, len(qWords))
	for _, w := range qWords {
		qWordSet[w] = true
	}
	qIDSet := make(map[string]bool, len(qIDs))
	for _, id := range qIDs {
		qIDSet[id] = true
	}

	type scoredSec struct {
		sec   snippetSection
		score float64
	}
	scored := make([]scoredSec, 0, len(sections))
	for _, sec := range sections {
		sc := 0.0
		switch sec.role {
		case snippetRoleOperative:
			sc = 10.0
		case snippetRoleSecondary:
			sc = 3.0
		case snippetRoleBody:
			sc = 2.0
			if sec.index == 0 {
				sc += 0.5
			}
		case snippetRolePreamble:
			sc = -5.0
		}
		if len(qWordSet) > 0 || len(qIDSet) > 0 {
			sWords, sIDs, _ := TokenizeRecall(sec.text)
			matchedW := 0
			seenW := map[string]bool{}
			for _, w := range sWords {
				if qWordSet[w] && !seenW[w] {
					seenW[w] = true
					matchedW++
				}
			}
			matchedID := 0
			seenID := map[string]bool{}
			for _, id := range sIDs {
				if qIDSet[id] && !seenID[id] {
					seenID[id] = true
					matchedID++
				}
			}
			if len(qWordSet) > 0 {
				ratio := float64(matchedW) / float64(len(qWordSet))
				if ratio > 1.0 {
					ratio = 1.0
				}
				sc += ratio * 4.0
			}
			if matchedID > 0 {
				bonus := float64(matchedID) * 1.0
				if bonus > 2.0 {
					bonus = 2.0
				}
				sc += bonus
			}
		}
		scored = append(scored, scoredSec{sec: sec, score: sc})
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].sec.index < scored[j].sec.index
	})

	// Reserve the main passage and every recognized restriction as a unit.
	// No partial sentences, even when a summary exhausts the budget.
	fallbackMemory := func() string {
		// Plain `.md` memories have no page link, so returning only RecallReadNotice
		// would drop the memory entirely. Pack top-scored complete sections/sentences
		// that fit, or truncate the top one cleanly at a word boundary.
		capRunes := maxChars - 2 // reserve "\n…" or "…"
		if capRunes <= 0 {
			return "…"
		}
		sel := make([]bool, len(sections))
		rem := capRunes
		pickedAny := false
		for _, cand := range scored {
			if cand.sec.role == snippetRolePreamble && pickedAny {
				continue
			}
			cost := utf8.RuneCountInString(cand.sec.text)
			if pickedAny {
				cost++ // newline
			}
			if cost <= rem {
				sel[cand.sec.index] = true
				rem -= cost
				pickedAny = true
			}
		}
		if pickedAny {
			var parts []string
			for i, sec := range sections {
				if sel[i] {
					parts = append(parts, sec.text)
				}
			}
			return strings.Join(parts, "\n") + "\n…"
		}
		rs := []rune(scored[0].sec.text)
		if len(rs) > capRunes {
			rs = rs[:capRunes]
			cut := len(rs)
			for i := len(rs) - 1; i > capRunes/2; i-- {
				if rs[i] == ' ' || rs[i] == '\n' {
					cut = i
					break
				}
			}
			rs = rs[:cut]
		}
		return strings.TrimSpace(string(rs)) + "…"
	}
	take := func(text string) bool {
		cost := 1 + utf8.RuneCountInString(text) // newline and text
		if remaining < cost {
			return false
		}
		remaining -= cost
		return true
	}

	if len(scored) == 0 {
		return RecallReadNotice
	}
	main := scored[0].sec
	selected := make([]bool, len(sections))
	for _, sec := range sections {
		isLead := main.role == snippetRoleOperative && sec.index == main.lead
		if isLead || sec.index == main.index || qualifiesRule(sec.role, sec.text) {
			if !take(sec.text) {
				if kind == "memory" {
					return fallbackMemory()
				}
				return RecallReadNotice
			}
			selected[sec.index] = true
		}
	}
	// A summary repeated in an omitted section is still useful. Only
	// suppress it when the selected text itself contains it.
	for i, sec := range sections {
		if selected[i] && strings.Contains(sec.text, s) {
			s = ""
			break
		}
	}
	requiredSummary := s != "" && qualifiesRule(snippetRolePreamble, s)
	if requiredSummary && !take(s) {
		if kind == "memory" {
			return fallbackMemory()
		}
		return RecallReadNotice
	}

	// Keep adjacent operative sentences together before spending the rest
	// on a summary or on supporting sections.
	if main.role == snippetRoleOperative {
		for _, sec := range sections[main.lead:] {
			if sec.lead != main.lead {
				break
			}
			if !selected[sec.index] {
				if !take(sec.text) {
					break
				}
				selected[sec.index] = true
			}
		}
	}
	if s != "" && !requiredSummary && !take(s) {
		s = ""
	}
	for _, candidate := range scored {
		sec := candidate.sec
		if sec.role == snippetRolePreamble || sec.role == snippetRoleOperative {
			continue
		}
		if !selected[sec.index] && take(sec.text) {
			selected[sec.index] = true
		}
	}

	// Select by relevance but display in source order.
	var parts []string
	for i, sec := range sections {
		if selected[i] {
			parts = append(parts, sec.text)
		}
	}
	bodyText := strings.Join(parts, "\n")
	return RecallReadNotice + "\n" + combineSummaryAndBody(s, bodyText)
}

func combineSummaryAndBody(summary, body string) string {
	switch {
	case summary != "" && body != "" && !strings.Contains(body, summary):
		return summary + "\n" + body
	case body != "":
		return body
	default:
		return summary
	}
}
