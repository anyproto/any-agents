package main

import "testing"

// Strict Phase 1A / SA5 gate: ONLY mode=="hybrid" && scoreScale=="unit" && vectorStatus=="used"
// injects automatic prompt hits, at the 0.90 floor (or ANY_AGENTS_RAG_MIN).
func TestRagFloor(t *testing.T) {
	t.Setenv("ANY_AGENTS_RAG_MIN", "")
	for _, c := range []struct {
		name  string
		res   SearchResult
		floor float64
		ok    bool
	}{
		{"hybrid on unit scale with vector used", SearchResult{Mode: "hybrid", ScoreScale: "unit", VectorStatus: "used"}, 0.90, true},
		{"hybrid without vectorStatus used", SearchResult{Mode: "hybrid", ScoreScale: "unit", VectorStatus: "unavailable"}, 0, false},
		{"hybrid with raw sum (no unit scale)", SearchResult{Mode: "hybrid", VectorStatus: "used"}, 0, false},
		{"fell back to full text", SearchResult{Mode: "fts", VectorStatus: "disabled"}, 0, false},
		{"vector only", SearchResult{Mode: "vector", VectorStatus: "used"}, 0, false},
		{"no mode", SearchResult{}, 0, false},
	} {
		if floor, ok := ragFloor(&c.res); floor != c.floor || ok != c.ok {
			t.Errorf("%s: floor %v, ok %v; want %v, %v", c.name, floor, ok, c.floor, c.ok)
		}
	}

	// The override sets the floor on the strict hybrid+unit+used gate only.
	t.Setenv("ANY_AGENTS_RAG_MIN", "0.5")
	if floor, ok := ragFloor(&SearchResult{Mode: "hybrid", ScoreScale: "unit", VectorStatus: "used"}); floor != 0.5 || !ok {
		t.Errorf("override on strict gate: %v, %v", floor, ok)
	}
	if floor, ok := ragFloor(&SearchResult{Mode: "hybrid"}); floor != 0 || ok {
		t.Errorf("override without unit scale/vectorStatus: %v, %v", floor, ok)
	}
}
