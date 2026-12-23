package pureengine

import (
	"fmt"
	"testing"
)

func TestRecallIndexExcludesDeniedAndUnapprovedRevisions(t *testing.T) {
	denied := VersionRef{SpaceID: "s", ObjectID: "denied", Version: "v1"}
	edited := VersionRef{SpaceID: "s", ObjectID: "edited", Version: "v2"}
	restricted := VersionRef{SpaceID: "s", ObjectID: "restricted", Version: "v1"}
	d := DerivedState{
		Decisions: map[ObjectRef]DecisionView{
			denied.ObjectRef(): {Ref: denied, Applicability: ApplicabilityCurrent, AccessDenied: true},
			edited.ObjectRef(): {Ref: edited, Applicability: ApplicabilityCurrent, AcceptedVersion: "v1"},
		},
		Learnings: map[ObjectRef]LearningView{
			restricted.ObjectRef(): {Ref: restricted, Applicability: ApplicabilityCurrent, AccessDenied: true},
		},
	}
	if idx := BuildRecallCorpusIndex("s", &d, nil, nil); idx.Count() != 0 {
		t.Fatalf("ineligible records entered the ranking index: %v", idx.Docs)
	}
}

// Synthetic fixtures. The live benchmark retained only the first Learning's
// evidence and the second one's cosine. These inputs exercise those boundaries
// without copying private records or requiring a running embedding server.
func learningCorpus(t *testing.T, records map[string]string, fillers int) (*RecallCorpusIndex, RecallRankOptions) {
	t.Helper()
	d := DerivedState{Learnings: map[ObjectRef]LearningView{}}
	add := func(id, text string) {
		d.Learnings[ObjectRef{SpaceID: "s", ObjectID: id}] = LearningView{
			Ref:   VersionRef{SpaceID: "s", ObjectID: id, Version: "v1"},
			Title: text, Repo: "team/project", Applicability: ApplicabilityCurrent,
		}
	}
	for i := 0; i < fillers; i++ {
		add(fmt.Sprintf("padding-%d", i), "Filler note about an unrelated module")
	}
	for id, text := range records {
		add(id, text)
	}
	return BuildRecallCorpusIndex("s", &d, nil, nil), RecallRankOptions{
		IsCollab: true, SoloVault: true, MinScore: 0.90,
		CheckoutRepoMatchFn: func(r string) bool { return r == "team/project" },
	}
}

func checkLearning(t *testing.T, idx *RecallCorpusIndex, opts RecallRankOptions, id, question string, cosine float64, want bool) RecallCandidate {
	t.Helper()
	var trace RecallCandidate
	opts.Trace = func(c RecallCandidate) {
		if c.ObjectID == id {
			trace = c
		}
	}
	opts.VectorHits = []RecallServerHit{vec(id, cosine)}
	hits := RankSpaceRecall(idx, question, []RecallServerHit{vec(id, 1)}, opts)
	if trace.ObjectID == "" || (want && (len(hits) != 1 || hits[0].ObjectID != id)) || (!want && len(hits) != 0) {
		t.Errorf("%q at %.3f: want recall %t, got %v, trace %+v", question, cosine, want, rankedIDs(hits), trace)
	}
	return trace
}

func TestLearningCalibration(t *testing.T) {
	records := map[string]string{
		"vocab":  "CI vocabulary lint flags room in guides. Inspect the diff for restricted terms.",
		"memory": "Parallel Multimem chats in one worktree can misroute notes. Supply an explicit session key per agent conversation.",
	}
	idx, opts := learningCorpus(t, records, 160)
	const vocab = "I added the word room to our guide. Why might CI fail when all the targeted tests pass and how should I check?"
	const memory = "How do I make sure Multimem notes from two parallel agent chats in one worktree end up on the right conversations?"
	a := checkLearning(t, idx, opts, "vocab", vocab, 0.569, true)
	b := checkLearning(t, idx, opts, "memory", memory, 0.471, true)
	if !a.ProjectSupport || !b.ProjectSupport {
		t.Fatal("expected both records to need independent project support")
	}
	checkLearning(t, idx, opts, "memory", memory, 0.45, false)
	checkLearning(t, idx, opts, "vocab", "Explain why CI vocabulary lint flags room in guides.", 0.569, false)
	checkLearning(t, idx, opts, "memory", "Tell me how parallel Multimem chats in one worktree handle agent notes.", 0.471, false)
	const noise = " panic gateway retry callback handler proxy expired buffer socket stream headers timeout stamp cache data container bind renew certificate client web request profile status address payload metadata"
	checkLearning(t, idx, opts, "memory", memory+noise, 0.471, false)
	other := opts
	other.CheckoutRepoMatchFn = func(string) bool { return false }
	checkLearning(t, idx, other, "vocab", vocab, 0.569, false)
	checkLearning(t, idx, other, "memory", memory, 0.471, false)
	strict := opts
	strict.MinScore = 1
	checkLearning(t, idx, strict, "memory", memory, 0.471, false)
	tiny, _ := learningCorpus(t, records, 0)
	checkLearning(t, tiny, opts, "memory", memory, 0.471, false)
}

func TestLearningCalibrationOtherSubjects(t *testing.T) {
	idx, opts := learningCorpus(t, map[string]string{
		"pool":       "Cancel streaming exports before releasing PostgreSQL pool connections. Close each cursor.",
		"assets":     "Parallel icon builds need separate cache directories for generated asset manifests.",
		"events":     "Unmount stale listeners on panel close. Remove the keydown handler.",
		"pagination": "Stats API pagination skips archived rows. Check the continuation token.",
	}, 160)
	for _, tc := range []struct {
		id, prompt string
		cosine     float64
		want       bool
	}{
		{"pool", "Our PostgreSQL pool leaks connections during streaming exports. How can we cancel the cursor safely?", .48, true},
		{"pool", "How does PostgreSQL handle cursor streaming and pool connections?", .55, false},
		{"pool", "Walk me through how a PostgreSQL pool manages connections for streaming exports.", .48, false},
		{"assets", "I need to isolate generated icon manifests for parallel asset builds. Which cache setting protects each branch?", .47, true},
		{"assets", "What are cache directories for generated asset manifests in parallel builds?", .56, false},
		{"assets", "How do I generate icon sets for high density displays?", .62, false},
		{"events", "Why do we still get a keydown after panel close? Which handler should we unmount?", .49, true},
		{"events", "Which listener fires first on keydown in the capture and bubble phases?", .59, false},
		{"pagination", "Our stats API misses archived rows during pagination, which token matters?", .48, true},
		{"pagination", "Describe API pagination with a continuation token.", .57, false},
		{"pagination", "How can I inspect HTTP headers returned by the stats API?", .58, false},
	} {
		checkLearning(t, idx, opts, tc.id, tc.prompt, tc.cosine, tc.want)
	}
}

// Separate topics reserved for a regression check after choosing the policy.
// The cosine inputs are synthetic. Live recall accuracy needs new questions.
func TestLearningCalibrationHoldout(t *testing.T) {
	idx, opts := learningCorpus(t, map[string]string{
		"telemetry": "Backfill missing telemetry when an offline device uploads delayed metrics. Preserve the client timestamp.",
		"updates":   "Pin the release channel before restarting desktop updates on a packaged Linux build.",
		"delivery":  "Retry payment webhook delivery after lease expiry. Deduplicate event ids on the receiver.",
	}, 160)
	checkLearning(t, idx, opts, "telemetry", "Our offline device uploads delayed telemetry metrics. Which timestamp should we preserve?", .48, true)
	checkLearning(t, idx, opts, "updates", "I am restarting desktop updates on a packaged Linux build. How do I pin the channel?", .47, true)
	checkLearning(t, idx, opts, "delivery", "How do we retry payment webhook delivery after lease expiry without losing events?", .49, true)
	checkLearning(t, idx, opts, "telemetry", "Explain how delayed telemetry uploads affect client timestamps.", .57, false)
	checkLearning(t, idx, opts, "telemetry", "What are offline telemetry metrics and client timestamps?", .55, false)
	checkLearning(t, idx, opts, "updates", "Tell me how Linux desktop updates choose a release channel.", .48, false)
	checkLearning(t, idx, opts, "updates", "How do I extract an archive manually on a Linux desktop?", .62, false)
	checkLearning(t, idx, opts, "delivery", "Can webhook delivery guarantee exactly once processing after lease expiry?", .56, false)
	checkLearning(t, idx, opts, "delivery", "Why do payment providers retry webhook delivery after receiver errors?", .56, false)
}

// A strong paraphrase can have just two overlapping metadata terms. Search
// rank can only help when an independent semantic lead covers the shortfall.
func TestLearningCalibrationSemanticLead(t *testing.T) {
	c := RecallCandidate{ServerScore: 1, SameRepo: true, SharedWords: 2, Score: .693, Cosine: .622}
	if !c.supportedLearning(.735, .52, 2) {
		t.Fatal("distinct semantic leader should supply a matching paraphrase")
	}
	if c.supportedLearning(.735, 0, 2) || c.supportedLearning(.735, .60, 2) || c.supportedLearning(.735, .52, 1) ||
		c.supportedLearning(.78, .52, 2) {
		t.Fatal("insufficient independent evidence or stricter floor")
	}
	c.SameRepo = false
	if c.supportedLearning(.735, .52, 2) {
		t.Fatal("unexpected help for an unrelated repository")
	}
}

func TestPreferLearningSibling(t *testing.T) {
	broad := RecallDoc{
		Kind: "learning", Repo: "team/project", Title: "Use a separate cache for concurrent builds",
		Summary: "The asset-builder stores temporary files in ./cache and shares output from ../cache-old between jobs.",
	}
	specific := RecallDoc{
		Kind: "learning", Repo: broad.Repo, Title: "Isolate the asset-builder cache",
		Summary: "Never write to `../cache`.",
	}
	other := specific
	other.Repo = "team/other"
	decision := specific
	decision.Kind = "decision"
	const path = "Can our builds share ../cache/ between jobs?"
	const tool = "How do we isolate asset-builder jobs?"
	for _, tc := range []struct {
		name, prompt  string
		current, next *RecallDoc
		gap           float64
		want          bool
	}{
		{"literal path in summary", path, &broad, &specific, .05, true},
		{"path beats length", path, &specific, &broad, .01, false},
		{"path requires close scores", path, &broad, &specific, .10, false},
		{"same basename is a different path", "Can we write to `./cache`?", &specific, &broad, .05, true},
		{"identifier in title", tool, &broad, &specific, .02, true},
		{"identifier beats length", tool, &specific, &broad, .02, false},
		{"identifier only breaks ties", tool, &broad, &specific, .05, false},
		{"path belongs to another repo", path, &broad, &other, .05, false},
		{"keep decision", path, &decision, &broad, .01, false},
		{"keep learning over duplicate decision", path, &broad, &decision, .01, false},
		{"prefer richer fallback", "How do we isolate builds?", &specific, &broad, .01, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := PreferLearningSibling(tc.prompt, tc.current, tc.next, tc.gap); got != tc.want {
				t.Fatalf("prefer sibling = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestRankSpaceRecallVaultScopeBreaksCloseTies(t *testing.T) {
	const prompt = "How do we retry failed uploads after lease expiry?"
	idx, opts := learningCorpus(t, map[string]string{
		"local": "Retry failed uploads after lease expiry in the desktop app",
		"other": "Retry failed uploads after lease expiry in the mobile app",
	}, 160)
	idx.Docs["other"].Repo = "team/mobile"
	check := func(local, other float64, want string) {
		t.Helper()
		opts.VectorHits = []RecallServerHit{vec("local", local), vec("other", other)}
		got := fmt.Sprint(rankedIDs(RankSpaceRecall(idx, prompt, nil, opts)))
		if got != want {
			t.Errorf("local %.2f other %.2f: got %s, want %s", local, other, got, want)
		}
	}
	check(.65, .72, "[local]")
	check(.72, .65, "[local]")
	check(.55, .83, "[other]")
	opts.PromptMentionsRepoFn = func(r string) bool { return r == "team/mobile" }
	check(.65, .72, "[other local]")
	opts.PromptMentionsRepoFn = nil
	idx.Docs["other"].Portable = true
	check(.65, .72, "[other local]")
}

func TestLearningCalibrationReleaseHistory(t *testing.T) {
	const history = "Which desktop release fixed the upload queue rejection after lease expiry?"
	const general = "Which release strategy works well for an offline queue?"
	if ConceptualReferenceTier(history) != 0 || ConceptualReferenceTier(general) == 0 {
		t.Fatal("distinguish a specific fix from general release advice")
	}
}
