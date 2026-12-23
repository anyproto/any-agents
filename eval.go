package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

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
	verbose := fs.Bool("v", false, "print every query, not just misses")
	_ = fs.Parse(args)
	b, err := os.ReadFile(*golden)
	if err != nil {
		fatal(err)
	}
	var entries []goldenEntry
	if err := json.Unmarshal(b, &entries); err != nil {
		fatal(err)
	}
	c := NewClient()
	st := mustSetup(c)
	evalSpaces, err := resolveEvalSpaces(st, *spaceFlagVal, *allSpaces)
	if err != nil {
		fatal(err)
	}
	if len(evalSpaces) == 0 {
		fatal(fmt.Errorf("no ready spaces selected for eval"))
	}
	cwd, _ := os.Getwd()
	scope := resolveScope(cwd)

	var derived pureengine.DerivedState
	if !*legacy {
		projStart := time.Now()
		d, _, perr := ProjectSpaces(c, st, ProjectOptions{Spaces: evalSpaces})
		if perr != nil {
			fatal(perr)
		}
		derived = d
		fmt.Printf("projected %d space(s) in %s\n", len(evalSpaces), time.Since(projStart).Round(time.Millisecond))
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
		for _, sp := range evalSpaces {
			limit := 10
			if !*legacy {
				limit = 20
			}
			res, err := c.Search(sp.Id, e.Query, limit)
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
				var picked []SearchHit
				if *legacy {
					picked = recallPick(c, sp, scope, res.Hits, floor, nil, 3)
				} else {
					picked = recallPickVerified(c, sp, scope, "", res.Hits, floor, nil, 3, &derived)
				}
				for _, h := range picked {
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
