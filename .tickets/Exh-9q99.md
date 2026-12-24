---
id: Exh-9q99
status: closed
deps: []
links: []
created: 2026-12-22T23:21:47Z
type: feature
priority: 1
assignee: Max Omdal
tags: [store, performance, sqlite]
---
# Stop slow database reads from blocking every other request

OpenSQLite caps its pool at one connection, so every read waits for every other read as well as for writes. One slow gallery listing or search delays sessions, renders and saved data for every account. SQLite in WAL mode allows reads to run beside each other and beside one writer, but the store does not use that.

A one-off benchmark on the dev VM (4 cores, about 2,000 artifacts with 10 KB of synthetic search text each) read saved state while three searches looped. With one connection the median was 42 ms and p95 127 ms. With four it was 0.05 ms and 0.4 ms. Idle reads took 0.04 ms. These figures are indicative, from single runs.

## Design

Keep the existing one-connection pool as the only writer. Add a second pool of four query_only connections for standalone reads, opened after migrations finish.

- Every transaction and write stays on the writer, so write concurrency does not change and there is no new SQLITE_BUSY retry logic. Raising the existing cap instead would let two transactions read the same state and then both try to write.
- A WAL read sees one committed snapshot. A read that starts after a commit sees that commit, which is what makes revoked sessions and grants take effect at once.
- Move only the hot reads: gallery listings and search, sessions, artifact lookup, render reads and saved state. Move others when measurements justify it.
- Reads that decide a write inside the store (ownership checks, state targets for writes) stay on the writer.
- Four connections matches the VM's cores and lets a quick read run beside a slow one on a single shared CPU. It is a constant, not a setting. Look at the pool's WaitCount and WaitDuration before raising it.

Out of scope, each worth its own ticket: indexing the gallery listing, narrowing the full-text update trigger, bounding concurrent large writes, and metrics. This change stops a slow listing from blocking others; it does not make the listing faster.

## Acceptance Criteria

- Hot reads complete while a write transaction is open and while other reads are in progress.
- A read that starts after a commit returns the committed data, including revoked sessions and grants.
- The read pool rejects writes.
- Every write and transaction still uses the single writer connection.
- Both pools close with the store.
- Store tests pass with the race detector, and the full Go suite passes.
- Architecture docs describe the two pools and which one a new query belongs on.


## Notes

**2026-12-23T01:32:10Z**

Implemented with a separate query_only pool of four connections (SQLiteStore.reads). The existing pool is still the only writer.

Reading saved data also opened a write transaction on every call, through RetainSharedConnectionDataPolicies. It now asks the read pool whether the artifact shares its data and has a policy to retain, and takes the writer only then. Shared artifacts with connected data still wait for the writer on each read.

Benchmark, main against this branch, 2,000 artifacts, three searches looping, 200 samples, one run each on the 4-core dev VM: saved-data read median 108 ms to 0.23 ms (p95 235 ms to 0.61 ms); save median 38 ms to 2.6 ms (p95 112 ms to 5.1 ms). Idle saves unchanged at 1.6 ms.

Tests: all 318 store tests pass, with and without the race detector. The race run left the third-party SQLite engine uninstrumented, because migrations otherwise take about 10 s per test; the three new tests also pass fully instrumented. In the full suite two tests fail the same way on main (TestPlatformModeStreamAndTranscriptNameNoModel, TestRealPiThinkingLevelFromEnvironment). TestAgentQuestionsBrowser fails now and then on a busy machine from the race tracked in Exh-x50z.

**2026-12-23T01:58:22Z**

Review round 1 (GPT-6.3-Astra, f9227a84) found that a browser refresh of saved data still waited for the writer. Its policy token makes the server read the artifact's connection grants, each granted account and its daily count. Those three reads now use the read pool; charging the quota is still one atomic write. An HTTP test holds the writer during a refresh and fails if any of the three goes back.

OpenSQLite now refuses paths that are not plain files. In-memory and file: URI databases cannot be shared by two pools the way they are opened here, and nothing in the repo uses them. The pool tests acquire connections with a deadline.

**2026-12-23T02:17:08Z**

Review round 2 (GPT-6.3-Astra, 8013ccdf) found a privacy regression. GetStateAsViewer chose whose rows to read, could wait for the writer, and read the rows afterwards. An owner who switched to private state and saved in between had that private value returned to a recipient. Access, sharing mode and rows now come from one transaction: on the read pool normally, or on the writer together with retaining data policies. That also closes the gap where a first connection grant landed between the policy check and the read. The renderer chose rows from an artifact it had read earlier, so it had the same gap; GetRenderState now applies the current mode as it reads. Both have a regression test that interleaves the private save.

The HTTP refresh test moved to internal/api, because importing that package from internal/store made the migration-versions job need built frontend assets.

**2026-12-23T02:26:45Z**

CodeRabbit found that GetRenderState opened the opposite gap: an owner switching from private to shared mid-render could put connected rows into a page whose protections were chosen without them. GetRenderState now refuses when the sharing mode differs from the artifact row the renderer started from, and the page answers 403 with the existing "access changed" message. Both directions are tested. This replaces the renderer behaviour described in the round 2 note.

Review round 3 has not happened: OpenAI's safety filter blocked the GPT-6.3-Astra request twice.

**2026-12-24T19:07:46Z**

Max approved a one-time exception to the GPT-6.3-Astra review: a fresh Claude security-reviewer agent reviewed 0a80ce73 instead and approved it with no blocking findings. Its smaller findings:

- The common path of the privacy fix, with no data policy, had no test. TestRecipientReadUsesTheSnapshotThatAuthorizedIt now covers it and fails without the read transaction.
- Public links were refused after a mode switch, although they show the owner's rows in either mode. They now render.
- The architecture docs and comments now say when a transaction belongs on the read pool.
- A page can still miss its protections if a first grant or two mode switches land mid-render. main has the same gap; tracked in Exh-u325.

**2026-12-24T19:31:32Z**

The same reviewer approved cf96984b after the fixes above. This last commit only corrects comments and docs, and makes the snapshot test also run the owner's switch before the data policy query.
