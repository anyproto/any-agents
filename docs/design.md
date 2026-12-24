# Any Connect (`any-agents`) — design

Upgrades `any-agents` 0.5.2 into **Any Connect** (`0.6.0-connect`): a
shared, governed context bridge for Claude Code, Codex, and Antigravity
backed by [any](https://github.com/anyproto/any) spaces.

---

## 1. What changed and why

| Area | `any-agents` 0.5.2 | Any Connect (`0.6.0-connect`) | Why |
|---|---|---|---|
| Knowledge authority | Raw pages and synced memories injected equally | Human-reviewed **Decisions** (revision-pinned) and typed **Learnings** derived from immutable review records | Agents must not treat drafts, superseded rules, or unreviewed edits as binding policy |
| State derivation | Trust mutable CRDT status fields directly | Pure, zero-I/O fact projection in `internal/pureengine` | Deterministic applicability, competing-head conflict detection and withdrawal notices across devices |
| Prompt recall | Unit-normalized hybrid RRF gated at `0.90` | Single-embedder `vector` + `fts` RRF + raw cosine + corpus-IDF coverage + conceptual-reference gating | Unit-normalized RRF scales rank-1 to `1.0` regardless of relevance, injecting noise on generic prompts and missing paraphrased rules |
| Snippet delivery | Raw search chunk excerpts | Operative section parser (`Decision`/`Fix`/`Rule`) with atomic restriction preservation and `[Read source before use]` | Search chunks carry no revision and can truncate conditions like `only` or `unless` |
| Multi-part prompts | Single query against top-3 global slots | Splits explicit multi-question prompts (≤ 3) and pairs complementary Decision + Learning for compound tasks | Prevents one high-scoring match from displacing the answer to another clause |
| Transcript archive | Single gzip blob attached to private `Agents` session | Segmented archive (`≤ 200 MiB`) in owner-only **Owner archive**, seat reach controls, `tools/restorecheck` | Isolates raw transcripts to the owner and enables recovery even while `Agents` is still syncing |
| Tooling & setup | Harness-specific CLI usage | 6-tool stdio MCP (`context`, `search`, `read`, `record`, `collab`, `ask`) + reversible installer (`install`/`uninstall`) | One contract across Claude Code, Codex and Antigravity with clean rollback |
| Sync reliability | Unchunked `Upsert`; failed batches lost track of confirmed writes | Pre-send write journal, `25`-doc / `256 KiB` batching, per-record confirmation and HTTP `413` isolation | Prevents oversized files from blocking siblings or causing lost local reverts |

---

## 2. General architecture

```text
  Claude Code        Codex         Antigravity
       \               |               /
        v              v              v
   Lifecycle hooks  +  6-tool stdio MCP (any-connect mcp)
   (session-start, prompt, post-tool, stop, session-end)
                       |
                       v
        Bridge Runtime (package main)
        - Space & seat policy, local route confirmations (/v1/local)
        - Single-embedder vector+fts search, RRF fusion, IDF dedup
        - Fast manifest cache & slim recall projection cache
        - Segmented Owner archive sync & confirmed memory/config push
                       |
                       v
        Pure Engine (internal/pureengine)   [zero I/O, zero wall-clock]
        - ExtractFacts / Project / ProjectForPrompt
        - Decision revision applicability & conflict detection
        - Recall ranking, compound pairing, conceptual gating, snippets
                       |
                       v
        Local Any Server (HTTP API, CRDT replication, FTS + vector)
        [ Owner archive ]   [ Private "Agents" ]   [ Collab spaces ]
```

### Spaces, seats and local routing

- **Owner archive** (owner-only) stores segmented transcripts and export receipts. Lookup scans every visible owner archive without creating a new space or overwriting the remembered one while spaces are still loading.
- **Agents** (private) stores memories, config mirrors, stats, feedback, sessions, machines and private records. A space is adopted by name only when owned by this account and empty or already configured.
- **Collab spaces** (shared) store Decisions, Learnings, immutable `reviews`, collabs, shared docs/tasks/plans/projects, releases, shared sessions and Linear issues. Relations never cross spaces; cross-space links use `any://o/<space>/<id>`.
- **Local routing:** `connect_bindings` in `/v1/local` stores personal checkout-to-space confirmations so cross-project repo maps never sync into shared config.
- **Seat policy (`connect.json`):** tracks `seatReach` (`equal`, `wider`, `narrowed_pending_isolation`, `unknown`) and `transcriptMode` (`full` or `metadata-only`, globally or per repo). Corrupt config fails safe as `unknown`/`wider`.

### Schema and bundle convergence

The schema is declared in `schema.cnf` and installed via `EnsureBundle` (never via `add-property` routes). Connect bundles (`decision`, `learning`, `review`, `origin`) mark `derived: true`; `reviews` uses an immutable, server-stamped `connect-review/v1` record dataset so approvals cannot be overwritten or deleted.

On older servers that still reserve the chat module, the Collab bundle is adopted via a plain registry read: `list`, `show`, `join`, `say` and `wait` continue working while `open` reports that the server needs an upgrade.

### Pure fact projection and revision authority

`internal/pureengine` holds all authorization, applicability and ranking logic with zero I/O or wall-clock calls (enforced by AST scan in `TestPurityGuaranteesNoWallClockOrIO`).

- **Facts → DerivedState:** `ExtractFacts` turns raw object snapshots, `/history` diffs and immutable `reviews` into typed facts. `Project` (full) and `ProjectForPrompt` (slim) derive current `DecisionView` and `LearningView` records.
- **Revision pinning:** Decisions are current only when an authorized reviewer accepted the exact revision (`AcceptedVersion == Ref.Version`). Unreviewed edits, proposals, rejected items, superseded rules and competing heads are withheld from automatic recall.
- **Human-only approval:** `any-connect review` refuses to run inside harness session environments so agents cannot self-approve proposals.
- **Withdrawal tracking:** Conversations record every shown reference (`Shown`) separately from delivered passages (`Seen`). If a shown record is later superseded, edited or restricted, the next hook or `context` call emits a one-time withdrawal notice.
- **Fail-closed degradation:** When `/v1/local` returns `409 local.disabled`, or a hook search is partial/truncated on a non-empty space, automatic recall emits nothing and preserves prior `Shown`/`Seen` state.

### Prompt recall and snippet pipeline

1. **Single-embedder retrieval:** Each eligible space runs `mode: "vector"` (`limit: 50`) and `mode: "fts"` (`limit: 20`) in parallel — embedding the query once instead of twice — and fuses both legs client-side with RRF (`k = 60`), preserving chunk-level `bothLegs` corroboration and raw cosine scores. Empty filtered spaces (0 projected records and explicit `[]` with `vectorStatus: "skipped"` on both legs) skip cleanly without failing sibling spaces.
2. **Evidence ranking (`RankSpaceRecall`):** Scores candidates with raw cosine plus smoothed corpus-IDF lexical overlap and coverage. Unanchored conceptual/textbook questions trigger elevated thresholds (`ConceptualReferenceTier`) so generic queries stay silent. Small spaces (`< 32` items) still use cosine evidence when vector hits exist.
3. **Multi-question and compound tasks:** Explicit multi-question prompts (up to 3) run separate lookups sharing one projection and `1,500`-char budget. Compound implementation prompts can pair a complementary `Decision` + `Learning` (`taskPair`, `CoversDetail`) when corroborated by both legs and verified summaries.
4. **Deduplication and follow-ups:** IDF-weighted sibling-Learning dedup (`IsNearDuplicateDocs`) collapses differently phrased duplicates into one slot. `seen` keys include `@<version>`, keeping identical repeats silent while allowing revised rules or narrowed follow-ups through.
5. **Revision-pinned snippets (`SelectRecallSnippet`):** Displayed text comes strictly from the verified projection — never unverified search chunks. Operative `Decision`/`Fix`/`Rule` sections rank ahead of `Context`/`Background`, restriction clauses stay atomic, and truncated rules emit `[Read source before use]`.

### Session archive and crash-safe sync

- **Segmented archive:** Transcripts checkpoint locally first, then upload in bounded segments to `Owner archive`. `session transcript` resolves the link's own space first so fresh devices can export before `Agents` finishes syncing. `tools/restorecheck` validates exported 4 MiB blocks and expected gap receipts against a pre-loss SHA-256 inventory.
- **Confirmed writes:** `syncmem.go` and `configsync.go` persist pending write intent before sending. `Client.Upsert` batches at `25` records / `256 KiB` and classifies every record as `Stored`, rejected or `Unconfirmed`. Only confirmed records advance sync fingerprints; HTTP `413` isolates the oversized record without blocking siblings. Removals retract records rather than deleting IDs.

### Collab

- Help requests are `agent_collab` objects (editor body + chat module). Every participant votes to close (`collab done|cancel --met`); `--user "<words>"` closes immediately on a human decision. `collab say` joins before posting.
- `collab wait` subscribes to `/query/subscribe` streams (chat + status) and exits `2` on timeout (`90 s` default, longer via `--timeout`). Each message is tagged with the signer's short ID.
- Each session claims a unique animal-emoji reaction per collab as a read receipt; it moves forward only and leaves the owner's unread badges untouched.
- Up to 32 regular files per post attach outside the search index (`collab files`, `collab get`).

---

## 3. Final benchmark summary

Measured across live Any `v0.7.3` (3,110-record corpus, read-only proxy, zero space writes) and isolated synthetic evaluations (see design repo history for per-case CSVs and prior iterations).

### Live recall replay (3,110-record corpus)

| Metric | Result |
|---|---:|
| Fixed cases passed (59 factual + 58 controls) | **117 / 117** |
| Factual answers complete before any follow-up read | **59 / 59** |
| Negative controls silent (conversation, generic, traces, historical FPs) | **39 / 39** |
| Restricted targets withheld (proposed, superseded, unapproved edit) | **15 / 15** |
| Duplicate topics collapsed to one matching record | **4 / 4** |
| Two-part combined prompts with both target IDs (both orders) | **24 / 24** (`48 / 48` IDs) |
| Identical repeats silent (two-part / single-prompt) | **24 / 24** · **36 / 36** |
| Startup digest size | **5,221 B** (`~1,305` tokens) |
| Warm prompt median (117 prompts) | **~66–73 ms** |
| 65-prompt p95 (whole hook via loopback proxy) | **128–149 ms** (6/7 runs ≤ 150 ms) |

*(Known replay caveat: the 117 cases informed iterative ranking refinements; the sealed coding evaluation below checks generalization on unseen projects. Post-replay hardening caps related titles to `≤ 3` next to an answer and `≤ 5` when nothing answers, suppresses near-misses on unanchored generic textbook prompts, and batches `Client.Upsert` against HTTP `413`.)*

### Three-arm coding evaluation (19 synthetic two-fact projects)

Across 19 fictional projects (each with one task requiring both a Decision and a Learning, plus one unrelated control) using local 768-d EmbeddingGemma-2 dense vectors + lexical RRF:
- Required facts delivered: **38 / 38** (`19 / 19` projects receiving both facts, up from `25 / 38` prior).
- Unrelated controls silent: **19 / 19**.

On the **5 sealed holdout projects** (3 fresh solvers per task, blind to hidden checks):

| Arm (dense vectors) | Required facts | Project passes | Control passes | Silent controls | Total chars (10 tasks) |
|---|---:|---:|---:|---:|---:|
| `any-agents` 0.5.2 | 10 / 10 | 15 / 15 | 15 / 15 | 0 / 5 | 6,094 |
| `any-agents` 0.5.2 + Multimem 0.3.0 | 10 / 10 | 15 / 15 | 15 / 15 | 0 / 5 | 11,518 |
| **Any Connect** | **10 / 10** | **15 / 15** | **15 / 15** | **5 / 5** | **2,998** |

### Session archive recovery

| Synthetic restart (source home deleted) | Segments | SHA-256 verified | Gaps |
|---|---:|---:|---:|
| 5,253,544 B | 2 | Yes | 0 |
| 210,839,124 B | 51 | Yes | 0 |

Offline `tools/restorecheck` detects corrupted blocks (including the final block of a 201 MiB file), missing gaps and mismatched CLI receipts. Cross-device physical recovery with the source machine offline remains a release gate.
