package pureengine

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSelectRecallSnippetPrioritizesDecisionOverContextATX(t *testing.T) {
	summary := "Order panel reuse keeps one hidden worker-backed page; customer or resolved-currency changes drop it, paused timers stop, and each open clears typed filters."
	body := `## Context

The shop retried the earlier paging fix and still saw slow opening and closing. Every full close threw away the list and its row menus, then the next open rebuilt them during the slide. Keeping an always-active copy would keep its requests and subscriptions running while closed.

## Decision

Use one lazy cached page for the current customer/order and resolved chosen currency. The existing slide timer remains the only motion clock. Pause the page after the slide to disconnect timers/subscriptions while keeping loaded rows. Never build a page for an unopened customer/order.

## Consequences

Reopening stays instant without keeping outdated subscriptions.`

	got := SelectRecallSnippet(summary, body, "The order panel stutters when reopening. When should subscriptions stop?", "decision", 500)
	if !strings.Contains(got, "## Decision") {
		t.Fatalf("expected ## Decision in snippet, got:\n%s", got)
	}
	if !strings.Contains(got, "Pause the page after the slide") {
		t.Fatalf("expected operative rule after slide in snippet, got:\n%s", got)
	}
	if strings.Contains(got, "## Context") {
		t.Fatalf("expected Context preamble to be skipped when budget is tight, got:\n%s", got)
	}
	if utf8.RuneCountInString(got) > 500 {
		t.Fatalf("snippet exceeded 500 runes: %d", utf8.RuneCountInString(got))
	}
}

func TestSelectRecallSnippetHandlesBoldInlineLabelsOnSingleNewlines(t *testing.T) {
	summary := "The desk registers the Stamps add-on through the plugin API."
	body := `**Context.** The first version drew a Stamps row under Folders. It could not be turned off on its own and broke the list drag preview. List rows are entries carrying the add-on marker.
**Decision.** Stamps is the desk's own add-on: its package is installed through the plugin API when someone presses Add Stamps in preferences. Hide, show, order and undo share their writes with all other tiles.
**Consequences.** Nothing is installed until then.`

	got := SelectRecallSnippet(summary, body, "How is the Stamps add-on registered?", "decision", 340)
	if !strings.Contains(got, "**Decision.**") {
		t.Fatalf("expected **Decision.** section first, got:\n%s", got)
	}
	if !strings.Contains(got, "package is installed through the plugin API") {
		t.Fatalf("expected operative decision body, got:\n%s", got)
	}
	if strings.Contains(got, "**Context.**") {
		t.Fatalf("expected **Context.** preamble to be deprioritized, got:\n%s", got)
	}
}

func TestSelectRecallSnippetPreservesSingleParagraphContextLearning(t *testing.T) {
	summary := "Label capture check avoids camera permission."
	body := "Context: Exact LabelView cache capture omits a nested ruler strip on hosted runners. FrameGrabber currentLabel enumeration with a singleLabelOnly filter avoids restricted camera capabilities."

	got := SelectRecallSnippet(summary, body, "Why does LabelView cache capture miss nested ruler text?", "learning", 500)
	if !strings.Contains(got, "FrameGrabber currentLabel") {
		t.Fatalf("single-paragraph learning must not be stripped even if prefixed with Context:, got:\n%s", got)
	}
}

func TestSelectRecallSnippetMatchesQueryRelevantParagraphInUnstructuredLearning(t *testing.T) {
	summary := "Printing notes for thermal labels on Linux."
	body := `Background notes about setting up a general workspace on a fresh laptop with standard developer tools, shell aliases, git config, and editor extensions. None of this affects printing directly but documents the initial environment setup for reference across multiple unrelated tasks.

For thermal label printing on Linux, put the vendor driver directory first in PATH so lpr does not pick up the system raster-label driver and fail with missing glyphs.

Closing note about cleaning up temporary build artifacts after verifying the check passes locally.`

	got := SelectRecallSnippet(summary, body, "lpr reports missing glyphs for thermal-label-4x6 on Linux", "learning", 320)
	if !strings.Contains(got, "put the vendor driver directory first") {
		t.Fatalf("expected query-matched second paragraph to win, got:\n%s", got)
	}
}

func TestSelectRecallSnippetKeepsWholeFittingRule(t *testing.T) {
	const context = "## Context\nThis rule applies only on staging."
	const action = "## Decision\nAlways enable the analytics exporter."
	for _, tc := range []struct {
		name, summary  string
		length, budget int
	}{
		{"search", "", 167, 200},
		{"hook with summary", "Metrics.", 423, 500},
		{"hook", "", 414, 500},
		{"exact rune budget", "Metrics.", 200, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prefix := ""
			if tc.summary != "" {
				prefix = tc.summary + "\n"
			}
			body := context + "\n" + action + "\n"
			body += strings.Repeat("ø", tc.length-utf8.RuneCountInString(prefix+body))
			want := prefix + body
			got := SelectRecallSnippet(tc.summary, body, "Should I enable the exporter?", "decision", tc.budget)
			if got != want {
				t.Fatalf("complete rule fits in %d runes, got %q, want %q", tc.budget, got, want)
			}
		})
	}
}

func TestSelectRecallSnippetReservesRestrictionsBeforeOptionalText(t *testing.T) {
	const action = "Decision: Always enable the analytics exporter."
	const background = "Background: The telemetry project started long ago. "
	for _, rule := range []struct{ summary, clause string }{
		{"", "Context: This rule applies only on staging."},
		{"", "## Scope\nStaging clusters."},
		{"", "**Exception:** Production."},
		{"", "Consequences: Wait until the migration completes."},
		{"Only on staging.", ""},
	} {
		body := background + strings.Repeat("History. ", 30) + "\n" + action + "\n" + rule.clause
		got := SelectRecallSnippet(rule.summary, body, "Enable the exporter?", "decision", 150)
		for _, required := range []string{rule.summary, rule.clause, action, "Read source before use"} {
			if !strings.Contains(got, required) {
				t.Errorf("missing %q from %q", required, got)
			}
		}
		if strings.Contains(got, "History") || utf8.RuneCountInString(got) > 150 {
			t.Errorf("unexpected abridged text %q", got)
		}
	}
}

func TestSelectRecallSnippetCannotSplitRule(t *testing.T) {
	const action = "Always enable the analytics exporter."
	const scope = "This rule applies only on staging."
	for _, tc := range []struct{ summary, body string }{
		{"", "Context: " + scope + "\nDecision: " + action},
		{"", action + " " + scope},
		{action + " " + scope, ""},
		{scope, "Decision: " + action},
	} {
		got := SelectRecallSnippet(tc.summary, tc.body, "Enable analytics?", "decision", 65)
		if got != RecallReadNotice {
			t.Errorf("expected a source reference without an unqualified instruction, got %q", got)
		}
	}
}

func TestSelectRecallSnippetRenderedBlocks(t *testing.T) {
	body := renderBlocks(map[string]editorBlockState{
		"a": {Pos: "1", Text: "Context"},
		"b": {Pos: "2", Text: "This rule applies only on staging."},
		"c": {Pos: "3", Text: "Decision"},
		"d": {Pos: "4", Text: "Enable the exporter."},
		"e": {Pos: "5", Text: "Exception"},
		"f": {Pos: "6", Text: "Skip sandbox accounts."},
		"g": {Pos: "7", Text: "Background"},
		"h": {Pos: "8", Text: strings.Repeat("More history. ", 30)},
	})
	got := SelectRecallSnippet("", body, "Enable the exporter?", "decision", 150)
	want := RecallReadNotice + "\nContext\nThis rule applies only on staging.\nDecision\nEnable the exporter.\nException\nSkip sandbox accounts."
	if got != want {
		t.Errorf("expected flattened headings and rule in order, got %q", got)
	}
}

func TestSelectRecallSnippetKeepsWholeSentencesInLongParagraph(t *testing.T) {
	const rule = "Launch the isolated smoke server on a free port. Wait until it is ready."
	body := strings.Repeat("Some unrelated diagnostics. ", 8) + rule + " " + strings.Repeat("Historical events. ", 8)
	got := SelectRecallSnippet("", body, "How do I launch an isolated smoke server?", "learning", 110)
	if got != RecallReadNotice+"\n"+strings.ReplaceAll(rule, ". ", ".\n") {
		t.Errorf("expected source notice and complete sentences, got %q", got)
	}
}

func TestSelectRecallSnippetLongDecisionKeepsTiming(t *testing.T) {
	const summary = "Order panel reuse keeps one hidden worker-backed page; customer or resolved-currency changes drop it, paused timers stop, and each open clears typed search/error/menu state."
	const body = `Context
The shop retried the paging fix. Every full close threw away the list and its row menus, then the next open rebuilt them during the slide. Keeping an always-active copy would keep its requests and subscriptions running while closed.
Decision
Use one lazy cached page for the current customer/order and resolved chosen currency. The existing slide timer remains the only motion clock. Pause the page after the slide to disconnect timers/subscriptions while keeping loaded rows. Never build a page for an unopened customer/order. Navigation, currency switching or fallback after currency removal drops the previous cache. A visit number clears typed search and retry errors without resetting page identity; a separate counter resets only a formerly open row menu. The first height measurement waits for the observer; other long lists keep measuring at once.
Consequences
Loaded rows and reading position survive normal toggles, paused writes do not trigger new panel requests, and the complete refresh resumes on open. A paused choice must be resolved by the always-live header before showing a cached page. Queued row measurements must use active references rather than mere presence in the list. Current frame tests improved; slow first frames remain on old laptops, so this does not promise perfect pacing.`
	got := SelectRecallSnippet(summary, body, "The order panel stutters when I reopen it. What can we keep loaded and when do subscriptions need to stop?", "decision", 500)
	for _, need := range []string{RecallReadNotice, "current customer/order and resolved chosen currency.", "The existing slide timer remains the only motion clock.", "Pause the page after the slide to disconnect timers/subscriptions while keeping loaded rows."} {
		if !strings.Contains(got, need) || utf8.RuneCountInString(got) > 500 {
			t.Fatalf("missing %q or over budget, got %q", need, got)
		}
	}
}

func TestSelectRecallSnippetKeepsRuleLimitsBuriedInOtherSections(t *testing.T) {
	const action = "Enable the exporter."
	const scope = "This rule applies only on staging."
	const exception = "Never enable it for sandbox accounts."
	noise := strings.Repeat("Historical deployment notes. ", 20)
	body := "Context\n" + noise + scope + "\nDecision\n" + action + " " + noise + "\nConsequences\n" + noise + exception
	got := SelectRecallSnippet("", body, "How do I enable the exporter?", "decision", 180)
	for _, need := range []string{RecallReadNotice, scope, action, exception} {
		if !strings.Contains(got, need) || utf8.RuneCountInString(got) > 180 {
			t.Fatalf("missing %q or over budget, got %q", need, got)
		}
	}
	if got := SelectRecallSnippet("", body, "How do I enable the exporter?", "decision", 100); got != RecallReadNotice {
		t.Errorf("unsafe excerpt %q", got)
	}
}

func TestSelectRecallSnippetScopeBeatsAdjacentSentences(t *testing.T) {
	const scope = "This rule applies only on staging."
	const action = "Enable the exporter."
	body := "Decision\n" + action + " " + strings.Repeat("Rotary controls are available. ", 12)
	for _, tc := range []struct{ summary, tail string }{
		{scope, ""},
		{"", "\nConsequences\nSome background. " + scope},
	} {
		got := SelectRecallSnippet(tc.summary, body+tc.tail, "Enable the exporter?", "decision", 108)
		if !strings.Contains(got, action) || !strings.Contains(got, scope) {
			t.Errorf("expected action and scope together, got %q", got)
		}
	}
}

func TestSelectRecallSnippetScopeVersusIncidentalOnly(t *testing.T) {
	const action = "Decision: Enable the exporter."
	for _, tc := range []struct {
		summary string
		want    string
	}{
		{"Review only blocks merging. The exporter provides diagnostic details.", RecallReadNotice + "\n" + action},
		{"Review only on staging. The exporter provides diagnostic details.", RecallReadNotice},
	} {
		got := SelectRecallSnippet(tc.summary, action, "Enable the exporter?", "decision", 65)
		if got != tc.want {
			t.Errorf("summary %q, got %q, want %q", tc.summary, got, tc.want)
		}
	}
}
