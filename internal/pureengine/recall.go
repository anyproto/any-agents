package pureengine

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"
)

var (
	recallURLRe          = regexp.MustCompile(`https?://[^\s)\]>\"']+`)
	recallSpecialURLRe   = regexp.MustCompile(`https?://(?:linear\.app|github\.com)/[^\s)\]>\"']+`)
	recallURLSplitRe     = regexp.MustCompile(`[/#?=&_-]+`)
	recallURLSpaceRe     = regexp.MustCompile(`[/._?=&]+`)
	recallLeadWrapRe     = regexp.MustCompile(`(?i)^\s*(?:can we|could you|please|let'?s|pull (?:the|te) latest main and)\s+(?:implement|fix|do|check)\s+(?:this|that|it)\s*(?:cleanly)?\s*:?\s*`)
	recallMultiSpaceRe   = regexp.MustCompile(`\s+`)
	recallDirectiveRe    = regexp.MustCompile(`(?i)^\s*(?:yes|yep|yeah|ok|okay|sure|please|now|done|just)\b`)
	recallShortcutRe     = regexp.MustCompile(`(?i)(?:cmd(?:/ctrl)?|ctrl|⌘|command|shift|alt|opt|option)\s*(?:\+\s*([a-z0-9]+)|-\s*([a-z0-9]|enter|return|tab|space|esc|escape|backspace|delete|up|down|left|right|click|f[1-9]|f1[0-2]))\b|⌘\s*([a-z0-9])\b`)
	recallSelectAllRe    = regexp.MustCompile(`(?i)\bselect[\s-]+all\b`)
	recallSkipURLSegment = map[string]bool{
		"https:": true, "http:": true, "": true,
		"linear.app": true, "github.com": true,
		"anyorg": true, "anyproto": true,
		"issue": true, "pull": true, "blob": true, "tree": true, "main": true,
	}
)

var recallStopWords = map[string]bool{
	"a": true, "an": true, "the": true, "and": true, "or": true, "but": true,
	"if": true, "then": true, "else": true, "when": true, "while": true,
	"where": true, "what": true, "which": true, "who": true, "whom": true, "whose": true,
	"why": true, "how": true, "is": true, "are": true, "was": true, "were": true,
	"be": true, "been": true, "being": true, "do": true, "does": true, "did": true, "done": true,
	"have": true, "has": true, "had": true, "having": true,
	"can": true, "could": true, "will": true, "would": true, "shall": true, "should": true,
	"may": true, "might": true, "must": true, "let": true, "lets": true,
	"please": true, "yes": true, "no": true, "ok": true, "okay": true,
	"just": true, "now": true, "here": true, "there": true,
	"this": true, "that": true, "these": true, "those": true,
	"it": true, "its": true, "i": true, "you": true, "we": true, "they": true,
	"me": true, "my": true, "our": true, "your": true, "their": true,
	"to": true, "of": true, "in": true, "on": true, "at": true, "by": true,
	"for": true, "with": true, "about": true, "against": true, "between": true,
	"into": true, "through": true, "during": true, "before": true, "after": true,
	"above": true, "below": true, "from": true, "up": true, "down": true,
	"out": true, "off": true, "over": true, "under": true, "again": true,
	"further": true, "once": true, "both": true, "each": true, "few": true,
	"more": true, "most": true, "other": true, "some": true, "such": true,
	"only": true, "own": true, "same": true, "so": true, "than": true,
	"too": true, "very": true, "also": true,
	"make": true, "made": true, "making": true,
	"use": true, "used": true, "using": true,
	"work": true, "works": true, "working": true, "worked": true,
	"need": true, "needs": true, "want": true, "wants": true,
	"like": true, "look": true, "looks": true, "see": true,
	"check": true, "implement": true, "implemented": true,
	"clean": true, "cleanly": true, "fix": true, "fixed": true, "fixing": true,
	"add": true, "added": true, "adding": true,
	"update": true, "updated": true, "change": true, "changes": true, "changed": true,
	"run": true, "running": true, "new": true, "old": true,
	"good": true, "great": true, "better": true, "best": true,
	"way": true, "thing": true, "things": true,
	"something": true, "anything": true, "everything": true, "nothing": true,
	"one": true, "two": true, "three": true, "first": true, "last": true, "next": true,
	"http": true, "https": true, "www": true, "com": true, "org": true, "net": true, "io": true,
	"app": true, "github": true, "linear": true, "anyorg": true,
	"issue": true, "issues": true, "pull": true, "blob": true, "tree": true,
	"write": true, "writing": true, "written": true, "explain": true,
	"simple": true, "words": true, "carefully": true, "maybe": true,
	"suggest": true, "sure": true, "any": true,
	"format": true, "parse": true, "rename": true, "list": true, "show": true,
	// Common Russian function/conversational words so Cyrillic prompts don't drown out topic stems.
	"и": true, "в": true, "во": true, "не": true, "что": true, "он": true, "на": true,
	"я": true, "с": true, "со": true, "как": true, "а": true, "то": true, "все": true,
	"она": true, "так": true, "его": true, "но": true, "да": true, "ты": true, "к": true,
	"у": true, "же": true, "вы": true, "за": true, "бы": true, "по": true, "только": true,
	"ее": true, "её": true, "мне": true, "было": true, "вот": true, "от": true, "меня": true,
	"еще": true, "ещё": true, "нет": true, "о": true, "из": true, "ему": true, "теперь": true,
	"когда": true, "даже": true, "ну": true, "ли": true, "если": true, "уже": true, "или": true,
	"ни": true, "быть": true, "был": true, "до": true, "вас": true, "вам": true, "ведь": true,
	"там": true, "потом": true, "себя": true, "может": true, "они": true, "тут": true, "где": true,
	"есть": true, "надо": true, "для": true, "мы": true, "тебя": true, "их": true, "чем": true,
	"была": true, "сам": true, "без": true, "чего": true, "раз": true, "тоже": true, "под": true,
	"будет": true, "тогда": true, "кто": true, "этот": true, "того": true, "потому": true,
	"этого": true, "какой": true, "здесь": true, "этом": true, "мой": true, "чтобы": true,
	"сейчас": true, "были": true, "куда": true, "зачем": true, "всех": true, "можно": true,
	"при": true, "два": true, "об": true, "другой": true, "после": true, "над": true,
	"больше": true, "тот": true, "через": true, "эти": true, "нас": true, "про": true,
	"всего": true, "них": true, "много": true, "эту": true, "моя": true, "хорошо": true,
	"этой": true, "перед": true, "лучше": true, "том": true, "такой": true, "более": true,
	"конечно": true, "между": true, "это": true, "почему": true, "давай": true, "сделай": true,
	"покажи": true, "расскажи": true, "объясни": true, "привет": true, "спасибо": true,
	"ладно": true, "окей": true, "понял": true,
}

// recallWorkItemRe matches a work-item reference as people type it: APP-101, WEB-12.
var recallWorkItemRe = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}-[0-9]{1,7}\b`)

// General syntactic patterns for conceptual/textbook reference prompts and
// project/normative/debugging anchors (zero hardcoded library or repo names).
var (
	recallConceptPoliteLeadRe = regexp.MustCompile(`(?i)^(?:(?:can|could)\s+you\s+|please\s+|briefly\s+|quickly\s+|tell\s+me\s+|walk\s+me\s+through\s+|teach\s+me\s+|show\s+me\s+how\s+|i(?:'m|\s+am)\s+trying\s+to\s+understand\s+|i\s+want\s+to\s+understand\s+|help\s+me\s+understand\s+|are\s+you\s+sure\s+about\s+|what\s+do\s+you\s+think\s+(?:of|about)\s+)+`)
	recallConceptFrameLeadRe  = regexp.MustCompile(`(?i)^(?:in|for|with|under)\s+[^,?.]{1,42},\s+`)
	recallConceptHowWhatRe    = regexp.MustCompile(`(?i)^(?:(?:how|what|why|when)\s+(?:does|do)|what\s+are)\s+`)
	recallConceptHowSubjRe    = regexp.MustCompile(`(?i)^how\s+`)
	recallConceptWhatIsRe     = regexp.MustCompile(`(?i)^what(?:'s|s|\s+is|\s+are)\s+(?:(?:the\s+)?(?:difference|differences|purpose|meaning|behavior|behaviour|default|role|syntax|semantics|lifecycle|order|effect|advantage|disadvantage|tradeoff|trade-off|definition|distinction|relationship)\b|(?:a|an)\s+)`)
	recallConceptExplainRe    = regexp.MustCompile(`(?i)^(?:explain|describe|define|compare|contrast|summarize)\s+`)
	recallConceptPedagLeadRe  = regexp.MustCompile(`(?i)^(?:tell\s+me\s+|walk\s+me\s+through\s+|teach\s+me\s+|i(?:'m|\s+am)\s+trying\s+to\s+understand\s+|i\s+want\s+to\s+understand\s+|help\s+me\s+understand\s+|are\s+you\s+sure\s+about\s+|what\s+do\s+you\s+think\s+(?:of|about)\s+)`)
	recallConceptHappensRe    = regexp.MustCompile(`(?i)^what\s+happens\s+(?:when|if)\s+`)
	recallConceptWhichRe      = regexp.MustCompile(`(?i)^which\s+`)
	recallConceptBoolRe       = regexp.MustCompile(`(?i)^(?:does|do|is|are)\s+`)
	recallConceptCanRe        = regexp.MustCompile(`(?i)^(?:can|could)\s+`)
	recallConceptCompareRe    = regexp.MustCompile(`(?i)\b(?:differ(?:s|ing)?\s+from|difference\s+between|compared\s+(?:to|with)|versus|vs\.?|in\s+standard|under\s+the\s+hood|across\s+browsers|in\s+general)\b`)
	recallConceptMetaCmpRe    = regexp.MustCompile(`(?i)\bwhy\b.*\b(?:better|worse)\b|\b(?:better|worse)\b.*\b(?:than|compared\s+(?:to|with)|vs\.?)\b`)
	recallMetaEvalPrefixRe    = regexp.MustCompile(`(?i)^(?:write\s+why\s+each|explain\s+why\s+each|rate\s+each|score\s+each|summarize\s+this|translate\s+this|proofread\s+this|rewrite\s+this)\b[^:\n]*:`)
	recallErrorTraceMarkerRe  = regexp.MustCompile(`(?i)(?:\b(?:panic:|traceback|enoent|econnrefused|eaddrinuse|etimedout|sigsegv)\b|\berror:\s|\bat\s+\S+\s+\([^)]+:\d+)`)
	recallUpperFailMarkerRe   = regexp.MustCompile(`(?m)(?:^---\s+FAIL:|^FAIL\s+\S)`)

	recallAnchorFixRe       = regexp.MustCompile(`(?i)\b(?:release|build|version|patch|update|commit)\s+(?:fixed|resolved|repaired|regressed|broke)\b`)
	recallAnchorNormativeRe = regexp.MustCompile(`(?i)\b(?:should|must|supposed\s+to|safe\s+to|okay\s+to|ok\s+to|prefer|preferred|convention|policy|decision|workflow|guideline)\b`)
	recallAnchorOwnershipRe = regexp.MustCompile(`(?i)\b(?:i|i'm|i've|i'd|im|ive|my|me|we|we're|we've|our|us|here|locally|local|this\s+(?:repo|repository|project|codebase|app|branch|pr|pull\s+request|worktree|workspace|view|page|panel|menu|sidebar|editor|component|hook|plugin|server|client|script|file|test|suite|fix|change|issue|bug|error))\b`)
	recallAnchorPathOrErrRe = regexp.MustCompile(`(?i)(?:\b[a-z0-9._/-]+\.(?:tsx?|jsx?|mjs|cjs|go|rs|py|sh|md|json|ya?ml|toml|css|scss|sql|swift|kt)\b|(?:^|[\s(` + "`" + `"'])(?:src|scripts|docs|cmd|internal|packages|apps|content|testdata|e2e)/|(?:\./|~/)[a-z0-9._/-]+|\b(?:http\s+[45]\d\d|enoent|econnrefused|eaddrinuse|etimedout|sigsegv|panic:)\b)`)
	recallAnchorSymptomRe   = regexp.MustCompile(`(?i)\b(?:fail|fails|failed|failing|failure|failures|broken|breaks|broke|bug|bugs|crash|crashes|crashed|crashing|freeze|freezes|froze|frozen|stutter|stutters|stuttering|blank|blanks|blanked|flash|flashes|flashed|vanish|vanishes|vanished|flicker|flickers|flickering|leak|leaks|leaked|leaking|hang|hangs|hung|hanging|stuck|missing|regression|slower|sluggish|repro|reproduce|reopen|reopening|smoke-test|smoke\s+test|unpushed|reject|rejects|rejected|refuse|refuses|refused|blocked|backwards|hallucinate|hallucinates|hallucinated|hallucinating|hallucination|nothing\s+happens|does\s+nothing)\b`)
)

// ConceptualReferenceTier classifies whether a prompt has the syntactic form of an
// unanchored general textbook/reference question:
//   - 0: anchored project/debugging/normative prompt (normal thresholds)
//   - 1: soft unanchored capability question ("Can X ...?")
//   - 2: strong conceptual/definitional/comparative textbook question
//     ("How does X differ from Y?", "What does X do?", "Explain why X...",
//     "Walk me through how X...", "Which event fires first...?", "Does X ...?")
//
// RankSpaceRecall never hard-blocks conceptual prompts; it elevates the required
// evidence bar (higher for empirical Learnings than for approved Decisions) so
// tangential framework traps stay silent while direct project answers still clear.
func ConceptualReferenceTier(prompt string) int {
	p := strings.TrimSpace(prompt)
	if p == "" {
		return 0
	}
	hadPedagLead := recallConceptPedagLeadRe.MatchString(p)
	// Strip polite/pedagogical wrappers ("Tell me ...", "Walk me through ...", "Can you ...")
	// BEFORE checking ownership pronouns so "Walk me through..." does not look like project ownership.
	stripped := strings.TrimSpace(recallConceptPoliteLeadRe.ReplaceAllString(p, ""))
	if stripped == "" {
		return 0
	}
	// Any project, normative, ownership, file/shortcut/work-item, or symptom anchor exempts the prompt.
	if len(workItemRefs(p)) > 0 || recallShortcutRe.MatchString(p) {
		return 0
	}
	if recallAnchorNormativeRe.MatchString(stripped) ||
		recallAnchorOwnershipRe.MatchString(stripped) ||
		recallAnchorPathOrErrRe.MatchString(p) ||
		recallAnchorFixRe.MatchString(stripped) ||
		recallAnchorSymptomRe.MatchString(stripped) {
		return 0
	}
	core := strings.TrimSpace(recallConceptFrameLeadRe.ReplaceAllString(stripped, ""))
	if core == "" {
		return 0
	}
	if hadPedagLead && (recallConceptHowSubjRe.MatchString(core) || recallConceptExplainRe.MatchString(core) || recallConceptHowWhatRe.MatchString(core) || recallConceptMetaCmpRe.MatchString(core)) {
		return 2
	}
	if recallConceptMetaCmpRe.MatchString(core) && !strings.Contains(p, "?") {
		return 2
	}
	if strings.HasPrefix(strings.ToLower(p), "are you sure about ") || strings.HasPrefix(strings.ToLower(p), "what do you think ") {
		return 2
	}
	if recallConceptHowWhatRe.MatchString(core) ||
		recallConceptWhatIsRe.MatchString(core) ||
		recallConceptExplainRe.MatchString(core) ||
		recallConceptHappensRe.MatchString(core) {
		return 2
	}
	hasQuestion := strings.Contains(p, "?")
	if hasQuestion && (recallConceptCompareRe.MatchString(p) || recallConceptWhichRe.MatchString(core) || recallConceptBoolRe.MatchString(core)) {
		return 2
	}
	if hasQuestion && recallConceptCanRe.MatchString(core) {
		return 1
	}
	return 0
}

var recallNotificationXMLRe = regexp.MustCompile(`(?s)<(?:task|bash)-notification>.*?</(?:task|bash)-notification>|<system-reminder>.*?</system-reminder>|<agent-message\b[^>]*>.*?</agent-message>|<multimem-memory>.*?</multimem-memory>`)

var recallSkipPrefixes = []string{
	"<send_user_message_question_reply>",
	"This session is being continued from a previous conversation that ran out of context.",
	"The following is the Codex agent history ",
	"<task-notification>",
	"<bash-notification>",
	"<background-task",
	"<SYSTEM_MESSAGE>",
	"[Message] timestamp=",
	"Stop hook blocked termination:",
	"The following is a <SYSTEM_MESSAGE>",
	"<local-command-",
	"<command-name>",
	"<turn_aborted>",
	"Another Claude session sent a message:",
	"<agent-message",
}

// StripRecallHarnessWrappers removes embedded harness XML wrapper blocks and rejects
// automated/inter-agent wrapper messages (returning "") so search, ranking, and snippet
// selection only ever operate on real user prompt text.
func StripRecallHarnessWrappers(prompt string) string {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" {
		return ""
	}
	for _, prefix := range recallSkipPrefixes {
		if strings.HasPrefix(trimmed, prefix) {
			return ""
		}
	}
	if strings.Contains(trimmed, "-notification>") ||
		strings.Contains(trimmed, "<system-reminder>") ||
		strings.Contains(trimmed, "<agent-message") ||
		strings.Contains(trimmed, "<multimem-memory>") {
		trimmed = strings.TrimSpace(recallNotificationXMLRe.ReplaceAllString(trimmed, ""))
	}
	if trimmed == "" {
		return ""
	}
	for _, prefix := range recallSkipPrefixes {
		if strings.HasPrefix(trimmed, prefix) {
			return ""
		}
	}
	return trimmed
}

// ExtractPrimaryPromptIntent strips harness wrappers and pasted rubric tables or prose blobs
// after a short meta-evaluation directive ("write why each of these far from 10: <table...>")
// when the pasted body has no runtime error/traceback markers.
func ExtractPrimaryPromptIntent(prompt string) string {
	p := StripRecallHarnessWrappers(prompt)
	if p == "" {
		return ""
	}
	loc := recallMetaEvalPrefixRe.FindStringIndex(p)
	if loc == nil {
		return p
	}
	lead := strings.TrimSpace(p[:loc[1]-1])
	rest := p[loc[1]:]
	if utf8.RuneCountInString(lead) >= 120 || len(rest) < 300 {
		return p
	}
	if recallErrorTraceMarkerRe.MatchString(rest) || recallUpperFailMarkerRe.MatchString(rest) {
		return p
	}
	return lead
}

// IsConceptualReferencePrompt reports whether a prompt is classified as an unanchored
// conceptual/reference question (tier > 0).
func IsConceptualReferencePrompt(prompt string) bool {
	return ConceptualReferenceTier(prompt) > 0
}

// NormalizeRecallQuery unpacks Linear/GitHub URLs, normalizes Command symbols,
// strips leading conversational wrappers, collapses whitespace, and caps at 450 bytes.
func NormalizeRecallQuery(prompt string) string {
	s := strings.ReplaceAll(prompt, "⌘", "Cmd+")
	s = recallSpecialURLRe.ReplaceAllStringFunc(s, func(u string) string {
		parts := recallURLSplitRe.Split(u, -1)
		kept := make([]string, 0, len(parts))
		for _, p := range parts {
			if !recallSkipURLSegment[strings.ToLower(p)] {
				kept = append(kept, p)
			}
		}
		if len(kept) == 0 {
			return " "
		}
		return " " + strings.Join(kept, " ") + " "
	})
	if stripped := recallLeadWrapRe.ReplaceAllString(s, ""); strings.TrimSpace(stripped) != "" {
		s = stripped
	}
	s = strings.TrimSpace(recallMultiSpaceRe.ReplaceAllString(s, " "))
	if len(s) > 450 {
		s = s[:450]
	}
	if s == "" {
		p := strings.TrimSpace(prompt)
		if len(p) > 450 {
			p = p[:450]
		}
		return p
	}
	return s
}

func isASCIIWord(w string) bool {
	for i := 0; i < len(w); i++ {
		if w[i] >= 0x80 {
			return false
		}
	}
	return true
}

func isCyrillicWord(w string) bool {
	hasCyr := false
	for _, r := range w {
		if unicode.Is(unicode.Cyrillic, r) {
			hasCyr = true
		} else if !unicode.IsDigit(r) {
			return false
		}
	}
	return hasCyr
}

var russianSuffixes = []string{
	"ами", "ями", "ого", "его", "ому", "ему", "ать", "ять", "ить", "еть",
	"ется", "ются", "ов", "ев", "ей", "ам", "ям", "ах", "ях", "ом", "ем",
	"ой", "ую", "юю", "ый", "ий", "ая", "яя", "ое", "ее", "ые", "ие",
	"а", "я", "ы", "и", "у", "ю", "е", "о",
}

func stemRussian(w string) string {
	n := utf8.RuneCountInString(w)
	if n < 5 {
		return w
	}
	for _, suf := range russianSuffixes {
		if strings.HasSuffix(w, suf) {
			base := w[:len(w)-len(suf)]
			if utf8.RuneCountInString(base) >= 4 {
				return base
			}
		}
	}
	return w
}

func recallStem(w string) string {
	if !isASCIIWord(w) {
		if isCyrillicWord(w) {
			return stemRussian(w)
		}
		return w
	}
	if len(w) <= 3 {
		return w
	}
	switch w {
	case "behaviour", "behavior":
		return "behavior"
	case "noisy":
		return "nois"
	case "flaky":
		return "flak"
	}
	out := w
	if strings.HasSuffix(out, "ies") && len(out) > 4 {
		out = out[:len(out)-3] + "y"
	} else {
		matched := false
		for _, suf := range []string{"aggable", "ing", "tion", "sion", "ment", "ness", "able", "ible", "ates", "ated"} {
			if strings.HasSuffix(out, suf) && len(out)-len(suf) >= 3 {
				b := out[:len(out)-len(suf)]
				if len(b) >= 4 && b[len(b)-1] == b[len(b)-2] && !strings.ContainsRune("lsz", rune(b[len(b)-1])) {
					b = b[:len(b)-1]
				}
				out = b
				matched = true
				break
			}
		}
		if !matched {
			switch {
			case strings.HasSuffix(out, "ed") && len(out) > 4:
				b := out[:len(out)-2]
				if len(b) >= 4 && b[len(b)-1] == b[len(b)-2] && !strings.ContainsRune("lsz", rune(b[len(b)-1])) {
					b = b[:len(b)-1]
				}
				out = b
			case len(out) > 4 && (strings.HasSuffix(out, "ches") || strings.HasSuffix(out, "shes") || strings.HasSuffix(out, "xes") || strings.HasSuffix(out, "sses") || strings.HasSuffix(out, "zes") || strings.HasSuffix(out, "tes")):
				if strings.HasSuffix(out, "tes") {
					out = out[:len(out)-1]
				} else {
					out = out[:len(out)-2]
				}
			case strings.HasSuffix(out, "s") && !strings.HasSuffix(out, "ss") && !strings.HasSuffix(out, "us") && !strings.HasSuffix(out, "is") && len(out) > 3:
				out = out[:len(out)-1]
			}
		}
	}
	if len(out) >= 5 && strings.HasSuffix(out, "e") && !strings.HasSuffix(out, "ee") {
		out = out[:len(out)-1]
	}
	return out
}

func hasCamelCase(s string) bool {
	if len(s) < 2 {
		return false
	}
	hasUpperAfterFirst := false
	hasLower := false
	for i, r := range s {
		if i > 0 && r >= 'A' && r <= 'Z' {
			hasUpperAfterFirst = true
		}
		if r >= 'a' && r <= 'z' {
			hasLower = true
		}
	}
	return hasUpperAfterFirst && hasLower
}

func hasAlphaAndDigit(s string) bool {
	hasA, hasD := false, false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			hasA = true
		} else if r >= '0' && r <= '9' {
			hasD = true
		}
	}
	return hasA && hasD
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Called only for ASCII words emitted by forEachRecallRawWord.
func splitCamelCase(s string) []string {
	var out []string
	start := 0
	isUpper := func(r byte) bool { return r >= 'A' && r <= 'Z' }
	isLower := func(r byte) bool { return r >= 'a' && r <= 'z' }
	isDigit := func(r byte) bool { return r >= '0' && r <= '9' }
	for i := 1; i < len(s); i++ {
		prev, cur := s[i-1], s[i]
		split := false
		switch {
		case isLower(prev) && isUpper(cur):
			split = true
		case isDigit(prev) != isDigit(cur):
			split = true
		case isUpper(prev) && isUpper(cur) && i+1 < len(s) && isLower(s[i+1]):
			split = true
		}
		if split {
			out = append(out, s[start:i])
			start = i
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}

func containsASCIIFold(s, sub string) bool {
	if len(sub) == 0 {
		return true
	}
	if len(s) < len(sub) {
		return false
	}
	lowerByte := func(b byte) byte {
		if b >= 'A' && b <= 'Z' {
			return b + ('a' - 'A')
		}
		return b
	}
	first := lowerByte(sub[0])
	limit := len(s) - len(sub)
	for i := 0; i <= limit; i++ {
		if lowerByte(s[i]) != first {
			continue
		}
		match := true
		for j := 1; j < len(sub); j++ {
			if lowerByte(s[i+j]) != lowerByte(sub[j]) {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func hasShortcutKeywordFold(s string) bool {
	return containsASCIIFold(s, "cmd") ||
		containsASCIIFold(s, "ctrl") ||
		containsASCIIFold(s, "shift") ||
		containsASCIIFold(s, "alt") ||
		containsASCIIFold(s, "opt") ||
		containsASCIIFold(s, "command") ||
		containsASCIIFold(s, "option")
}

func isASCIIAlnum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// forEachRecallRawWord scans word tokens (ASCII fast path + Unicode letters/numbers)
// with internal '-', '+', '.' connectors without regex allocation.
func forEachRecallRawWord(s string, fn func(rw string)) {
	n := len(s)
	if isASCIIWord(s) {
		i := 0
		for i < n {
			for i < n && !isASCIIAlnum(s[i]) {
				i++
			}
			if i >= n {
				break
			}
			start := i
			for i < n && isASCIIAlnum(s[i]) {
				i++
			}
			for i+1 < n && (s[i] == '-' || s[i] == '+' || s[i] == '.') && isASCIIAlnum(s[i+1]) {
				i++
				for i < n && isASCIIAlnum(s[i]) {
					i++
				}
			}
			fn(s[start:i])
		}
		return
	}
	isWordRune := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }
	i := 0
	for i < n {
		r, sz := utf8.DecodeRuneInString(s[i:])
		if !isWordRune(r) {
			i += sz
			continue
		}
		start := i
		i += sz
		for i < n {
			r, sz = utf8.DecodeRuneInString(s[i:])
			if isWordRune(r) {
				i += sz
				continue
			}
			if (r == '-' || r == '+' || r == '.') && i+sz < n {
				nr, _ := utf8.DecodeRuneInString(s[i+sz:])
				if isWordRune(nr) {
					i += sz
					continue
				}
			}
			break
		}
		fn(s[start:i])
	}
}

// forEachRecallPart splits rw on '-', '+', '.', '/' by slicing without regex or allocation.
func forEachRecallPart(rw string, fn func(part string)) {
	start := 0
	for i := 0; i < len(rw); i++ {
		c := rw[i]
		if c == '-' || c == '+' || c == '.' || c == '/' {
			if i > start {
				fn(rw[start:i])
			}
			start = i + 1
		}
	}
	if start < len(rw) {
		fn(rw[start:])
	}
}

func sortCompact(xs []string) []string {
	if len(xs) <= 1 {
		return xs
	}
	slices.Sort(xs)
	return slices.Compact(xs)
}

func sortedContains(xs []string, target string) bool {
	_, ok := slices.BinarySearch(xs, target)
	return ok
}

func hashBigram(a, b string) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	for i := 0; i < len(a); i++ {
		h ^= uint64(a[i])
		h *= prime64
	}
	h ^= 0
	h *= prime64
	for i := 0; i < len(b); i++ {
		h ^= uint64(b[i])
		h *= prime64
	}
	return h
}

func sortCompactUint64(xs []uint64) []uint64 {
	if len(xs) <= 1 {
		return xs
	}
	slices.Sort(xs)
	return slices.Compact(xs)
}

func sortedContainsUint64(xs []uint64, target uint64) bool {
	_, ok := slices.BinarySearch(xs, target)
	return ok
}

// TokenizeRecall extracts canonical deduplicated word stems, technical/shortcut identifiers,
// and hashed adjacent stem bigrams from text.
func TokenizeRecall(text string) (words, ids []string, bigrams []uint64) {
	var buf recallTokenBuffer
	return buf.tokenize(text)
}

// Each index worker can reuse its own scratch space across documents.
type recallTokenBuffer struct {
	words, ids []string
	bigrams    []uint64
}

func (buf *recallTokenBuffer) tokenize(text string) (words, ids []string, bigrams []uint64) {
	if text == "" {
		return nil, nil, nil
	}
	if buf.words == nil {
		buf.words = make([]string, 0, 24)
		buf.ids = make([]string, 0, 8)
		buf.bigrams = make([]uint64, 0, 24)
	}
	words, ids, bigrams = buf.words[:0], buf.ids[:0], buf.bigrams[:0]

	if strings.Contains(text, "⌘") || (strings.ContainsAny(text, "+-") && hasShortcutKeywordFold(text)) {
		for _, m := range recallShortcutRe.FindAllStringSubmatch(text, -1) {
			key := strings.ToLower(m[1])
			if key == "" {
				key = strings.ToLower(m[2])
			}
			if key == "" {
				key = strings.ToLower(m[3])
			}
			if key == "" {
				continue
			}
			full := strings.ReplaceAll(strings.ToLower(m[0]), "⌘", "cmd+")
			full = strings.ReplaceAll(full, "cmd/ctrl", "cmd")
			full = strings.Join(strings.Fields(full), "")
			if strings.Contains(full, "shift") {
				ids = append(ids, "sc:shift+"+key)
			} else {
				ids = append(ids, "sc:cmd+"+key)
			}
		}
	}

	norm := text
	if containsASCIIFold(norm, "select") {
		norm = recallSelectAllRe.ReplaceAllString(norm, "select-all")
	}
	if strings.Contains(norm, "://") {
		norm = recallURLRe.ReplaceAllStringFunc(norm, func(u string) string {
			return " " + recallURLSpaceRe.ReplaceAllString(u, " ") + " "
		})
	}

	prevStem := ""
	addWord := func(word string) {
		if utf8.RuneCountInString(word) < 2 || recallStopWords[word] || (len(word) < 3 && allDigits(word)) {
			return
		}
		st := recallStem(word)
		if utf8.RuneCountInString(st) < 2 || (st != word && recallStopWords[st]) {
			return
		}
		words = append(words, st)
		if prevStem != "" && prevStem != st {
			bigrams = append(bigrams, hashBigram(prevStem, st))
		}
		prevStem = st
	}
	forEachRecallRawWord(norm, func(rw string) {
		if utf8.RuneCountInString(rw) < 2 {
			return
		}
		// Lowercase ASCII words have no identifier features or separators.
		// Skip case folding and splitting for the common prose path.
		plain := true
		for i := range len(rw) {
			if rw[i] < 'a' || rw[i] > 'z' {
				plain = false
				break
			}
		}
		if plain {
			addWord(rw)
			return
		}
		low := strings.ToLower(rw)
		if (hasCamelCase(rw) || strings.ContainsAny(low, "-.") || hasAlphaAndDigit(low)) && !recallStopWords[low] {
			ids = append(ids, "id:"+strings.ReplaceAll(low, "-", ""))
		}
		forEachRecallPart(rw, func(p string) {
			if hasCamelCase(p) {
				ids = append(ids, "id:"+strings.ToLower(p))
				for _, sp := range splitCamelCase(p) {
					addWord(strings.ToLower(sp))
				}
			} else {
				addWord(strings.ToLower(p))
			}
		})
	})

	// Keep any grown buffers for this worker, but give each document
	// independent slices of just the compacted tokens.
	buf.words, buf.ids, buf.bigrams = words, ids, bigrams
	words = append([]string(nil), sortCompact(words)...)
	ids = append([]string(nil), sortCompact(ids)...)
	bigrams = append([]uint64(nil), sortCompactUint64(bigrams)...)
	return words, ids, bigrams
}

// recallConversationalWords are generic conversational / meta-turn stems used ONLY by
// IsEligibleRecallPrompt to avoid running search on assistant-directed chitchat or status
// checks ("What did you end up changing?", "Looks clean, let's move on to the next step.").
// They are NOT stop words during document scoring so technical queries keep full precision.
var recallConversationalWords = map[string]bool{
	"actual": true, "actually": true, "ahead": true, "already": true, "almost": true, "answer": true,
	"approach": true, "ask": true, "awesom": true, "back": true, "begin": true,
	"beginn": true, "bit": true, "clarify": true, "confirm": true, "continu": true,
	"cool": true, "detail": true, "did": true, "differ": true, "different": true,
	"doubl": true, "elaborat": true, "end": true, "enough": true, "exact": true,
	"far": true, "feel": true, "finish": true, "follow": true, "give": true,
	"go": true, "going": true, "happen": true, "help": true, "hold": true,
	"idea": true, "item": true, "keep": true, "know": true, "left": true,
	"mean": true, "mind": true, "minut": true, "moment": true, "move": true,
	"never": true, "nice": true, "okay": true, "order": true, "output": true,
	"part": true, "perfect": true, "pick": true, "plan": true, "point": true,
	"previou": true, "proceed": true, "progres": true, "progress": true, "question": true,
	"quick": true, "ready": true, "reason": true, "recheck": true, "remain": true,
	"repeat": true, "reply": true, "result": true, "review": true, "right": true,
	"second": true, "seem": true, "sens": true, "skip": true, "sorry": true,
	"sound": true, "start": true, "statu": true, "step": true, "still": true,
	"stop": true, "summary": true, "sure": true, "talk": true, "task": true,
	"tell": true, "thank": true, "think": true, "thought": true, "time": true,
	"try": true, "understand": true, "wait": true, "wrap": true, "wrong": true, "yet": true,
}

// IsEligibleRecallPrompt decides whether a prompt should trigger automatic recall.
func IsEligibleRecallPrompt(prompt string) bool {
	trimmed := StripRecallHarnessWrappers(prompt)
	if trimmed == "" || strings.HasPrefix(trimmed, "/") || strings.HasPrefix(trimmed, "!") {
		return false
	}
	p := ExtractPrimaryPromptIntent(trimmed)
	if p == "" || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "!") {
		return false
	}
	words, ids, _ := TokenizeRecall(p)
	if recallDirectiveRe.MatchString(p) && len(words) <= 3 && len(ids) == 0 {
		return false
	}
	// Pure conversational / assistant-directed meta-turns with no identifiers, quotes,
	// or work-item references and at most one non-conversational word need no search.
	// Note: ignore apostrophes in contractions ("let's", "didn't") when checking for quoted phrases.
	hasQuotedPhrase := strings.ContainsAny(p, "\"`") || topicQuoteRe.MatchString(p)
	if len(ids) == 0 && len(workItemRefs(p)) == 0 && !hasQuotedPhrase {
		substantive := 0
		for _, w := range words {
			if !recallConversationalWords[w] {
				substantive++
			}
		}
		if substantive <= 1 && len(words) <= 6 {
			return false
		}
	}
	nFields := len(strings.Fields(p))
	nRunes := utf8.RuneCountInString(p)
	if nRunes >= 20 && nFields >= 4 && (len(words) >= 2 || len(ids) >= 1) {
		return true
	}
	if nRunes >= 12 && nFields >= 2 && (len(ids) >= 1 || len(words) >= 3) {
		return true
	}
	return false
}

// RecallDoc holds pre-tokenized metadata for one active Decision or Learning.
type RecallDoc struct {
	ObjectID string
	Kind     string // "decision" | "learning"
	Title    string
	Summary  string
	Repo     string
	Portable bool
	Words    []string
	IDs      []string
	Bigrams  []uint64
}

// RecallCorpusIndex holds an in-memory IDF index over active Decisions & Learnings for one space.
type RecallCorpusIndex struct {
	SpaceID string
	Docs    map[string]*RecallDoc
	DF      map[string]int

	// Filled only for the current hook invocation, before publishing the index.
	prepared map[string]recallQuery
}

type recallQuery struct {
	words, ids []string
	lexical    []RecallLexHit
}

// WithPrompts prepares the corpus scans while the server is searching. The
// returned index shares immutable documents but has its own exact-prompt
// results. A different question always uses the ordinary scoring path.
func (idx RecallCorpusIndex) WithPrompts(prompts ...string) *RecallCorpusIndex {
	idx.prepared = make(map[string]recallQuery, len(prompts))
	for _, prompt := range prompts {
		idx.prepared[prompt] = idx.query(prompt)
	}
	return &idx
}

func (idx *RecallCorpusIndex) query(prompt string) recallQuery {
	if q, ok := idx.prepared[prompt]; ok {
		return q
	}
	words, ids, bigrams := TokenizeRecall(prompt)
	if locationTerms(prompt) != prompt {
		words = sortCompact(append(words, "checkout"))
	}
	if len(ids) == 0 && (len(words) < 2 || (len(words) <= 3 && recallDirectiveRe.MatchString(prompt))) {
		return recallQuery{}
	}
	return recallQuery{words, ids, idx.ScoreLexicalTopK(words, ids, bigrams, 12)}
}

// Count returns the number of indexed active documents.
func (idx *RecallCorpusIndex) Count() int {
	if idx == nil {
		return 0
	}
	return len(idx.Docs)
}

func (idx *RecallCorpusIndex) idf(tok string) float64 {
	n := float64(len(idx.Docs))
	df := float64(idx.DF[tok])
	return math.Log((n+1.0)/(df+1.0)) + 1.0
}

// evidenceIDF computes corpus IDF smoothed with a minimum effective corpus size of 16
// so small spaces (e.g., 1-10 records) still credit genuine lexical overlap without
// letting rank-normalized hybrid scores bypass the cosine floor.
func (idx *RecallCorpusIndex) evidenceIDF(tok string) float64 {
	n := max(float64(len(idx.Docs)), 16.0)
	df := float64(idx.DF[tok])
	return math.Log((n+1.0)/(df+1.0)) + 1.0
}

// BuildRecallCorpusIndex builds an in-memory IDF index over all current, non-excluded Decisions
// and current, non-stale, non-excluded Learnings in spaceID.
func BuildRecallCorpusIndex(
	spaceID string,
	derived *DerivedState,
	portableDec func(DecisionView) bool,
	portableLrn func(LearningView) bool,
) *RecallCorpusIndex {
	if derived == nil || spaceID == "" {
		return nil
	}
	type docWork struct {
		doc  *RecallDoc
		text string
	}
	work := make([]docWork, 0, len(derived.Decisions)+len(derived.Learnings))
	for _, dv := range derived.Decisions {
		if dv.Ref.SpaceID != spaceID || !dv.RecallEligible() {
			continue
		}
		port := false
		if portableDec != nil {
			port = portableDec(dv)
		}
		text := dv.Title + " " + dv.Summary + " " + dv.Subject.Key + " " + strings.Join(dv.Subject.CanonicalAreas, " ")
		work = append(work, docWork{
			doc: &RecallDoc{
				ObjectID: dv.Ref.ObjectID,
				Kind:     "decision",
				Title:    dv.Title,
				Summary:  dv.Summary,
				Repo:     dv.Subject.CanonicalRepoID,
				Portable: port,
			},
			text: text,
		})
	}
	for _, lv := range derived.Learnings {
		if lv.Ref.SpaceID != spaceID || !lv.RecallEligible() {
			continue
		}
		port := false
		if portableLrn != nil {
			port = portableLrn(lv)
		}
		text := lv.Title + " " + lv.Summary + " " + lv.Key + " " + strings.Join(lv.Areas, " ")
		work = append(work, docWork{
			doc: &RecallDoc{
				ObjectID: lv.Ref.ObjectID,
				Kind:     "learning",
				Title:    lv.Title,
				Summary:  lv.Summary,
				Repo:     lv.Repo,
				Portable: port,
			},
			text: text,
		})
	}

	// Tokenize in parallel across 4 workers for large spaces; populate Docs & DF single-threaded.
	tokenize := func(batch []docWork) {
		var buf recallTokenBuffer
		for _, dw := range batch {
			dw.doc.Words, dw.doc.IDs, dw.doc.Bigrams = buf.tokenize(dw.text)
		}
	}
	if len(work) >= 256 {
		const workers = 4
		chunk := (len(work) + workers - 1) / workers
		var wg sync.WaitGroup
		for start := 0; start < len(work); start += chunk {
			end := min(start+chunk, len(work))
			wg.Add(1)
			go func(slice []docWork) {
				defer wg.Done()
				tokenize(slice)
			}(work[start:end])
		}
		wg.Wait()
	} else {
		tokenize(work)
	}

	idx := &RecallCorpusIndex{
		SpaceID: spaceID,
		Docs:    make(map[string]*RecallDoc, len(work)),
		DF:      make(map[string]int, 4096),
	}
	for _, dw := range work {
		idx.Docs[dw.doc.ObjectID] = dw.doc
		for _, t := range dw.doc.Words {
			idx.DF[t]++
		}
		for _, t := range dw.doc.IDs {
			idx.DF[t]++
		}
	}
	return idx
}

// RecallLexHit is one lexical candidate scored against RecallCorpusIndex.
type RecallLexHit struct {
	ObjectID string
	Score    float64
}

// ScoreLexicalTopK returns up to k active documents matching the tokenized query with score >= 2.2.
func (idx *RecallCorpusIndex) ScoreLexicalTopK(qWords, qIDs []string, qBigrams []uint64, k int) []RecallLexHit {
	if idx == nil || len(idx.Docs) == 0 || k <= 0 {
		return nil
	}
	if len(qWords) < 2 && len(qIDs) == 0 {
		return nil
	}
	wordQIDF := 0.0
	for _, t := range qWords {
		wordQIDF += idx.idf(t)
	}
	idQIDF := 0.0
	for _, t := range qIDs {
		if idx.DF[t] > 0 {
			idQIDF += idx.idf(t)
		}
	}
	totalQIDF := wordQIDF + 0.5*idQIDF
	if totalQIDF <= 0 {
		return nil
	}
	bigramIDF := math.Log(float64(len(idx.Docs)+1)) + 1.0

	var cands []RecallLexHit
	for _, doc := range idx.Docs {
		swCount := 0
		swIDF := 0.0
		for _, t := range qWords {
			if sortedContains(doc.Words, t) {
				swCount++
				swIDF += idx.idf(t)
			}
		}
		sidCount := 0
		sidIDF := 0.0
		for _, t := range qIDs {
			if sortedContains(doc.IDs, t) {
				sidCount++
				sidIDF += idx.idf(t)
			}
		}
		if swCount < 2 && sidCount == 0 {
			continue
		}
		if sidCount > 0 && swCount == 0 && len(qWords) > 2 {
			continue
		}
		sbiIDF := 0.0
		for _, bh := range qBigrams {
			if sortedContainsUint64(doc.Bigrams, bh) {
				sbiIDF += bigramIDF
			}
		}
		sIDF := swIDF + 0.9*sidIDF + 0.4*sbiIDF
		cov := swIDF / max(wordQIDF, 1.0)
		if sidCount > 0 {
			if alt := (swIDF + 0.6*sidIDF) / max(totalQIDF, 1.0); alt > cov {
				cov = alt
			}
		}
		docNorm := math.Sqrt(max(float64(len(doc.Words)), 4.0))
		lexSc := (sIDF / docNorm) * (0.45 + 0.55*min(cov, 1.2))
		if lexSc >= 2.2 {
			cands = append(cands, RecallLexHit{ObjectID: doc.ObjectID, Score: lexSc})
		}
	}
	slices.SortFunc(cands, func(a, b RecallLexHit) int {
		if a.Score > b.Score {
			return -1
		}
		if a.Score < b.Score {
			return 1
		}
		return strings.Compare(a.ObjectID, b.ObjectID)
	})
	if len(cands) > k {
		cands = cands[:k]
	}
	return cands
}

// RecallSearchLexHit is one corpus match for explicit ConnectSearch (including single-word
// or single-identifier queries such as "Cmd+D" or "APP-102").
type RecallSearchLexHit struct {
	ObjectID    string
	MatchedIDF  float64
	Coverage    float64
	SharedWords int
	SharedIDs   int
	LexScore    float64
}

// ScoreSearchLexical scores active Decisions and Learnings for explicit search queries,
// including short single-identifier ("Cmd+D", "APP-102") and single-word queries that
// automatic prompt recall intentionally skips.
func (idx *RecallCorpusIndex) ScoreSearchLexical(qWords, qIDs []string, qBigrams []uint64, k int) []RecallSearchLexHit {
	if idx == nil || len(idx.Docs) == 0 || k <= 0 || (len(qWords) == 0 && len(qIDs) == 0) {
		return nil
	}
	promptIDF := 0.0
	for _, t := range qWords {
		promptIDF += idx.evidenceIDF(t)
	}
	for _, t := range qIDs {
		promptIDF += 0.9 * idx.evidenceIDF(t)
	}
	if promptIDF <= 0 {
		return nil
	}
	bigramIDF := math.Log(float64(len(idx.Docs)+1)) + 1.0

	var out []RecallSearchLexHit
	for _, doc := range idx.Docs {
		swCount := 0
		swIDF := 0.0
		for _, t := range qWords {
			if sortedContains(doc.Words, t) {
				swCount++
				swIDF += idx.evidenceIDF(t)
			}
		}
		sidCount := 0
		sidIDF := 0.0
		for _, t := range qIDs {
			if sortedContains(doc.IDs, t) {
				sidCount++
				sidIDF += idx.evidenceIDF(t)
			}
		}
		if swCount == 0 && sidCount == 0 {
			continue
		}
		// Multi-word queries without an identifier match require at least 2 shared words
		// (or 1 when the query itself is a single word) to avoid flooding with 1-word matches.
		if sidCount == 0 && len(qWords) >= 2 && swCount < 2 {
			continue
		}
		sbiIDF := 0.0
		for _, bh := range qBigrams {
			if sortedContainsUint64(doc.Bigrams, bh) {
				sbiIDF += bigramIDF
			}
		}
		matchedIDF := swIDF + 0.9*sidIDF
		cov := min(1.0, matchedIDF/promptIDF)
		docNorm := math.Sqrt(max(float64(len(doc.Words)), 4.0))
		lexSc := ((matchedIDF + 0.4*sbiIDF) / docNorm) * (0.45 + 0.55*min(cov, 1.2))
		// Always keep exact identifier matches (e.g., "Cmd+D", "APP-102") even when
		// the query has zero extra words and docNorm pulls lexSc below 2.2.
		if sidCount == 0 && len(qWords) >= 2 && lexSc < 1.8 {
			continue
		}
		out = append(out, RecallSearchLexHit{
			ObjectID:    doc.ObjectID,
			MatchedIDF:  matchedIDF,
			Coverage:    cov,
			SharedWords: swCount,
			SharedIDs:   sidCount,
			LexScore:    lexSc,
		})
	}
	slices.SortFunc(out, func(a, b RecallSearchLexHit) int {
		if a.SharedIDs != b.SharedIDs && len(qIDs) > 0 {
			if a.SharedIDs > b.SharedIDs {
				return -1
			}
			return 1
		}
		if a.LexScore > b.LexScore {
			return -1
		}
		if a.LexScore < b.LexScore {
			return 1
		}
		return strings.Compare(a.ObjectID, b.ObjectID)
	})
	if len(out) > k {
		out = out[:k]
	}
	return out
}

// ScoreSearchEvidence computes an absolute relevance score for one candidate in explicit
// ConnectSearch by combining vector cosine (when available), corpus-IDF lexical evidence,
// exact identifier overlap, and fused server rank score.
func ScoreSearchEvidence(idx *RecallCorpusIndex, objectID, bodyBuf string, qWords, qIDs []string, cosine, fusedScore float64, hasVector bool) (score float64, idMatches int) {
	var docWords, docIDs []string
	if idx != nil {
		if doc := idx.Docs[objectID]; doc != nil {
			docWords = doc.Words
			docIDs = doc.IDs
		}
	}
	var bodyW, bodyIDs []string
	if bodyBuf != "" {
		bodyW, bodyIDs, _ = TokenizeRecall(bodyBuf)
	}
	promptIDF := 0.0
	matchedWordIDF := 0.0
	for _, t := range qWords {
		idf := 2.5
		if idx != nil {
			idf = idx.evidenceIDF(t)
		}
		promptIDF += idf
		if sortedContains(docWords, t) || (len(bodyW) > 0 && sortedContains(bodyW, t)) {
			matchedWordIDF += idf
		}
	}
	matchedIDIDF := 0.0
	for _, t := range qIDs {
		idf := 4.0
		if idx != nil {
			idf = idx.evidenceIDF(t)
		}
		promptIDF += 0.9 * idf
		if sortedContains(docIDs, t) || (len(bodyIDs) > 0 && sortedContains(bodyIDs, t)) {
			idMatches++
			matchedIDIDF += idf
		}
	}
	matchedIDF := matchedWordIDF + 0.9*matchedIDIDF
	cov := 0.0
	if promptIDF > 0 {
		cov = min(1.0, matchedIDF/promptIDF)
	}
	lexEv := recallLexWeight * min(matchedIDF, recallLexCap) * min(1.0, cov/recallCovFull)
	idBonus := 0.0
	if len(qIDs) > 0 && idMatches > 0 {
		idBonus = 0.35 * (float64(idMatches) / float64(len(qIDs)))
	}
	if hasVector {
		return cosine + lexEv + idBonus + 0.08*fusedScore, idMatches
	}
	return fusedScore + 0.5*lexEv + idBonus, idMatches
}

// RecallServerHit is the pureengine representation of one server search hit.
type RecallServerHit struct {
	BothLegs bool // the same chunk independently appeared in both search legs
	ObjectID string
	Dataset  string
	Scope    string
	RecordID string
	Data     string
	Score    float64
	Match    string
}

func (h RecallServerHit) isBodyOrBasic() bool {
	return h.Dataset == "editor_blocks" || (h.Dataset == "prop" && h.Scope == "basic" && (h.RecordID == "name" || h.RecordID == "description"))
}

func (h RecallServerHit) corroboratedBy(hits []RecallServerHit) bool {
	return h.isBodyOrBasic() && slices.ContainsFunc(hits, func(other RecallServerHit) bool {
		return other.BothLegs && other.Match == "" && other.ObjectID == h.ObjectID &&
			other.Dataset == h.Dataset && other.Scope == h.Scope && other.RecordID == h.RecordID
	})
}

// Evidence-mode constants (RankSpaceRecall with RecallRankOptions.VectorHits).
//
// Both signals are absolute. Cosine comes from the server's vector leg; matched IDF is the
// summed corpus IDF of the prompt's words and identifiers that occur in the record. A
// question asked in the user's own words covers only part of the record that answers it,
// so coverage is not a gate here. It only scales the lexical credit down once a record
// covers under a quarter of the prompt: that is what a pasted trace or an essay-length
// request looks like when it shares words with many records by chance.
const (
	recallLexWeight                 = 0.010 // evidence per unit of matched IDF
	recallLexCap                    = 30.0  // lexical evidence saturates
	recallCovFull                   = 0.25  // share of the prompt's IDF a record must cover for full lexical credit
	recallCosFloor                  = 0.50  // default semantic gate, see supportedLearning below
	recallServerBonus               = 0.05  // weight of the hybrid ranking signal
	recallRepoBonus                 = 0.02  // existing repository affinity credit
	recallEvidenceMin               = 0.735 // at MinScore 0.90; scales with MinScore like the lexical floor
	recallConceptualLrnCosFloor     = 0.72  // strong conceptual prompt hitting an empirical Learning
	recallConceptualLrnEvidenceBump = 0.25  // +0.25 above evidenceFloor (0.985 at MinScore 0.90)
	recallConceptualLrnSoloCos      = 0.78  // or direct semantic match on its own
	recallConceptualDecCosFloor     = 0.66  // strong conceptual prompt hitting an approved project Decision
	recallConceptualDecEvidenceBump = 0.16  // +0.16 above evidenceFloor (0.895 at MinScore 0.90)
	recallConceptualDecSoloCos      = 0.74  // or direct semantic match on its own
	recallConceptualSoftLrnCos      = 0.64  // soft unanchored capability prompt ("Can X ...?") hitting a Learning
	recallConceptualSoftLrnBump     = 0.14  // +0.14 above evidenceFloor (0.875 at MinScore 0.90)
	recallConceptualSoftDecCos      = 0.60  // soft unanchored capability prompt hitting a Decision
	recallConceptualSoftDecBump     = 0.10  // +0.10 above evidenceFloor (0.835 at MinScore 0.90)
	recallRelativeCut               = 0.15  // a further entry must come this close to the best one
	recallRefBonus                  = 0.25  // ordering bonus for a record that names the work item the prompt names
	recallNearMin                   = 0.70  // evidence that is enough to name a record, though not to quote it
	recallNearSharedWords           = 4     // and it must share this many of the prompt's words, so short generic questions name nothing
)

// RecallCandidate is one candidate's evidence and verdict, for diagnostics.
type RecallCandidate struct {
	ObjectID    string  `json:"objectId"`
	Kind        string  `json:"kind"`
	Title       string  `json:"title"`
	Repo        string  `json:"repo,omitempty"`
	Mode        string  `json:"mode"`        // "evidence" or "lexical"
	Cosine      float64 `json:"cosine"`      // best vector-leg cosine; 0 when the vector reply did not list the record
	MatchedIDF  float64 `json:"matchedIdf"`  // summed IDF of the prompt's words (and, at 0.9, identifiers) found in the record
	Coverage    float64 `json:"coverage"`    // matched IDF as a share of the prompt's whole IDF
	SharedWords int     `json:"sharedWords"` // how many of the prompt's words the record has
	WorkItemRef bool    `json:"workItemRef,omitempty"`
	ServerScore float64 `json:"serverScore"` // hybrid unit score: rank-based, 1.0 for the first hit
	LexScore    float64 `json:"lexScore"`
	SameRepo    bool    `json:"sameRepo"`
	Score       float64 `json:"score"`   // evidence (evidence mode) or fused score (lexical mode); 0 when rejected before scoring
	Verdict     string  `json:"verdict"` // "accepted", or why the record was left out

	// A marginal match used corroborating project evidence.
	ProjectSupport bool `json:"projectSupport,omitempty"`
}

// A project-specific Learning can earn the existing repository bonus with
// corroboration from the metadata index. A cosine deficit must be covered by
// surplus evidence, so even maximum lexical credit cannot admit cosine .45.
func (c RecallCandidate) supportedLearning(floor, runnerUp float64, headSharedWords int) bool {
	if !c.SameRepo {
		return false
	}
	floor = max(recallEvidenceMin, floor)
	if c.LexScore > 0 && c.SharedWords >= 3 && c.Coverage >= recallCovFull {
		surplus := c.Score + recallRepoBonus - floor
		if surplus >= max(0, recallCosFloor-c.Cosine) {
			return true
		}
	}
	// A paraphrase may have few words in common. Require the strongest
	// hybrid hit and a real semantic lead over a DIFFERENT eligible object.
	// Limit that credit to the existing server bonus. A single candidate,
	// repeated chunks of one object, or a normalized rank alone earns none.
	if runnerUp <= 0 || c.Cosine <= runnerUp || c.ServerScore != 1 || headSharedWords < 2 || c.Cosine < recallCosFloor {
		return false
	}
	return c.Score+min(recallServerBonus, c.Cosine-runnerUp) >= floor
}

// RecallRankOptions configures repo gating and threshold scaling in RankSpaceRecall.
type RecallRankOptions struct {
	// VectorHits is the reply of a mode:"vector" search for the same query and filter:
	// raw cosine per chunk. When present, candidates are judged by evidence (cosine plus
	// matched IDF) and the prompt-side coverage gates are not applied.
	VectorHits []RecallServerHit
	// Trace, when set, receives each candidate with its evidence and verdict: every one in
	// evidence mode, the accepted ones in lexical mode.
	Trace func(RecallCandidate)
	// Near, when set, receives in rank order the records left out of the result that still
	// match well enough to be named: a little under the thresholds, or far behind the best.
	Near                 func(RecallScoredHit)
	IsCollab             bool
	SoloVault            bool
	MinScore             float64
	ConfirmedRepoMatchFn func(recordRepo string) bool
	CheckoutRepoMatchFn  func(recordRepo string) bool
	PromptMentionsRepoFn func(recordRepo string) bool
	SiblingRepoFn        func(recordRepo string) bool
}

// RecallScoredHit is a fused, specificity-verified recall result.
type RecallScoredHit struct {
	Companion  string // another independently supported clause of this task
	ObjectID   string
	Kind       string
	FusedScore float64
	ServerHit  RecallServerHit
	HasServer  bool
	otherRepo  bool // unmentioned repository in a multi-repository vault
}

// Preserve the full relative path when comparing siblings. TokenizeRecall
// splits on '/', so e.g. ../cache and ./cache otherwise look identical.
func recallRelativePaths(text string) []string {
	const delimiters = "`'\"()[]{}<>:;,!?"
	var paths []string
	for field := range strings.FieldsSeq(text) {
		p := strings.TrimLeft(field, delimiters)
		if strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "~/") {
			p = strings.TrimRight(p, delimiters+"./")
			if strings.Contains(p, "/") {
				paths = append(paths, p)
			}
		}
	}
	return sortCompact(paths)
}

// PreferLearningSibling compares two already accepted hits on the same topic.
// The literal checkout or file a prompt asks about can distinguish close
// matches. For near ties, prefer a title naming the requested identifier to
// incidental mentions in the summary, then fall back to informativeness.
func PreferLearningSibling(prompt string, current, next *RecallDoc, scoreGap float64) bool {
	if current == nil || next == nil || current.Kind != "learning" || next.Kind != "learning" || scoreGap > recallRelativeCut/2 {
		return false
	}
	nearTie := scoreGap <= 0.025
	if current.Repo != "" && current.Repo == next.Repo {
		if paths := recallRelativePaths(prompt); len(paths) > 0 {
			count := func(d *RecallDoc) int {
				return sortedIntersectionCount(paths, recallRelativePaths(d.Title+" "+d.Summary))
			}
			if a, b := count(current), count(next); a != b {
				return b > a
			}
		}
		if nearTie {
			_, ids, _ := TokenizeRecall(prompt)
			if len(ids) > 0 {
				_, a, _ := TokenizeRecall(current.Title)
				_, b, _ := TokenizeRecall(next.Title)
				if x, y := sortedIntersectionCount(ids, a), sortedIntersectionCount(ids, b); x != y {
					return y > x
				}
			}
		}
	}
	return nearTie && RecallDocRichness(next) > RecallDocRichness(current)+20
}

// workItemRefs returns the work-item references a prompt names, in the id form TokenizeRecall
// gives them ("APP-101" -> "id:app101").
func workItemRefs(prompt string) []string {
	var out []string
	for _, m := range recallWorkItemRe.FindAllString(prompt, -1) {
		out = append(out, "id:"+strings.ReplaceAll(strings.ToLower(m), "-", ""))
	}
	return sortCompact(out)
}

var (
	recallMultilingualTextbookRe = regexp.MustCompile(`(?i)(?:^\s*(?:в\s+ч[её]м\s+разниц|чем\s+отлича|как\s+работает\s+(?:режим\s+|сборщик\s+|кэширование\s+)|зачем\s+нужен\s+|что\s+означает\s+)|\bразниц[аыуе]\s+между\b|\bчем\s+отлича(?:ется|ются)\b|^\s*(?:was\s+(?:ist|macht)\s+|wie\s+(?:funktioniert|funktionieren|verkleinern|unterscheiden)\s+|worin\s+unterscheid|welcher\s+http)|\bunterschied(?:e)?\s+zwischen\b)`)
	recallTextbookComparisonRe   = regexp.MustCompile(`(?i)(?:\bdifference(?:s)?\s+between\b|\bdiffer(?:s|ing)?\s+from\b|\bin\s+general\b|\bunder\s+the\s+hood\b|\bразниц[аыуе]\s+между\b|\bчем\s+отлича(?:ется|ются)\b|\bunterschied(?:e)?\s+zwischen\b|\bworin\s+unterscheid(?:et|en)\s+sich\b)`)
)

func isNonLatinLetterWord(w string) bool {
	for _, r := range w {
		if unicode.IsLetter(r) && !unicode.Is(unicode.Latin, r) {
			return true
		}
	}
	return false
}

func isMultilingualTextbookPrompt(prompt string) bool {
	p := strings.TrimSpace(prompt)
	if p == "" {
		return false
	}
	if len(workItemRefs(p)) > 0 || recallAnchorPathOrErrRe.MatchString(p) || recallAnchorNormativeRe.MatchString(p) || recallAnchorOwnershipRe.MatchString(p) || recallAnchorSymptomRe.MatchString(p) {
		return false
	}
	return recallMultilingualTextbookRe.MatchString(p)
}

func isUnanchoredTextbookComparison(qText string) bool {
	p := strings.TrimSpace(qText)
	if p == "" {
		return false
	}
	if len(workItemRefs(p)) > 0 || recallAnchorOwnershipRe.MatchString(p) || recallAnchorNormativeRe.MatchString(p) || recallAnchorPathOrErrRe.MatchString(p) || recallAnchorSymptomRe.MatchString(p) {
		return false
	}
	return recallTextbookComparisonRe.MatchString(p)
}

func nonASCIIShare(words []string) float64 {
	if len(words) == 0 {
		return 0
	}
	n := 0
	for _, w := range words {
		if isNonLatinLetterWord(w) {
			n++
		}
	}
	return float64(n) / float64(len(words))
}

func isCrossScriptWords(a, b []string) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	sa, sb := nonASCIIShare(a), nonASCIIShare(b)
	return (sa >= 0.50 && sb < 0.25) || (sb >= 0.50 && sa < 0.25)
}

func classifyCrossScript(qWords, dWords []string, sharedWords, sharedIDs int) (crossPure, crossMixed bool) {
	if len(qWords) == 0 || len(dWords) == 0 {
		return false, false
	}
	qNonLatin := 0
	matchedNonLatin := 0
	for _, w := range qWords {
		if isNonLatinLetterWord(w) {
			qNonLatin++
			if sortedContains(dWords, w) {
				matchedNonLatin++
			}
		}
	}
	dNonLatin := 0
	for _, w := range dWords {
		if isNonLatinLetterWord(w) {
			dNonLatin++
		}
	}
	dNonShare := float64(dNonLatin) / float64(len(dWords))
	qNonShare := float64(qNonLatin) / float64(len(qWords))
	if qNonLatin > 0 && matchedNonLatin == 0 && dNonLatin == 0 {
		crossPure = qNonShare >= 0.50
		crossMixed = qNonLatin >= 1 && (sharedWords >= 1 || sharedIDs >= 1)
		return crossPure, crossMixed
	}
	if qNonLatin == 0 && dNonShare >= 0.50 && sharedWords == 0 {
		return true, false
	}
	return false, false
}

// ScoreMemoryCandidate gates a plain `.md` memory hit using raw vector cosine plus
// smoothed lexical evidence (with pure and mixed cross-script semantic corroboration),
// preventing rank-1 unit-normalized RRF scores from injecting unrelated memories on
// generic prompts without penalizing project questions phrased as "How does..."/"Which...".
func ScoreMemoryCandidate(prompt, recordID, text string, vecCos, runnerUpCos float64, hasVector, bothLegs bool, minScore float64) (float64, bool) {
	if minScore <= 0 {
		minScore = 0.90
	}
	qText := ExtractPrimaryPromptIntent(prompt)
	qWords, qIDs, _ := TokenizeRecall(qText)
	if len(qWords) == 0 && len(qIDs) == 0 {
		return 0, false
	}
	dWords, dIDs, _ := TokenizeRecall(strings.ReplaceAll(recordID, ":", " ") + " " + text)
	sharedWords := sortedIntersectionCount(qWords, dWords)
	sharedIDs := sortedIntersectionCount(qIDs, dIDs)
	// Smoothed IDF (N=16, df=1) for plain memory rows outside the Decision/Learning index.
	unitIDF := math.Log(17.0/2.0) + 1.0
	crossPure, crossMixed := classifyCrossScript(qWords, dWords, sharedWords, sharedIDs)
	denomWords := len(qWords)
	if crossMixed {
		latinQWords := 0
		for _, w := range qWords {
			if !isNonLatinLetterWord(w) {
				latinQWords++
			}
		}
		if latinQWords > 0 {
			denomWords = latinQWords
		}
	}
	promptIDF := unitIDF*float64(denomWords) + 0.9*unitIDF*float64(len(qIDs))
	matchedIDF := unitIDF*float64(sharedWords) + 0.9*unitIDF*float64(sharedIDs)
	coverage := 0.0
	if promptIDF > 0 {
		coverage = min(1.0, matchedIDF/promptIDF)
	}
	if !hasVector {
		if bothLegs && sharedWords >= 3 && coverage >= recallCovFull {
			return 0.5 + 0.5*coverage, true
		}
		return 0, false
	}
	cmpBlocked := isUnanchoredTextbookComparison(qText) && !comparesBoth(qText, text) && vecCos < 0.62
	evidenceFloor := recallEvidenceMin * (minScore / 0.90)
	evidence := vecCos + recallLexWeight*min(matchedIDF, recallLexCap)*min(1.0, coverage/recallCovFull)
	if bothLegs && sharedWords >= 2 && coverage >= recallCovFull && vecCos >= 0.44 {
		evidence += 2 * recallServerBonus
	}
	if crossMixed && !cmpBlocked {
		mixedOK := vecCos >= 0.44 && (
			(sharedIDs >= 1 && vecCos >= 0.46) ||
				sharedWords >= 2 ||
				(sharedWords >= 1 && (bothLegs || vecCos >= 0.49 || (runnerUpCos > 0 && vecCos-runnerUpCos >= 0.05))))
		if mixedOK {
			score := max(evidence, evidenceFloor)
			if bothLegs {
				score += recallServerBonus
			}
			return score, true
		}
	}
	if crossPure {
		if cmpBlocked {
			return evidence, false
		}
		crossOK := vecCos >= recallCosFloor ||
			(vecCos >= 0.43 && ((runnerUpCos > 0 && vecCos-runnerUpCos >= 0.06) || (runnerUpCos == 0 && vecCos >= 0.47)))
		if crossOK {
			score := max(evidence, evidenceFloor)
			if bothLegs {
				score += recallServerBonus
			}
			return score, true
		}
		return evidence, false
	}
	if cmpBlocked {
		return evidence, false
	}
	corrobShort := bothLegs && sharedWords >= 4 && coverage >= 0.65 && vecCos >= 0.44 &&
		(runnerUpCos == 0 || vecCos-runnerUpCos >= 0.08)
	if corrobShort {
		evidence = max(evidence, evidenceFloor)
	}
	cosOK := vecCos >= recallCosFloor || corrobShort || (bothLegs && sharedWords >= 3 && coverage >= 0.30 && vecCos >= 0.47)
	if !cosOK || evidence < evidenceFloor {
		return evidence, false
	}
	score := evidence
	if bothLegs {
		score += recallServerBonus
	}
	return score, true
}

// RankSpaceRecall decides which active Decisions and Learnings of one space a prompt recalls.
//
// With opts.VectorHits (the normal prompt-hook path) a candidate is judged by evidence:
// its best vector-leg cosine plus the capped summed IDF of the prompt's words it contains
// (scaled down when the record covers under a quarter of the prompt). A Learning
// with independent project evidence may use its repo credit at the gate.
// A record that names a work item the prompt names is recalled on that alone.
// A corroborated Learning can support one Decision on the same subject. Without
// vector hits it falls back to fusing the hybrid hits with in-memory IDF lexical matches
// under multi-concept specificity gating, rare-identifier checks and repo affinity.
func RankSpaceRecall(idx *RecallCorpusIndex, prompt string, serverHits []RecallServerHit, opts RecallRankOptions) []RecallScoredHit {
	if idx == nil || len(idx.Docs) == 0 || strings.TrimSpace(prompt) == "" {
		return nil
	}
	q := idx.query(prompt)
	qWords, qIDs := q.words, q.ids
	if len(qWords) == 0 && len(qIDs) == 0 {
		return nil
	}
	wordQIDF := 0.0
	for _, t := range qWords {
		wordQIDF += idx.idf(t)
	}
	if wordQIDF <= 0 && len(qIDs) == 0 {
		return nil
	}

	minScore := opts.MinScore
	if minScore <= 0 {
		minScore = 0.90
	}
	effectiveFloor := 0.815 * (minScore / 0.90)

	type srvAgg struct {
		score        float64
		bestHit      RecallServerHit
		dataBuf      string
		corroborated bool
		wordTitleHit bool
		bothLegs     bool
	}
	srvByObj := map[string]*srvAgg{}
	for _, h := range serverHits {
		if h.ObjectID == "" || idx.Docs[h.ObjectID] == nil {
			continue
		}
		if !h.isBodyOrBasic() {
			continue
		}
		agg := srvByObj[h.ObjectID]
		if agg == nil {
			agg = &srvAgg{}
			srvByObj[h.ObjectID] = agg
		}
		if h.Match == "" && h.Score >= 0 && h.Score <= 1.0 {
			agg.bothLegs = agg.bothLegs || h.BothLegs
			if h.Score >= 0.25 {
				agg.corroborated = true
			}
			if h.Score > agg.score || agg.bestHit.ObjectID == "" {
				agg.score = h.Score
				agg.bestHit = h
			}
			if len(agg.dataBuf) < 600 && h.Data != "" {
				if agg.dataBuf != "" {
					agg.dataBuf += " "
				}
				rem := 600 - len(agg.dataBuf)
				if len(h.Data) > rem {
					agg.dataBuf += h.Data[:rem]
				} else {
					agg.dataBuf += h.Data
				}
			}
		} else if h.Dataset == "prop" && h.Scope == "basic" && h.RecordID == "name" && h.Match == "words" && h.Score >= 20.0 {
			agg.wordTitleHit = true
		}
	}

	lexByObj := make(map[string]float64, len(q.lexical))
	for _, lh := range q.lexical {
		lexByObj[lh.ObjectID] = lh.Score
	}

	// Vector leg: best cosine per object, plus its closest body chunk as a lexical window and snippet.
	type vecAgg struct {
		cos     float64
		bestHit RecallServerHit
		bodyHit RecallServerHit
		dataBuf string
	}
	var leader RecallServerHit
	vecByObj := map[string]*vecAgg{}
	for _, h := range opts.VectorHits {
		if h.ObjectID == "" || idx.Docs[h.ObjectID] == nil {
			continue
		}
		va := vecByObj[h.ObjectID]
		if va == nil {
			va = &vecAgg{}
			vecByObj[h.ObjectID] = va
		}
		if h.Score > va.cos {
			va.cos, va.bestHit = h.Score, h
			if h.Score > leader.Score {
				leader = h
			}
		}
		if h.Dataset == "editor_blocks" && h.Data != "" {
			if va.bodyHit.ObjectID == "" || h.Score > va.bodyHit.Score {
				va.bodyHit = h
			}
			if len(va.dataBuf) < 600 {
				if va.dataBuf != "" {
					va.dataBuf += " "
				}
				rem := 600 - len(va.dataBuf)
				if len(h.Data) > rem {
					va.dataBuf += h.Data[:rem]
				} else {
					va.dataBuf += h.Data
				}
			}
		}
	}
	useEvidence := len(vecByObj) > 0
	evidenceFloor := recallEvidenceMin * (minScore / 0.90)
	conceptualTier := ConceptualReferenceTier(prompt)
	anchored := useEvidence && conceptualTier == 0 &&
		recallAnchorOwnershipRe.MatchString(recallConceptPoliteLeadRe.ReplaceAllString(strings.TrimSpace(prompt), ""))
	projectPrompt := anchored && idx.Count() >= 32
	var runnerUp float64
	if anchored {
		for id, v := range vecByObj {
			if id != leader.ObjectID {
				runnerUp = max(runnerUp, v.cos)
			}
		}
	}
	qRefs := workItemRefs(prompt)
	// Only the unique semantic leader can lend evidence. A lexical hit on
	// another chunk of that Learning cannot corroborate its strongest chunk.
	var linkedRule *RecallDoc
	if anchored && len(qRefs) == 0 && len(qWords) >= 4 &&
		leader.Score > runnerUp && leader.Score+recallServerBonus >= max(evidenceFloor, recallEvidenceMin) {
		detail, agg := idx.Docs[leader.ObjectID], srvByObj[leader.ObjectID]
		if detail.Kind == "learning" && agg != nil && agg.score == 1 && leader.corroboratedBy(serverHits) {
			for id, h := range srvByObj {
				doc := idx.Docs[id]
				if !h.bothLegs || !idx.governingDecision(doc, detail, qWords, prompt) {
					continue
				}
				if linkedRule != nil { // the subject does not identify a unique rule
					linkedRule = nil
					break
				}
				linkedRule = doc
			}
		}
	}
	promptIDF := 0.0
	for _, t := range qWords {
		promptIDF += idx.evidenceIDF(t)
	}
	for _, t := range qIDs {
		promptIDF += 0.9 * idx.evidenceIDF(t)
	}
	trace := func(doc *RecallDoc, cand RecallCandidate, verdict string) {
		if opts.Trace == nil {
			return
		}
		cand.ObjectID, cand.Kind, cand.Title, cand.Repo, cand.Verdict = doc.ObjectID, doc.Kind, doc.Title, doc.Repo, verdict
		cand.Mode = "lexical"
		if useEvidence {
			cand.Mode = "evidence"
		}
		opts.Trace(cand)
	}
	var near []RecallScoredHit
	miss := func(doc *RecallDoc, cand RecallCandidate, verdict string, allowNear bool) {
		trace(doc, cand, verdict)
		if allowNear && cand.Coverage >= recallCovFull &&
			cand.Score >= recallNearMin*(minScore/0.90) && cand.SharedWords >= recallNearSharedWords {
			near = append(near, RecallScoredHit{ObjectID: doc.ObjectID, Kind: doc.Kind, FusedScore: cand.Score})
		}
	}

	candSet := map[string]bool{}
	for oid := range vecByObj {
		candSet[oid] = true
	}
	for oid, agg := range srvByObj {
		if agg.bestHit.ObjectID != "" {
			candSet[oid] = true
		}
	}
	for oid := range lexByObj {
		candSet[oid] = true
	}

	var out []RecallScoredHit
	var bestScoped float64
	considerTask := useEvidence && minScore <= 0.90 && conceptualTier == 0 &&
		len(qRefs) == 0 && len(qWords) >= 4 && compoundTask(prompt)
	var task []taskMatch
	for oid := range candSet {
		doc := idx.Docs[oid]
		if doc == nil {
			continue
		}
		agg := srvByObj[oid]
		srv := 0.0
		bodyBuf := ""
		if agg != nil {
			srv = agg.score
			bodyBuf = agg.dataBuf
		}
		isCorrobWordTitle := agg != nil && agg.wordTitleHit && agg.corroborated
		cos := 0.0
		if va := vecByObj[oid]; va != nil {
			cos = va.cos
			if va.dataBuf != "" {
				if bodyBuf != "" {
					bodyBuf += " "
				}
				bodyBuf += va.dataBuf
			}
		}

		var bodyW, bodyIDs []string
		if bodyBuf != "" {
			bodyW, bodyIDs, _ = TokenizeRecall(bodyBuf)
		}

		sharedWords := 0
		headSharedWords := 0
		matchedWordIDF := 0.0
		maxMatchedIDF := 0.0
		unmatchedSpecific := 0
		for _, t := range qWords {
			tidf := idx.idf(t)
			inHead := sortedContains(doc.Words, t)
			if inHead || (len(bodyW) > 0 && sortedContains(bodyW, t)) {
				sharedWords++
				matchedWordIDF += tidf
				if tidf > maxMatchedIDF {
					maxMatchedIDF = tidf
				}
				if inHead {
					headSharedWords++
				}
			} else if tidf >= 5.6 {
				unmatchedSpecific++
			}
		}
		sharedIDs := 0
		hasRareID := false
		for _, t := range qIDs {
			if sortedContains(doc.IDs, t) || (len(bodyIDs) > 0 && sortedContains(bodyIDs, t)) {
				sharedIDs++
				if tidf := idx.idf(t); tidf > maxMatchedIDF {
					maxMatchedIDF = tidf
				}
				if df := idx.DF[t]; df > 0 && df <= 40 {
					hasRareID = true
				}
			}
		}

		quotedTrig := doc.Portable && srv >= 0.45 && MatchesQuotedTrigger(prompt, doc.Title)
		hasTechID := quotedTrig || hasRareID

		wordCov := 0.0
		if wordQIDF > 0 {
			wordCov = matchedWordIDF / wordQIDF
		}

		lexSc := lexByObj[oid]
		cand := RecallCandidate{Cosine: cos, MatchedIDF: matchedWordIDF, SharedWords: sharedWords, ServerScore: srv, LexScore: lexSc, SameRepo: true}

		if useEvidence {
			sameRepo := true
			if opts.IsCollab {
				if opts.SoloVault {
					// One vault holds every repository's records. Evidence decides relevance;
					// the checkout only breaks ties, so a rule recorded under another (or a
					// renamed) repository is still found when the prompt is about it.
					sameRepo = (opts.CheckoutRepoMatchFn != nil && opts.CheckoutRepoMatchFn(doc.Repo)) || doc.Portable ||
						(opts.PromptMentionsRepoFn != nil && opts.PromptMentionsRepoFn(doc.Repo))
				} else if opts.ConfirmedRepoMatchFn != nil && !opts.ConfirmedRepoMatchFn(doc.Repo) {
					cand.SameRepo = false
					trace(doc, cand, "other repository in a project space")
					continue
				}
			}
			cand.SameRepo = sameRepo
			for _, r := range qRefs {
				if sortedContains(doc.IDs, r) || (len(bodyIDs) > 0 && sortedContains(bodyIDs, r)) {
					cand.WorkItemRef = true
					break
				}
			}
			// Shared words and identifiers (shortcuts, code names) use smoothed evidenceIDF so
			// small spaces (1..31 items) credit real lexical overlap without weakening cosine gating.
			evMatchedWordIDF := 0.0
			for _, t := range qWords {
				if sortedContains(doc.Words, t) || (len(bodyW) > 0 && sortedContains(bodyW, t)) {
					evMatchedWordIDF += idx.evidenceIDF(t)
				}
			}
			matchedIDIDF := 0.0
			for _, t := range qIDs {
				if sortedContains(doc.IDs, t) || (len(bodyIDs) > 0 && sortedContains(bodyIDs, t)) {
					matchedIDIDF += idx.evidenceIDF(t)
				}
			}
			cand.MatchedIDF = evMatchedWordIDF + 0.9*matchedIDIDF
			cand.Coverage = 1
			if promptIDF > 0 {
				cand.Coverage = min(1, cand.MatchedIDF/promptIDF)
			}
			evidence := cos + recallLexWeight*min(cand.MatchedIDF, recallLexCap)*min(1, cand.Coverage/recallCovFull)
			cand.Score = evidence
			if considerTask && sameRepo &&
				cos >= recallCosFloor/2 && srv >= 0.90 && agg.bothLegs && headSharedWords >= 2 &&
				vecByObj[oid].bestHit.corroboratedBy(serverHits) {
				title, _, _ := TokenizeRecall(doc.Title)
				summary, _, _ := TokenizeRecall(doc.Summary)
				match := taskMatch{doc, title, summary, vecByObj[oid].bestHit, cand}
				if match.matches(qWords) {
					task = append(task, match)
				}
			}
			promptMentionsDocRepo := opts.PromptMentionsRepoFn != nil && opts.PromptMentionsRepoFn(doc.Repo)
			effTier := conceptualTier
			if effTier < 2 && !promptMentionsDocRepo && !anchored && isMultilingualTextbookPrompt(prompt) {
				effTier = 2
			}
			conceptualBlocked := false
			if effTier > 0 && !promptMentionsDocRepo {
				if effTier >= 2 {
					if doc.Kind == "decision" {
						conceptualBlocked = cos < recallConceptualDecSoloCos && (cos < recallConceptualDecCosFloor || evidence < evidenceFloor+recallConceptualDecEvidenceBump)
					} else {
						conceptualBlocked = cos < recallConceptualLrnSoloCos && (cos < recallConceptualLrnCosFloor || evidence < evidenceFloor+recallConceptualLrnEvidenceBump)
					}
				} else {
					if doc.Kind == "decision" {
						conceptualBlocked = cos < recallConceptualDecSoloCos && (cos < recallConceptualSoftDecCos || evidence < evidenceFloor+recallConceptualSoftDecBump)
					} else {
						conceptualBlocked = cos < recallConceptualLrnSoloCos && (cos < recallConceptualSoftLrnCos || evidence < evidenceFloor+recallConceptualSoftLrnBump)
					}
				}
			}
			// Cross-script queries (e.g. non-Latin prompt -> English record)
			// have structurally zero stem overlap; corroborate using raw cosine and separation.
			crossAccepted := false
			crossPure, _ := classifyCrossScript(qWords, doc.Words, sharedWords, sharedIDs)
			if effTier == 0 && !isMultilingualTextbookPrompt(prompt) && sameRepo && crossPure && cos >= 0.51 {
				if cos >= 0.55 {
					crossAccepted = true
				} else {
					crossRunner := 0.0
					for otherID, ova := range vecByObj {
						if otherID != oid && ova.cos > crossRunner {
							crossRunner = ova.cos
						}
					}
					if crossRunner > 0 && cos-crossRunner >= 0.08 {
						crossAccepted = true
					}
				}
			}
			// A general question about a technology matches many records by its
			// words alone. Name those only when it asks about their project.
			allowNear := effTier == 0 || promptMentionsDocRepo
			switch {
			case quotedTrig, cand.WorkItemRef:
			case crossAccepted:
				evidence = max(evidence, evidenceFloor)
				cand.ProjectSupport = true
			case len(qRefs) > 0 && !sameRepo:
				trace(doc, cand, "unrelated repository without the requested work item")
				continue
			case projectPrompt && evidence < evidenceFloor && agg != nil && agg.bothLegs &&
				cand.supportedByBothLegs(evidenceFloor, headSharedWords):
				cand.ProjectSupport = true
			case projectPrompt && doc.Kind == "learning" && (cos < recallCosFloor || evidence < evidenceFloor) &&
				cand.supportedLearning(evidenceFloor, runnerUp, headSharedWords):
				cand.ProjectSupport = true
			case evidence < evidenceFloor && doc == linkedRule && sameRepo &&
				cand.Coverage >= recallCovFull && cos+recallServerBonus*(1+srv) >= recallCosFloor:
				// Admit the rule at the threshold. Do not copy the other
				// record's score or matched terms.
				evidence = evidenceFloor
				cand.ProjectSupport = true
			case cos < recallCosFloor:
				miss(doc, cand, "cosine below floor", allowNear)
				continue
			case evidence < evidenceFloor:
				miss(doc, cand, "evidence below threshold", allowNear)
				continue
			case conceptualBlocked:
				trace(doc, cand, "conceptual reference below elevated threshold")
				continue
			}
			score := evidence + recallServerBonus*srv
			// A lexical and vector match on the very same chunk can break
			// a near tie with a record found in just one leg.
			if agg != nil && agg.bothLegs && sameRepo {
				score += recallServerBonus
			}
			if quotedTrig {
				score = max(score, evidenceFloor+0.10)
			}
			if cand.WorkItemRef {
				score += recallRefBonus
			} else if sameRepo && comparesBoth(prompt, doc.Title) {
				// Both subjects in the title beat a near tie about only one.
				score += recallRelativeCut
			}
			if doc.Kind == "decision" {
				score += 0.02
			}
			if sameRepo {
				score += recallRepoBonus
			}
			cand.Score = score
			trace(doc, cand, "accepted")
			sh := RecallScoredHit{ObjectID: oid, Kind: doc.Kind, FusedScore: score}
			if opts.SoloVault && doc.Repo != "" {
				sh.otherRepo = !sameRepo && !cand.WorkItemRef
				if sameRepo && !doc.Portable {
					bestScoped = max(bestScoped, score)
				}
			}
			if agg != nil && agg.bestHit.ObjectID != "" {
				sh.ServerHit = agg.bestHit
				sh.HasServer = true
			}
			if va := vecByObj[oid]; va != nil && va.bodyHit.ObjectID != "" && !(sh.HasServer && sh.ServerHit.Dataset == "editor_blocks") {
				sh.ServerHit = va.bodyHit
				sh.HasServer = true
			}
			out = append(out, sh)
			continue
		}

		if !hasTechID {
			if sharedWords < 2 {
				continue
			}
			if headSharedWords < 2 && sharedWords < 3 {
				continue
			}
			if maxMatchedIDF < 4.9 && sharedWords < 4 {
				continue
			}
			if wordCov < 0.50 && (sharedWords < 3 || matchedWordIDF < 14.5) {
				continue
			}
			if unmatchedSpecific >= 1 && sharedWords < 3 && wordCov < 0.60 {
				continue
			}
			if unmatchedSpecific >= 2 && (sharedWords < 4 || wordCov < 0.58) {
				continue
			}
		} else if !quotedTrig {
			if sharedWords < 1 && sharedIDs < 2 {
				continue
			}
			if wordCov < 0.30 && sharedWords < 2 && sharedIDs < 2 {
				continue
			}
		}

		if !quotedTrig && !isCorrobWordTitle && srv < 0.75 && lexSc < 3.0 {
			continue
		}

		sameRepo := true
		if opts.IsCollab {
			if opts.SoloVault {
				checkoutMatch := opts.CheckoutRepoMatchFn != nil && opts.CheckoutRepoMatchFn(doc.Repo)
				promptMatch := opts.PromptMentionsRepoFn != nil && opts.PromptMentionsRepoFn(doc.Repo)
				sameRepo = checkoutMatch || doc.Portable || promptMatch
				if !sameRepo {
					highSpec := srv >= 0.95 && maxMatchedIDF >= 5.3 && wordCov >= 0.60
					siblingOK := opts.SiblingRepoFn != nil && opts.SiblingRepoFn(doc.Repo) &&
						((sharedWords >= 3 && wordCov >= 0.55 && (srv >= 0.82 || lexSc >= 3.3)) ||
							(hasTechID && sharedWords >= 2 && wordCov >= 0.42))
					if !quotedTrig && !highSpec && !siblingOK {
						continue
					}
				}
			} else {
				if opts.ConfirmedRepoMatchFn != nil && !opts.ConfirmedRepoMatchFn(doc.Repo) {
					continue
				}
			}
		}

		lexNorm := min(lexSc/4.2, 1.0)
		fused := 0.0
		switch {
		case quotedTrig:
			fused = max(0.86, srv)
		case srv > 0:
			fused = max(0.55*srv+0.45*max(lexNorm, min(wordCov, 1.0)*0.90), 0.92*lexNorm)
		case lexSc >= 3.1:
			fused = 0.92 * lexNorm
		default:
			continue
		}
		if doc.Kind == "decision" {
			fused += 0.04
		}
		if sameRepo {
			fused += 0.03
		}
		if fused < effectiveFloor {
			continue
		}
		cand.SameRepo, cand.Score = sameRepo, fused
		trace(doc, cand, "accepted")
		sh := RecallScoredHit{
			ObjectID:   oid,
			Kind:       doc.Kind,
			FusedScore: fused,
		}
		if agg != nil && agg.bestHit.ObjectID != "" {
			sh.ServerHit = agg.bestHit
			sh.HasServer = true
		}
		out = append(out, sh)
	}

	if pair := idx.taskPair(prompt, qWords, task, out); pair != nil {
		for _, m := range pair {
			if slices.ContainsFunc(out, func(h RecallScoredHit) bool { return h.ObjectID == m.doc.ObjectID }) {
				continue
			}
			m.candidate.Score, m.candidate.ProjectSupport = evidenceFloor, true
			trace(m.doc, m.candidate, "accepted complementary task evidence")
			out = append(out, RecallScoredHit{
				ObjectID: m.doc.ObjectID, Kind: m.doc.Kind, FusedScore: evidenceFloor,
				HasServer: true, ServerHit: m.hit,
			})
		}
		out[0].Companion, out[1].Companion = out[1].ObjectID, out[0].ObjectID
	}

	byRank := func(a, b RecallScoredHit) int {
		if a.FusedScore > b.FusedScore {
			return -1
		}
		if a.FusedScore < b.FusedScore {
			return 1
		}
		if a.Kind != b.Kind {
			if a.Kind == "decision" {
				return -1
			}
			return 1
		}
		return strings.Compare(a.ObjectID, b.ObjectID)
	}
	slices.SortFunc(out, byRank)
	if useEvidence && len(out) > 1 {
		// One clearly best record usually answers the prompt; keep only what comes close to it.
		lead := out[0]
		out = slices.DeleteFunc(out, func(h RecallScoredHit) bool {
			if h.ObjectID == lead.Companion || h.FusedScore >= lead.FusedScore-recallRelativeCut {
				return false
			}
			// A detail and its governing rule satisfy different clauses.
			if idx.Docs[h.ObjectID] == linkedRule || idx.CoversDetail(prompt, lead.ObjectID, h.ObjectID) {
				return false
			}
			near = append(near, h)
			return true
		})
		// A near tie in a solo vault should spend the shared passage budget on
		// the checkout or a named repo. A clear cross-repo winner, portable
		// guidance and explicit work-item matches still travel.
		if bestScoped > 0 && bestScoped >= out[0].FusedScore-recallRelativeCut/2 {
			out = slices.DeleteFunc(out, func(h RecallScoredHit) bool {
				if h.otherRepo {
					near = append(near, h)
				}
				return h.otherRepo
			})
		}
	}
	if opts.Near != nil {
		slices.SortFunc(near, byRank)
		for _, h := range near {
			// A complementary task match can return after its first rejection.
			if !slices.ContainsFunc(out, func(o RecallScoredHit) bool { return o.ObjectID == h.ObjectID }) {
				opts.Near(h)
			}
		}
	}
	return out
}
