package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/anyproto/any-agents/internal/pureengine"
)

func checkoutRouteFixture(t testing.TB, count int) (*Client, *State, RepoIdentity, map[string]pureengine.LocalBindingConfirmation, string, *atomic.Int32) {
	t.Helper()
	c, st, sp, _, checks := promptCacheFixture(t, count)
	sp.Bundles["project"] = &BundleState{RootId: "projects"}
	ri := RepoIdentity{CanonicalID: "example.org/org/service", IsGit: true}
	conf := pureengine.LocalBindingConfirmation{SpaceID: sp.Id, ProjectID: "project", CanonicalRepoID: ri.CanonicalID, Confirmed: true, OwnerTerm: "grant", BindingRevision: "v1"}
	bindings := map[string]pureengine.LocalBindingConfirmation{sp.Id + "/project": conf}
	var fs pureengine.FactSet
	if !addCachedSpaceFacts(&fs, sp.Id, "verified") {
		t.Fatal("missing verified facts")
	}
	fs.Add(pureengine.SignedFact{
		Key:    pureengine.FactKey{Kind: pureengine.FactOwnerControlsSigned, SpaceID: sp.Id, ObjectID: conf.ProjectID, Version: conf.BindingRevision},
		Signer: st.Identity,
		OwnerControlsSigned: &pureengine.OwnerControlsSignedPayload{
			ProjectID: conf.ProjectID, OwnerTerm: conf.OwnerTerm, HeldGrantAtSign: true, DescendsFromOwnerTerm: true,
			RepoBinding: &pureengine.RepoBindingChoice{CanonicalRepoID: ri.CanonicalID},
		},
	})
	if err := saveCachedSpaceFacts(sp.Id, "verified", fs); err != nil {
		t.Fatal(err)
	}
	route, _, disabled, err := resolveCheckoutRoute(c, st, "", ri, bindings, true)
	if err != nil || disabled || route.Space != sp || route.CanonicalRepoID != ri.CanonicalID {
		t.Fatalf("route=%v err=%v disabled=%v", route, err, disabled)
	}
	hash := computeProjectHash(st.Identity, currentSeatID(), pureengine.ScopeFilter{RepoQuery: ri.CanonicalID}, bindings, map[string]string{sp.Id: "verified"})
	return c, st, ri, bindings, hash, checks
}

func TestPromptRouteRechecksBindingsAndManifests(t *testing.T) {
	c, st, ri, bindings, hash, checks := checkoutRouteFixture(t, 64)
	if err := os.Remove(safeCacheFile("derived", hash)); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadCachedRouting(hash); !ok {
		t.Fatal("missing route in slim projection")
	}
	route, _, disabled, err := resolveCheckoutRoute(c, st, "", ri, bindings, true)
	if err != nil || disabled || route.BindingRevision != "v1" || checks.Load() != 2 {
		t.Fatalf("route=%v disabled=%v err=%v checks=%d", route, disabled, err, checks.Load())
	}
	conf := bindings["vault/project"]
	conf.BindingRevision = "v2"
	bindings["vault/project"] = conf
	if route, _, _, err := resolveCheckoutRoute(c, st, "", ri, bindings, true); route != nil || !errors.Is(err, ErrNoVerifiedProject) || checks.Load() != 3 {
		t.Fatalf("stale route=%v err=%v checks=%d", route, err, checks.Load())
	}
}

func TestPromptRouteRefusesDisabledLocalStore(t *testing.T) {
	_, st, ri, bindings, _, _ := checkoutRouteFixture(t, 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/local/get":
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error":{"code":"local.disabled"}}`)
		case "/v1/spaces/vault", "/v1/spaces/vault/members":
			fmt.Fprint(w, `{}`)
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
		}
	}))
	defer srv.Close()
	c := &Client{base: srv.URL, hc: srv.Client()}
	if route, _, disabled, err := resolveCheckoutRoute(c, st, "", ri, bindings, true); route != nil || !disabled || !errors.Is(err, ErrNoVerifiedProject) {
		t.Fatalf("disabled store returned route=%v disabled=%v err=%v", route, disabled, err)
	}
}

// Include unrelated learning records to catch accidental full decoding of
// the same projection each time a confirmed checkout is routed.
func BenchmarkPromptCheckoutRoute(b *testing.B) {
	c, st, ri, bindings, _, checks := checkoutRouteFixture(b, 3100)
	for b.Loop() {
		before := checks.Load()
		route, _, disabled, err := resolveCheckoutRoute(c, st, "", ri, bindings, true)
		if err != nil || disabled || route.CanonicalRepoID != ri.CanonicalID || checks.Load() != before+1 {
			b.Fatalf("route=%v err=%v disabled=%v checks=%d", route, err, disabled, checks.Load()-before)
		}
	}
}
