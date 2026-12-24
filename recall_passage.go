package main

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/anyproto/any-agents/internal/pureengine"
)

// A record's reference, permission to use it and displayed text must come
// from one projection. Search hits can help rank it but carry no revision.
type projectedRecord struct {
	ref                        pureengine.VersionRef
	kind, title, summary, body string
	status, repo, learningKind string
	applicability              pureengine.Applicability
	winner                     *pureengine.VersionRef
	automatic                  bool
}

func recordForRecall(d *pureengine.DerivedState, key pureengine.ObjectRef) (projectedRecord, bool) {
	var r projectedRecord
	if v, ok := d.Decisions[key]; ok {
		if v.AccessDenied || v.Ref.ObjectRef() != key {
			return r, false
		}
		r = projectedRecord{
			ref: v.Ref, kind: "decision", title: v.Title, summary: v.Summary, body: v.Body,
			status: string(v.StoredStatus), repo: v.Subject.CanonicalRepoID, winner: v.WinnerRef,
			applicability: v.Applicability, automatic: v.RecallEligible() && v.DerivedStatus == pureengine.StatusAccepted,
		}
		if v.AcceptedVersion != "" && v.AcceptedVersion != v.Ref.Version && v.Applicability == pureengine.ApplicabilityCurrent {
			return projectedRecord{}, false
		}
	} else if v, ok := d.Learnings[key]; ok {
		if v.AccessDenied || v.Ref.ObjectRef() != key {
			return r, false
		}
		r = projectedRecord{
			ref: v.Ref, kind: "learning", title: v.Title, summary: v.Summary, body: v.Body,
			status: "active", repo: v.Repo, learningKind: strings.ToLower(strings.TrimSpace(v.Kind)),
			applicability: v.Applicability, automatic: v.RecallEligible(),
		}
		if v.Stale {
			r.status = "stale"
		}
	} else {
		return r, false
	}
	if r.ref.Version == "" {
		r.applicability, r.automatic = pureengine.ApplicabilityUnknown, false
	}
	return r, true
}

func (r projectedRecord) snippet(prompt string, budget int) string {
	return pureengine.SelectRecallSnippet(r.summary, r.body, prompt, r.kind, budget)
}

// label names a verified record with its authority and repository.
func (r projectedRecord) label() string {
	authority := "approved decision"
	if r.kind == "learning" {
		authority = "observed learning"
		if r.learningKind != "" {
			authority += " (" + r.learningKind + ")"
		}
	}
	repo := ""
	if r.repo != "" {
		repo = " (repo: " + r.repo + ")"
	}
	return fmt.Sprintf("%s %q%s", authority, r.title, repo)
}

func projectedSearchHit(d *pureengine.DerivedState, key pureengine.ObjectRef, query string) (SearchHitOut, string, bool) {
	r, ok := recordForRecall(d, key)
	if !ok {
		return SearchHitOut{}, "", false
	}
	h := SearchHitOut{
		Kind: r.kind, Title: r.title, StoredStatus: r.status,
		Applicability: string(r.applicability), Ref: key.String(),
	}
	if r.ref.Version != "" {
		h.Ref = r.ref.String()
		h.Snippet = oneLine(r.snippet(query, 200))
	}
	return h, r.ref.Version, true
}

const (
	maxPromptPassages   = 3
	promptPassageBudget = 500
	promptBodyBudget    = maxPromptPassages * promptPassageBudget
	maxRelatedTitles    = 5 // when nothing answers the prompt
	maxAnsweredTitles   = 3 // next to an answer, given now or earlier in the session
)

// searchHint introduces a prompt that matched records only nearly. Silence
// would read as "nothing is recorded", which the search does not show.
const searchHint = "No stored record clearly answers this prompt; the closest are listed by title. If project rules or earlier findings matter here, check with the any-connect `search` tool before guessing."

// Do not split ordinary follow-up sentences that rely on the same setup.
var separateQuestion = regexp.MustCompile(`(?i)\?\s+(?:separately|on another topic|unrelated question)[,:]?\s+`)
var questionBullet = regexp.MustCompile(`^(?:[-*+]|[0-9]+[.)])\s+`)
var followupClause = regexp.MustCompile(`(?i)\b(?:and|also|then)\s+(?:how|when|where|why|which|who|what)\b`)

// Close matches and approved fixes after a diagnosis support the lead. A
// more distant Learning after a rule needs to address more of the actual
// question.
func supportsPrompt(idx *pureengine.RecallCorpusIndex, prompt string, lead, next SearchHit) bool {
	if idx == nil || idx.Docs[lead.ObjectId] == nil || idx.Docs[next.ObjectId] == nil {
		return false
	}
	a, b := idx.Docs[lead.ObjectId], idx.Docs[next.ObjectId]
	if lead.companion == next.ObjectId || idx.CoversDetail(prompt, lead.ObjectId, next.ObjectId) {
		return true
	}
	if a.Kind == b.Kind {
		// A second clause can ask for a different operation on the same
		// subject. Only give extra latitude when the hit adds evidence.
		if next.Score >= lead.Score-0.025 {
			return true
		}
		split := followupClause.FindStringIndex(prompt)
		return split != nil && idx.AddsPromptEvidence(prompt[split[1]:], lead.ObjectId, next.ObjectId)
	}
	return b.Kind == "decision" || next.Score >= lead.Score-0.05 ||
		idx.AddsPromptEvidence(prompt, lead.ObjectId, next.ObjectId)
}

func promptCandidateRef(d *pureengine.DerivedState, spaceID string, h SearchHit) (pureengine.VersionRef, bool) {
	if h.Dataset != "prop" && h.Dataset != "editor_blocks" {
		return pureengine.VersionRef{}, false
	}
	record, ok := recordForRecall(d, pureengine.ObjectRef{SpaceID: spaceID, ObjectID: h.ObjectId})
	return record.ref, ok && record.automatic
}

func heldForPrompt(seen map[string]bool, d *pureengine.DerivedState, spaceID string, h SearchHit, prompt string) bool {
	ref, ok := promptCandidateRef(d, spaceID, h)
	return ok && seen[recallPromptKey(ref.String(), prompt)]
}

// Titles are still shown as current and require withdrawal tracking.
// Only an actual passage may suppress a different question about the revision.
func (item promptPassage) remember(seen map[string]bool, conv *StoredConversation, prompt string) {
	ref := item.shown.Ref
	delivered := item.text != pureengine.RecallReadNotice
	seen[recallPromptKey(ref.SpaceID, prompt)] = true
	if delivered {
		delete(seen, "listed:"+ref.String())
		seen["obj:"+ref.String()] = true
	} else {
		seen[recallPromptKey(ref.String(), prompt)] = true
		seen["listed:"+ref.String()] = true
	}
	if conv != nil {
		conv.trackExposure(item.shown, delivered)
	}
}

func restoreSeen(seen map[string]bool, conv *StoredConversation) {
	for _, ref := range conv.Seen {
		legacy := "obj:" + ref.ObjectRef().String()
		listed := "listed:" + ref.String()
		if ref.Version != "" && (seen[legacy] || seen[listed]) {
			seen["obj:"+ref.String()] = true
			delete(seen, legacy)
			delete(seen, listed)
		}
	}
}

type promptPassage struct {
	label, text string
	shown       pureengine.ShownItem
}

func promptPassageForHit(sp *Space, h SearchHit, d *pureengine.DerivedState, prompt string, remaining int) (promptPassage, bool) {
	return promptPassageWithBudget(sp, h, d, prompt, remaining, false)
}

func promptPassageWithBudget(sp *Space, h SearchHit, d *pureengine.DerivedState, prompt string, allowed int, shared bool) (promptPassage, bool) {
	// A pointer is not charged to the budget, so a full one can still name
	// a record in a free slot. A body that short is charged, see below.
	remaining := max(allowed, len(pureengine.RecallReadNotice))
	budget := min(promptPassageBudget, remaining)
	if h.Dataset != "prop" && h.Dataset != "editor_blocks" {
		if h.Dataset == "" || h.Dataset != sp.coll(dsMemories) {
			return promptPassage{}, false
		}
		if shared {
			budget = remaining
		} else if remaining == promptBodyBudget {
			budget = remaining - promptPassageBudget
		}
		text := pureengine.SelectRecallSnippet("", h.Data, prompt, "memory", budget)
		if text == pureengine.RecallReadNotice && remaining > budget {
			text = pureengine.SelectRecallSnippet("", h.Data, prompt, "memory", remaining)
		}
		if text == "" || text == pureengine.RecallReadNotice || utf8.RuneCountInString(text) > allowed {
			return promptPassage{}, false
		}
		return promptPassage{label: "memory " + h.RecordId, text: text}, true
	}
	key := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: h.ObjectId}
	r, ok := recordForRecall(d, key)
	if !ok || !r.automatic {
		return promptPassage{}, false
	}
	// Give the leading record room for the verified summary and body,
	// reserving a normal passage for a complementary result. Only borrow
	// that last slot if the rule and its restrictions cannot fit together.
	if shared {
		budget = remaining
	} else if remaining == promptBodyBudget {
		budget = remaining - promptPassageBudget
	}
	text := r.snippet(prompt, budget)
	// An omitted verified summary can contain an operative fact. Only
	// borrow room when the larger preview would actually restore it.
	if remaining == promptBodyBudget && r.summary != "" && strings.HasPrefix(text, pureengine.RecallReadNotice) && !strings.Contains(text, r.summary) {
		if full := r.snippet(prompt, remaining); strings.Contains(full, r.summary) {
			text = full
		}
	}
	if text == pureengine.RecallReadNotice && remaining > budget {
		text = r.snippet(prompt, remaining)
	}
	if text == "" {
		return promptPassage{}, false
	}
	if utf8.RuneCountInString(text) > allowed {
		text = pureengine.RecallReadNotice
	}
	// When no complete passage fits, the text is the notice alone. The
	// label still names the verified record so the match is not lost.
	return promptPassage{
		label: r.label() + " " + globalLink(sp.Id, h.ObjectId),
		text:  text,
		shown: pureengine.ShownItem{Ref: r.ref, Kind: r.kind},
	}, true
}

// A search hit the ranker accepted for this prompt. Its score is evidence
// only where the vector and full-text searches replied separately.
type promptHit struct {
	sp       *Space
	h        SearchHit
	evidence bool
	question string
	primary  bool
	related  bool // matches well enough to be named, never quoted
}

type promptGroup struct{ space, question string }

func (p promptHit) group() promptGroup { return promptGroup{p.sp.Id, p.question} }

// Reserve the best distinct result for each question before filling spare
// slots in rank order. A shared lead consumes only one slot.
func prioritizeQuestions(picked []promptHit, questions []string, derived *pureengine.DerivedState, recallIdxBySpace map[string]*pureengine.RecallCorpusIndex) []promptHit {
	// Deduplicate across spaces by (spaceId, objectId), then collapse near-duplicate topics.
	type keptTopic struct {
		spaceID string
		objID   string
		sig     pureengine.TopicSig
	}
	var kept []promptHit
	seenObj := map[string]bool{}
	seenMemory := map[[3]string]bool{}
	var keptTopics []keptTopic
	keep := func(p promptHit) bool {
		var sig *pureengine.TopicSig
		if p.h.ObjectId != "" && (p.h.Dataset == "editor_blocks" || p.h.Dataset == "prop") {
			key := p.sp.Id + "/" + p.h.ObjectId
			if seenObj[key] {
				return false
			}
			oref := pureengine.ObjectRef{SpaceID: p.sp.Id, ObjectID: p.h.ObjectId}
			if dv, ok := derived.Decisions[oref]; ok {
				s := pureengine.PrecomputeTopicSig("", dv.Title, dv.Summary)
				sig = &s
			} else if lv, ok := derived.Learnings[oref]; ok {
				s := pureengine.PrecomputeTopicSig(lv.Key, lv.Title, lv.Summary)
				sig = &s
			}
			if sig != nil {
				dup := false
				for _, prev := range keptTopics {
					var spIdx *pureengine.RecallCorpusIndex
					if prev.spaceID == p.sp.Id {
						spIdx = recallIdxBySpace[p.sp.Id]
					}
					if pureengine.IsNearDuplicateDocs(spIdx, p.h.ObjectId, prev.objID, *sig, prev.sig) {
						dup = true
						break
					}
				}
				if dup {
					return false
				}
			}
			seenObj[key] = true
			if sig != nil {
				keptTopics = append(keptTopics, keptTopic{spaceID: p.sp.Id, objID: p.h.ObjectId, sig: *sig})
			}
		} else if len(questions) > 1 {
			key := [3]string{p.sp.Id, p.h.Dataset, p.h.RecordId}
			if seenMemory[key] {
				return false
			}
			seenMemory[key] = true
		}
		kept = append(kept, p)
		return true
	}

	if len(questions) > 1 {
		for _, q := range questions {
			for _, p := range picked {
				if p.question != q || p.related {
					continue
				}
				p.primary = true
				if keep(p) {
					break
				}
			}
		}
	}
	for _, p := range picked {
		keep(p)
	}
	return kept
}

type promptDelivery struct {
	promptHit
	promptPassage
}

// A short answer releases its unused allowance to the other questions.
// If a whole rule cannot fit an equal split, try rendering it first so
// peers can trim optional text, then last with one normal slot per peer.
func primaryPassages(picked []promptHit, d *pureengine.DerivedState, seen map[string]bool, prompt string) map[string]promptPassage {
	if len(picked) == 0 || !picked[0].primary {
		return nil
	}
	var leads []promptHit
	for _, p := range picked {
		if !p.primary {
			break
		}
		if !heldForPrompt(seen, d, p.sp.Id, p.h, prompt) {
			leads = append(leads, p)
		}
	}
	// Allocate shorter records first, then render in the user's order.
	// Use only verified text to estimate sizes, never a search excerpt.
	size := func(p promptHit) int {
		r, ok := recordForRecall(d, pureengine.ObjectRef{SpaceID: p.sp.Id, ObjectID: p.h.ObjectId})
		if !ok {
			return promptPassageBudget
		}
		return utf8.RuneCountInString(r.summary) + utf8.RuneCountInString(r.body)
	}
	slices.SortFunc(leads, func(a, b promptHit) int {
		if delta := size(a) - size(b); delta != 0 {
			return delta
		}
		return strings.Compare(a.question, b.question)
	})
	render := func(first, last *promptHit) (map[string]promptPassage, int) {
		items := make(map[string]promptPassage)
		remaining := promptBodyBudget
		count := 0
		add := func(p promptHit, budget int) {
			item, ok := promptPassageWithBudget(p.sp, p.h, d, p.question, budget, true)
			if !ok {
				return
			}
			items[p.question] = item
			if item.text != pureengine.RecallReadNotice {
				remaining -= utf8.RuneCountInString(item.text)
				count++
			}
		}
		peers := len(leads)
		if first != nil {
			add(*first, remaining)
			peers--
		}
		for i := range leads {
			p := &leads[i]
			if p == first || p == last {
				continue
			}
			if last != nil {
				add(*p, promptPassageBudget)
			} else {
				add(*p, remaining/peers)
			}
			peers--
		}
		if last != nil {
			add(*last, remaining)
		}
		return items, count
	}
	best, count := render(nil, nil)
	for i := range leads {
		p := &leads[i]
		if best[p.question].text != pureengine.RecallReadNotice {
			continue
		}
		if alt, n := render(p, nil); n > count {
			best, count = alt, n
		}
		if count < len(leads) {
			if alt, n := render(nil, p); n > count {
				best, count = alt, n
			}
		}
	}
	return best
}

// promptPassagesFor chooses what a prompt receives, in display order, and
// returns the leading record for each question in each space. Records that
// support their lead go first. The other accepted records then use the slots
// and budget still free, because dropping them can hide the record that
// answers. Only compare scores from the same space and the same question.
func promptPassagesFor(picked []promptHit, d *pureengine.DerivedState, idx map[string]*pureengine.RecallCorpusIndex, seen map[string]bool, prompt string) ([]promptDelivery, map[promptGroup]SearchHit) {
	var out []promptDelivery
	leads := make(map[promptGroup]SearchHit)
	remaining := promptBodyBudget
	primary := primaryPassages(picked, d, seen, prompt)
	deliver := func(p promptHit, q string) {
		lead, led := leads[p.group()]
		item, ok := primary[q]
		if !p.primary {
			item, ok = promptPassageForHit(p.sp, p.h, d, q, remaining)
			// A bare pointer adds no answer to an already covered question,
			// unless its record matched that question better than the lead.
			if len(primary) > 1 && primary[q].text != "" && item.text == pureengine.RecallReadNotice && (!led || p.h.Score <= lead.Score) {
				return
			}
		}
		if !ok {
			return
		}
		if !led && p.evidence && item.shown.Kind != "" {
			leads[p.group()] = p.h
		}
		out = append(out, promptDelivery{p, item})
		if item.text != pureengine.RecallReadNotice {
			remaining -= utf8.RuneCountInString(item.text)
		}
	}
	var waiting []promptHit
	memCountByQ := map[string]int{}
	firstMemScoreByQ := map[string]float64{}
	seenMemSlugByQ := map[string]map[string]bool{}
	for _, p := range picked {
		if len(out) == maxPromptPassages || p.related { // these come last
			break
		}
		if heldForPrompt(seen, d, p.sp.Id, p.h, prompt) {
			continue
		}
		q := cmp.Or(p.question, prompt)
		if p.h.Dataset != "prop" && p.h.Dataset != "editor_blocks" {
			_, slug, hasSlug := strings.Cut(p.h.RecordId, ":")
			if !hasSlug {
				slug = p.h.RecordId
			}
			if seenMemSlugByQ[q] == nil {
				seenMemSlugByQ[q] = map[string]bool{}
			}
			if seenMemSlugByQ[q][slug] {
				continue
			}
			nMem := memCountByQ[q]
			if nMem >= 2 {
				continue
			}
			if nMem == 1 && (p.h.Score < 0.88 || p.h.Score < firstMemScoreByQ[q]-0.04) {
				continue
			}
			before := len(out)
			deliver(p, q)
			if len(out) > before {
				seenMemSlugByQ[q][slug] = true
				memCountByQ[q] = nMem + 1
				if nMem == 0 {
					firstMemScoreByQ[q] = p.h.Score
				}
			}
			continue
		}
		if lead, ok := leads[p.group()]; ok && (p.h.Dataset == "prop" || p.h.Dataset == "editor_blocks") && !supportsPrompt(idx[p.sp.Id], q, lead, p.h) {
			waiting = append(waiting, p)
			continue
		}
		deliver(p, q)
	}
	for _, p := range waiting {
		if len(out) == maxPromptPassages {
			break
		}
		deliver(p, cmp.Or(p.question, prompt))
	}
	return out, leads
}

// relatedTitles returns verified records that match the prompt but were not
// delivered, best first. The agent sees that they exist and can read one, at
// the cost of a title. A title already listed in this session is not repeated.
func relatedTitles(picked []promptHit, chosen []promptDelivery, d *pureengine.DerivedState, seen map[string]bool, prompt string) []promptDelivery {
	delivered := make(map[pureengine.VersionRef]bool, len(chosen))
	for _, p := range chosen {
		delivered[p.shown.Ref] = true
	}
	var out []promptDelivery
	for _, p := range picked {
		if len(out) == maxRelatedTitles {
			break
		}
		r, ok := recordForRecall(d, pureengine.ObjectRef{SpaceID: p.sp.Id, ObjectID: p.h.ObjectId})
		if !ok || !r.automatic || delivered[r.ref] || seen["listed:"+r.ref.String()] || heldForPrompt(seen, d, p.sp.Id, p.h, prompt) {
			continue
		}
		out = append(out, promptDelivery{p, promptPassage{
			label: r.label(), text: pureengine.RecallReadNotice,
			shown: pureengine.ShownItem{Ref: r.ref, Kind: r.kind},
		}})
	}
	return out
}

// renderRelated groups titles by space, so that the long space link is
// written once and each line needs only the object id.
func renderRelated(titles []promptDelivery) string {
	var b strings.Builder
	done := map[string]bool{}
	for _, first := range titles {
		sp := first.sp
		if done[sp.Id] {
			continue
		}
		done[sp.Id] = true
		name := ""
		if sp.Kind == kindCollab {
			name = " in " + sp.Name
		}
		fmt.Fprintf(&b, "\nRelated records%s, by title only. Read one as %s before relying on it:\n", name, globalLink(sp.Id, "<id>"))
		for _, p := range titles {
			if p.sp.Id == sp.Id {
				fmt.Fprintf(&b, "- %s %s\n", p.label, p.h.ObjectId)
			}
		}
	}
	return b.String()
}

// Search complete questions independently so a strong match on one topic
// cannot displace the answer to another. Treat wrapped prose, code, traces,
// and lists longer than the delivery budget as a single request.
func promptQuestions(prompt string) []string {
	single := []string{prompt}
	if !strings.Contains(prompt, "\n") {
		if !strings.Contains(prompt, "?") {
			return single
		}
		prompt = separateQuestion.ReplaceAllString(prompt, "?\n")
		if !strings.Contains(prompt, "\n") {
			return single
		}
	}
	if strings.Contains(prompt, "```") {
		return single
	}
	var questions []string
	for line := range strings.SplitSeq(prompt, "\n") {
		q := strings.TrimSpace(line)
		if q == "" {
			continue
		}
		q = questionBullet.ReplaceAllString(q, "")
		if slices.Contains(questions, q) {
			continue
		}
		if len(questions) == maxPromptPassages || !strings.HasSuffix(q, "?") || !pureengine.IsEligibleRecallPrompt(q) {
			return single
		}
		questions = append(questions, q)
	}
	if len(questions) == 0 {
		return single
	}
	return questions
}
