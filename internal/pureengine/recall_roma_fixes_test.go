package pureengine

import (
	"strings"
	"testing"
)

func TestRoma4CyrillicEligibilityAndTokenization(t *testing.T) {
	if !IsEligibleRecallPrompt("Почему кэш экспорта ломается в staging?") {
		t.Fatal("expected Cyrillic technical question to be eligible")
	}
	if IsEligibleRecallPrompt("Привет, спасибо!") {
		t.Fatal("expected short Russian greeting to stay ineligible")
	}
	words, _, _ := TokenizeRecall("Почему кэш экспорта ломается в staging?")
	joined := strings.Join(words, ",")
	if !strings.Contains(joined, "кэш") || !strings.Contains(joined, "экспорт") || !strings.Contains(joined, "stag") {
		t.Fatalf("expected Cyrillic and Latin stems, got %v", words)
	}
	if strings.Contains(joined, "почему") {
		t.Fatalf("expected Russian stopword to be removed, got %v", words)
	}
	// Stemmed inflection matching.
	w1, _, _ := TokenizeRecall("настройки экспорта")
	w2, _, _ := TokenizeRecall("настройка экспортом")
	if sortedIntersectionCount(w1, w2) < 2 {
		t.Fatalf("expected inflected Russian stems to match: %v vs %v", w1, w2)
	}
}

func TestRoma12DedupPolarityAndEnvironmentConflicts(t *testing.T) {
	a := PrecomputeTopicSig("", "Always cache export responses in staging", "Cache export HTTP responses in staging for 5 minutes.")
	b := PrecomputeTopicSig("", "Never cache export responses in production", "Do not cache export HTTP responses in production.")
	if IsNearDuplicateTopic(a, b) {
		t.Fatal("opposite polarity / different env rules must not collapse as duplicates")
	}
	c := PrecomputeTopicSig("", "Never cache export responses in staging", "Do not cache export HTTP responses in staging.")
	if IsNearDuplicateTopic(a, c) {
		t.Fatal("Always vs Never on the same env must not collapse as duplicates")
	}
	d := PrecomputeTopicSig("", "Always cache export responses in production", "Cache export HTTP responses in production.")
	if IsNearDuplicateTopic(a, d) {
		t.Fatal("staging vs production rules must not collapse as duplicates")
	}
	e := PrecomputeTopicSig("", "Always cache export responses in staging", "Always cache HTTP export responses on staging.")
	if !IsNearDuplicateTopic(a, e) {
		t.Fatal("same polarity and same env duplicates should still collapse")
	}
}

func TestRoma2MemorySnippetFallbackDeliversText(t *testing.T) {
	body := strings.Join([]string{
		"When running export tests locally, only enable the mock cache after the server finishes migrating.",
		"Never run cleanup scripts before checking active WAL files, unless the process is stopped and verified.",
		"Always verify the staging database checksum before restoring snapshots after a crash recovery test.",
		"Keep fixture payloads deterministic so CI comparisons remain valid across Go versions and platforms.",
		"Before closing the session, record every migration edge case discovered during staging verification.",
		"Do not mix staging and production configuration files when testing offline restore procedures.",
		"Only commit generated schema artifacts once both unit tests and integration probes pass locally.",
	}, "\n\n")
	if len(body) < 700 {
		t.Fatalf("test fixture too short: %d", len(body))
	}
	got := SelectRecallSnippet("", body, "export tests mock cache staging", "memory", 400)
	if got == "" || got == RecallReadNotice {
		t.Fatalf("expected memory fallback snippet, got %q", got)
	}
	if len([]rune(got)) > 400 {
		t.Fatalf("snippet exceeded budget: %d runes", len([]rune(got)))
	}
	// Decisions keep strict atomic RecallReadNotice when restrictions cannot fit.
	dec := SelectRecallSnippet("", body, "export tests mock cache staging", "decision", 200)
	if dec != RecallReadNotice {
		t.Fatalf("expected decision to stay atomic RecallReadNotice, got %q", dec)
	}
}

func TestRoma3MemoryEvidenceGating(t *testing.T) {
	// Off-topic haiku with low cosine must be blocked even if rank-1.
	if _, ok := ScoreMemoryCandidate(
		"write a short haiku about autumn leaves falling",
		"any:export-format",
		"Export format uses tabs and preserves empty cells in CSV compatibility mode.",
		0.28, 0.20, true, false, 0.90,
	); ok {
		t.Fatal("expected haiku prompt to be rejected for unrelated memory")
	}
	// Unanchored conceptual question with moderate cosine stays blocked by ConceptualReferenceTier.
	if _, ok := ScoreMemoryCandidate(
		"how does python dict handle empty keys in general",
		"any:export-format",
		"Export format uses tabs and preserves empty cells in CSV compatibility mode.",
		0.62, 0.35, true, false, 0.90,
	); ok {
		t.Fatal("expected unanchored conceptual question below conceptual floor to stay blocked")
	}
	// On-topic project query with strong cosine + lexical overlap must pass.
	if _, ok := ScoreMemoryCandidate(
		"how does our export format handle empty cells in compatibility mode",
		"any:export-format",
		"Export format uses tabs and preserves empty cells in CSV compatibility mode.",
		0.68, 0.40, true, true, 0.90,
	); !ok {
		t.Fatal("expected relevant memory to pass evidence gating")
	}
	// Cross-script Cyrillic prompt matching an English memory via strong vector cosine + runner-up gap passes.
	if _, ok := ScoreMemoryCandidate(
		"Нужно ли создавать Claude Docs или онлайн артефакты для Антона",
		"scratch:feedback-documents-go-to-any-not-claude-docs",
		"Never create or offer Claude Docs or online Artifacts for Anton; documents belong in his Any space.",
		0.564, 0.374, true, false, 0.90,
	); !ok {
		t.Fatal("expected cross-script Cyrillic query with strong cosine gap to pass")
	}
	// Cross-script Russian negative with low cosine stays blocked.
	if _, ok := ScoreMemoryCandidate(
		"Объясни разницу между протоколами TCP и UDP простыми словами",
		"scratch:feedback-documents-go-to-any-not-claude-docs",
		"Never create or offer Claude Docs or online Artifacts for Anton; documents belong in his Any space.",
		0.202, 0.0, true, false, 0.90,
	); ok {
		t.Fatal("expected cross-script Russian off-topic query to stay blocked")
	}
}

func TestLiveChatMetaComparisonAndPastedTable(t *testing.T) {
	// Meta comparison starting with "i am trying to understand..." must be conceptual tier 2.
	p := "i am trying to understand reasinign why any-connect is better as a recall to any-agents"
	if tier := ConceptualReferenceTier(p); tier < 2 {
		t.Fatalf("expected conceptual tier >= 2 for %q, got %d", p, tier)
	}
	// "recall" is no longer stripped from search/ranking tokens.
	words, _, _ := TokenizeRecall("how does recall ranking work")
	foundRecall := false
	for _, w := range words {
		if w == "recall" {
			foundRecall = true
			break
		}
	}
	if !foundRecall {
		t.Fatalf("expected 'recall' to be kept as a token, got %v", words)
	}
	// Pasted rubric table after a short meta-evaluation directive must extract only the directive.
	pasted := "write why each of these far from 10:\n" + strings.Repeat("Prompt recall & noise control 9/10 SHA-256 session-restore-check.md any-connect binary.\n", 8)
	intent := ExtractPrimaryPromptIntent(pasted)
	if intent != "write why each of these far from 10" {
		t.Fatalf("expected short directive intent, got %q", intent)
	}
	if IsEligibleRecallPrompt(pasted) {
		t.Fatal("expected pasted rubric table meta-prompt to be ineligible for auto-recall")
	}
	// Pasted rubric table containing "fail-closed" must still be stripped (not mistaken for FAIL trace).
	pastedFailClosed := "write why each of these far from 10: " + strings.Repeat("Authority & revision safety 8.5/10 fail-closed 409 local.disabled handling. ", 8)
	if IsEligibleRecallPrompt(pastedFailClosed) {
		t.Fatal("expected fail-closed inside pasted rubric table not to bypass meta-eval stripping")
	}
	// Real Go test FAIL trace stays eligible.
	realFail := "write why each of these far from 10:\n" + strings.Repeat("some context line in the pasted test output log\n", 10) + "--- FAIL: TestFoo (0.02s)\n"
	if !IsEligibleRecallPrompt(realFail) {
		t.Fatal("expected real --- FAIL: marker to keep pasted log eligible")
	}
	// "opt-in" / "opt-out" must not parse as Option keyboard shortcuts, and LIVE3_sure must be tier 2.
	_, live3IDs, _ := TokenizeRecall("are you sure about opt-in per space and opt-out defaults")
	for _, id := range live3IDs {
		if strings.HasPrefix(id, "sc:") {
			t.Fatalf("unexpected shortcut token %q from opt-in/opt-out", id)
		}
	}
	live3 := "are you sure about the Shared collab spaces default auto-recall to off (opt-in per space) so Team Agents stays completely quiet unless someone enables it, while private / dedicated memory spaces (Agents, Multi-pulti) can run auto-recall. - why?"
	if tier := ConceptualReferenceTier(live3); tier < 2 {
		t.Fatalf("expected conceptual tier >= 2 for LIVE3_sure, got %d", tier)
	}
	// Real shortcuts still emit sc: tokens.
	_, scIDs, _ := TokenizeRecall("press Cmd+A, Ctrl-C, Option+Click, and ⌘K")
	if len(scIDs) < 3 {
		t.Fatalf("expected real keyboard shortcuts to emit sc: tokens, got %v", scIDs)
	}
	// Harness compaction/assessor wrappers stay ineligible.
	for _, wrap := range []string{
		"<send_user_message_question_reply> answers here",
		"This session is being continued from a previous conversation that ran out of context. Summary follows...",
		"The following is the Codex agent history added since your last approval assessment.",
	} {
		if IsEligibleRecallPrompt(wrap) {
			t.Fatalf("expected harness wrapper to be ineligible: %q", wrap)
		}
	}
}
