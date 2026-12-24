package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anyproto/any-agents/internal/pureengine"
)

// Exercise the actual prompt path with a verified manifest and synthetic
// signed material. Keep network variability and corpus changes out of timings.
func promptCacheFixture(t testing.TB, count int) (*Client, *State, *Space, string, *atomic.Int32) {
	t.Helper()
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	t.Setenv("ANY_DATA_DIR", t.TempDir())
	sp := &Space{
		Id: "vault", Kind: kindCollab,
		Usecases: map[string]bool{"collections": true},
		Bundles:  map[string]*BundleState{"learning": {RootId: "learning"}},
	}
	st := &State{Identity: "owner", Spaces: map[string]*Space{sp.Id: sp}}
	access := buildSpaceAccess(sp, &SpaceInfo{OwnRole: "owner"}, nil)
	hash := computeProjectHash(st.Identity, currentSeatID(), pureengine.ScopeFilter{}, nil, map[string]string{sp.Id: "verified"})
	var checks atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/local/get":
			checks.Add(1)
			fmt.Fprintf(w, `{"record":{"storeEpoch":"epoch","totalRows":%d,"digestHash":"verified","reviewSig":"0","accessSig":%q}}`, count, spaceAccessSig(access))
		case "/v1/local/query":
			fmt.Fprint(w, `{"records":[]}`)
		case "/v1/spaces/vault":
			fmt.Fprint(w, `{"id":"vault","ownRole":"owner"}`)
		case "/v1/spaces/vault/members":
			fmt.Fprint(w, `{"members":[]}`)
		case "/v1/spaces/vault/objects/query":
			fmt.Fprint(w, `{"storeEpoch":"epoch"}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	t.Cleanup(srv.Close)
	// Match NewClient. Three parallel manifest requests otherwise exceed
	// the default idle pool and churn loopback sockets on every iteration.
	srv.Client().Transport.(*http.Transport).MaxIdleConnsPerHost = 16
	fs := pureengine.NewFactSet(pureengine.SignedFact{
		Key:            pureengine.FactKey{Kind: pureengine.FactOwnershipGrant, SpaceID: sp.Id, Version: "grant"},
		Signer:         st.Identity,
		OwnershipGrant: &pureengine.OwnershipGrantPayload{OwnerAccountID: st.Identity},
	})
	for i := range count {
		id := fmt.Sprintf("record-%04d", i)
		fs.Add(pureengine.SignedFact{
			Key:    pureengine.FactKey{Kind: pureengine.FactLearningMaterial, SpaceID: sp.Id, ObjectID: id, Version: "rev-1"},
			Signer: st.Identity,
			LearningMaterial: &pureengine.LearningMaterialPayload{
				Title: "Scoped learning " + id, Summary: "Summary of " + id,
				Body: strings.Repeat("Use the approved revision of "+id+". ", 24),
			},
		})
	}
	if err := saveCachedSpaceFacts(sp.Id, "verified", fs); err != nil {
		t.Fatal(err)
	}
	return &Client{base: srv.URL, hc: srv.Client()}, st, sp, hash, &checks
}

func BenchmarkPromptProjectionCache(b *testing.B) {
	benchmarkPromptProjectionCache(b, 3100)
}

func BenchmarkPromptProjectionScaling(b *testing.B) {
	for _, count := range []int{64, 700, 10000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			benchmarkPromptProjectionCache(b, count)
		})
	}
}

func benchmarkPromptProjectionCache(b *testing.B, count int) {
	c, st, sp, hash, _ := promptCacheFixture(b, count)
	prompt := func(b *testing.B) {
		d, _, disabled, err := ProjectSpacesForPrompt(c, st, []*Space{sp}, nil, "", time.Time{})
		if err != nil || disabled || len(d.Learnings) != count || d.Learnings[pureengine.ObjectRef{SpaceID: sp.Id, ObjectID: "record-0000"}].Body == "" {
			b.Fatalf("err=%v disabled=%t count=%d", err, disabled, len(d.Learnings))
		}
	}
	b.Run("rebuild", func(b *testing.B) {
		for b.Loop() {
			for _, p := range []string{safeCacheFileExt("slim", hash, ".gob"), safeCacheFile("slim", hash), safeCacheFile("derived", hash)} {
				if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
					b.Fatal(err)
				}
			}
			prompt(b)
		}
	})
	b.Run("warm", func(b *testing.B) {
		prompt(b)
		for b.Loop() {
			prompt(b)
		}
	})
}

func TestCachePublicationPreservesPreviousEntryOnFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cache", "entry")
	if err := writeGobFile(path, "previous"); err != nil {
		t.Fatal(err)
	}
	want := errors.New("interrupted encoder")
	err := publishCache(path, func(w io.Writer) error {
		if _, err := io.WriteString(w, strings.Repeat("partial", 1024)); err != nil {
			return err
		}
		return want
	})
	if !errors.Is(err, want) {
		t.Fatalf("publication error = %v, want %v", err, want)
	}
	var got string
	if err := readGobFile(path, &got); err != nil || got != "previous" {
		t.Fatalf("failed publication replaced the cache: got %q, err=%v", got, err)
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1 {
		t.Fatalf("temporary cache file left behind: files=%v, err=%v", files, err)
	}
}

func TestPromptCacheRebuildFromVerifiedFacts(t *testing.T) {
	c, st, sp, hash, checks := promptCacheFixture(t, 64)
	spaces := []*Space{sp}
	cold, _, disabled, err := ProjectSpacesForPrompt(c, st, []*Space{sp, sp}, nil, "", time.Time{})
	if err != nil || disabled || len(cold.Learnings) != 64 || checks.Load() != 1 {
		t.Fatalf("rebuild: err=%v disabled=%v count=%d manifest checks=%d", err, disabled, len(cold.Learnings), checks.Load())
	}
	for _, p := range []string{safeCacheFile("derived", hash), safeCacheFile("slim", hash)} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("unnecessary prompt cache %q: %v", p, err)
		}
	}
	warm, ok := loadCachedSlim(hash)
	if !ok || !reflect.DeepEqual(warm.Learnings, cold.Learnings) {
		t.Fatal("slim cache lost verified learning material")
	}
	// A later full projection still needs to compute and persist its digest.
	full, _, err := ProjectSpaces(c, st, ProjectOptions{Spaces: spaces})
	if err != nil || full.DefaultDigest.Text == "" || !reflect.DeepEqual(warm.Learnings, full.Learnings) {
		t.Fatalf("full projection mismatch or missing digest: %v", err)
	}
	if _, _, ok := loadCachedDerived(hash); !ok {
		t.Fatal("full projection missing from cache")
	}
	// If just the slim file disappears, recover it from current full views.
	if err := os.Remove(safeCacheFileExt("slim", hash, ".gob")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(safeCacheFile("facts", sp.Id)); err != nil {
		t.Fatal(err)
	}
	if _, _, disabled, err := ProjectSpacesForPrompt(c, st, spaces, nil, "", time.Time{}); err != nil || disabled {
		t.Fatalf("full cache recovery: err=%v disabled=%t", err, disabled)
	}
	if restored, ok := loadCachedSlim(hash); !ok || !reflect.DeepEqual(restored.Learnings, full.Learnings) {
		t.Fatal("full cache did not restore slim material")
	}
}

func TestCachedFactDigestAndDisputes(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	fact := pureengine.SignedFact{
		Key:    pureengine.FactKey{Kind: pureengine.FactLearningMaterial, SpaceID: "space", ObjectID: "rule", Version: "v1"},
		Signer: "owner", LearningMaterial: &pureengine.LearningMaterialPayload{Body: "first"},
	}
	if err := saveCachedSpaceFacts("space", "verified", pureengine.NewFactSet(fact)); err != nil {
		t.Fatal(err)
	}
	fact.LearningMaterial = &pureengine.LearningMaterialPayload{Body: "other"}
	aggregate := pureengine.NewFactSet(fact)
	if addCachedSpaceFacts(&aggregate, "space", "different") || aggregate.Len() != 1 {
		t.Fatal("mismatched fact cache changed projection inputs")
	}
	if !addCachedSpaceFacts(&aggregate, "space", "verified") || !aggregate.IsDisputed(fact.Key) {
		t.Fatal("merging a verified cache lost a disputed revision")
	}
}

func TestSlimCacheMigratesMatchingJSON(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	ref := pureengine.VersionRef{SpaceID: "vault", ObjectID: "rule", Version: "v1"}
	bundle := cachedSlimBundle{ProjectHash: "wrong", Learnings: []pureengine.LearningView{{Ref: ref, Body: "verified", Applicability: pureengine.ApplicabilityCurrent}}}
	if err := writeGzipJSON(safeCacheFile("slim", "key"), bundle); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadCachedSlim("key"); ok {
		t.Fatal("wrong project hash accepted")
	}
	bundle.ProjectHash = "key"
	if err := writeGzipJSON(safeCacheFile("slim", "key"), bundle); err != nil {
		t.Fatal(err)
	}
	if d, ok := loadCachedSlim("key"); !ok || d.Learnings[ref.ObjectRef()].Body != "verified" {
		t.Fatal("matching JSON cache unavailable")
	}
	if _, err := os.Stat(safeCacheFileExt("slim", "key", ".gob")); err != nil {
		t.Fatal(err)
	}
}

func TestIncompleteFactCacheCannotReplaceWireVerification(t *testing.T) {
	t.Setenv("ANY_AGENTS_HOME", t.TempDir())
	path := safeCacheFile("facts", "space")
	var dst pureengine.FactSet
	if err := writeGzipJSON(path, cachedFactsBundle{DigestHash: "checked"}); err != nil {
		t.Fatal(err)
	}
	if addCachedSpaceFacts(&dst, "space", "checked") {
		t.Fatal("missing fact list accepted as an empty space")
	}
	if err := saveCachedSpaceFacts("space", "checked", dst); err != nil {
		t.Fatal(err)
	}
	if !addCachedSpaceFacts(&dst, "space", "checked") {
		t.Fatal("valid empty space rejected")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw[:len(raw)-4], 0o600); err != nil {
		t.Fatal(err)
	}
	if addCachedSpaceFacts(&dst, "space", "checked") {
		t.Fatal("truncated cache footer accepted")
	}
}

// The projection contains many records from the same few repositories.
// Exercise scope checks independently of tokenization and network requests.
func BenchmarkPromptRepoScope(b *testing.B) {
	sp := &Space{Id: "vault", Kind: kindCollab}
	d := pureengine.DerivedState{Learnings: map[pureengine.ObjectRef]pureengine.LearningView{}}
	for i := range 3100 {
		ref := pureengine.VersionRef{SpaceID: sp.Id, ObjectID: fmt.Sprint(i), Version: "rev"}
		d.Learnings[ref.ObjectRef()] = pureengine.LearningView{Ref: ref, Repo: fmt.Sprintf("example.org/org/repo-%d", i%12)}
	}
	for b.Loop() {
		recallPickVerifiedWithVector(nil, sp, "", "example.org/org/repo-0", "", "", true, nil, .9, nil, 1, &d, nil, nil)
	}
}

func TestPromptWithdrawalAfterRegrant(t *testing.T) {
	ref := pureengine.VersionRef{SpaceID: "vault", ObjectID: "rule", Version: "v1"}
	item := pureengine.ShownItem{Ref: ref, Kind: "learning"}
	conv := &StoredConversation{}
	revoked := func() bool {
		state := pureengine.ProjectForPrompt(pureengine.NewFactSet(), pureengine.ExtrinsicInputs{
			ReadableSpaces: map[string]pureengine.SpaceAccess{ref.SpaceID: {GrantRevoked: true}},
			Conversations: map[string]pureengine.ConversationState{
				"session": {VerifiedRoot: true, Shown: conv.Shown, Seen: conv.Seen},
			},
		})
		out := state.Conversations["session"]
		conv.Shown, conv.Seen = out.UpdatedShown, out.UpdatedSeen
		return out.WithdrawalNotice != ""
	}

	// Re-grants can show the same revision as a pointer or a full read.
	for _, delivered := range []bool{true, false, true} {
		if !conv.trackExposure(item, delivered) || conv.trackExposure(item, delivered) {
			t.Fatal("only the first exposure after access returns should require saving")
		}
		if len(conv.Shown) != 1 || conv.Shown[0] != item || (len(conv.Seen) == 1) != delivered {
			t.Fatalf("incorrect exposure after re-grant: shown=%v seen=%v", conv.Shown, conv.Seen)
		}
		if !revoked() || revoked() || len(conv.Seen) != 0 {
			t.Fatal("each revocation must warn exactly once and clear delivery state")
		}
	}
}
