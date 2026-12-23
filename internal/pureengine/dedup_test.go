package pureengine

import (
	"fmt"
	"strings"
	"testing"
)

func TestTopicNearDuplicateClusteringAndNonCollision(t *testing.T) {
	// Near-duplicate "stop at the draft label" variants must collapse.
	c1 := PrecomputeTopicSig("", "Parcel jobs end at a draft label; print and post the label only when the owner asks.", "")
	c2 := PrecomputeTopicSig("", "Parcel sessions end with a draft label and a report; print and post happen only after the user's Send Label click.", "The parcel playbook says not to print or post a label without the user's go-ahead.")
	c3 := PrecomputeTopicSig("", "Parcel jobs end at a draft label; printing and posting the label wait for the owner's Send Label request", "")
	if !IsNearDuplicateTopic(c1, c2) {
		t.Fatalf("expected draft-label variants c1 & c2 to collapse as near-duplicates")
	}
	if !IsNearDuplicateTopic(c1, c3) {
		t.Fatalf("expected draft-label variants c1 & c3 to collapse as near-duplicates")
	}

	// Near-duplicate quoted trigger variants must collapse.
	r1 := PrecomputeTopicSig("", "When the owner says 'print so i can check', leave the numbered proof sheet out and reply with where it is", "")
	r2 := PrecomputeTopicSig("", "When the owner says 'print so I can check', make a new proof sheet with the fix and add a short list of changes.", "")
	if !IsNearDuplicateTopic(r1, r2) {
		t.Fatalf("expected 'print so I can check' variants to collapse as near-duplicates")
	}

	// Exact same non-empty key must collapse even if phrased differently.
	k1 := PrecomputeTopicSig("deploy.port", "Use port 8080 for staging", "")
	k2 := PrecomputeTopicSig("deploy.port", "Staging listener binds eighty-eighty", "")
	if !IsNearDuplicateTopic(k1, k2) {
		t.Fatalf("expected identical non-empty keys to collapse as near-duplicates")
	}

	// Distinct rules sharing only one tech keyword must NOT collapse.
	d1 := PrecomputeTopicSig("", "Kafka consumer.poll inside a rebalance listener drops pending offsets unlogged", "")
	d2 := PrecomputeTopicSig("", "ZooKeeper leaves a lock at the root when Kafka holds a PartitionLease on a topic", "")
	if IsNearDuplicateTopic(d1, d2) {
		t.Fatalf("distinct Kafka traps must NOT collapse as near-duplicates")
	}
	s1 := PrecomputeTopicSig("", "Gradle done phase includes skipped tasks; check TASK_OUTCOME status", "")
	s2 := PrecomputeTopicSig("", "Gradle daemon memory collapses on small limits during cold build tests", "")
	if IsNearDuplicateTopic(s1, s2) {
		t.Fatalf("distinct Gradle traps must NOT collapse as near-duplicates")
	}
}

func TestIsNearDuplicateDocsIDFCollapsesSiblingLearningsWithoutFalseCollisions(t *testing.T) {
	derived := DerivedState{
		Decisions: map[ObjectRef]DecisionView{},
		Learnings: map[ObjectRef]LearningView{},
	}
	for i := 0; i < 60; i++ {
		oid := fmt.Sprintf("filler-%02d", i)
		derived.Learnings[ObjectRef{SpaceID: "sp1", ObjectID: oid}] = LearningView{
			Ref:           VersionRef{SpaceID: "sp1", ObjectID: oid, Version: "v1"},
			Title:         fmt.Sprintf("Unrelated note %d about component%d rendering state", i, i),
			Summary:       fmt.Sprintf("Summary detail for subsystem%d workflow.", i),
			Applicability: ApplicabilityCurrent,
		}
	}
	addL := func(oid, title, summary string) TopicSig {
		derived.Learnings[ObjectRef{SpaceID: "sp1", ObjectID: oid}] = LearningView{
			Ref:           VersionRef{SpaceID: "sp1", ObjectID: oid, Version: "v1"},
			Title:         title,
			Summary:       summary,
			Applicability: ApplicabilityCurrent,
		}
		return PrecomputeTopicSig("", title, summary)
	}
	addD := func(oid, title, summary string) TopicSig {
		derived.Decisions[ObjectRef{SpaceID: "sp1", ObjectID: oid}] = DecisionView{
			Ref:           VersionRef{SpaceID: "sp1", ObjectID: oid, Version: "v1"},
			Title:         title,
			Summary:       summary,
			Applicability: ApplicabilityCurrent,
		}
		return PrecomputeTopicSig("", title, summary)
	}

	// Sibling container probe learnings with low Jaccard but high IDF overlap must collapse.
	w1 := addL("w1", "In a container, docker build fails in the pre-start probe with tools/warmup.sh missing from base image", "Override core.probeDir to the container's own .probes/_ directory.")
	w2 := addL("w2", "A nested container pins core.probeDir to the base image's .probes/_ so stale pre-start runs missing tools/warmup.sh", "Build using the container probes path.")
	// Sibling Postgres + MariaDB verification learnings must collapse.
	b1 := addL("b1", "Check query and schema fixes on both Postgres and MariaDB because the billing service uses MariaDB", "Check sorting and locking behavior on both engines with Testcontainers.")
	b2 := addL("b2", "The billing service uses a MariaDB cluster (GaleraCluster on Linux), so Postgres-only Testcontainers checks miss engine bugs", "Check query fixes on Postgres and MariaDB.")
	// Distinct traps sharing only one framework word must NOT collapse.
	x1 := addL("x1", "Kafka consumer.poll inside a rebalance listener drops pending offsets unlogged", "Move polls outside listeners.")
	x2 := addL("x2", "ZooKeeper leaves a lock at the root when Kafka holds a PartitionLease on a topic", "Avoid root lock fallback.")
	// Distinct Decision + Learning pair must NOT collapse via IDF sibling rule.
	d1 := addD("d1", "All empty-cell readers use one header-based helper instead of measuring an empty column", "Handles MariaDB CSV zero-width empty cell sizes.")
	l1 := addL("l1", "MariaDB returns an empty Column at the edge of comma-separated files with a 0x0 size under strict-mode", "Measure neighbouring header instead of empty cell column.")

	idx := BuildRecallCorpusIndex("sp1", &derived, nil, nil)

	if !IsNearDuplicateDocs(idx, "w1", "w2", w1, w2) {
		t.Fatalf("expected sibling container probe Learnings to collapse via IDF overlap")
	}
	if !IsNearDuplicateDocs(idx, "b1", "b2", b1, b2) {
		t.Fatalf("expected sibling Postgres/MariaDB Learnings to collapse via IDF overlap")
	}
	if IsNearDuplicateDocs(idx, "x1", "x2", x1, x2) {
		t.Fatalf("distinct Kafka traps must NOT collapse")
	}
	if IsNearDuplicateDocs(idx, "d1", "l1", d1, l1) {
		t.Fatalf("Decision and complementary symptom Learning must NOT collapse")
	}
}

func TestMatchesQuotedTrigger(t *testing.T) {
	title := "When the owner says 'print so I can check', make a new proof sheet with the fix and add a short list of changes."
	if !MatchesQuotedTrigger("print the label so I can check this fix on paper right now", title) {
		t.Fatalf("expected first-person phrasing to match quoted trigger")
	}
	for _, neg := range []string{
		"maybe you do the fix and print more checks",
		"run go vet and fix any compiler warnings",
		"shall we make a benchmark now again?",
	} {
		if MatchesQuotedTrigger(neg, title) {
			t.Fatalf("expected negative prompt %q NOT to match quoted trigger", neg)
		}
	}
}

func TestBudgetedDigestPrioritizationDedupAndUnboundedCompatibility(t *testing.T) {
	const sp = "sp1"
	grant := SignedFact{
		Key:            FactKey{Kind: FactOwnershipGrant, SpaceID: sp, Version: "term1"},
		Signer:         "owner",
		OwnershipGrant: &OwnershipGrantPayload{OwnerAccountID: "owner", IsShared: false, MemberCount: 1},
	}

	// 2 accepted Decisions (older + newer).
	mD1, sD1, cD1 := makeDecisionWithReview(sp, "D1", "v1", "s1", "c1", "owner", "Use ASCII tabs", 10)
	mD2, sD2, cD2 := makeDecisionWithReview(sp, "D2", "v2", "s2", "c2", "owner", "Prefer strict mode", 500)
	facts := []SignedFact{grant, mD1, sD1, cD1, mD2, sD2, cD2}

	// Add 2 near-duplicate standing preference rules + 30 verbose episodic traps.
	facts = append(facts, SignedFact{
		Key:    FactKey{Kind: FactLearningMaterial, SpaceID: sp, ObjectID: "L_pref_1", Version: "v1"},
		Signer: "owner",
		LearningMaterial: &LearningMaterialPayload{
			Title:     "Parcel jobs end at a draft label; print and post the label only when the owner asks.",
			Summary:   "Save the draft label and stop until asked to print.",
			Body:      strings.Repeat("verbose preference detail ", 30),
			Kind:      "preference",
			Areas:     []string{"process"},
			CreatedAt: 20,
		},
	}, SignedFact{
		Key:    FactKey{Kind: FactLearningMaterial, SpaceID: sp, ObjectID: "L_pref_2", Version: "v1"},
		Signer: "owner",
		LearningMaterial: &LearningMaterialPayload{
			Title:     "Parcel jobs end at a draft label; printing and posting the label wait for the owner's Send Label request",
			Summary:   "Save the draft label and hold printing until Send Label.",
			Body:      strings.Repeat("duplicate preference detail ", 30),
			Kind:      "preference",
			Areas:     []string{"process"},
			CreatedAt: 25,
		},
	})
	distinctTraps := []string{
		"SQLite WAL checkpoint stalls when read snapshot stays open",
		"Firefox canvas rect reports zero width after hidden tab restore",
		"Playwright trace archive omits cross-origin iframe console logs",
		"gRPC keepalive pings drop idle tunnels behind corporate proxies",
		"Vite optimizer caches stale CommonJS wrapper after workspace link",
		"Docker buildx invalidates layer digest when symlink mtime drifts",
		"OAuth refresh races when two tabs expire tokens simultaneously",
		"Redis Lua script rejects nondeterministic math.random calls",
		"macOS launchd kills background sync lacking TMPDIR permission",
		"Postgres JSONB containment skips GIN index under coalesce cast",
		"Tailwind CSS purge drops dynamic grid template class strings",
		"Electron IPC drops structured clone errors missing custom fields",
		"Go race detector flags unsynchronized map reads in test cleanup",
		"Homebrew formula relocates rpath incorrectly on ARM64 runners",
		"Safari IndexedDB transaction closes across microtask await gaps",
		"Git LFS smudge skips binary blobs inside detached worktree HEAD",
		"TypeScript project references fail on circular barrel exports",
		"Protobuf enum aliases conflict during JSON unmarshal fallback",
		"Kubernetes readiness probe flaps under CPU throttling bursts",
		"Cloudflare Worker strips Authorization header on cross-host redirect",
		"Nginx proxy buffering delays Server-Sent Events heartbeat flush",
		"ESLint flat config ignores overrides targeting nested dot directories",
		"Cargo workspace feature unification enables dev mocks in release",
		"Python asyncio gathers swallow cancellation inside finally blocks",
		"GraphQL dataloader batches duplicate keys unless normalized first",
		"Jest fake timers freeze native AbortSignal timeout callbacks",
		"Linux inotify exhausts watches across monorepo node_modules trees",
		"OpenSSL legacy renegotiation rejects older TLS client handshakes",
		"Storybook docs iframe resets scroll position on control knob edit",
		"Webpack source map loader warns on missing inline typescript roots",
	}
	for i, title := range distinctTraps {
		facts = append(facts, SignedFact{
			Key:    FactKey{Kind: FactLearningMaterial, SpaceID: sp, ObjectID: fmt.Sprintf("L_trap_%02d", i), Version: "v1"},
			Signer: "owner",
			LearningMaterial: &LearningMaterialPayload{
				Title:     title,
				Summary:   fmt.Sprintf("Summary for trap %02d.", i),
				Body:      strings.Repeat("long episodic trap body text ", 40),
				Kind:      "trap",
				Areas:     []string{"backend"},
				CreatedAt: int64(100 + i),
			},
		})
	}

	ext := ExtrinsicInputs{
		CallerAccountID: "owner",
		ReadableSpaces:  map[string]SpaceAccess{sp: {CanRead: true, CanWrite: true, Role: RoleOwner, MemberCount: 1}},
	}

	// 1. Unbounded (0, 0) keeps all 32 Learnings + 2 Decisions with full bodies.
	sUnb, _ := Project(NewFactSet(facts...), ext)
	if len(sUnb.DefaultDigest.Items) != 34 {
		t.Fatalf("unbounded DefaultDigest expected 34 items, got %d", len(sUnb.DefaultDigest.Items))
	}
	if sUnb.DefaultDigest.OmittedLearnings != 0 {
		t.Fatalf("unbounded DefaultDigest expected OmittedLearnings=0, got %d", sUnb.DefaultDigest.OmittedLearnings)
	}

	// 2. Budgeted (budgetTokens=900, maxItems=10):
	//    - keeps both accepted Decisions D1 & D2
	//    - prioritizes standing preference L_pref_1 and collapses duplicate L_pref_2
	//    - stays <= budget + omits remaining Learnings with truncation line
	//    - renders kept items in strict (CreatedAt, ObjectID) order
	extBud := ext
	extBud.DefaultDigestMaxItems = 10
	extBud.DefaultDigestBudgetTokens = 900
	sBud, _ := Project(NewFactSet(facts...), extBud)
	bd := sBud.DefaultDigest

	if bd.OmittedAcceptedDecisions != 0 {
		t.Fatalf("expected both accepted Decisions retained, omitted=%d", bd.OmittedAcceptedDecisions)
	}
	if bd.OmittedLearnings == 0 || !strings.Contains(bd.Text, "Learning(s) omitted due to digest budget") {
		t.Fatalf("expected omitted Learnings notice, got omitted=%d text=%q", bd.OmittedLearnings, bd.Text)
	}
	if !strings.Contains(bd.Text, "D1") || !strings.Contains(bd.Text, "D2") {
		t.Fatalf("expected both D1 and D2 in budgeted digest:\n%s", bd.Text)
	}
	if !strings.Contains(bd.Text, "L_pref_1") || strings.Contains(bd.Text, "L_pref_2") {
		t.Fatalf("expected L_pref_1 kept and duplicate L_pref_2 collapsed:\n%s", bd.Text)
	}
	if strings.Contains(bd.Text, "verbose preference detail") {
		t.Fatalf("expected Learning body compacted when Summary is present:\n%s", bd.Text)
	}
	if estimateTokens(bd.Text) > 950 {
		t.Fatalf("budgeted digest exceeded budget: tokens=%d len=%d", estimateTokens(bd.Text), len(bd.Text))
	}
	// Verify deterministic (CreatedAt, ObjectID) order across kept items.
	for i := 1; i < len(bd.Items); i++ {
		if bd.Items[i].CreatedAt < bd.Items[i-1].CreatedAt {
			t.Fatalf("digest items not sorted by CreatedAt: %+v", bd.Items)
		}
	}
}

func makeDecisionWithReview(sp, objID, ver, stageID, commitID, signer, title string, createdAt int64) (SignedFact, SignedFact, SignedFact) {
	m := SignedFact{
		Key:    FactKey{Kind: FactDecisionMaterial, SpaceID: sp, ObjectID: objID, Version: ver},
		Signer: signer,
		DecisionMaterial: &DecisionMaterialPayload{
			Title:                  title,
			TitlePresent:           true,
			Summary:                "Summary for " + title,
			SummaryPresent:         true,
			Body:                   "Body for " + title,
			BodyPresent:            true,
			AreasPresent:           true,
			RepoPresent:            true,
			Key:                    "k." + objID,
			KeyPresent:             true,
			SupersedesPresent:      true,
			ProjectPresent:         true,
			CreatedAt:              createdAt,
			StatusAtWrite:          StatusProposed,
			MaterialFieldsComplete: true,
		},
	}
	s, c := makeReviewStageAndCommit(sp, objID, stageID, commitID, signer, ActorHuman, ver, ReviewActionAccept, StatusAccepted, []string{ver}, ReviewBasis{})
	return m, s, c
}
