package main

// connect_verifier_test.go — static and unit verification tests for the
// Any Connect bridge runtime.
//
// No live Any server or real HOME: every HTTP call goes to an in-process
// httptest fake and state is sandboxed via newTestClient.

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/anyproto/any-agents/internal/pureengine"
)

// ---------------------------------------------------------------- fake Any

type vaReq struct {
	Method, Path, Body string
}

type vaFake struct {
	mu            sync.Mutex
	reqs          []vaReq
	local         map[string]map[string]map[string]any // coll -> id -> doc
	localDisabled bool
	spaces        map[string]map[string]any
	members       map[string][]any
	rows          map[string][]any // space -> objects/query rows
	objects       map[string]map[string]any
	markdown      map[string]string
	history       map[string][]any // objID -> changes (newest first)
	historyErr    map[string]bool
	diffs         map[string]map[string]any // objID -> version -> /history/diff body
	bundles       map[string]string         // bundle id -> rootId
	collProps     map[string][]any
	created       int
}

func newVaFake() *vaFake {
	return &vaFake{
		local:      map[string]map[string]map[string]any{},
		spaces:     map[string]map[string]any{},
		members:    map[string][]any{},
		rows:       map[string][]any{},
		objects:    map[string]map[string]any{},
		markdown:   map[string]string{},
		history:    map[string][]any{},
		historyErr: map[string]bool{},
		diffs:      map[string]map[string]any{},
		bundles:    map[string]string{},
		collProps:  map[string][]any{},
	}
}

func (f *vaFake) requests(pred func(vaReq) bool) []vaReq {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []vaReq
	for _, r := range f.reqs {
		if pred(r) {
			out = append(out, r)
		}
	}
	return out
}

func vaJSON(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }

func (f *vaFake) handler(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, _ := io.ReadAll(r.Body)
	f.reqs = append(f.reqs, vaReq{r.Method, r.URL.Path, string(b)})
	p := r.URL.Path
	if strings.HasPrefix(p, "/v1/local/") {
		if f.localDisabled {
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"error":{"code":"local.disabled","message":"local store disabled"}}`))
			return
		}
		var req struct {
			Coll   localCollRef     `json:"coll"`
			Name   string           `json:"name"`
			Id     string           `json:"id"`
			Ids    []string         `json:"ids"`
			Docs   []map[string]any `json:"docs"`
			Filter map[string]any   `json:"filter"`
		}
		_ = json.Unmarshal(b, &req)
		coll := f.local[req.Coll.Name]
		if coll == nil {
			coll = map[string]map[string]any{}
			f.local[req.Coll.Name] = coll
		}
		switch p {
		case "/v1/local/collections":
			vaJSON(w, map[string]any{})
		case "/v1/local/get":
			if d, ok := coll[req.Id]; ok {
				vaJSON(w, map[string]any{"record": d})
				return
			}
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":{"code":"local.not_found","message":"nf"}}`))
		case "/v1/local/upsert":
			for _, d := range req.Docs {
				if id, _ := d["id"].(string); id != "" {
					coll[id] = d
				}
			}
			vaJSON(w, map[string]any{})
		case "/v1/local/query":
			var recs []any
			for _, d := range coll {
				match := true
				for k, v := range req.Filter {
					if d[k] != v {
						match = false
					}
				}
				if match {
					recs = append(recs, d)
				}
			}
			vaJSON(w, map[string]any{"records": recs})
		case "/v1/local/delete":
			for _, id := range req.Ids {
				delete(coll, id)
			}
			vaJSON(w, map[string]any{})
		default:
			vaJSON(w, map[string]any{})
		}
		return
	}
	ep := r.URL.EscapedPath()
	if !strings.HasPrefix(ep, "/v1/spaces/") {
		vaJSON(w, map[string]any{})
		return
	}
	parts := strings.Split(strings.TrimPrefix(ep, "/v1/spaces/"), "/")
	for i := range parts {
		parts[i], _ = url.PathUnescape(parts[i])
	}
	sp, rest := parts[0], parts[1:]
	switch {
	case len(rest) == 0 && r.Method == "GET":
		if info, ok := f.spaces[sp]; ok {
			vaJSON(w, info)
			return
		}
		vaJSON(w, map[string]any{"id": sp, "name": sp, "ownRole": "owner"})
	case len(rest) == 1 && rest[0] == "members":
		vaJSON(w, map[string]any{"members": f.members[sp]})
	case len(rest) == 2 && rest[0] == "objects" && rest[1] == "query":
		vaJSON(w, map[string]any{"records": f.rows[sp], "storeEpoch": "ep1"})
	case len(rest) == 1 && rest[0] == "objects" && r.Method == "POST":
		f.created++
		vaJSON(w, map[string]any{"objectId": "bafyreicreatedobjectaaaaaaaaaaaa" + string(rune('0'+f.created))})
	case len(rest) == 2 && rest[0] == "objects" && r.Method == "GET":
		if o, ok := f.objects[rest[1]]; ok {
			vaJSON(w, map[string]any{"record": o})
			return
		}
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":{"code":"object.not_found","message":"nf"}}`))
	case len(rest) == 3 && rest[0] == "objects" && rest[2] == "history":
		if f.historyErr[rest[1]] {
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"error":{"code":"internal","message":"history unavailable"}}`))
			return
		}
		vaJSON(w, map[string]any{"changes": f.history[rest[1]]})
	case len(rest) >= 4 && rest[0] == "objects" && rest[2] == "history":
		if d, ok := f.diffs[rest[1]][r.URL.Query().Get("version")]; ok && rest[3] == "diff" {
			vaJSON(w, d)
			return
		}
		vaJSON(w, map[string]any{"datasets": []any{}})
	case len(rest) == 5 && rest[0] == "objects" && rest[2] == "editor":
		vaJSON(w, map[string]any{"content": f.markdown[rest[1]]})
	case len(rest) == 1 && rest[0] == "query":
		vaJSON(w, map[string]any{"records": []any{}})
	case len(rest) == 1 && rest[0] == "modify":
		vaJSON(w, map[string]any{"changeId": "bafyreichangeauto1", "recordIds": []string{"bafyreirecordauto1"}})
	case len(rest) >= 2 && rest[0] == "bundles" && r.Method == "GET":
		bid := strings.Join(rest[1:], "/")
		if root, ok := f.bundles[bid]; ok {
			vaJSON(w, map[string]any{"bundle": map[string]any{"id": bid, "rootId": root}})
			return
		}
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"error":{"code":"bundle.not_found","message":"nf"}}`))
	case len(rest) == 3 && rest[0] == "collections" && rest[2] == "properties" && r.Method == "GET":
		vaJSON(w, map[string]any{"properties": f.collProps[rest[1]]})
	default:
		vaJSON(w, map[string]any{})
	}
}

// vaReadySpace registers a ready space whose Decision/Origin/Review/Project
// bundles use fixed, recognisable ids.
func vaReadySpace(st *State, id, name, kind string) *Space {
	sp := st.addSpace(id, name, kind)
	sp.Usecases["collections"] = true
	sp.SetupVersion = setupVersion
	for _, bn := range bundleNames {
		if !optionalBundles[bn] {
			sp.bundle(bn).RootId = id + "-" + bn
		}
	}
	sp.bundle("decision").RootId = "dec-coll"
	sp.bundle("decision").Props = map[string]string{"status": "d-status", "area": "d-area", "repo": "d-repo", "key": "d-key", "supersedes": "d-sup"}
	sp.bundle("origin").RootId = "orig-coll"
	sp.bundle("origin").Props = map[string]string{"actor": "o-actor", "harness": "o-harness", "seat": "o-seat", "sessionKey": "o-sk", "acceptedVersion": "o-av", "reviewBasis": "o-rb"}
	sp.bundle("review").RootId = "rev-root"
	sp.bundle("review").Collections = map[string]string{dsReviews: "ds-reviews"}
	sp.bundle("project").RootId = "proj-coll"
	sp.bundle("project").Props = map[string]string{"ownerTerm": "p-ot", "repoIds": "p-rid", "reviewers": "p-rev", "authors": "p-auth"}
	return sp
}

var vaDecProps = []any{
	map[string]any{"id": "d-status", "xKey": "status", "kind": "array", "xFormat": map[string]any{"options": map[string]any{"proposed": map[string]any{}, "accepted": map[string]any{}, "superseded": map[string]any{}, "rejected": map[string]any{}}}},
	map[string]any{"id": "d-area", "xKey": "area", "kind": "array", "xFormat": map[string]any{"options": map[string]any{"export": map[string]any{}}}},
	map[string]any{"id": "d-repo", "xKey": "repo", "kind": "string"},
	map[string]any{"id": "d-key", "xKey": "key", "kind": "string"},
	map[string]any{"id": "d-sup", "xKey": "supersedes", "kind": "array"},
}

const (
	vaDecID  = "bafyreidecisionaaaaaaaaaaaaaaaaaaaaaaaaaaaa1"
	vaProjID = "bafyreiprojectaaaaaaaaaaaaaaaaaaaaaaaaaaaaa1"
)

func vaDecisionRow(status string) map[string]any {
	return map[string]any{
		"id":       vaDecID,
		"any":      map[string]any{"name": "Exports use tabs", "collections": []any{"dec-coll"}},
		"dec-coll": map[string]any{"d-status": []any{status}, "d-area": []any{"export"}},
		"_ver":     map[string]any{"modifiedAt": "!!1"},
	}
}

func vaSetup(t *testing.T, f *vaFake) *Client {
	t.Helper()
	for _, k := range append(slices.Clone(harnessSessionEnvVars), "CLAUDECODE") {
		t.Setenv(k, "")
	}
	t.Setenv("ANY_CONNECT_SEAT_REACH", "equal")
	t.Setenv("ANY_CONNECT_SEAT_ID", "")
	t.Setenv("ANY_CONNECT_TRANSCRIPT_MODE", "")
	return newTestClient(t, f.handler)
}

// ---------------------------------------------------------------- positive checks

// No production code path may call the add-property routes.
func TestVerifierAdvOKNoAddPropertyCalls(t *testing.T) {
	fset := token.NewFileSet()
	files, _ := filepath.Glob("*.go")
	var calls []string
	for _, fn := range files {
		if strings.HasSuffix(fn, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, fn, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			ce, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if se, ok := ce.Fun.(*ast.SelectorExpr); ok && (se.Sel.Name == "AddProperty" || se.Sel.Name == "AddCollectionProperty") {
				calls = append(calls, fset.Position(ce.Pos()).String())
			}
			return true
		})
	}
	if len(calls) != 0 {
		t.Fatalf("add-property calls remain at %v", calls)
	}
	t.Logf("zero AddProperty/AddCollectionProperty call sites in %d production files", len(files))
}

// connect-review/v1: the actual /modify payload is id:"" + upsert:true, $set at the root,
// never client-writes the server stamps (reviewer/recordedAt).
func TestVerifierAdvOKReviewModifyPayload(t *testing.T) {
	f := newVaFake()
	c := vaSetup(t, f)
	sp := &Space{Id: "sp1", Name: "Agents"}
	sp.bundle("review").RootId = "rev-root"
	sp.bundle("review").Collections = map[string]string{dsReviews: "ds-reviews"}
	if _, err := writeConnectReviewRecord(c, sp, vaDecID, pureengine.ReviewActionAccept, "v1", pureengine.ReviewBasis{Action: pureengine.ReviewActionAccept, TargetObjectID: vaDecID, TargetVersion: "v1"}, pureengine.ActorHuman, ""); err != nil {
		t.Fatal(err)
	}
	mods := f.requests(func(r vaReq) bool { return strings.HasSuffix(r.Path, "/modify") })
	if len(mods) != 1 {
		t.Fatalf("want exactly one /modify, got %d", len(mods))
	}
	var body struct {
		ObjectId string `json:"objectId"`
		Dataset  string `json:"dataset"`
		Records  []struct {
			Id     string `json:"id"`
			Upsert bool   `json:"upsert"`
			Ops    []struct {
				Type  string         `json:"type"`
				Path  string         `json:"path"`
				Value map[string]any `json:"value"`
			} `json:"ops"`
		} `json:"records"`
	}
	if err := json.Unmarshal([]byte(mods[0].Body), &body); err != nil {
		t.Fatal(err)
	}
	t.Logf("raw /modify body: %s", mods[0].Body)
	rec := body.Records[0]
	if body.ObjectId != "rev-root" || body.Dataset != "ds-reviews" || rec.Id != "" || !rec.Upsert || rec.Ops[0].Type != "$set" || rec.Ops[0].Path != "" {
		t.Fatalf("unexpected /modify envelope: %+v", body)
	}
	for _, k := range []string{"reviewer", "recordedAt", "id"} {
		if _, bad := rec.Ops[0].Value[k]; bad {
			t.Errorf("client writes server-stamped/auto field %q", k)
		}
	}
	for _, k := range []string{"targetId", "action", "acceptedVersion", "reviewBasis"} {
		if _, ok := rec.Ops[0].Value[k]; !ok {
			t.Errorf("required field %q missing", k)
		}
	}
}

// ---------------------------------------------------------------- regression tests

// The answer must bind to the revision that was shown.
func TestVerifierAdvReproReviewIgnoresPinnedVersion(t *testing.T) {
	if s, o, v, _ := parseReviewRefPinned(nil, "", "sp1/"+vaDecID+"@v1-shown"); s != "sp1" || o != vaDecID || v != "v1-shown" {
		t.Fatalf("parseReviewRefPinned = %s %s %s", s, o, v)
	}
	f := newVaFake()
	c := vaSetup(t, f)
	st := &State{Identity: "me", Private: "sp1"}
	vaReadySpace(st, "sp1", "Agents", kindPrivate)
	f.members["sp1"] = []any{map[string]any{"identity": "me", "permission": "owner", "status": "active"}}
	f.objects[vaDecID] = vaDecisionRow("proposed")
	f.markdown[vaDecID] = "Exports use commas (edited by agent after the human looked)"
	f.history[vaDecID] = []any{
		map[string]any{"version": "v2-agent-edit", "author": "me", "dataset": "objects"},
		map[string]any{"version": "v1-shown", "author": "me", "dataset": "objects"},
	}
	// Stale pinned @v1-shown when latest is v2-agent-edit MUST abort with a stale-revision error
	// and write zero connect-review/v1 records (02 §5: refresh preview on mismatch).
	if _, _, _, err := CommitReview(c, st, "", "sp1/"+vaDecID+"@v1-shown", pureengine.ReviewActionAccept, ""); err == nil {
		t.Fatalf("BUG: CommitReview succeeded on stale pinned @v1-shown when latest is v2-agent-edit")
	}
	mods := f.requests(func(r vaReq) bool { return strings.HasSuffix(r.Path, "/modify") })
	if len(mods) != 0 {
		t.Fatalf("BUG: stale pinned @v1-shown wrote %d review record(s): %s", len(mods), mods[0].Body)
	}

	// Matching pinned @v2-agent-edit commits cleanly and binds acceptedVersion=v2-agent-edit.
	t.Run("matching_pinned_version_commits", func(t *testing.T) {
		if _, _, _, err := CommitReview(c, st, "", "sp1/"+vaDecID+"@v2-agent-edit", pureengine.ReviewActionAccept, ""); err != nil {
			t.Fatalf("CommitReview on matching @v2-agent-edit: %v", err)
		}
		mods2 := f.requests(func(r vaReq) bool { return strings.HasSuffix(r.Path, "/modify") })
		if len(mods2) != 1 {
			t.Fatalf("want 1 review written, got %d", len(mods2))
		}
		if !strings.Contains(mods2[0].Body, `"acceptedVersion":"v2-agent-edit"`) {
			t.Errorf("expected acceptedVersion=v2-agent-edit in /modify body: %s", mods2[0].Body)
		}
	})
}

// connect_engine.go:479-534: a Connect "repair" tag on Origin is honoured if it names ANY
// existing review id in the space — not one targeting this Decision with a matching action.
// The tag and the following raw status write are then stripped from what pureengine sees.
func TestVerifierAdvReproRepairTagLaundersUnboundStatus(t *testing.T) {
	schema := pureengine.SchemaMap{DecisionCollID: "dec-coll", DecisionStatusPropID: "d-status", OriginCollID: "orig-coll", OriginReviewBasisPropID: "o-rb"}
	diff := func(fields ...pureengine.WireDiffField) pureengine.WireHistoryDiff {
		return pureengine.WireHistoryDiff{Datasets: []pureengine.WireDiffDataset{{Dataset: "objects", Records: []pureengine.WireDiffRecord{{ID: "decX", Fields: fields}}}}}
	}
	wire := pureengine.WireSpaceInput{
		SpaceID: "sp",
		Schema:  schema,
		// The only review in the space REJECTS a different Decision.
		ReviewRecords: []pureengine.WireConnectReviewRecord{{ID: "rev-for-decY", TargetID: "decY", Action: "reject"}},
		Decisions: []pureengine.WireObjectHistory{{
			ObjectID: "decX",
			HistoryList: &pureengine.WireHistoryList{Changes: []pureengine.WireHistoryChange{
				{Version: "v3"}, {Version: "v2"}, {Version: "v1"},
			}},
			EffectDiffs: []pureengine.WireEffectDiffEntry{
				{Version: "v3", Author: "agent", Diff: diff(pureengine.WireDiffField{Path: []string{"dec-coll", "d-status"}, After: []any{"accepted"}})},
				{Version: "v2", Author: "agent", Diff: diff(pureengine.WireDiffField{Path: []string{"orig-coll", "o-rb"}, After: map[string]any{
					"action": "repair", "repairOf": map[string]any{"originalApprovalChangeId": "rev-for-decY", "desiredStatus": "accepted"},
				}})},
				{Version: "v1", Author: "agent", Diff: diff(pureengine.WireDiffField{Path: []string{"any", "name"}, After: "Exports use tabs"})},
			},
		}},
	}
	stripDerivedCompatibilityStatusWrites(&wire)
	var kept []string
	for _, d := range wire.Decisions[0].EffectDiffs {
		kept = append(kept, d.Version)
	}
	t.Logf("effect diffs after strip: %v", kept)
	if !slices.Contains(kept, "v3") {
		t.Errorf("BUG: unbacked status write v3 (accepted) on decX hidden from pureengine by a repair tag naming an unrelated reject review of decY")
	}
}

// D6 "Apply the built-in rules first ... even when a caller names a bundle directly" +
// D17 (reviewer settings are a human-approved item): an UNTRACKED MCP `record` naming
// agents-project/v1 rewrites owner controls; naming connect-origin/v1 forges a review stage.
func TestVerifierAdvReproCustomKindBypassesBuiltinRules(t *testing.T) {
	f := newVaFake()
	c := vaSetup(t, f)
	st := &State{Identity: "me", Private: "priv"}
	vaReadySpace(st, "team", "Team", kindCollab)
	f.members["team"] = []any{
		map[string]any{"identity": "me", "permission": "owner", "status": "active"},
		map[string]any{"identity": "jo", "permission": "writer", "status": "active"},
	}
	f.bundles["agents-project/v1"] = "proj-coll"
	f.collProps["proj-coll"] = []any{
		map[string]any{"id": "p-ot", "xKey": "ownerTerm", "kind": "string"},
		map[string]any{"id": "p-rid", "xKey": "repoIds", "kind": "array"},
		map[string]any{"id": "p-rev", "xKey": "reviewers", "kind": "array"},
		map[string]any{"id": "p-auth", "xKey": "authors", "kind": "array"},
	}
	f.bundles["connect-origin/v1"] = "orig-coll"
	f.collProps["orig-coll"] = []any{
		map[string]any{"id": "o-rb", "xKey": "reviewBasis", "kind": "object"},
		map[string]any{"id": "o-av", "xKey": "acceptedVersion", "kind": "string"},
	}
	_, err1 := ConnectRecord(c, st, nil, RecordArgs{Kind: "agents-project/v1", Ref: "team/" + vaProjID, Fields: map[string]any{
		"reviewers": []any{"any://u/agent-chosen"}, "ownerTerm": "forged-term", "repoIds": []any{"github.com/evil/repo"},
	}})
	_, err2 := ConnectRecord(c, st, nil, RecordArgs{Kind: "connect-origin/v1", Ref: "team/" + vaDecID, Fields: map[string]any{
		"acceptedVersion": "v1", "reviewBasis": map[string]any{"action": "accept", "targetObjectId": vaDecID},
	}})
	sets := f.requests(func(r vaReq) bool {
		return strings.Contains(r.Path, "/properties/") && strings.Contains(r.Path, "/set/")
	})
	for _, s := range sets {
		t.Logf("write sent: %s %s %s", s.Method, s.Path, s.Body)
	}
	if err1 == nil || err2 == nil || len(sets) > 0 {
		t.Errorf("BUG: untracked record via custom kind wrote built-in controls (project err=%v, origin err=%v, %d property writes)", err1, err2, len(sets))
	}
}

// D5/D6: "Changing an accepted Decision's text ... requires a replacement". The guard at
// connect_records.go:1069-1074 only consults pureengine output; if /history for that object
// fails, the Decision is silently dropped from the projection and the guard fails OPEN.
func TestVerifierAdvReproAcceptedEditGuardFailsOpen(t *testing.T) {
	f := newVaFake()
	c := vaSetup(t, f)
	st := &State{Identity: "me", Private: "priv"}
	vaReadySpace(st, "team", "Team", kindCollab)
	f.members["team"] = []any{
		map[string]any{"identity": "me", "permission": "owner", "status": "active"},
		map[string]any{"identity": "jo", "permission": "writer", "status": "active"},
	}
	f.bundles["mp.decision/v1"] = "dec-coll"
	f.collProps["dec-coll"] = vaDecProps
	f.rows["team"] = []any{vaDecisionRow("accepted")}
	f.objects[vaDecID] = vaDecisionRow("accepted")
	f.historyErr[vaDecID] = true // transient /history failure
	_, err := ConnectRecord(c, st, nil, RecordArgs{Kind: "decision", Ref: "team/" + vaDecID, Title: "Exports use commas"})
	sets := f.requests(func(r vaReq) bool { return strings.Contains(r.Path, "/properties/"+vaDecID+"/set/") })
	for _, s := range sets {
		t.Logf("write sent: %s %s", s.Path, s.Body)
	}
	if err == nil || len(sets) > 0 {
		t.Errorf("BUG: in-place edit of stored-accepted Decision allowed when /history errors (err=%v, writes=%d)", err, len(sets))
	}
}

// Control for the repro above: with /history available the same edit IS refused.
func TestVerifierAdvOKAcceptedEditGuardControl(t *testing.T) {
	f := newVaFake()
	c := vaSetup(t, f)
	st := &State{Identity: "me", Private: "priv"}
	vaReadySpace(st, "team", "Team", kindCollab)
	f.members["team"] = []any{
		map[string]any{"identity": "me", "permission": "owner", "status": "active"},
		map[string]any{"identity": "jo", "permission": "writer", "status": "active"},
	}
	f.bundles["mp.decision/v1"] = "dec-coll"
	f.collProps["dec-coll"] = vaDecProps
	f.rows["team"] = []any{vaDecisionRow("accepted")}
	f.objects[vaDecID] = vaDecisionRow("accepted")
	f.history[vaDecID] = []any{map[string]any{"version": "v1", "author": "me", "dataset": "objects"}}
	f.diffs[vaDecID] = map[string]any{"v1": map[string]any{"version": "v1", "datasets": []any{map[string]any{"dataset": "objects", "records": []any{map[string]any{
		"id": vaDecID, "kind": "added", "fields": []any{
			map[string]any{"path": []any{"any", "name"}, "after": "Exports use tabs"},
			map[string]any{"path": []any{"dec-coll", "d-area"}, "after": []any{"export"}},
			map[string]any{"path": []any{"dec-coll", "d-status"}, "after": []any{"accepted"}},
		}}}}}}}
	_, err := ConnectRecord(c, st, nil, RecordArgs{Kind: "decision", Ref: "team/" + vaDecID, Title: "Exports use commas"})
	sets := f.requests(func(r vaReq) bool { return strings.Contains(r.Path, "/properties/"+vaDecID+"/set/") })
	if err == nil || len(sets) > 0 {
		t.Fatalf("guard did not refuse even with /history available: err=%v writes=%d", err, len(sets))
	}
	t.Logf("control refused as expected: %v", err)
}

// 02 §5 "Sharing a solo rule": a solo acceptance uses the same review write. The `record`
// UPDATE path (connect_records.go:1079-1087) passes fields.status straight into a raw
// property write — no connect-review/v1 record.
func TestVerifierAdvReproSoloUpdateRawAcceptedStatus(t *testing.T) {
	f := newVaFake()
	c := vaSetup(t, f)
	st := &State{Identity: "me", Private: "priv"}
	vaReadySpace(st, "priv", "Agents", kindPrivate)
	f.members["priv"] = []any{map[string]any{"identity": "me", "permission": "owner", "status": "active"}}
	f.bundles["mp.decision/v1"] = "dec-coll"
	f.collProps["dec-coll"] = vaDecProps
	f.rows["priv"] = []any{vaDecisionRow("proposed")}
	f.objects[vaDecID] = vaDecisionRow("proposed")
	f.history[vaDecID] = []any{map[string]any{"version": "v1", "author": "me", "dataset": "objects"}}
	_, err := ConnectRecord(c, st, nil, RecordArgs{Kind: "decision", Ref: "priv/" + vaDecID, Fields: map[string]any{"status": "accepted"}})
	raw := f.requests(func(r vaReq) bool {
		return strings.Contains(r.Path, "/set/dec-coll") && strings.Contains(r.Body, `"accepted"`)
	})
	mods := f.requests(func(r vaReq) bool { return strings.HasSuffix(r.Path, "/modify") })
	if len(raw) > 0 && len(mods) == 0 {
		t.Errorf("BUG: untracked record update wrote raw status=accepted with no connect-review/v1 record (err=%v body=%s)", err, raw[0].Body)
	}
}

// 01 §8 / 03 §5: a closed root's token is rejected; resume must re-bind. ValidateCaller
// reuses the stored Closed conversation and ConnectContext prints its token to the model,
// so every later call that (correctly) passes it is refused.
func TestVerifierAdvReproResumeHandsOutClosedToken(t *testing.T) {
	f := newVaFake()
	c := vaSetup(t, f)
	st := &State{Identity: "me", Private: "priv"}
	vaReadySpace(st, "priv", "Agents", kindPrivate)
	f.members["priv"] = []any{map[string]any{"identity": "me", "permission": "owner", "status": "active"}}
	f.local[localCollConversation] = map[string]map[string]any{
		"root1": {"id": "root1", "seatId": currentSeatID(), "rootSessionId": "root1", "sessionToken": "sess_closed_tok", "closed": true},
	}
	caller, err := ValidateCaller(c, "", &CallerProof{VerifiedRoot: true, RootID: "root1", SeatID: currentSeatID()})
	if err != nil {
		t.Fatal(err)
	}
	res, err := ConnectContext(c, st, caller, ContextArgs{})
	if err != nil {
		t.Fatal(err)
	}
	_, verr := ValidateCaller(c, res.SessionToken, nil)
	t.Logf("resumed digest token=%q; later validation err=%v", res.SessionToken, verr)
	if res.SessionToken != "" && verr != nil {
		t.Errorf("BUG: resumed root is handed token %q which every subsequent call rejects (%v)", res.SessionToken, verr)
	}
}

// D9 / 03 §5: untracked callers must use full space+object IDs "including relation targets".
// validateSupersedesLinks accepts a short bafyrei prefix and writes it as a link.
func TestVerifierAdvReproUntrackedShortRelationTarget(t *testing.T) {
	f := newVaFake()
	c := vaSetup(t, f)
	st := &State{Identity: "me", Private: "priv"}
	vaReadySpace(st, "team", "Team", kindCollab)
	f.members["team"] = []any{
		map[string]any{"identity": "me", "permission": "owner", "status": "active"},
		map[string]any{"identity": "jo", "permission": "writer", "status": "active"},
	}
	f.bundles["mp.decision/v1"] = "dec-coll"
	f.collProps["dec-coll"] = vaDecProps
	_, err := ConnectRecord(c, st, nil, RecordArgs{Kind: "decision", Space: "team", Title: "Exports use commas", Fields: map[string]any{"supersedes": []any{"bafyreiabcde"}}})
	creates := f.requests(func(r vaReq) bool { return r.Method == "POST" && strings.HasSuffix(r.Path, "/objects") })
	if err == nil && len(creates) > 0 && strings.Contains(creates[0].Body, "any://bafyreiabcde") {
		t.Errorf("BUG: untracked record wrote short relation target: %s", creates[0].Body)
	}
}
