package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/anyproto/any-agents/internal/pureengine"
)

func searchTestState(ids ...string) *State {
	st := &State{Identity: "me"}
	for _, id := range ids {
		sp := st.addSpace(id, id, kindCollab)
		sp.Usecases["collections"] = true
		for _, k := range []string{"decision", "learning", "doc", "session"} {
			sp.bundle(k).RootId = "coll-" + k
		}
		sp.bundle("decision").Props["status"] = "status"
	}
	return st
}

// The server deliberately ignores kind filters. Hits carry their kind in the
// fixture ID so metadata classification can be tested independently of rank.
func searchTestClient(t *testing.T, ids []string, filter string, fail func(space, mode string) bool) *Client {
	t.Helper()
	return searchTestReplies(t, filter, func(space, mode string) *SearchResult {
		if fail != nil && fail(space, mode) {
			return nil
		}
		res := SearchResult{Mode: mode, VectorStatus: "skipped"}
		if mode == searchModeVector {
			res.VectorStatus = "used"
		}
		for _, id := range ids {
			res.Hits = append(res.Hits, SearchHit{ObjectId: id, Dataset: "editor_blocks", Score: .8, Data: "unverified index text"})
		}
		return &res
	})
}

func searchTestReplies(t *testing.T, filter string, reply func(space, mode string) *SearchResult) *Client {
	t.Helper()
	return newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/v1/local/"):
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error":{"code":"local.disabled"}}`)
		case strings.HasSuffix(r.URL.Path, "/search"):
			var q struct {
				Mode   string
				Filter json.RawMessage
			}
			if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
				t.Error(err)
				return
			}
			if !strings.Contains(string(q.Filter), "bin") || (filter != "" && !strings.Contains(string(q.Filter), "coll-"+filter)) {
				t.Errorf("unexpected collection filter for %s in %s", filter, q.Filter)
			}
			space := strings.Split(r.URL.Path, "/")[3]
			res := reply(space, q.Mode)
			if res == nil {
				http.Error(w, "unavailable", http.StatusServiceUnavailable)
				return
			}
			json.NewEncoder(w).Encode(res)
		case strings.Contains(r.URL.Path, "/objects/"):
			_, id, _ := strings.Cut(r.URL.Path, "/objects/")
			if id == "missing" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			kind, _, _ := strings.Cut(id, "-")
			row := map[string]any{
				"id":            id,
				"any":           map[string]any{"name": id, "collections": []string{"coll-" + kind}},
				"coll-decision": map[string]any{"status": []string{"accepted"}},
			}
			json.NewEncoder(w).Encode(map[string]any{"record": row})
		default:
			t.Errorf("unexpected request %s", r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func TestConnectSearchUnknownApplicability(t *testing.T) {
	for _, kind := range []string{"decision", "learning", ""} {
		t.Run("kind="+kind, func(t *testing.T) {
			c := searchTestClient(t, []string{"decision-1", "learning-1"}, kind, nil)
			args := SearchArgs{Query: "indentation inside quotes"}
			want := 2
			if kind != "" {
				args.Kinds, want = []string{kind}, 1
			}
			out, err := ConnectSearch(c, searchTestState("sp"), nil, args)
			if err != nil || len(out.Hits) != want || !strings.Contains(out.Text, "Verification unavailable") || strings.Contains(out.Text, "No matches") {
				t.Fatalf("disabled local projection lost manual matches: %+v, %v", out, err)
			}
			for _, h := range out.Hits {
				if h.Applicability != "unknown" || h.Snippet != "" || h.Ref != "sp/"+h.Kind+"-1" || (kind != "" && h.Kind != kind) {
					t.Errorf("unverified result %+v", h)
				}
				if h.Kind == "decision" && h.StoredStatus != "accepted" {
					t.Errorf("missing stored status: %+v", h)
				}
			}
		})
	}
}

func TestConnectSearchFiltersBeforeMetadataLimit(t *testing.T) {
	var ids []string
	for i := range 10 {
		ids = append(ids, fmt.Sprintf("doc-%d", i))
	}
	c := searchTestClient(t, append(ids, "session-11"), "session", nil)
	out, err := ConnectSearch(c, searchTestState("sp"), nil, SearchArgs{Query: "sidebar", Kinds: []string{"session"}, Limit: 5})
	if err != nil || len(out.Hits) != 1 || out.Hits[0].Ref != "sp/session-11" || len(out.Warnings) != 0 {
		t.Fatalf("session at rank 11 missing after unrelated documents: %+v, %v", out, err)
	}
}

func TestConnectSearchPartialResults(t *testing.T) {
	for _, tc := range []struct {
		name, failedSpace, failedLeg, mode string
		wantHits                           int
		wantWarning                        string
	}{
		{"vector only", "", "fts", "vector", 2, `Full-text search unavailable in "a", "b".`},
		{"full text only", "", "vector", "fts", 2, `Vector search unavailable in "a", "b".`},
		{"one space degraded", "b", "fts", "mixed", 2, `Full-text search unavailable in "b".`},
		{"one space unavailable", "a", "", "mixed", 1, `Vector search unavailable in "a". Full-text search unavailable in "a".`},
		{"both legs unavailable", "", "", "unavailable", 0, `Vector search unavailable in "a", "b". Full-text search unavailable in "a", "b".`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := searchTestClient(t, []string{"session-1"}, "session", func(space, mode string) bool {
				return (tc.failedSpace == "" || tc.failedSpace == space) && (tc.failedLeg == "" || tc.failedLeg == mode)
			})
			out, err := ConnectSearch(c, searchTestState("a", "b"), nil, SearchArgs{Query: "sidebar", Kinds: []string{"session"}})
			if err != nil || out.Mode != tc.mode || len(out.Hits) != tc.wantHits || len(out.Warnings) != 1 || strings.Contains(out.Text, "No matches") {
				t.Fatalf("partial results misreported: %+v, %v", out, err)
			}
			if out.Warnings[0] != "Search incomplete. "+tc.wantWarning || !strings.Contains(out.Text, out.Warnings[0]) {
				t.Fatalf("wrong failure reported: %s", out.Text)
			}
		})
	}
}

// A null hits field leaves a skipped vector response ambiguous.
func TestConnectSearchSkippedVector(t *testing.T) {
	st := searchTestState("a", "b", "c", "d", "hidden")
	st.Spaces["a"].Name = "Agents"
	st.Spaces["b"].Name = "Team Agents"
	st.Spaces["c"].Name = "Working"
	st.Spaces["d"].Name = "Offline"
	c := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		var q struct{ Mode string }
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			return
		}
		space := strings.Split(r.URL.Path, "/")[3]
		if space == "hidden" {
			t.Error("queried unreadable space")
		}
		res := SearchResult{Mode: q.Mode, VectorStatus: "skipped"}
		if q.Mode == searchModeVector {
			switch space {
			case "c":
				res.VectorStatus = "used"
			case "d":
				http.Error(w, "private error body", http.StatusServiceUnavailable)
				return
			}
		}
		json.NewEncoder(w).Encode(res)
	})
	if err := saveConnectConfig(&ConnectConfig{SeatSpaces: []string{"a", "b", "c", "d"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ space, mode, status, warning string }{
		{"", "mixed", "mixed", `Search incomplete. Vector search skipped in "Agents", "Team Agents". Vector search unavailable in "Offline".`},
		{"a", "fts", "skipped", `Search incomplete. Vector search skipped in "Agents".`},
		{"c", "hybrid", "used", ""},
		{"d", "fts", "unavailable", `Search incomplete. Vector search unavailable in "Offline".`},
	} {
		out, err := ConnectSearch(c, st, nil, SearchArgs{Query: "sidebar", Kinds: []string{"session"}, Space: tc.space})
		if err != nil || out.Mode != tc.mode || out.VectorStatus != tc.status {
			t.Errorf("space %q: %+v, %v", tc.space, out, err)
			continue
		}
		if strings.Join(out.Warnings, "\n") != tc.warning || !strings.Contains(out.Text, tc.warning) || strings.Contains(out.Text, "No matches.") != (tc.warning == "") {
			t.Errorf("space %q: wrong empty result %s", tc.space, out.Text)
		}
	}
}

func TestConnectSearchFilteredCoverage(t *testing.T) {
	vector := &SearchResult{Mode: "vector", VectorStatus: "skipped", Hits: []SearchHit{}}
	fts := &SearchResult{Mode: "fts", VectorStatus: "skipped", Hits: []SearchHit{}}
	hit := &SearchResult{Mode: "fts", VectorStatus: "skipped", Hits: []SearchHit{{ObjectId: "session-1", Score: .7}}}
	for _, tc := range []struct {
		name        string
		vector, fts *SearchResult
		warning     string
	}{
		{"empty filter", vector, fts, ""},
		{"failed fts", vector, nil, `Vector search skipped in "Empty". Full-text search unavailable in "Empty".`},
		{"fts hit", vector, hit, `Vector search skipped in "Empty".`},
		{"disabled", &SearchResult{Mode: "vector", VectorStatus: "disabled", Hits: []SearchHit{}}, fts, `Vector search disabled in "Empty".`},
		{"truncated fts", vector, &SearchResult{Mode: "fts", VectorStatus: "skipped", Hits: []SearchHit{}, Truncated: true}, `Vector search skipped in "Empty". Filtered results truncated in "Empty".`},
		{"truncated vector", &SearchResult{Mode: "vector", VectorStatus: "used", Hits: []SearchHit{}, Truncated: true}, fts, `Filtered results truncated in "Empty".`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := searchTestState("a", "b")
			st.Spaces["a"].Name = "Empty"
			var calls atomic.Int32
			c := searchTestReplies(t, "session", func(space, mode string) *SearchResult {
				calls.Add(1)
				if space == "b" {
					if mode == searchModeVector {
						return &SearchResult{Mode: "vector", VectorStatus: "used", Hits: []SearchHit{}}
					}
					return fts
				}
				if mode == searchModeVector {
					return tc.vector
				}
				return tc.fts
			})
			out, err := ConnectSearch(c, st, nil, SearchArgs{Query: "sidebar", Kinds: []string{"session"}})
			if err != nil || calls.Load() != 4 {
				t.Fatalf("got %d requests, %v", calls.Load(), err)
			}
			if tc.warning == "" {
				if len(out.Warnings) != 0 || !slices.Equal(out.EmptyFilterSpaces, []string{"a"}) ||
					out.Mode != "mixed" || out.VectorStatus != "mixed" || !strings.Contains(out.Text, "No matches.") ||
					!strings.Contains(out.Text, `Vector search skipped in "Empty" because no objects matched the filter.`) {
					t.Fatalf("empty space misreported: %+v", out)
				}
				return
			}
			if len(out.EmptyFilterSpaces) != 0 || strings.Join(out.Warnings, "\n") != "Search incomplete. "+tc.warning || strings.Contains(out.Text, "No matches.") {
				t.Fatalf("partial coverage misreported: %+v", out)
			}
			if tc.fts == hit && (len(out.Hits) != 1 || out.Hits[0].Ref != "a/session-1") {
				t.Fatalf("lost surviving full-text result: %+v", out)
			}
		})
	}
}

func TestProjectedSearchObjectsRespectSpaceAndKind(t *testing.T) {
	ref := pureengine.ObjectRef{SpaceID: "a", ObjectID: "1"}
	d := pureengine.DerivedState{Learnings: map[pureengine.ObjectRef]pureengine.LearningView{ref: {}}}
	if !hasProjectedSearchObjects(&d, "a", nil) || !hasProjectedSearchObjects(&d, "a", map[string]bool{"learning": true}) ||
		hasProjectedSearchObjects(&d, "b", nil) || hasProjectedSearchObjects(&d, "a", map[string]bool{"decision": true}) {
		t.Error("projected evidence did not match the requested filter")
	}
}

func TestConnectSearchDistinguishesUnavailableAndEmpty(t *testing.T) {
	for _, missing := range []bool{false, true} {
		var ids []string
		if missing {
			ids = []string{"missing"}
		}
		c := searchTestClient(t, ids, "session", nil)
		out, err := ConnectSearch(c, searchTestState("sp"), nil, SearchArgs{Query: "sidebar", Kinds: []string{"session"}})
		if err != nil || len(out.Hits) != 0 || strings.Contains(out.Text, "No matches.") == missing || strings.Contains(out.Text, "metadata") != missing {
			t.Fatalf("missing=%t: %+v, %v", missing, out, err)
		}
	}
}

func TestConnectSearchTiedScores(t *testing.T) {
	// FTS-only replies retain the supplied scores and hit order until final ranking.
	c := searchTestClient(t, []string{"session-z", "session-a"}, "session", func(_, mode string) bool {
		return mode == searchModeVector
	})
	st := searchTestState("a", "z")
	st.Spaces["z"].Name = "0" // Traverse z before a.
	out, err := ConnectSearch(c, st, nil, SearchArgs{Query: "sidebar", Kinds: []string{"session"}, Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	var refs []string
	for _, h := range out.Hits {
		refs = append(refs, h.Ref)
	}
	if !slices.Equal(refs, []string{"a/session-a", "a/session-z", "z/session-a"}) {
		t.Fatalf("unstable order on tied scores: %v", refs)
	}
}

func TestProjectedSearchHitUsesRevisionText(t *testing.T) {
	dec := pureengine.VersionRef{SpaceID: "sp", ObjectID: "dec", Version: "v1"}
	lrn := pureengine.VersionRef{SpaceID: "sp", ObjectID: "lrn", Version: "v2"}
	d := pureengine.DerivedState{
		Decisions: map[pureengine.ObjectRef]pureengine.DecisionView{dec.ObjectRef(): {Ref: dec, Applicability: pureengine.ApplicabilityCurrent, Body: "Only on staging."}},
		Learnings: map[pureengine.ObjectRef]pureengine.LearningView{lrn.ObjectRef(): {Ref: lrn, Applicability: pureengine.ApplicabilityCurrent, Summary: "Only on staging."}},
	}
	for _, ref := range []pureengine.VersionRef{dec, lrn} {
		hit, version, ok := projectedSearchHit(&d, ref.ObjectRef(), "staging")
		if !ok || hit.Ref != ref.String() || version != ref.Version || hit.Snippet != "Only on staging." {
			t.Fatalf("unexpected projected snippet: %+v (%q, %t)", hit, version, ok)
		}
	}
	d.Decisions[dec.ObjectRef()] = pureengine.DecisionView{Ref: lrn, Body: "Wrong object."}
	d.Learnings[lrn.ObjectRef()] = pureengine.LearningView{Ref: lrn, AccessDenied: true, Body: "Restricted."}
	for _, ref := range []pureengine.VersionRef{dec, lrn} {
		if hit, _, ok := projectedSearchHit(&d, ref.ObjectRef(), "staging"); ok || hit.Snippet != "" {
			t.Fatalf("unavailable projection returned a passage: %+v", hit)
		}
	}
}
