package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/anyproto/any-agents/internal/pureengine"
)

// Recall-quality eval: replays a golden set of paraphrased queries
// against the live index and reports (a) retrieval quality — hit@1 /
// hit@3 / MRR over the top-10 — and (b) auto-RAG injection behavior at
// the configured threshold: would the hook have injected the right
// item (positives) or anything at all (negatives)? Negatives are
// entries with an empty expect list.

type goldenEntry struct {
	Query  string   `json:"query"`
	Expect []string `json:"expect"`
}

func resolveEvalSpaces(st *State, spaceFlagVal string, allSpaces bool) ([]*Space, error) {
	if strings.TrimSpace(spaceFlagVal) != "" {
		var out []*Space
		seen := map[string]bool{}
		for _, part := range strings.Split(spaceFlagVal, ",") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			sp, err := st.pick(part)
			if err != nil {
				return nil, err
			}
			if !seen[sp.Id] {
				seen[sp.Id] = true
				out = append(out, sp)
			}
		}
		if len(out) > 0 {
			return out, nil
		}
	}
	var out []*Space
	if priv := st.private(); priv != nil && priv.ready() {
		out = append(out, priv)
	}
	if allSpaces {
		for _, cs := range st.collabs() {
			if cs.ready() {
				out = append(out, cs)
			}
		}
	}
	return out, nil
}

func evalHitMatches(sp *Space, h SearchHit, expect []string, derived *pureengine.DerivedState) bool {
	if len(expect) == 0 {
		return false
	}
	if contains(expect, h.RecordId) || (h.ObjectId != "" && contains(expect, h.ObjectId)) {
		return true
	}
	for _, want := range expect {
		if strings.HasPrefix(want, "id:") && h.ObjectId == strings.TrimPrefix(want, "id:") {
			return true
		}
	}
	if derived != nil && h.Dataset == "editor_blocks" && h.ObjectId != "" {
		oref := pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: h.ObjectId}
		title := ""
		if dv, ok := derived.Decisions[oref]; ok {
			title = dv.Title
		} else if lv, ok := derived.Learnings[oref]; ok {
			title = lv.Title
		}
		if title != "" && contains(expect, title) {
			return true
		}
	}
	return false
}

func cmdEval(args []string) {
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	golden := fs.String("golden", filepath.Join(stateDir(), "eval", "golden.json"), "golden set file")
	minScore := fs.Float64("min", -1, "RAG injection floor to simulate on hybrid replies; negative = the hook's own floor for each reply")
	spaceFlagVal := fs.String("space", "", "comma-separated space name(s)/id(s) (default: private space)")
	allSpaces := fs.Bool("all-spaces", false, "evaluate across private and all configured collab/Multimem spaces")
	legacy := fs.Bool("legacy", false, "use legacy recallPick instead of verified Connect recallPickVerified")
	transcripts := fs.Bool("transcripts", false, "replay real local Claude/Codex/Antigravity user turns read-only, comparing 0.5.2 legacy vs current recall")
	maxTurns := fs.Int("turns", 150, "with --transcripts: max real user turns to sample across local transcripts")
	verbose := fs.Bool("v", false, "print every query or diff, not just misses")
	_ = fs.Parse(args)
	c := NewClient()
	c.readOnly = true
	st, err := loadState()
	if err == nil {
		err = ensureSetup(c, st, false)
	}
	if err != nil {
		fatal(err)
	}
	evalSpaces, err := resolveEvalSpaces(st, *spaceFlagVal, *allSpaces)
	if err != nil {
		fatal(err)
	}
	if len(evalSpaces) == 0 {
		fatal(fmt.Errorf("no ready spaces selected for eval"))
	}
	if *transcripts {
		runTranscriptEval(c, st, evalSpaces, *maxTurns, *minScore, *verbose)
		return
	}
	b, err := os.ReadFile(*golden)
	if err != nil {
		fatal(err)
	}
	var entries []goldenEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		fatal(err)
	}
	cwd, _ := os.Getwd()
	scope := resolveScope(cwd)

	var derived pureengine.DerivedState
	var evalTargets []evalRecallTarget
	var recallIdxBySpace map[string]*pureengine.RecallCorpusIndex
	cwdDisplay := ""
	if !*legacy {
		projStart := time.Now()
		var projSpaces []*Space
		for _, sp := range evalSpaces {
			solo := sp.Kind == kindCollab && !sp.has("app") && !sp.has("project") && (sp.has("decision") || sp.has("learning"))
			memOnly := sp.Kind == kindCollab && !solo && sp.coll(dsMemories) != ""
			if !memOnly {
				projSpaces = append(projSpaces, sp)
			}
		}
		if len(projSpaces) > 0 {
			d, _, perr := ProjectSpaces(c, st, ProjectOptions{Spaces: projSpaces, ReadOnly: true})
			if perr != nil {
				fatal(perr)
			}
			derived = d
		}
		if checkout, cerr := ResolveCanonicalRepo(cwd, false); cerr == nil {
			cwdDisplay = checkout.DisplayName
		}
		recallIdxBySpace = make(map[string]*pureengine.RecallCorpusIndex, len(evalSpaces))
		for _, sp := range evalSpaces {
			solo := sp.Kind == kindCollab && !sp.has("app") && !sp.has("project") && (sp.has("decision") || sp.has("learning"))
			memOnly := sp.Kind == kindCollab && !solo && sp.coll(dsMemories) != ""
			evalTargets = append(evalTargets, evalRecallTarget{sp: sp, soloVault: solo, memoriesOnly: memOnly})
			if !memOnly {
				recallIdxBySpace[sp.Id] = pureengine.BuildRecallCorpusIndex(sp.Id, &derived, isPortableDecision, isPortableLearning)
			}
		}
		fmt.Printf("projected %d space(s) in %s\n", len(projSpaces), time.Since(projStart).Round(time.Millisecond))
	}

	type evalHit struct {
		sp *Space
		h  SearchHit
	}
	var pos, hit1, hit3, injected int
	var mrr float64
	var negs, negFP, negFPHits int
	var latencies []time.Duration
	floors := map[float64]int{} // floor → replies gated at it
	notHybrid := 0              // replies scored by BM25: the hook injects nothing from them
	for _, e := range entries {
		qStart := time.Now()
		var allHits []evalHit
		var wouldInject []evalHit
		if *legacy {
			for _, sp := range evalSpaces {
				res, err := c.Search(sp.Id, e.Query, 10)
				if err != nil {
					fatal(err)
				}
				for _, h := range res.Hits {
					allHits = append(allHits, evalHit{sp: sp, h: h})
				}
				floor, ok := ragFloor(res)
				if ok && *minScore >= 0 {
					floor = *minScore
				}
				if ok {
					floors[floor]++
					for _, h := range recallPick(c, sp, scope, res.Hits, floor, nil, 3) {
						wouldInject = append(wouldInject, evalHit{sp: sp, h: h})
					}
				} else {
					notHybrid++
				}
			}
			sort.SliceStable(allHits, func(i, j int) bool { return allHits[i].h.Score > allHits[j].h.Score })
			sort.SliceStable(wouldInject, func(i, j int) bool { return wouldInject[i].h.Score > wouldInject[j].h.Score })
			if len(wouldInject) > 3 {
				wouldInject = wouldInject[:3]
			}
		} else {
			res := runHookRecall(c, e.Query, cwdDisplay, scope, evalTargets, *minScore, &derived, recallIdxBySpace, map[string]bool{})
			for f, n := range res.floorsUsed {
				floors[f] += n
			}
			notHybrid += res.notHybrid
			for _, eh := range res.allFused {
				allHits = append(allHits, evalHit{sp: eh.sp, h: eh.h})
			}
			for _, d := range res.chosen {
				wouldInject = append(wouldInject, evalHit{sp: d.sp, h: d.h})
			}
			sort.SliceStable(allHits, func(i, j int) bool { return allHits[i].h.Score > allHits[j].h.Score })
		}
		latencies = append(latencies, time.Since(qStart))

		if len(e.Expect) == 0 {
			negs++
			if len(wouldInject) > 0 {
				negFP++
				negFPHits += len(wouldInject)
				fmt.Printf("FP    %-55q injects %d (top %s %.4f)\n",
					trunc(e.Query, 52), len(wouldInject), wouldInject[0].h.RecordId, wouldInject[0].h.Score)
			} else if *verbose {
				fmt.Printf("ok-   %-55q injects nothing\n", trunc(e.Query, 52))
			}
			continue
		}
		pos++
		rank := 0
		for i, eh := range allHits {
			if i >= 10 {
				break
			}
			if *legacy {
				if eh.h.Dataset == eh.sp.coll(dsMemories) && contains(e.Expect, eh.h.RecordId) {
					rank = i + 1
					break
				}
			} else if evalHitMatches(eh.sp, eh.h, e.Expect, &derived) {
				rank = i + 1
				break
			}
		}
		inj := false
		for _, eh := range wouldInject {
			if evalHitMatches(eh.sp, eh.h, e.Expect, &derived) {
				inj = true
				break
			}
		}
		switch {
		case rank == 1:
			hit1++
			hit3++
		case rank > 1 && rank <= 3:
			hit3++
		}
		if rank > 0 {
			mrr += 1.0 / float64(rank)
		}
		if inj {
			injected++
		}
		if rank == 0 || rank > 3 || !inj || *verbose {
			top := "-"
			score := 0.0
			if len(allHits) > 0 {
				top = allHits[0].h.RecordId
				score = allHits[0].h.Score
			}
			fmt.Printf("r=%-3s inj=%-5v %-55q top=%s %.4f\n",
				rankStr(rank), inj, trunc(e.Query, 52), top, score)
		}
	}
	fmt.Printf("\npositives: %d  hit@1 %.0f%%  hit@3 %.0f%%  MRR %.3f  auto-injected %.0f%%\n",
		pos, pct(hit1, pos), pct(hit3, pos), mrr/float64(max(pos, 1)), pct(injected, pos))
	fmt.Printf("negatives: %d  false-positive prompts %d (%d hits injected)\n", negs, negFP, negFPHits)
	if len(latencies) > 0 {
		sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
		p50 := latencies[len(latencies)/2]
		p95 := latencies[(len(latencies)*95)/100]
		if p95Idx := (len(latencies) * 95) / 100; p95Idx >= len(latencies) {
			p95 = latencies[len(latencies)-1]
		}
		maxLat := latencies[len(latencies)-1]
		fmt.Printf("latency:   p50 %s  p95 %s  max %s\n",
			p50.Round(time.Millisecond), p95.Round(time.Millisecond), maxLat.Round(time.Millisecond))
	}
	keys := make([]float64, 0, len(floors))
	for f := range floors {
		keys = append(keys, f)
	}
	sort.Float64s(keys)
	for _, f := range keys {
		fmt.Printf("injection floor %.3f: %d replies\n", f, floors[f])
	}
	if notHybrid > 0 {
		fmt.Printf("not hybrid (the hook injects nothing from them): %d replies\n", notHybrid)
	}
}

func rankStr(r int) string {
	if r == 0 {
		return "MISS"
	}
	return fmt.Sprint(r)
}

func pct(a, b int) float64 {
	if b == 0 {
		return 0
	}
	return 100 * float64(a) / float64(b)
}

// --- Zero-write real-transcript comparison (`any-connect eval --transcripts`) ---

type transcriptEvalSession struct {
	tool      string
	sessionID string
	cwd       string
	turns     []string
}

var (
	evalSysReminderRe = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)
	evalTaskNotifRe   = regexp.MustCompile(`(?s)<(?:task|bash)-notification>.*?</(?:task|bash)-notification>`)
	evalAgentMsgRe    = regexp.MustCompile(`(?s)<agent-message\b[^>]*>.*?</agent-message>`)
)

func cleanEvalUserText(t string) string {
	s := strings.TrimSpace(t)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "<USER_REQUEST>") {
		if end := strings.Index(s, "</USER_REQUEST>"); end >= 0 {
			s = strings.TrimSpace(s[len("<USER_REQUEST>"):end])
		}
	}
	for _, pref := range []string{
		"<local-command-", "<command-name>", "<system-reminder>", "<CONTEXT_SUMMARY>",
		"<multimem", "# AGENTS.md", "<environment_context>", "<permissions ",
		"<turn_aborted>", "Caveat: The messages below",
		"<send_user_message_question_reply>",
		"This session is being continued from a previous conversation that ran out of context.",
		"The following is the Codex agent history ",
		"<task-notification>", "<bash-notification>", "<background-task",
		"<SYSTEM_MESSAGE>", "[Message] timestamp=",
		"Stop hook blocked termination:",
		"The following is a <SYSTEM_MESSAGE>",
		"Another Claude session sent a message:",
		"<agent-message",
	} {
		if strings.HasPrefix(s, pref) {
			return ""
		}
	}
	if strings.Contains(s, "<system-reminder>") {
		s = strings.TrimSpace(evalSysReminderRe.ReplaceAllString(s, ""))
	}
	if strings.Contains(s, "-notification>") {
		s = strings.TrimSpace(evalTaskNotifRe.ReplaceAllString(s, ""))
	}
	if strings.Contains(s, "<agent-message") {
		s = strings.TrimSpace(evalAgentMsgRe.ReplaceAllString(s, ""))
	}
	if utf8.RuneCountInString(s) < 12 || strings.HasPrefix(s, "/") || strings.HasPrefix(s, "!") {
		return ""
	}
	if len(s) > 2500 {
		s = s[:2500]
	}
	return s
}

func newestFiles(paths []string) []string {
	type item struct {
		path string
		mod  int64
	}
	items := make([]item, 0, len(paths))
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			items = append(items, item{p, fi.ModTime().UnixNano()})
		}
	}
	sort.Slice(items, func(i, j int) bool { return items[i].mod > items[j].mod })
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.path
	}
	return out
}

func loadLocalTranscriptSessions(maxTurns int) []transcriptEvalSession {
	if maxTurns <= 0 {
		maxTurns = 150
	}
	home, _ := os.UserHomeDir()
	claudeFiles, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", "*.jsonl"))
	claudeFiles = newestFiles(claudeFiles)
	var codexFiles []string
	codexRoot := filepath.Join(home, ".codex", "sessions")
	_ = filepath.WalkDir(codexRoot, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".jsonl") {
			codexFiles = append(codexFiles, path)
		}
		return nil
	})
	codexFiles = newestFiles(codexFiles)
	agyFiles, _ := filepath.Glob(filepath.Join(home, ".gemini", "antigravity", "brain", "*", ".system_generated", "logs", "transcript.jsonl"))
	agyFiles = newestFiles(agyFiles)

	available := 0
	for _, list := range [][]string{claudeFiles, codexFiles, agyFiles} {
		if len(list) > 0 {
			available++
		}
	}
	if available == 0 {
		return nil
	}
	quota := (maxTurns + available - 1) / available
	readLines := func(path string, fn func([]byte)) {
		b, err := os.ReadFile(path)
		if err != nil {
			return
		}
		for _, ln := range strings.Split(string(b), "\n") {
			if strings.TrimSpace(ln) != "" {
				fn([]byte(ln))
			}
		}
	}

	var out []transcriptEvalSession
	addClaude := func(limit int) {
		n := 0
		for _, path := range claudeFiles {
			if n >= limit {
				break
			}
			var turns []string
			cwd := ""
			sid := strings.TrimSuffix(filepath.Base(path), ".jsonl")
			readLines(path, func(raw []byte) {
				var o struct {
					Type        string `json:"type"`
					IsSidechain bool   `json:"isSidechain"`
					Cwd         string `json:"cwd"`
					Message     struct {
						Content json.RawMessage `json:"content"`
					} `json:"message"`
				}
				if json.Unmarshal(raw, &o) != nil {
					return
				}
				if cwd == "" && o.Cwd != "" {
					cwd = o.Cwd
				}
				if o.IsSidechain || o.Type != "user" {
					return
				}
				txt := ""
				var s string
				if json.Unmarshal(o.Message.Content, &s) == nil {
					txt = s
				} else {
					var parts []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					}
					if json.Unmarshal(o.Message.Content, &parts) == nil {
						var sb strings.Builder
						for _, p := range parts {
							if p.Type == "text" {
								sb.WriteString(p.Text)
								sb.WriteByte('\n')
							}
						}
						txt = sb.String()
					}
				}
				if clean := cleanEvalUserText(txt); clean != "" {
					turns = append(turns, clean)
				}
			})
			if len(turns) == 0 || cwd == "" {
				continue
			}
			take := min(len(turns), min(12, limit-n))
			out = append(out, transcriptEvalSession{tool: "claude", sessionID: sid, cwd: cwd, turns: turns[:take]})
			n += take
		}
	}
	addCodex := func(limit int) {
		n := 0
		for _, path := range codexFiles {
			if n >= limit {
				break
			}
			var turns []string
			cwd := ""
			skipSession := false
			sid := strings.TrimSuffix(filepath.Base(path), ".jsonl")
			readLines(path, func(raw []byte) {
				if skipSession {
					return
				}
				var o struct {
					Type    string `json:"type"`
					Payload struct {
						Cwd        string          `json:"cwd"`
						SessionID  string          `json:"session_id"`
						Originator string          `json:"originator"`
						Source     json.RawMessage `json:"source"`
						Role       string          `json:"role"`
						Content    json.RawMessage `json:"content"`
					} `json:"payload"`
				}
				if json.Unmarshal(raw, &o) != nil {
					return
				}
				if o.Type == "session_meta" {
					if isSub, isNonInt := parseCodexSessionMetaLine(raw); isSub || isNonInt {
						skipSession = true
						return
					}
					if o.Payload.Cwd != "" {
						cwd = o.Payload.Cwd
					}
					if o.Payload.SessionID != "" {
						sid = o.Payload.SessionID
					}
					return
				}
				if o.Type != "response_item" || o.Payload.Role != "user" {
					return
				}
				txt := ""
				var s string
				if json.Unmarshal(o.Payload.Content, &s) == nil {
					txt = s
				} else {
					var parts []struct {
						Type string `json:"type"`
						Text string `json:"text"`
					}
					if json.Unmarshal(o.Payload.Content, &parts) == nil {
						var sb strings.Builder
						for _, p := range parts {
							if p.Type == "input_text" || p.Type == "text" {
								sb.WriteString(p.Text)
								sb.WriteByte('\n')
							}
						}
						txt = sb.String()
					}
				}
				if clean := cleanEvalUserText(txt); clean != "" {
					turns = append(turns, clean)
				}
			})
			if skipSession || len(turns) == 0 || cwd == "" {
				continue
			}
			take := min(len(turns), min(12, limit-n))
			out = append(out, transcriptEvalSession{tool: "codex", sessionID: sid, cwd: cwd, turns: turns[:take]})
			n += take
		}
	}
	addAgy := func(limit int) {
		n := 0
		cwdFallback, _ := os.Getwd()
		for _, path := range agyFiles {
			if n >= limit {
				break
			}
			var turns []string
			sid := filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(path))))
			readLines(path, func(raw []byte) {
				var o struct {
					Source  string `json:"source"`
					Type    string `json:"type"`
					Content string `json:"content"`
				}
				if json.Unmarshal(raw, &o) != nil {
					return
				}
				if o.Type == "USER_INPUT" && o.Source == "USER_EXPLICIT" {
					if clean := cleanEvalUserText(o.Content); clean != "" {
						turns = append(turns, clean)
					}
				}
			})
			if len(turns) == 0 {
				continue
			}
			take := min(len(turns), min(12, limit-n))
			out = append(out, transcriptEvalSession{tool: "antigravity", sessionID: sid, cwd: cwdFallback, turns: turns[:take]})
			n += take
		}
	}
	if len(claudeFiles) > 0 {
		addClaude(quota)
	}
	if len(codexFiles) > 0 {
		addCodex(quota)
	}
	if len(agyFiles) > 0 {
		addAgy(quota)
	}
	return out
}

func evalLatencySummary(ds []time.Duration) (p50, p95 time.Duration) {
	if len(ds) == 0 {
		return 0, 0
	}
	cp := append([]time.Duration(nil), ds...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	p50 = cp[len(cp)/2]
	idx95 := (len(cp) * 95) / 100
	if idx95 >= len(cp) {
		idx95 = len(cp) - 1
	}
	return p50.Round(time.Millisecond), cp[idx95].Round(time.Millisecond)
}

func runTranscriptEval(c *Client, st *State, evalSpaces []*Space, maxTurns int, minScore float64, verbose bool) {
	sessions := loadLocalTranscriptSessions(maxTurns)
	if len(sessions) == 0 {
		fatal(fmt.Errorf("no local Claude/Codex/Antigravity transcripts found"))
	}
	totalTurns := 0
	byTool := map[string]int{}
	for _, s := range sessions {
		totalTurns += len(s.turns)
		byTool[s.tool] += len(s.turns)
	}

	var projSpaces []*Space
	var targets []evalRecallTarget
	for _, sp := range evalSpaces {
		solo := sp.Kind == kindCollab && !sp.has("app") && !sp.has("project") && (sp.has("decision") || sp.has("learning"))
		memOnly := sp.Kind == kindCollab && !solo && sp.coll(dsMemories) != ""
		if !memOnly {
			projSpaces = append(projSpaces, sp)
		}
		targets = append(targets, evalRecallTarget{sp: sp, soloVault: solo, memoriesOnly: memOnly})
	}
	var derived pureengine.DerivedState
	projStart := time.Now()
	if len(projSpaces) > 0 {
		d, _, err := ProjectSpaces(c, st, ProjectOptions{Spaces: projSpaces, ReadOnly: true})
		if err != nil {
			fatal(err)
		}
		derived = d
	}
	recallIdx := make(map[string]*pureengine.RecallCorpusIndex, len(targets))
	for _, tgt := range targets {
		if !tgt.memoriesOnly {
			recallIdx[tgt.sp.Id] = pureengine.BuildRecallCorpusIndex(tgt.sp.Id, &derived, isPortableDecision, isPortableLearning)
		}
	}

	type armStats struct {
		fired, chars int
		latencies    []time.Duration
		kinds        map[string]int
	}
	leg := armStats{kinds: map[string]int{}}
	cur := armStats{kinds: map[string]int{}}
	type diffSample struct {
		tool, repo, prompt, legSummary, curSummary string
	}
	var diffs []diffSample

	classifyLegacyHit := func(sp *Space, h SearchHit) string {
		switch {
		case sp.coll(dsMemories) != "" && h.Dataset == sp.coll(dsMemories):
			return "memory"
		case sp.coll(dsConfig) != "" && h.Dataset == sp.coll(dsConfig):
			return "config"
		case sp.coll(dsFeedback) != "" && h.Dataset == sp.coll(dsFeedback):
			return "feedback"
		default:
			return "doc/other"
		}
	}

	for _, s := range sessions {
		scope := resolveScope(s.cwd)
		cwdDisplay := filepath.Base(s.cwd)
		legSeen := map[string]bool{}
		curSeen := map[string]bool{}
		for _, prompt := range s.turns {
			// --- 0.5.2 legacy arm ---
			t0 := time.Now()
			type lhit struct {
				sp *Space
				h  SearchHit
			}
			var lPicked []lhit
			if len(prompt) >= 20 && len(strings.Fields(prompt)) >= 4 && !strings.HasPrefix(prompt, "/") && !strings.HasPrefix(prompt, "!") {
				for _, sp := range evalSpaces {
					res, err := c.Search(sp.Id, prompt, 8)
					if err != nil {
						continue
					}
					floor, ok := ragFloor(res)
					if !ok {
						continue
					}
					if minScore >= 0 {
						floor = minScore
					}
					for _, h := range recallPick(c, sp, scope, res.Hits, floor, legSeen, 3) {
						lPicked = append(lPicked, lhit{sp, h})
					}
				}
				sort.SliceStable(lPicked, func(i, j int) bool { return lPicked[i].h.Score > lPicked[j].h.Score })
				kept, ex := lPicked[:0], 0
				for _, p := range lPicked {
					if p.h.Dataset == "editor_blocks" {
						if ex == 1 {
							continue
						}
						ex++
					}
					kept = append(kept, p)
				}
				if len(kept) > 3 {
					kept = kept[:3]
				}
				lPicked = kept
			}
			leg.latencies = append(leg.latencies, time.Since(t0))
			legSummary := "silent"
			if len(lPicked) > 0 {
				leg.fired++
				var labels []string
				for _, p := range lPicked {
					legSeen[p.h.Dataset+"/"+p.h.RecordId] = true
					k := classifyLegacyHit(p.sp, p.h)
					leg.kinds[k]++
					leg.chars += len(trunc(p.h.Data, 500))
					labels = append(labels, k+":"+trunc(p.h.RecordId, 32))
				}
				legSummary = strings.Join(labels, ", ")
			}

			// --- new recall arm ---
			t1 := time.Now()
			res := runHookRecall(c, prompt, cwdDisplay, scope, targets, minScore, &derived, recallIdx, curSeen)
			cur.latencies = append(cur.latencies, time.Since(t1))
			curSummary := "silent"
			if len(res.chosen)+len(res.titles) > 0 {
				cur.fired++
				var labels []string
				for _, d := range res.chosen {
					if d.shown.Kind != "" {
						d.remember(curSeen, nil, prompt)
						cur.kinds[d.shown.Kind]++
						labels = append(labels, d.shown.Kind+":"+trunc(d.h.ObjectId, 16))
					} else {
						curSeen[d.h.Dataset+"/"+d.h.RecordId] = true
						cur.kinds["memory"]++
						labels = append(labels, "memory:"+trunc(d.h.RecordId, 32))
					}
					cur.chars += len(d.text)
				}
				if len(res.titles) > 0 {
					cur.kinds["related_title"] += len(res.titles)
					labels = append(labels, fmt.Sprintf("+%d titles", len(res.titles)))
				}
				for _, d := range res.titles {
					d.remember(curSeen, nil, prompt)
				}
				curSummary = strings.Join(labels, ", ")
			}
			if legSummary != curSummary {
				diffs = append(diffs, diffSample{tool: s.tool, repo: cwdDisplay, prompt: trunc(oneLine(prompt), 80), legSummary: legSummary, curSummary: curSummary})
			}
		}
	}

	l50, l95 := evalLatencySummary(leg.latencies)
	c50, c95 := evalLatencySummary(cur.latencies)
	fmt.Printf("Read-only real-transcript eval (0 writes; projected %d space(s) in %s)\n", len(projSpaces), time.Since(projStart).Round(time.Millisecond))
	fmt.Printf("Spaces: %d  Sessions: %d  Turns: %d (claude=%d, codex=%d, antigravity=%d)\n\n",
		len(evalSpaces), len(sessions), totalTurns, byTool["claude"], byTool["codex"], byTool["antigravity"])
	fmt.Printf("%-14s %14s %12s %14s  %s\n", "Arm", "Fired", "Chars (avg)", "Latency p50/p95", "Hit kinds")
	fmt.Printf("%-14s %6d/%-4d %2.0f%% %6d (%3.0f) %6s / %-6s  %v\n",
		"0.5.2 legacy", leg.fired, totalTurns, pct(leg.fired, totalTurns), leg.chars, float64(leg.chars)/float64(max(leg.fired, 1)), l50, l95, leg.kinds)
	fmt.Printf("%-14s %6d/%-4d %2.0f%% %6d (%3.0f) %6s / %-6s  %v\n",
		"new recall", cur.fired, totalTurns, pct(cur.fired, totalTurns), cur.chars, float64(cur.chars)/float64(max(cur.fired, 1)), c50, c95, cur.kinds)
	limit := 10
	if verbose {
		limit = len(diffs)
	}
	if len(diffs) > 0 {
		fmt.Printf("\nSample differences (%d shown of %d):\n", min(limit, len(diffs)), len(diffs))
		for i := 0; i < len(diffs) && i < limit; i++ {
			df := diffs[i]
			fmt.Printf("  [%s/%s] %q\n    0.5.2: %s\n    new:   %s\n", df.tool, df.repo, df.prompt, df.legSummary, df.curSummary)
		}
	}
}
