# Portable state store contract

The persistence half of [portable artifact actions](portable-artifact-actions.md):
revision-controlled, atomic state commits for the portable (v2) artifacts, and the
schema and Go interfaces every other part of the feature builds on.

Owned by `internal/store` (ticket mct-ioe4, Opus B4/B5). This document is the contract
for the workers building the API routes, the parent-page transport, the artifact
runtime, the headless worker and the export path. It is written before the code so it
can be built against; the identifiers below are the identifiers in the package.

## 1. What the store owns, and what it does not

The store owns: the artifact's protocol level, the opaque state revision, the atomic
commit transaction (revision check + state change + operation receipt), the limits and
the permission check that resolves whose rows a commit touches.

The store does not: execute artifact JavaScript, validate action schemas, decide which
action versions are still valid, or notify anyone. Those are the runner's, the API's
and the parent page's jobs. `CommitPortableState` returns only after `COMMIT`.

## 2. Activating an artifact: v2 script detection

An artifact is *portable* when its current source declares the v2 protocol. Detection
is one rule:

> A `<script>` element carrying a `data-exhibit-protocol` attribute whose value parses
> as an integer greater than or equal to `2`.

The declaring manifest looks like this and is the only thing the store reads:

```html
<script type="application/exhibit-actions+json" data-exhibit-protocol="2">
{"protocol":2,"artifact":"run-tracker","actions":[…]}
</script>
```

`data-exhibit-protocol` is the detection attribute because it is cheap, unambiguous and
independent of the manifest payload (which the runtime parses separately). Detection
ignores every other element, ignores our own preamble, and treats unparseable markup as
legacy. Levels are forward-compatible: `3` activates exactly as `2` does. The store
never parses the manifest body.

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

-- Committed operation receipts, for retry safety.
CREATE TABLE artifact_state_operations (
    artifact_id  TEXT    NOT NULL,
    user_id      INTEGER NOT NULL,
    operation_id TEXT    NOT NULL,
    action_hash  TEXT    NOT NULL,
    revision     INTEGER NOT NULL,
    created_at   DATETIME NOT NULL DEFAULT (datetime('now')),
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

Consequently every existing mutation path is covered with no Go change:
`SetState`/`DeleteState`/`ClearState`, the `…AsViewer` delegates, versioned frame writes
(`mutateVersionedState`), `ImportState`, `RestoreVersion`, `ClearConnectionData`,
duplication, relay schedules and inspector edits. `DeleteAccount` additionally removes
the deleted user's revision and operation rows (state rows on *other* owners' artifacts
go through migration 014's trigger, which bumps first).

No backfill is needed: a pre-059 artifact's state reads as revision `"0"` and its first
write becomes `"1"`.

## 4. Interfaces (`store.StateStore`)

```go
// PortableState is one viewer's saved state at the revision it was read at.
type PortableState struct {
    ArtifactID string
    Protocol   int               // the artifact's current portable_protocol
    Revision   string            // opaque; StateRevisionInitial for state never written
    State      map[string]string // never nil
}

// PortableStateCommit is one action's effect on one viewer's state.
type PortableStateCommit struct {
    ExpectedRevision string            // exactly the token ReadPortableState returned
    OperationID      string            // the action's own id; the retry key
    ActionHash       string            // binds the receipt to the action implementation
    Set              map[string]string // keys to write
    Delete           []string          // keys to remove
}

type PortableCommitResult struct {
    Revision string // the revision after this commit
    Replayed bool   // true: already committed, nothing was applied now
}

func (s *SQLiteStore) ReadPortableState(ctx context.Context, viewerID ViewerID, artifactID string) (*PortableState, error)
func (s *SQLiteStore) CommitPortableState(ctx context.Context, viewerID ViewerID, artifactID string, c PortableStateCommit) (*PortableCommitResult, error)

const StateRevisionInitial = "0"
```

Both methods are on `StateStore`, so they are reachable from `store.Store`, the API's
composite store and the headless worker's store handle.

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

### Committing

In one transaction:

1. Resolve the artifact and principal (`ErrNotFound` if unreadable).
2. Refuse unless `PortableActionsEnabled(protocol)`: `ErrPortableProtocolInactive`.
   This is what keeps agent writes off legacy artifacts, where a legacy client can
   still overwrite state unconditionally.
3. Validate the commit (`ErrInvalidStateCommit`): a non-empty `ExpectedRevision`,
   `OperationID` and `ActionHash`; bounded key/value sizes; no key in both `Set` and
   `Delete`; the resulting state within the quota (below). An empty `ExpectedRevision`
   is refused rather than read as "unconditional" — an unconditional write has no
   portable spelling.
4. Look up the receipt for `(artifact, principal, OperationID)`:
   - same `ActionHash` → return the recorded revision with `Replayed: true`;
   - different `ActionHash` → `ErrStateOperationReused`.
   A replay changes nothing, not even the revision.
5. Compare `ExpectedRevision` with the current revision; a mismatch is
   `*StateConflictError` (see §5).
6. Apply every `Set` as an upsert and every `Delete` as a delete. A commit that
   touches no key still advances the revision, so a receipt always names a real
   revision.
7. Record the receipt at the new revision and prune the principal's receipts to the
   newest `MaxPortableOperationReceipts`.
8. `COMMIT`, then return the new revision.

Limits (`ErrInvalidStateCommit` when exceeded):

| Limit | Value |
|---|---|
| keys one viewer's state may hold | `MaxPortableStateKeys` = 10000 (`MaxImportedStateKeys`) |
| bytes in one key | `MaxPortableStateKeyBytes` = 512 |
| bytes in one value | `MaxPortableStateValueBytes` = 256 KiB |
| bytes across one viewer's state | `MaxPortableStateBytes` = 8 MiB |
| bytes in an operation id / action hash | 200 each |
| retained receipts per principal | `MaxPortableOperationReceipts` = 256 |

Key and value bounds are checked on the keys the commit names; the two totals are
checked after applying, and a violation rolls the whole commit back.

### Errors

```go
var ErrPortableProtocolInactive = errors.New(…)
var ErrInvalidStateCommit       = errors.New(…)
var ErrStateOperationReused     = errors.New(…)
var ErrStateConflict            = errors.New(…)

type StateConflictError struct{ Expected, Current string } // errors.Is(err, ErrStateConflict)
```

The shipped mapping (`internal/api/portable_state.go`) is: conflict and reused
operation id and inactive protocol → 409, each with a machine-readable `code`
(`state_conflict`, `operation_reused`, `artifact_not_portable`); invalid commit → 400;
`ErrNotFound` → 404.

## 5. Revisions

- Opaque decimal strings. Clients compare for equality against the value
  `ReadPortableState` returned; they do not add, parse or order them. `"0"` is the
  state that was never written, and is a legal expectation.
- Every state change advances the revision — including legacy writes, imports,
  restores, clears and deletes. A revision is therefore invalidated by *any* writer,
  which is the whole point: an unconditional legacy write makes the next portable
  commit conflict instead of silently losing it.
- The revision is per (artifact, state principal), not per artifact. Two viewers with
  private state do not invalidate each other; two viewers of a shared artifact are one
  board and do.
- `StateConflictError.Expected` is what the caller sent and `.Current` is the store's
  now. The caller refetches (`ReadPortableState`) and rebases, reusing the same
  `OperationID` when it re-sends: a commit that did land before the lost response
  replays as `Replayed: true` instead of applying twice.

## 6. Out of scope here

- SSE/transport notification of a new revision (parent page, ticket mct-ioe4 §"live
  collaboration").
- Rebase/replay policy: which actions auto-replay, and what happens to pending
  operations from an older action version. The store provides the revision check and
  the receipt; the frame/worker decides.
- Content-version ("source changed") checking: a portable commit is not conditional on
  the artifact's head version, only on the state revision. The runner rejects stale
  action versions before it invokes a handler.
- Legacy state routes and the storage shim: unchanged. Their writes bump the revision
  through the triggers; they never read it.
