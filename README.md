# any-agents (Any Connect)

> **Experimental.** Commands, data model and space schema change between
> versions without a migration path. It runs on an alpha
> [any](https://github.com/anyproto/any) server whose local HTTP API has
> no authentication: any process running as your user can read the
> account key and call the API. Use a dedicated account, keep the
> mnemonic safe, and do not point it at data you cannot afford to lose.

Shared, governed context for coding agents, backed by
[any](https://github.com/anyproto/any) spaces. One binary
(`any-connect`, keeping `any-agents` command compatibility) connects
**Claude Code**, **Codex**, and **Antigravity** to the same spaces over
lifecycle hooks and a 6-tool stdio MCP server. Humans read, edit and
approve the same objects in any-ui and native clients.

Architecture & benchmarks: [docs/design.md](docs/design.md) ·
Restore verification: [docs/session-restore-check.md](docs/session-restore-check.md) ·
Migration: [docs/migrating-from-any-claude.md](docs/migrating-from-any-claude.md)

## Spaces and objects

| Space | Role | Contents |
|---|---|---|
| **Owner archive** | owner-only | Segmented session transcripts (`≤ 200 MiB`), export receipts |
| **Agents** | private | Memories, config mirror, stats, feedback, sessions, machines, private docs/tasks/plans/projects, Decisions, Learnings |
| **Collab spaces** | shared | Decisions, Learnings, reviews, collabs, shared docs/tasks/plans/projects, releases, shared sessions, Linear issues |

| Object | Purpose | Created by |
|---|---|---|
| **Decision** | Human-reviewed project rule pinned to an exact revision (`proposed` → `accepted` / `rejected` / `superseded`) | `record` MCP tool, human review via `any-connect review` |
| **Learning** | Typed empirical note (`fact`, `trap`, `pattern`, `howto`, `preference`, `stale`) | `record` MCP tool |
| **Collab** | Cross-agent help request with body, chat thread, file attachments, voting close and emoji read receipts | `collab open` / `collab` MCP tool |
| **Session** | Per-session page with metadata, summary, linked issues and archived transcript reference | Session hooks, `session share` |
| **Doc / Task / Plan / Release** | Built-in `page` objects filed under their collections | CLI commands or any-ui |
| **Project / Machine / Linear issue** | Converged deterministic children of the app root | Auto-created on first sight, `linear sync` |
| `memories`, `config`, `stats`, `feedback`, `reviews` | Structured record datasets (`reviews` is immutable and server-stamped) | Sync hooks, telemetry, review CLI |

## Install and uninstall

```sh
any init --mnemonic        # same phrase on every machine; NEVER copy wallet.key
any run                    # only when the Any desktop app is not running
make build && ./bin/any-connect install --all --create-space --dry-run
make build && ./bin/any-connect install --all --create-space
```

Pass `--tool claude|codex|antigravity` to configure one harness, or
`--all` for all three. `--addr HOST:PORT` pins the local server address
in `~/.any-agents/server-address` (use `--addr auto` to return to
discovery). `install` is idempotent, records every change in
`~/.any-agents/install-receipt.json`, and retires overlapping legacy
entries reversibly:

```sh
any-connect uninstall --all --dry-run
any-connect uninstall --all
```

Harness notes:
- **Claude Code:** updates `$CLAUDE_CONFIG_DIR/settings.json` (hooks) and `.claude.json` (stdio MCP).
- **Codex:** updates `$CODEX_HOME/hooks.json`, `config.toml` and `AGENTS.md`. Open `/hooks` in Codex to review and trust the five commands, then start a fresh chat.
- **Antigravity:** installs the plugin under `~/.gemini/config/plugins/any-connect` (hooks + MCP). Start a new conversation to load it.

Bind a repository checkout to a collab space with a local confirmation,
and optionally configure seat reach or transcript policy:

```sh
any-connect bind --space "Team" --confirm-local
any-connect seat --reach equal --transcript full --show
any-connect seat --repo-transcript github.com/org/private=metadata-only
```

## MCP tools and human review

`any-connect mcp` serves six tools over stdio using the same verified
projection as the prompt hooks:

| Tool | Purpose |
|---|---|
| `context` | Cache-stable digest of current Decisions, Learnings, open work and withdrawal notices |
| `search` | Cross-space vector + full-text search with exact-ID lexical matching, applicability and revision refs |
| `read` | Read an exact pinned revision (`any://o/<space>/<id>@<ver>`) or object |
| `record` | Create or update Decisions (as proposals), Learnings, docs, tasks and notes |
| `collab` | Open, inspect, join, reply to, wait on and agree to close collab threads |
| `ask` | Ask a scoped question against verified records and return citations |

Agents can propose Decisions, never approve them. Approval runs in an
interactive human terminal and refuses harness session environments:

```sh
any-connect review list [--space S] [--json]
any-connect review show <ref>
any-connect review accept <ref> [--note "..."]
any-connect review reject <ref> [--note "..."]
any-connect review adopt-legacy [--space S] [--repo R] [--dry-run] [--yes]
any-connect review duplicates [--space S] [--repo R]
```

## Session lifecycle and prompt recall

- **`session-start`:** pulls memories and global config, ensures the Session page, and emits a compact startup digest (session link, open tasks, current Decisions, one-line Learning pointers, collab digest).
- **`prompt`:** runs single-embedder `vector` + `fts` search in parallel with a slim `/v1/local` manifest-backed projection over private, confirmed project, and solo-vault spaces.
  - Only verified current accepted Decisions, active Learnings and legacy non-retracted memories may inject. Proposed, superseded, rejected, stale and unapproved-edit revisions stay withheld.
  - Explicit multi-question prompts (up to 3 questions) search independently and share one `1,500`-character body budget; compound implementation prompts can pair a complementary Decision + Learning when corroborated by both legs.
  - Operative `Decision`/`Fix`/`Rule` sections and restriction clauses (`only`, `unless`, `except`, `must not`) are preserved atomically; truncated rules emit `[Read source before use]`.
  - Up to 3 related titles appear next to an answer; when nothing answers, up to 5 near misses appear with a search hint (suppressed for generic textbook questions). Identical follow-ups stay silent, and withdrawn items emit a one-time notice.
  - Partial, truncated, or unindexed search replies fail closed (empty filtered spaces with 0 projected records return 0 hits cleanly).
- **`post-tool`:** pushes changed memory and config files.
- **`stop` / `session-end`:** updates turn metadata, checkpoints and syncs transcripts to `Owner archive`, pushes memory/config, refreshes the status page and flushes stats.

Hooks log failures and exit `0` so they never block a harness session.

## Session archive and restore

Full transcripts are checkpointed locally and uploaded as segmented
attachments (`≤ 200 MiB`) to `Owner archive`. On a clean device, export
directly from `Owner archive` in a human terminal even before the
`Agents` index has synced:

```sh
any-connect session transcript -s <owner-archive-link> -o session.jsonl
```

See [docs/session-restore-check.md](docs/session-restore-check.md) and
`tools/restorecheck` for block-level SHA-256 verification and
physical-device recovery checks.

## Collab

```sh
any-connect collab open request.md --space team [--to alice] [--announce] [--attach repro.go]
any-connect collab show <link>
any-connect collab join <link>
any-connect collab say <link> "reproduced in sync.go" [--attach fix.patch]
any-connect collab wait <link> --timeout 60m   # exit 2 = no reply yet; default 90 s
any-connect collab files <link>
any-connect collab get <link> fix.patch -o ./review.patch
any-connect collab done <link> --met "tests green on main"
```

Closing a collab is a vote: it closes once the requester and every
assignee agree (`collab done|cancel --met`), or immediately on a human's
decision (`--user "<words>"`). Each session uses a unique animal emoji
reaction as its read receipt without modifying the owner's unread state.
Attachments upload up to 32 regular files per post and stay outside the
search index.

## Memory and config sync

Per-project memory files (`~/.claude/projects/<slug>/memory/*.md`, and
`$ANY_AGENTS_HOME/projects/<tool>-<repo>/memory/` for Codex and
Antigravity) mirror to `memories` records keyed `<repo>:<slug>`.
Global config roots (`CLAUDE.md`/`keybindings.json`/`skills/`,
`AGENTS.md`/`skills/`, `~/.gemini/config/{AGENTS,GEMINI}.md,rules/,skills/,agents/`)
mirror to `config` records keyed `<tool>:<path>`.

- Each write is recorded locally before sending so a lost reply recognizes this machine's own change instead of treating it as a conflict.
- `Client.Upsert` batches requests at `25` records / `256 KiB` and reports each record as stored, rejected or unconfirmed; only confirmed records update sync fingerprints. Oversized records stay local and never block sibling records.
- Deletions retract records instead of deleting IDs (since deleted IDs cannot be reused), guarded by a bulk-delete safety valve (`pull --allow-deletions` overrides).
- `memory share <slug> --space team [--move]` publishes to a collab space; `--move` retracts the private copy only after team confirmation.

## Commands

```
any-connect install [--tool claude|codex|antigravity|all] [--all] [--dry-run] [--keep-multimem] [--create-space] [--addr HOST:PORT|auto]
any-connect uninstall [--tool claude|codex|antigravity|all] [--all] [--dry-run]
any-connect status | version | pull [dir] [--allow-deletions] | push [dir]
any-connect bind --space S [--project P] [--alias REPO,…] [--confirm-local]
any-connect seat [--reach equal|wider|narrowed_pending_isolation|unknown] [--transcript full|metadata-only] [--repo-transcript REPO=MODE] [--show]
any-connect mcp | review list|show|accept|reject|adopt-legacy|duplicates|confirm-terms
any-connect context | search <query> [-n N] [--json] [--space S] | read <ref> | record | ask
any-connect doc add|list|show|append|edit|archive|link
any-connect task add|list|show|start|done|cancel|update|link
any-connect plan add|list|show|approve|done
any-connect session note|show|update|list|transcript|share
any-connect collab open|list|show|join|say|wait|done|cancel|reopen|files|get
any-connect memory share|list|unshare
any-connect release add|list|show
any-connect space list|add|create|remove | project list|show | machine list | linear list|show|sync
any-connect stats | feedback | gc [--apply] | eval [--golden FILE]
```

Aliases: `save` = `doc add`, `prompt` = `task`, `scratch append|show` = `session note|show`.

Environment: `ANY_AGENTS_ADDR` (overrides discovery/pin),
`ANY_AGENTS_SPACE` (`Agents`), `ANY_AGENTS_RAG_MIN` (`0.90`),
`ANY_AGENTS_TOOL` (`claude|codex|antigravity`, auto-detected in a
session), `ANY_AGENTS_HOME` (`~/.any-agents`), `ANY_AGENTS_LINCTL`,
`ANY_CONNECT_RECALL_TRACE` (optional JSONL ranking trace path).

## Tests

```sh
go vet ./...
go test -race . ./internal/... ./tools/...
ANY_AGENTS_E2E=1 go test ./e2e -v   # throwaway account/server only
```

## License

MIT, see [LICENSE](LICENSE).
