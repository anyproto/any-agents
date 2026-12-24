package main

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/anyproto/any-agents/internal/pureengine"
)

func TestPromptUnevenRulesShareBudget(t *testing.T) {
	// Both rules exceed a normal slot. Fitting the longer one requires
	// dropping optional background from the one that fits half the budget.
	short := "Decision: Only when " + strings.Repeat("ø", 599) + "."
	long := "Only when " + strings.Repeat("ø", 809) + "."
	d, idx, hits := promptCandidates(
		rankedRecord{"queue", "decision", .96, short + "\nBackground: " + strings.Repeat("x", 87)},
		rankedRecord{"retry", "decision", .95, long},
	)
	hits[0].question, hits[0].primary = "Which worker queues imports?", true
	hits[1].question, hits[1].primary = "When can we retry imports?", true
	for _, order := range [][]promptHit{hits, {hits[1], hits[0]}} {
		got, _ := promptPassagesFor(order, d, idx, nil, order[0].question+"\n"+order[1].question)
		if len(got) != 2 || got[0].question != order[0].question || got[1].question != order[1].question {
			t.Fatalf("lost question order: %s", deliveredIDs(got))
		}
		text := got[0].text + got[1].text
		if !strings.Contains(text, long) || !strings.Contains(text, pureengine.RecallReadNotice+"\n"+short) || utf8.RuneCountInString(text) > promptBodyBudget {
			t.Fatalf("incomplete or excessive answers: %d runes", utf8.RuneCountInString(text))
		}
	}
}

// A body can be shorter than the notice that replaces it. It still counts,
// while a bare pointer is free and keeps the match visible.
func TestPromptShortBodiesStayInBudget(t *testing.T) {
	const q = "Which worker queues imports?"
	const short = "Use worker two."
	lead := "Only when " + strings.Repeat("ø", promptBodyBudget-len("Only when .")) + "."
	fits := "Only when " + strings.Repeat("ø", promptBodyBudget-len("Only when .")-len(short)) + "."
	for _, tc := range []struct{ lead, want string }{
		{lead, pureengine.RecallReadNotice + "|" + pureengine.RecallReadNotice},
		{fits, short + "|" + pureengine.RecallReadNotice},
	} {
		d, idx, hits := promptCandidates(
			rankedRecord{"lead", "decision", .96, tc.lead},
			rankedRecord{"second", "decision", .95, short},
			rankedRecord{"third", "decision", .94, short},
		)
		got, _ := promptPassagesFor(hits, d, idx, nil, q)
		if deliveredIDs(got) != "lead second third" || got[0].text != tc.lead || got[1].text+"|"+got[2].text != tc.want {
			t.Fatalf("got %s: %q, %q", deliveredIDs(got), got[min(1, len(got)-1)].text, got[len(got)-1].text)
		}
		used := 0
		for _, p := range got {
			if p.text != pureengine.RecallReadNotice {
				used += utf8.RuneCountInString(p.text)
			}
		}
		if used > promptBodyBudget {
			t.Fatalf("%d runes of text over a budget of %d", used, promptBodyBudget)
		}
	}
}
