# Verify a session restore

## Local regression

Run from the repository root. Allow space for synthetic transcripts over
200 MiB and memory for a full download.

```sh
go test -count=1 -run '^TestSessionSync' .
ANY_CONNECT_TEST_LARGE_SESSION=1 go test -count=1 -timeout 2m -v -run '^TestSessionSyncRestoreAfterRestart$' .
ANY_CONNECT_TEST_LARGE_SESSION=1 go test -count=1 -v ./tools/restorecheck
```

The restart test removes the source home and restarts a loopback archive
from its saved object directory and attachments. A fresh client uses the
Owner archive link with no corresponding Agents page. The small test also
exercises CLI export when run from a human terminal. Leave all harness
identifiers intact. The verifier tests use synthetic files and simulated
CLI output. Neither test establishes independent retention.

## Physical device check

Use an isolated test account and synthetic content. Fix the deadline and
recovery budget in advance. Keep a private evidence log outside Connect.
Run the offline [verifier](../tools/restorecheck) from this repository
on each machine. It reads local files and never invokes the export CLI.

### A · Record what should survive

With full sync enabled and model access disabled, exercise each supported
harness. Include completed, abandoned and resumed sessions, failed calls
and outputs, a final reply and unique markers before and after resuming.
Log harness versions, each revision boundary, capture lag and hook latency.
Repeat with a rotated log, interrupted transfer, divergent branches and a
deliberate exclusion. Keep fault cases separate from intact runs.

Create a private folder `$src`. For each revision, save a frozen copy of
the **original synthetic harness file** as `KEY.jsonl`. Base the inventory
on these originals even if Connect never indexed a session. In
`$src/plan.json`, use one unique key per harness, native ID, branch and
revision. Use lowercase letters, digits, underscores and hyphens for keys,
harness names and device labels. Start each with a letter or digit.

```json
{
  "source": "laptop-a",
  "sessions": [
    {"key":"resumed","harness":"codex","id":"synthetic-1","branch":"main","revision":1},
    {"key":"excluded","harness":"claude","id":"synthetic-2","branch":"main","revision":2,
     "gaps":[{"start":120,"end":180,"reason":"metadata-only"}]}
  ]
}
```

Use the actual ordered, non-overlapping byte exclusions, counting from
zero and excluding the end offset. Each revision needs some permitted
content. Leave out `gaps` for intact cases. Never adjust expectations to
match a failed restore.

```sh
umask 077
go run ./tools/restorecheck inventory "${src:?}/plan.json" "$src" > "$src/inventory.json"
```

Check the count against the original plan. Before shutting down A, put
`inventory.json` in private storage separate from Connect and both test
devices. Save the printed inventory SHA-256 separately in the evidence
log. The inventory contains private identifiers, lengths and hashes of
permitted ranges in blocks of at most 4 MiB.

### Independent storage · Check retention

Record the independent store or admitted third device, manifest identity,
each attachment, verified coverage, validity and time of confirmation.
An upload ID, a synced index or a read served by A is insufficient.
Record when A shuts down. Keep A offline from before B first connects
until after the entire check.

### B · Discover, export and compare

Record independent evidence of B's physical identity and clean start.
Use a fresh device without A's credentials, cache, index or native
harness. Sign in as the same owner. Discover the revisions in Owner
archive **before receiving the inventory**. Record object links, branch
and session identities and searchable markers. Count undiscoverable
sessions as failures even if a known native ID can retrieve them later.

Only now bring over `inventory.json`. Set `inventory` to its path and
`digest` to the SHA-256 saved in the evidence log. Keep the source files
on A. In a **human terminal**, create one new
directory with `umask 077` and `out=$(mktemp -d)`. For each discovered
intact revision set `OWNER_LINK` and `key` using the recorded mapping.
Use relative filenames exactly as shown. Keep the command status and
combined output for each attempt.

```sh
(
  cd "${out:?}" || exit 1
  any-connect session transcript -s "${OWNER_LINK:?}" -o "${key:?}.jsonl" > "$key.log" 2>&1
)
```

For a planned gap, first require strict export to fail and keep that
attempt separately. Repeat with `--allow-partial` in the command above.
Never use partial mode to rescue an intact case. Leave missing exports
absent. Run the comparison even if some exports failed.

```sh
go run ./tools/restorecheck verify "${inventory:?}" "${out:?}" "${digest:?}" laptop-b
```

A mismatch exits nonzero. The verifier checks every planned export,
including the exact CLI report of Owner archive, revision, byte count and
gap positions and reasons. It compares the ordered permitted bytes with
the original block hashes and reports expected partial exports separately.
It rejects identical device labels. Labels and hashes cannot establish
device identity, discovery, authentic export provenance or retention.

Check both markers in owner search. Verify that a project-only agent
cannot find raw content in tools, search, recall, logs or exports. Log
counts by harness, revision and outcome, elapsed time to independent
recovery, retries, peak memory and all failures. Keep acceptance open
if independent retention, owner isolation, discovery or complete
recovery of permitted content remains unverified.
