# Portable state store contract

The persistence half of [portable artifact actions](portable-artifact-actions.md):
revision-controlled, atomic state commits for the portable (v2) artifacts, and the
schema and Go interfaces every other part of the feature builds on.

Owned by `internal/store` (ticket mct-ioe4, Opus B4/B5). This document is the contract
for the workers building the API routes, the parent-page transport, the artifact
runtime, the headless worker and the export path. It is written before the code so it
can be built against; the identifiers below are the identifiers in the package.

## 1. What the store owns, and what it does not

The store owns: the artifact's protocol level, the opaque state revision and the source
revision an action was resolved from, the atomic commit transaction (source pin +
receipt + revision check + state change), the refusal of an unconditional viewer write on
a portable artifact, the limits, and the permission check that resolves whose rows a
commit touches.

The store does not: execute artifact JavaScript, validate action schemas, decide which
action versions are still valid, or notify anyone. Those are the runner's, the API's
and the parent page's jobs. `CommitPortableState` returns only after `COMMIT`.

## 2. Activating an artifact: v2 script detection

Saving an artifact with a valid Exhibit portable manifest activates revision-controlled persistence. Explicit protocol markers on script elements are also recognized. The format implementation parses the manifest once per detection so the browser package and storage agree about the tracker's declaration.

```go
const (
    PortableProtocolLegacy = 0 // absent marker: legacy artifact, no agent commits
    PortableProtocolV2     = 2 // first portable protocol
)

// DetectPortableProtocol reports the protocol level an artifact source declares.
func DetectPortableProtocol(source string) int

// PortableActionsEnabled reports whether a protocol level accepts commits.
func PortableActionsEnabled(protocol int) bool // protocol >= PortableProtocolV2
```

The level is stored per artifact (`artifacts.portable_protocol`) and per version
(`artifact_versions.portable_protocol`), because the head is a version: a restore puts
back the level of the code it restores. `Artifact.PortableProtocol` and
`Version.PortableProtocol` are readable in JSON (`portable_protocol`).

**API wiring (outside `internal/store`).** Two call sites set it; both already hold the
body text:

```go
a.PortableProtocol = store.DetectPortableProtocol(req.Body)      // ingest (POST /api/artifacts)
change.PortableProtocol = &level                                 // body change (PATCH body, agent edit)
replacement.PortableProtocol = &level                            // body-changing refetch (ArtifactSnapshot)
```

The three sites are `createArtifact` (`internal/api/artifacts.go`), the editor's save and
an agent edit (`internal/api/versions.go`), and `storeRefetchedSnapshot`
(`internal/api/refetch.go`). A widget-only version change leaves
`VersionChange.PortableProtocol` nil and inherits the head's level, and so does a refetch
that collected no new body. Duplication copies it with the body; restoring re-reads it
from the restored version.

## 3. Schema (migration 059)

```sql
ALTER TABLE artifacts ADD COLUMN portable_protocol INTEGER NOT NULL DEFAULT 0;
ALTER TABLE artifact_versions ADD COLUMN portable_protocol INTEGER NOT NULL DEFAULT 0;

-- One row per (artifact, state principal). The revision is a per-principal counter,
-- exposed to callers as an opaque decimal string. No row means revision "0".
CREATE TABLE artifact_state_revisions (
    artifact_id TEXT    NOT NULL,
    user_id     INTEGER NOT NULL,
    revision    INTEGER NOT NULL,
    updated_at  DATETIME NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (artifact_id, user_id)
);

-- Committed operation receipts, for retry safety and replayed results.
CREATE TABLE artifact_state_operations (
    artifact_id         TEXT     NOT NULL,
    user_id             INTEGER  NOT NULL,
    operation_id        TEXT     NOT NULL,
    action_hash         TEXT     NOT NULL, -- which action implementation
    request_fingerprint TEXT     NOT NULL, -- sha256 of action + keys/values it named
    revision            INTEGER  NOT NULL, -- the revision this operation produced
    result              TEXT     NOT NULL DEFAULT '', -- the action's own answer
    retired_at          DATETIME,          -- set when the result is aged out (tombstone)
    created_at          DATETIME NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (artifact_id, user_id, operation_id)
);
```

`user_id` is the **state principal**: the viewer, or the artifact's owner when
`share_state_mode = 'shared'`. It is `artifact_state.user_id`, resolved by
`Artifact.StatePrincipal` — the same value the state rows are keyed by.

**Mandatory writer coverage.** The revision advances in SQL triggers, not in Go, so
every writer advances it and a future writer cannot forget:

- `AFTER INSERT`, `AFTER UPDATE` and `AFTER DELETE` on `artifact_state` upsert
  `artifact_state_revisions.revision = revision + 1` for `(NEW/OLD.artifact_id,
  NEW/OLD.user_id)`. The insert creates the row at 1. The triggers skip an artifact row
  that no longer exists, which is what a delete cascade looks like from inside.
- `AFTER DELETE ON artifacts` removes that artifact's revision and operation rows.

The triggers are the *second* half of the contract, not the guard. Every writer that
still writes state advances the revision, so an outstanding commit is invalidated by
whichever of them ran — `ImportState`, `RestoreVersion`, `ClearConnectionData`,
duplication, and the legacy viewer paths below while they run on a legacy artifact.
`DeleteAccount` additionally removes the deleted user's revision and operation rows
(state rows on *other* owners' artifacts go through migration 014's trigger, which bumps
first).

**Unconditional viewer writes are refused on a portable artifact (§6).** A trigger that
bumps the revision *after* a stale write has already overwritten a committed action is
too late: the action is gone. So `SetState`/`DeleteState`/`ClearState`, their `…AsViewer`
delegates (the frame's `PUT`/`DELETE /state`, a raw agent `PUT`/`DELETE`) and
`mutateVersionedState` (the storage shim's `X-Exhibit-Version` path) re-read
`artifacts.portable_protocol` **inside their own write transaction** and return
`ErrPortableCommitRequired` when it is active. A protocol change between a handler's read
and the write therefore cannot slip an unconditional write through.

Explicit maintenance writes stay allowed, because they are somebody deliberately
replacing state rather than a client replaying what it last saw: `ImportState` (owner
confirms), `RestoreVersion`, `ClearConnectionData`, duplication. Relay schedules are a
viewer write and are refused; the API declines to create one on a portable artifact.

No backfill is needed: a pre-059 artifact's state reads as revision `"0"` and its first
write becomes `"1"`.

## 4. Interfaces (`store.StateStore`)

```go
// PortableState is one viewer's saved state at the revision it was read at.
type PortableState struct {
    ArtifactID     string
    Protocol       int               // the artifact's current portable_protocol
    Revision       string            // opaque; StateRevisionInitial for state never written
    SourceRevision string            // the source this snapshot was read at (a content hash)
    State          map[string]string // never nil
}

// PortableStateCommit is one action's effect on one viewer's state.
type PortableStateCommit struct {
    ExpectedRevision       string            // exactly the token ReadPortableState returned
    ExpectedSourceRevision string            // pin the source the action was resolved from; "" = unpinned
    OperationID            string            // the command's own id; the retry key
    ActionHash             string            // binds the receipt to the action implementation
    CommandFingerprint     string            // the command's identity, when the caller can name one
    Set                    map[string]string // keys to write
    Delete                 []string          // keys to remove
    Result                 string            // the action's own answer, persisted for replay
}

type PortableCommitResult struct {
    Revision string // the revision after this commit
    Replayed bool   // true: already committed, nothing was applied now
    Result   string // the recorded result (empty on a retired receipt)
    Retired  bool   // true: replayed from a receipt past the live window; result is gone
}

// PortableOperation is one committed command, as its receipt records it.
type PortableOperation struct {
    CommandFingerprint string // the identity the commit bound; compare, never parse
    Revision           string // the revision that commit produced
    Result             string // empty on a retired receipt
    Retired            bool
}

func (s *SQLiteStore) ReadPortableState(ctx context.Context, viewerID ViewerID, artifactID string) (*PortableState, error)
func (s *SQLiteStore) ReadPortableOperation(ctx context.Context, viewerID ViewerID, artifactID, operationID string) (*PortableOperation, error)
func (s *SQLiteStore) CommitPortableState(ctx context.Context, viewerID ViewerID, artifactID string, c PortableStateCommit) (*PortableCommitResult, error)

const StateRevisionInitial = "0"
```

All three methods are on `StateStore`, so they are reachable from `store.Store`, the
API's composite store and the headless worker's store handle.

### Permission and principal

One principal, like `GetStateAsViewer`: the viewer. Authorization is the same
`readableByViewer` predicate (owner, or an artifact a grant names them on), and the rows
are the viewer's own — or the owner's under `share_state_mode = 'shared'`. A caller
cannot name a target principal, so it cannot write as somebody else. An artifact the
viewer cannot read is `ErrNotFound` for both methods, exactly like a missing id.

Agent surfaces keep their existing extra rule at the API layer (an agent principal must
*own* the artifact); the store is not the place that decides whether an agent is
allowed to act on a shared library artifact, and this interface does not widen that.

### Reading

`ReadPortableState` reads the revision and the rows in one read transaction, so the
returned pair is consistent. It does not care whether the artifact is activated: a
legacy artifact reads with `Protocol == 0` and callers may use that to decide what to
offer. It is not a new read surface for legacy documents — `GetState`/`GetStateAsViewer`
keep working unchanged.

`ReadPortableOperation` is the receipt read: what one operation id already committed, or
`nil` when it has not. It exists because a *retry* cannot be answered by re-running the
handler — that reads the state as it is now, resolves the handler out of the source as
it is now, and can refuse or decide something else — so an executor asks for the receipt
first and answers from it without executing anything. It is the same record the commit
checks, scoped to the same principal, and it answers regardless of the protocol, the
source or the revision the artifact is at now: none of those unmake a command that
landed.

### Committing

In one transaction:

1. Resolve the artifact and principal (`ErrNotFound` if unreadable). This is also where
   the source revision the pin is compared against comes from.
2. Look up the receipt for `(artifact, principal, OperationID)` — first, because it is
   the answer to a retry and applies nothing:
   - same request fingerprint, and — for a commit that names no `CommandFingerprint` —
     the same `ActionHash` → return the recorded revision, result and `Replayed: true`
     (plus `Retired: true` and no result when the receipt is a tombstone, §4.1);
   - anything else → `ErrStateOperationReused`.
   A replay changes nothing, not even the revision.
3. Refuse unless `PortableActionsEnabled(protocol)`: `ErrPortableProtocolInactive`.
   This is what keeps agent writes off legacy artifacts, where a legacy client can
   still overwrite state unconditionally.
4. If `ExpectedSourceRevision` is non-empty and differs from the artifact's current
   source revision → `ErrSourceChanged`. The state revision cannot see a body edit, and
   an action resolved out of replaced code is a different action.
5. Validate the commit (`ErrInvalidStateCommit`): a non-empty `ExpectedRevision`,
   `OperationID` and `ActionHash`; bounded key/value/result sizes; no key in both `Set`
   and `Delete`. An empty `ExpectedRevision` is refused rather than read as
   "unconditional" — an unconditional write has no portable spelling.
6. Compare `ExpectedRevision` with the current revision; a mismatch is
   `*StateConflictError` (see §5). The resulting state must also be within the quota
   (below).
7. Apply every `Set` as an upsert and every `Delete` as a delete. A commit that
   touches no key still advances the revision, so a receipt always names a real
   revision.
8. Record the receipt — action hash, request fingerprint, revision, result — and run the
   retention ladder (§4.1).
9. `COMMIT`, then return the new revision and the result.

### Request fingerprint and result

`request_fingerprint` is the commit's identity, and which identity it is depends on what
the caller can name.

- A commit that names a `CommandFingerprint` stores it verbatim. That is the agent path:
  the caller knows the action, the arguments, the day and any version it pinned, none of
  which the artifact can change, so a retry is the *same command* however the state, the
  source or a concurrent duplicate has moved on. A racing duplicate whose handler run
  produced a different document still replays — the keys a command writes are its
  effect, not what it asked for.
- A commit that names none (a browser frame, whose arguments its own runtime already
  consumed) fingerprints `sha256` over the action hash and the exact `Set`/`Delete` the
  commit names (map keys sorted by `encoding/json`, the delete list sorted explicitly).
  For a frame the output *is* the only statement of what was asked for.

Both deliberately **exclude** `ExpectedRevision`: a caller whose acknowledgement was lost
refetches, rebases and re-sends the same operation under the same id, and that retry has
to replay rather than conflict. "Same id, different command" is a used id and is refused
(`ErrStateOperationReused`) — answering it as "already done" would drop a real command,
and applying it would break the idempotency the id promises.

`Result` is the action's own answer (the generated run id, the resolved date, whatever
the caller must report). The store never parses it; it persists it with the receipt and
returns it verbatim on a replay, so "preserve the result across retries" is a property of
the commit rather than of the caller keeping a variable in step.

### 4.1 Receipt retention: retirement, not deletion

A deleted receipt is worse than a missing one: a late retry would read as a fresh
command and could re-add state a later commit removed ("resurrect a deleted run"). So
receipts expire in two tiers:

| Tier | Bound | Kept | What a commit with that id gets |
|---|---|---|---|
| live | newest `MaxPortableOperationReceipts` = 256 | identity + revision + result | `Replayed: true` with the recorded result |
| retired (tombstone) | newest `MaxPortableOperationTombstones` = 4096 | identity + revision, result cleared | `Replayed: true`, `Retired: true`, no result — and nothing is applied |
| forgotten | past both bounds | nothing | treated as a new operation; only the revision check remains |

A `Retired` replay's revision is the one that original commit produced, so it is
historical by definition — a caller that needs to commit again refetches rather than
reusing it.

Retirement happens inside the committing transaction, immediately after the new receipt
is written. `rowid` orders both tiers (insertion order; `created_at` is second-resolution).
The outer bound is documented rather than eliminated: past 4096 retired receipts for one
principal on one artifact we cannot recognise an id, which is why a caller **re-issuing a
decision mints a new operation id** and a caller **retrying re-sends the original request
unchanged**.

Limits (`ErrInvalidStateCommit` when exceeded):

| Limit | Value |
|---|---|
| keys one viewer's state may hold | `MaxPortableStateKeys` = 10000 (`MaxImportedStateKeys`) |
| bytes in one key | `MaxPortableStateKeyBytes` = 512 |
| bytes in one value | `MaxPortableStateValueBytes` = 256 KiB |
| bytes across one viewer's state | `MaxPortableStateBytes` = 8 MiB |
| bytes in an operation id / action hash | 200 each |
| bytes in a persisted action result | `MaxPortableOperationResultBytes` = 64 KiB |
| live receipts per principal | `MaxPortableOperationReceipts` = 256 |
| retired receipts per principal | `MaxPortableOperationTombstones` = 4096 |

Key and value bounds are checked on the keys the commit names; the two totals are
checked after applying, and a violation rolls the whole commit back.

### Errors

```go
var ErrPortableProtocolInactive = errors.New(…) // commit on a legacy artifact
var ErrPortableCommitRequired   = errors.New(…) // legacy write on a portable artifact
var ErrInvalidStateCommit       = errors.New(…)
var ErrStateOperationReused     = errors.New(…)
var ErrStateConflict            = errors.New(…)
var ErrSourceChanged            = errors.New(…) // the shared content-precondition error
type StateConflictError struct{ Expected, Current string } // errors.Is(err, ErrStateConflict)
```

The shipped mapping (`internal/api/portable_state.go`, and `writeArtifactError` for the
legacy state routes) is:

| Store answer | HTTP | `code` |
|---|---|---|
| `*StateConflictError` | 409 | `state_conflict` (`expected`, `current`) |
| `ErrStateOperationReused` | 409 | `operation_reused` |
| `ErrSourceChanged` | 409 | `source_conflict` (`resource: source`) |
| `ErrPortableProtocolInactive` | 409 | `artifact_not_portable` |
| `ErrPortableCommitRequired` | 428 | `state_commit_required` (`resource: state`, `portable_state` URL) |
| `ErrInvalidStateCommit` | 400 | `invalid_commit` |
| `ErrNotFound` | 404 | — |

428 rather than 409 for `ErrPortableCommitRequired`: the request is not in conflict with
anything it named — it named nothing — and what is missing is a precondition. The body
carries the relative URL of the revisioned route, because a client that only learns
"refused" would retry the same unconditional write.

## 5. Revisions

- Opaque decimal strings. Clients compare for equality against the value
  `ReadPortableState` returned; they do not add, parse or order them. `"0"` is the
  state that was never written, and is a legal expectation.
- Every state change advances the revision — including maintenance writes (imports,
  restores, cleared connection data, duplication) and the legacy viewer writes while they
  run on a legacy artifact. A revision is therefore invalidated by *any* writer, and the
  maintenance writes are how a deliberate replacement supersedes outstanding commits.
- A legacy *viewer* write never gets that far on a portable artifact: it is refused
  inside its own transaction, because bumping the revision after it overwrote a
  committed action would record a loss, not prevent one (§3).
- `SourceRevision` is a second, independent token: the artifact's content revision at the
  same read (the same token `GET`/`PATCH` content accepts as
  `expected_source_revision`). It changes when the body does, which the state revision
  does not see. A commit that pins it is refused when the source moved, so action code is
  never run against a source it was not resolved from.
- The revision is per (artifact, state principal), not per artifact. Two viewers with
  private state do not invalidate each other; two viewers of a shared artifact are one
  board and do.
- `StateConflictError.Expected` is what the caller sent and `.Current` is the store's
  now. The caller refetches (`ReadPortableState`) and rebases, reusing the same
  `OperationID` when it re-sends: a commit that did land before the lost response
  replays as `Replayed: true` instead of applying twice.

## 6. Unconditional writes

A legacy artifact is exactly what it was: `PUT`/`DELETE /state`, the versioned frame
write, imports, restores and relay schedules all still write it unconditionally, and the
triggers advance a revision nobody there reads.

A portable artifact (protocol ≥ 2) refuses the viewer ones:

| Path | Where the refusal is | Answer |
|---|---|---|
| `PUT /api/artifacts/:id/state` | `SetStateAsViewer` → `SetState`, in its write tx | 428 `state_commit_required` |
| `DELETE /api/artifacts/:id/state` (+ `?key=`) | `DeleteStateAsViewer`/`ClearStateAsViewer` | 428 |
| the same writes carrying `X-Exhibit-Version` | `mutateVersionedState`, in its write tx | 428 (before the generation check) |
| a raw agent `PUT`/`DELETE` of state | the same routes; the agent scope also narrows it | 428 / `actions` only |
| a relay schedule's fetched response | `SetStateAsViewer` from the tick; creation is refused up front | 428 / 409 at creation |
| `ImportState`, `RestoreVersion`, `ClearConnectionData`, duplication | allowed — maintenance writes; they invalidate the revision instead | 2xx |

The 428 body is `{code: "state_commit_required", resource: "state", error, portable_state}`
where `portable_state` is the relative URL to read the revision from. A client that
receives it must stop writing that way and commit through §4.

## 7. For the agent action worker (coordination notes)

The action surface (`internal/api/actions.go`, `GET /actions` and
`POST /actions/{name}`) is built on these rules; this section is what the store promises
it and what it must send.

1. **Read once, then commit against that read.** `ReadPortableState` gives
   `Revision`, `SourceRevision` and the rows. Both tokens come from one read
   transaction.
2. **Send both pins.** `ExpectedRevision: state.Revision` and
   `ExpectedSourceRevision: state.SourceRevision`, the latter being the source the
   handler was resolved from (not whatever the row says when the commit runs). The
   store compares both inside the commit's transaction; a 409 `source_conflict` means
   the code moved and the invocation must be re-resolved, not retried as-is.
3. **Mint one `OperationID` per command, not per attempt.** A retry re-sends the same
   id, the same `Set`, the same `Delete`, the same `ActionHash` and the same `Result`.
   The store then replays the original outcome. A *new* decision (a second "log a run"
   in the same conversation) needs a new id — reusing a retired one is the only way a
   retry can be forgotten.
4. **Put the decision in `Result`.** The generated run id, the resolved date, the
   rounded distance: `Result` is persisted with the receipt and returned on replay.
   Do not recompute it from the replayed state — that is how two attempts at one command
   end up disagreeing.
5. **Read the outcome literally.** `Replayed: true` means "nothing was applied now";
   `Retired: true` means "it landed, the result is no longer retained, nothing was
   applied" — report success without the payload rather than treating it as a fresh
   command. `ErrStateOperationReused` is a bug in the caller (two commands under one id),
   never a retry to absorb.
6. **Raw state writes are not available to agents on a portable artifact.** They are
   refused with 428 (§6). The agent scope allows `actions`, not `portable-state` and not
   a state mutation on a portable artifact, so this is defence in depth rather than the
   only guard.
7. **Do not run a handler against a source you did not pin.** If the artifact's source
   moved between discovery and commit, the commit is refused; running the old handler
   first is wasted work with side effects the caller must not see as done.

## 8. Out of scope here

- SSE/transport notification of a new revision (parent page, ticket mct-ioe4 §"live
  collaboration").
- Rebase/replay policy: which actions auto-replay, and what happens to pending
  operations from an older action version that has no automatic replay. The store
  provides both pins, the receipt and the retirement ladder; the frame/worker decides.
- Which action versions are still valid, argument schemas, and resource limits in the
  runner: the format and `internal/actionworker` own those.
