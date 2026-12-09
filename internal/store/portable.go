// Portable (v2) artifact state: revision-controlled, atomic commits.
//
// The problem this file answers is that state has always been last-write-wins.
// A saved tab, an agent acting on last-synced data and a scheduled fetch can all
// write the same key, and the slowest one wins with nothing to notice. Once an
// agent may act on an artifact, that silence becomes data loss: the agent's
// five-mile run disappears under a browser tab that loaded ten minutes ago.
//
// The answer is one opaque revision per (artifact, state principal) and a commit
// that names the revision it was computed from. A commit either applies at that
// exact revision — every key, the operation receipt and the new revision in one
// transaction — or it is refused and the caller refetches. There is no partial
// apply and no merge: general-purpose merging is deliberately out of scope
// (docs/designs/portable-artifact-actions.md §5).
//
// Two kinds of writer therefore exist, and the difference matters:
//
//   - Portable commits (CommitPortableState) name the revision they rebased off,
//     so a stale one is refused instead of applied.
//   - Every other write of the same rows is unconditional by definition — the
//     storage shim, an inspector edit, a relay schedule, a raw agent PUT. On a
//     portable artifact those are refused *inside their own write transaction*
//     (ErrPortableCommitRequired). A trigger that merely bumps the revision
//     afterwards is not enough: by then the portable action the stale writer
//     overwrote is already gone.
//
// Explicit maintenance writes — an import the owner confirmed, a version
// restore, releasing provider data, duplication — are still allowed, because
// they are somebody deliberately replacing state rather than a client replaying
// what it last saw. They advance the revision through the triggers, which is
// what invalidates every outstanding commit.
//
// The revision is advanced by triggers on artifact_state (migration 059), not by
// the Go below, so *every* writer advances it — the storage shim, the inspector,
// an import, a restore, a schedule, or whatever is added next. A writer that
// forgets is not possible; a writer that skips the trigger would also skip the
// state change. The Go here reads and compares; it never bumps on behalf of a
// writer that already did, and bumps only for a commit that touched no key.
//
// docs/designs/portable-store-contract.md is the published contract other
// workers build against; this file is its implementation.
package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/momja/Exhibit/internal/portableactions"
	"golang.org/x/net/html"
)

// Portable protocol levels. A level is what an artifact's source declares, so it
// is a property of the code, not of the data: two artifacts can hold the same
// saved state and only one of them accept agent writes.
const (
	// PortableProtocolLegacy is an artifact that declares no portable protocol.
	// Its state routes are exactly what they were before mct-ioe4.
	PortableProtocolLegacy = 0
	// PortableProtocolV2 is the first protocol an artifact can opt into: a
	// manifest script declaring data-exhibit-protocol="2".
	PortableProtocolV2 = 2
)

// StateRevisionInitial is the revision of state no writer has touched since the
// per-principal revision existed. It is a legal expectation to commit against —
// "I read an artifact with no saved state" is exactly the case an unconditional
// write would silently swallow.
const StateRevisionInitial = "0"

// Limits on one commit and on the state it leaves behind. A portable action runs
// in a sandboxed worker and its result crosses a network boundary, so the store
// refuses an oversized commit rather than discovering it at render time; the
// totals are also what keeps one artifact's saved state from becoming an
// unbounded side channel into the database.
const (
	// MaxPortableStateKeys caps both the keys one commit may name and the keys
	// one principal's state may hold — the same ceiling an import uses, since
	// both are "somebody else's JSON arriving at once".
	MaxPortableStateKeys = MaxImportedStateKeys
	// MaxPortableStateKeyBytes bounds a key. Web Storage keys are identifiers,
	// not payloads; existing legacy keys are unaffected, since only the keys a
	// commit names are checked.
	MaxPortableStateKeyBytes = 512
	// MaxPortableStateValueBytes bounds one value. An action returns ordinary
	// saved state — a run, a list, a serialized board — and a megabyte in one
	// key is not that.
	MaxPortableStateValueBytes = 256 << 10
	// MaxPortableStateBytes bounds everything one principal has saved on one
	// artifact.
	MaxPortableStateBytes = 8 << 20
	// MaxPortableStateOperationIDBytes and MaxPortableStateActionHashBytes keep
	// the receipt's two identifying strings from being a storage channel of
	// their own.
	MaxPortableStateOperationIDBytes = 200
	MaxPortableStateActionHashBytes  = 200
	// MaxPortableOperationReceipts is how many live receipts one principal keeps
	// per artifact. Retries arrive within a session, not a year later, so a
	// bounded recent window is enough to make a lost acknowledgement harmless
	// without growing a table nobody prunes.
	MaxPortableOperationReceipts = 256
	// MaxPortableOperationResultBytes bounds the action result a commit persists
	// for its replay. It is the caller's own output — "logged run r1, 5.0 mi" –
	// not the state it wrote, so it is capped separately and tightly.
	MaxPortableOperationResultBytes = 64 << 10
	// MaxPortableOperationTombstones is how many retired receipts one principal
	// keeps per artifact. A live receipt beyond MaxPortableOperationReceipts is
	// retired rather than deleted: its result is dropped, but its identity
	// (action hash, request fingerprint, revision) is kept, so a late retry is
	// still recognised as an operation that already landed instead of being
	// applied a second time. Retired receipts are the tombstone, and the bound
	// is what stops them being one.
	MaxPortableOperationTombstones = 4096
)

// ErrPortableProtocolInactive refuses a portable commit on an artifact whose
// source declares no portable protocol. It is the store's half of "keep agent
// writes disabled wherever a legacy client can still overwrite participating
// state unconditionally": without a revision-honouring client there is nothing
// for a commit to be safe against.
var ErrPortableProtocolInactive = errors.New("this artifact does not accept portable action commits")

// ErrPortableCommitRequired refuses an unconditional write of state on a
// portable artifact. The mirror image of ErrPortableProtocolInactive: there,
// agent writes are off because the client cannot honour a revision; here, the
// unconditional write is off because the artifact *does* honour one, and a
// client replaying what it last saw would silently undo a committed action.
//
// The refusal is raised inside the write's own transaction, after re-reading the
// artifact's protocol, so a source edit that activates the protocol between a
// caller's read and its write cannot slip an unconditional write past the check.
// Callers answer it with 428 and a pointer to the revisioned route; there is no
// spelling of "just write it" for these rows any more.
var ErrPortableCommitRequired = errors.New("this artifact saves state through revisioned commits; reload it and commit against the revision it reports")

// ErrInvalidStateCommit reports a commit the store will not apply: an empty
// expected revision (which is not an unconditional write), a missing operation
// id or action hash, a key in both Set and Delete, or a size/count over the
// limits above. It is the caller's request that is wrong, so it maps to 400.
var ErrInvalidStateCommit = errors.New("invalid portable state commit")

// ErrStateOperationReused reports an operation id already committed with a
// different action hash. A receipt that matched an unrelated action would let a
// fresh commit be reported as "already done" and silently dropped.
var ErrStateOperationReused = errors.New("that operation id was already committed for a different command")

// ErrStateConflict reports that the state moved on since it was read. It is not
// a failure of the write but the absence of a place to put it; use errors.As
// with *StateConflictError to read the two revisions.
var ErrStateConflict = errors.New("state changed since it was read; refetch and rebase before committing")

// StateConflictError carries the two revisions of a refused commit: what the
// caller expected and what the store holds now. The caller refetches and rebases
// off Current; Expected is there so the failure can be logged and shown without
// guessing.
type StateConflictError struct {
	Expected string
	Current  string
}

func (e *StateConflictError) Error() string {
	return fmt.Sprintf("%s (expected revision %q, current %q)", ErrStateConflict, e.Expected, e.Current)
}

// Is lets errors.Is(err, ErrStateConflict) answer for a refusal that also has
// details to read, so a caller can branch on the class without asserting a type
// it may not care about.
func (e *StateConflictError) Is(target error) bool { return target == ErrStateConflict }

// PortableState is one viewer's saved state, at the revision it was read at.
type PortableState struct {
	ArtifactID string
	// Protocol is the artifact's current portable protocol level. A caller uses
	// it to decide whether to offer agent actions at all — a read succeeds on a
	// legacy artifact, which is how the parent page learns not to.
	Protocol int
	// Revision is opaque: compare it for equality against the revision a commit
	// expects, and never parse or order it other than as the token it is.
	Revision string
	// SourceRevision is the artifact's source revision at the same read — the
	// token Artifact.SourceRevision exposes, which a content edit changes. A
	// caller that resolves actions out of that source puts it in
	// PortableStateCommit.ExpectedSourceRevision, so a commit computed against
	// action code that has since been replaced is refused rather than applied
	// under the old one's rules.
	SourceRevision string
	// State is never nil, so a caller can index it without a nil check.
	State map[string]string
}

// PortableStateCommit is one action's effect on one viewer's state: the keys it
// writes, the keys it removes, and the revision it computed that effect from.
type PortableStateCommit struct {
	// ExpectedRevision is exactly the token ReadPortableState returned — or
	// StateRevisionInitial for an artifact whose state was never written. It is
	// required: an empty string is refused rather than read as "overwrite
	// whatever is there", because an unconditional write is not a portable
	// operation and there is no way to spell one here.
	ExpectedRevision string
	// ExpectedSourceRevision pins the artifact source the action was resolved
	// from — the SourceRevision ReadPortableState returned alongside the
	// revision. Empty means unpinned, which is legal for a browser frame that
	// carries the artifact's own code; an agent invocation resolves handlers out
	// of a source it read earlier and therefore sends it (the action surface
	// does). It is compared in the commit's transaction, so a body edit between
	// the read and the commit cannot slip old action code past it.
	ExpectedSourceRevision string
	// OperationID is the action invocation's own stable id: the retry key. The
	// same id committing twice applies once.
	OperationID string
	// ActionHash identifies the action implementation that produced this commit.
	// It is stored with the receipt so that a reused operation id cannot be read
	// as "already done" by a different action.
	ActionHash string
	// Set writes or overwrites keys; Delete removes them.
	Set    map[string]string
	Delete []string
	// Result is the action's own answer — the run id and distance the caller
	// wants to report ("preserve the result across retries"). It is stored with
	// the receipt and returned verbatim by a replay, so a lost acknowledgement
	// answers with what the first attempt decided instead of recomputing it.
	// It is opaque to the store: not parsed, not indexed, only bounded.
	Result string
	// CommandFingerprint names the command this commit is the effect of, when
	// the caller can name one — an agent invoking a declared action knows the
	// action, the arguments and the day, and those are immutable. It replaces
	// the output-derived identity above, so "the same command again" is decided
	// by what was asked for rather than by what the run happened to produce: a
	// retry after the state moved, or a second caller racing the first, replays
	// the recorded answer instead of failing as a reused id. A browser frame has
	// no such command (its arguments were consumed by its own runtime) and
	// leaves this empty, keeping the output-derived fingerprint.
	CommandFingerprint string
}

// PortableCommitResult reports what a commit did. Revision is the revision after
// it: the one to hold for the next commit, and the one to pass to any reader.
type PortableCommitResult struct {
	Revision string
	// Replayed is true when the operation had already been committed and nothing
	// was applied now. The revision is the one the original commit produced.
	Replayed bool
	// Result is the result the original commit recorded, echoed by a replay. A
	// fresh commit gets its own Result back unchanged, so a caller can answer
	// from the commit rather than from a variable it has to keep in step.
	Result string
	// Retired is true on a replay whose receipt has outlived the live window:
	// the operation landed and was not applied again, but its result is gone.
	// The distinction is what keeps an expired receipt safe — it refuses to
	// resurrect state — while still telling the caller "this already happened".
	// Revision is then the revision that original commit produced, which is
	// historical: refetch before committing anything else against it.
	Retired bool
}

// DetectPortableProtocol reports the portable action protocol level an artifact
// source declares, PortableProtocolLegacy when it declares none.
//
// A valid portable manifest opts into revisioned persistence. Older explicit
// protocol markers are recognized as well.
func DetectPortableProtocol(source string) int {
	if strings.Contains(source, portableactions.ManifestScriptID) {
		if _, found, err := portableactions.Parse(source); found && err == nil {
			return PortableProtocolV2
		}
	}
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		// html.Parse is lenient and essentially never fails on string input; a
		// failure means we cannot read a declaration, which is the legacy answer.
		return PortableProtocolLegacy
	}
	level := PortableProtocolLegacy
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if level >= PortableProtocolV2 {
			return
		}
		if n.Type == html.ElementNode && n.Data == "script" {
			if v := getAttr(n, "data-exhibit-protocol"); v != "" {
				if p, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && p > level {
					level = p
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return level
}

// PortableActionsEnabled reports whether an artifact at this protocol level
// accepts portable commits. One predicate rather than a comparison at each call
// site, for the same reason ValidShareStateMode is a function: the read path and
// the write path must not be able to disagree about whether an artifact is
// portable.
func PortableActionsEnabled(protocol int) bool {
	return protocol >= PortableProtocolV2
}

// normalizePortableProtocol keeps a level the column can hold. A negative level
// is not a protocol, and a caller that computed one has a bug; storing the
// legacy answer keeps it visible in the data as "no protocol" rather than as a
// number no reader expects.
func normalizePortableProtocol(protocol int) int {
	if protocol < PortableProtocolLegacy {
		return PortableProtocolLegacy
	}
	return protocol
}

// refuseLegacyStateWriteTx is the guard every unconditional write of
// artifact_state runs, inside its own transaction, before it touches a row.
//
// It reads the artifact's protocol from the database rather than trusting a
// value a handler resolved a moment earlier, because the race this closes is
// exactly that gap: an artifact is edited to declare the portable protocol
// while a stale frame's write is in flight, and the write — which cannot name a
// revision — would land on top of a committed action. Refusing inside the same
// transaction as the write is what makes the answer true at the moment it
// matters; the trigger that advances the revision afterwards cannot undo an
// overwrite that already happened.
//
// A missing artifact answers nil: the statements that follow already fail or
// no-op for one, and inventing a portable artifact here would answer the wrong
// question.
func refuseLegacyStateWriteTx(ctx context.Context, tx *sql.Tx, artifactID string) error {
	var protocol int
	err := tx.QueryRowContext(ctx, `SELECT portable_protocol FROM artifacts WHERE id = ?`, artifactID).Scan(&protocol)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if PortableActionsEnabled(protocol) {
		return ErrPortableCommitRequired
	}
	return nil
}

// queryRower is the single-row read both a transaction and the pool satisfy, so
// the resolution below is written once and used by the read and the commit.
type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// portableScope is what both portable methods need from the artifact row: whose
// rows this viewer is on, the protocol level its source declares, and the source
// revision that code was read at.
type portableScope struct {
	Principal      ViewerID
	Protocol       int
	SourceRevision string
}

// portableTarget resolves the artifact a viewer is addressing portable state on.
//
// Authorization is readableByViewer, the same predicate GetStateAsViewer uses —
// not ownedArtifact. A viewer who may use a shared artifact may commit its state;
// an artifact they may not reach is ErrNotFound, which is what a nonexistent id
// answers too.
func (s *SQLiteStore) portableTarget(ctx context.Context, q queryRower, viewerID ViewerID, artifactID string) (portableScope, error) {
	var owner int64
	var shareStateMode, sourceBlobID string
	var protocol int
	err := q.QueryRowContext(ctx,
		`SELECT artifacts.owner_id, artifacts.share_state_mode, artifacts.source_blob_id, artifacts.portable_protocol
		   FROM artifacts WHERE artifacts.id = ? AND `+readableByViewer,
		artifactID, int64(viewerID), int64(viewerID)).Scan(&owner, &shareStateMode, &sourceBlobID, &protocol)
	if errors.Is(err, sql.ErrNoRows) {
		return portableScope{}, ErrNotFound
	}
	if err != nil {
		return portableScope{}, err
	}
	a := &Artifact{OwnerID: owner, ShareStateMode: shareStateMode}
	return portableScope{
		Principal:      a.StatePrincipal(viewerID),
		Protocol:       protocol,
		SourceRevision: ContentRevision(sourceBlobID),
	}, nil
}

// stateRevisionTx reads one principal's current revision, StateRevisionInitial
// when no writer has touched it. Inside a transaction it is the value the commit
// below compares against and the value a read reports, so both see one revision.
func stateRevisionTx(ctx context.Context, q queryRower, artifactID string, userID ViewerID) (string, error) {
	var revision int64
	err := q.QueryRowContext(ctx,
		`SELECT COALESCE((SELECT revision FROM artifact_state_revisions
		                    WHERE artifact_id = ? AND user_id = ?), 0)`,
		artifactID, int64(userID)).Scan(&revision)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(revision, 10), nil
}

// ReadPortableState returns one viewer's saved state together with the revision
// it is at, read in one transaction so the two describe the same moment.
//
// The read is allowed on any artifact the viewer may reach, portable or not: a
// legacy artifact answers with Protocol 0, which is how the parent page learns
// that this artifact offers no agent actions rather than having to ask elsewhere.
func (s *SQLiteStore) ReadPortableState(ctx context.Context, viewerID ViewerID, artifactID string) (*PortableState, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	scope, err := s.portableTarget(ctx, tx, viewerID, artifactID)
	if err != nil {
		return nil, err
	}
	revision, err := stateRevisionTx(ctx, tx, artifactID, scope.Principal)
	if err != nil {
		return nil, err
	}
	state, err := stateRowsTx(ctx, tx, artifactID, scope.Principal)
	if err != nil {
		return nil, err
	}
	return &PortableState{
		ArtifactID:     artifactID,
		Protocol:       scope.Protocol,
		Revision:       revision,
		SourceRevision: scope.SourceRevision,
		State:          state,
	}, nil
}

// stateRowsTx reads every key one principal holds on one artifact. The owner
// predicate the owner-scoped methods carry is not needed here: the artifact was
// already authorized by portableTarget, and userID was resolved from that very
// row, so there is no second principal to get wrong.
func stateRowsTx(ctx context.Context, tx *sql.Tx, artifactID string, principal ViewerID) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx,
		`SELECT key, value FROM artifact_state WHERE artifact_id = ? AND user_id = ?`,
		artifactID, int64(principal))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	state := make(map[string]string)
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		state[k] = v
	}
	return state, rows.Err()
}

// CommitPortableState applies one action's change to one viewer's state, at the
// revision it was computed from, atomically.
//
// The transaction is the whole answer to "did that commit land": the source pin,
// the receipt, the revision check, every key change and the revision the triggers
// advance are one COMMIT, so a caller never sees half an action, and a retry of an
// operation that did land replays instead of applying twice. See
// PortableStateCommit for the fields and docs/designs/portable-store-contract.md
// §4 for the sequence.
func (s *SQLiteStore) CommitPortableState(ctx context.Context, viewerID ViewerID, artifactID string, c PortableStateCommit) (*PortableCommitResult, error) {
	if err := validatePortableCommit(c); err != nil {
		return nil, err
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }() // no-op once committed

	scope, err := s.portableTarget(ctx, tx, viewerID, artifactID)
	if err != nil {
		return nil, err
	}

	// A receipt is the retry answer, so it comes before every gate that refuses a
	// *new* commit: a command that landed but whose response was lost must replay
	// even though the state, the source or the protocol has moved on since (the
	// state moved on *because* this operation landed). The lookup applies nothing,
	// so answering it cannot break an invariant the gates protect.
	receipt, recorded, err := operationReceiptTx(ctx, tx, artifactID, scope.Principal, c.OperationID)
	if err != nil {
		return nil, err
	}
	if recorded {
		// The same id for a different command is a reused id, not a retry.
		// Answering "already done" would drop a real command; applying it would
		// break the idempotency the id promises. A command fingerprint *is* the
		// identity, so it decides alone; the action hash only decides for a
		// commit that cannot name its command, where it is the identity.
		if receipt.Fingerprint != portableRequestFingerprint(c) {
			return nil, ErrStateOperationReused
		}
		if c.CommandFingerprint == "" && receipt.ActionHash != c.ActionHash {
			return nil, ErrStateOperationReused
		}
		return &PortableCommitResult{
			Revision: receipt.Revision,
			Replayed: true,
			Result:   receipt.Result,
			Retired:  receipt.Retired,
		}, nil
	}

	if !PortableActionsEnabled(scope.Protocol) {
		return nil, ErrPortableProtocolInactive
	}
	// Pinned at the same moment as the revision: an action resolved out of a
	// source that has since been replaced must not run under the new one's rules.
	if c.ExpectedSourceRevision != "" && c.ExpectedSourceRevision != scope.SourceRevision {
		return nil, fmt.Errorf("%w (expected source revision %q, current %q)",
			ErrSourceChanged, c.ExpectedSourceRevision, scope.SourceRevision)
	}

	current, err := stateRevisionTx(ctx, tx, artifactID, scope.Principal)
	if err != nil {
		return nil, err
	}
	if current != c.ExpectedRevision {
		return nil, &StateConflictError{Expected: c.ExpectedRevision, Current: current}
	}

	if err := applyPortableCommitTx(ctx, tx, artifactID, scope.Principal, c); err != nil {
		return nil, err
	}
	if len(c.Set) == 0 && len(c.Delete) == 0 {
		// Nothing touched artifact_state, so no trigger fired: a commit that names
		// no key still has to leave a new revision behind, both so the receipt
		// records one and so subscribers see the action happened.
		if err := touchStateRevisionTx(ctx, tx, artifactID, scope.Principal); err != nil {
			return nil, err
		}
	}
	if err := enforcePortableStateQuotaTx(ctx, tx, artifactID, scope.Principal); err != nil {
		return nil, err
	}

	revision, err := stateRevisionTx(ctx, tx, artifactID, scope.Principal)
	if err != nil {
		return nil, err
	}
	revisionValue, err := strconv.ParseInt(revision, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("read state revision: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO artifact_state_operations
		     (artifact_id, user_id, operation_id, action_hash, request_fingerprint, revision, result)
		 VALUES (?, ?, ?, ?, ?, ?, ?)`,
		artifactID, int64(scope.Principal), c.OperationID, c.ActionHash,
		portableRequestFingerprint(c), revisionValue, c.Result); err != nil {
		return nil, err
	}
	if err := pruneOperationReceiptsTx(ctx, tx, artifactID, scope.Principal,
		MaxPortableOperationReceipts, MaxPortableOperationTombstones); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &PortableCommitResult{Revision: revision, Result: c.Result}, nil
}

// validatePortableCommit refuses the requests that have no meaning before
// touching the database. Everything here is a property of the commit alone —
// sizes, counts, required identifiers — so a bad commit fails the same way on
// every artifact, and the checks below can assume a well-formed shape.
func validatePortableCommit(c PortableStateCommit) error {
	if c.ExpectedRevision == "" {
		return fmt.Errorf("%w: expected revision is required; read the state and commit against the revision it returned", ErrInvalidStateCommit)
	}
	if len(c.ExpectedSourceRevision) > MaxPortableStateActionHashBytes {
		return fmt.Errorf("%w: expected source revision must be at most %d bytes", ErrInvalidStateCommit, MaxPortableStateActionHashBytes)
	}
	if c.OperationID == "" || len(c.OperationID) > MaxPortableStateOperationIDBytes {
		return fmt.Errorf("%w: operation id is required and must be at most %d bytes", ErrInvalidStateCommit, MaxPortableStateOperationIDBytes)
	}
	if c.ActionHash == "" || len(c.ActionHash) > MaxPortableStateActionHashBytes {
		return fmt.Errorf("%w: action hash is required and must be at most %d bytes", ErrInvalidStateCommit, MaxPortableStateActionHashBytes)
	}
	if len(c.Result) > MaxPortableOperationResultBytes {
		return fmt.Errorf("%w: the action result must be at most %d bytes", ErrInvalidStateCommit, MaxPortableOperationResultBytes)
	}
	if len(c.CommandFingerprint) > MaxPortableStateActionHashBytes {
		return fmt.Errorf("%w: a command fingerprint must be at most %d bytes", ErrInvalidStateCommit, MaxPortableStateActionHashBytes)
	}
	if len(c.Set)+len(c.Delete) > MaxPortableStateKeys {
		return fmt.Errorf("%w: a commit may name at most %d keys", ErrInvalidStateCommit, MaxPortableStateKeys)
	}
	deleted := make(map[string]struct{}, len(c.Delete))
	for _, key := range c.Delete {
		if len(key) > MaxPortableStateKeyBytes {
			return fmt.Errorf("%w: a key may be at most %d bytes", ErrInvalidStateCommit, MaxPortableStateKeyBytes)
		}
		if _, dup := deleted[key]; dup {
			return fmt.Errorf("%w: key %q is deleted twice", ErrInvalidStateCommit, key)
		}
		deleted[key] = struct{}{}
	}
	for key, value := range c.Set {
		if len(key) > MaxPortableStateKeyBytes {
			return fmt.Errorf("%w: a key may be at most %d bytes", ErrInvalidStateCommit, MaxPortableStateKeyBytes)
		}
		if len(value) > MaxPortableStateValueBytes {
			return fmt.Errorf("%w: a value may be at most %d bytes", ErrInvalidStateCommit, MaxPortableStateValueBytes)
		}
		if _, both := deleted[key]; both {
			return fmt.Errorf("%w: key %q is both written and deleted", ErrInvalidStateCommit, key)
		}
	}
	return nil
}

// applyPortableCommitTx performs the key changes. Each branch is the same
// statement the legacy methods use, so a portable commit and a legacy write of
// the same key leave the identical row — only the revision bookkeeping differs,
// and that is the triggers' business.
func applyPortableCommitTx(ctx context.Context, tx *sql.Tx, artifactID string, principal ViewerID, c PortableStateCommit) error {
	for key, value := range c.Set {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO artifact_state (artifact_id, user_id, key, value, updated_at)
			 VALUES (?, ?, ?, ?, datetime('now'))
			 ON CONFLICT(artifact_id, user_id, key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
			artifactID, int64(principal), key, value); err != nil {
			return err
		}
	}
	for _, key := range c.Delete {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM artifact_state WHERE artifact_id = ? AND user_id = ? AND key = ?`,
			artifactID, int64(principal), key); err != nil {
			return err
		}
	}
	return nil
}

// touchStateRevisionTx advances a revision without a state change. It is the
// one place the Go here writes the counter directly, and it exists for exactly
// one case: an action that committed no keys still committed.
func touchStateRevisionTx(ctx context.Context, tx *sql.Tx, artifactID string, principal ViewerID) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO artifact_state_revisions (artifact_id, user_id, revision)
		 VALUES (?, ?, 1)
		 ON CONFLICT(artifact_id, user_id)
		 DO UPDATE SET revision = revision + 1, updated_at = datetime('now')`,
		artifactID, int64(principal))
	return err
}

// enforcePortableStateQuotaTx applies the two totals that cannot be checked from
// the commit alone: how many keys the state now holds and how many bytes. A
// violation returns an error, which rolls the whole commit back — the caller's
// state is left exactly as it was, at the revision it committed against.
func enforcePortableStateQuotaTx(ctx context.Context, tx *sql.Tx, artifactID string, principal ViewerID) error {
	var keys, bytes int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*), COALESCE(SUM(LENGTH(value)), 0) FROM artifact_state
		  WHERE artifact_id = ? AND user_id = ?`,
		artifactID, int64(principal)).Scan(&keys, &bytes); err != nil {
		return err
	}
	if keys > MaxPortableStateKeys {
		return fmt.Errorf("%w: saved state would hold %d keys, more than the %d allowed", ErrInvalidStateCommit, keys, MaxPortableStateKeys)
	}
	if bytes > MaxPortableStateBytes {
		return fmt.Errorf("%w: saved state would hold %d bytes, more than the %d allowed", ErrInvalidStateCommit, bytes, MaxPortableStateBytes)
	}
	return nil
}

// portableOperationReceipt is one recorded operation: the revision it produced,
// the identity that decides whether a later commit is the same request, and the
// result to answer it with.
type portableOperationReceipt struct {
	Revision    string
	ActionHash  string
	Fingerprint string
	// Result is empty on a retired receipt: the identity is kept for as long as
	// the tombstone bound allows, and the payload is not.
	Result  string
	Retired bool
}

// operationReceiptTx answers whether an operation has already been committed for
// this principal and artifact, and with what arguments and result.
func operationReceiptTx(ctx context.Context, tx *sql.Tx, artifactID string, principal ViewerID, operationID string) (portableOperationReceipt, bool, error) {
	var stored int64
	var r portableOperationReceipt
	var retiredAt sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT action_hash, request_fingerprint, revision, result, retired_at
		   FROM artifact_state_operations
		  WHERE artifact_id = ? AND user_id = ? AND operation_id = ?`,
		artifactID, int64(principal), operationID).
		Scan(&r.ActionHash, &r.Fingerprint, &stored, &r.Result, &retiredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return portableOperationReceipt{}, false, nil
	}
	if err != nil {
		return portableOperationReceipt{}, false, err
	}
	r.Revision = strconv.FormatInt(stored, 10)
	r.Retired = retiredAt.Valid
	return r, true, nil
}

// portableRequestFingerprint is what makes an operation id mean "this request"
// rather than "whatever arrives under this id". When the caller can name its
// command (CommandFingerprint) that is the identity outright. Otherwise it
// covers the action and the exact keys the commit names, and deliberately not
// ExpectedRevision: a caller whose acknowledgement was lost refetches, rebases
// and re-sends the same operation, and that rebased retry has to replay rather
// than conflict. A different action, or the same action with different
// arguments, is a different request and is refused (ErrStateOperationReused).
//
// encoding/json sorts map keys, so two callers that built the same Set in a
// different order fingerprint identically; Delete is sorted for the same reason.
func portableRequestFingerprint(c PortableStateCommit) string {
	// A caller that can name its command says what the request *is*; the keys it
	// happens to write are that command's effect and answer a retry badly, since
	// the effect depends on the state the run read.
	if c.CommandFingerprint != "" {
		return c.CommandFingerprint
	}
	set := c.Set
	if set == nil {
		set = map[string]string{}
	}
	deleted := append([]string{}, c.Delete...)
	sort.Strings(deleted)
	payload, err := json.Marshal(struct {
		ActionHash string            `json:"action_hash"`
		Set        map[string]string `json:"set"`
		Delete     []string          `json:"delete"`
	}{c.ActionHash, set, deleted})
	if err != nil {
		// The payload is strings and a map of strings; json.Marshal cannot fail.
		// Falling back to the empty string would make every request collide, so
		// the caller-visible behaviour is instead to never match.
		return ""
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// pruneOperationReceiptsTx keeps one principal's bookkeeping bounded in two
// tiers, so that "we ran out of room" never turns into "we applied it twice".
//
// The newest liveLimit receipts keep their result: that is the retry window, and
// a retry inside it answers with the result the first attempt produced. Older
// receipts are *retired* — the result is dropped, the identity stays — so a
// retry after the window is still recognised. Retiring rather than deleting is
// what stops an expired receipt resurrecting state a later commit removed: the
// retry replays as Replayed with Retired set and applies nothing.
//
// Retired receipts are pruned only beyond tombstoneLimit, and that bound is the
// documented outer edge: past it an operation id is forgotten, and the revision
// check is then the only thing standing between a very old retry and the state
// (which is why a caller re-issuing a decision mints a new operation id and a
// caller retrying re-sends the original request unchanged).
//
// The limits are parameters rather than the package constants so the retirement
// ladder can be tested at three rows instead of five thousand.
func pruneOperationReceiptsTx(ctx context.Context, tx *sql.Tx, artifactID string, principal ViewerID, liveLimit, tombstoneLimit int) error {
	if err := retireOperationReceiptsTx(ctx, tx, artifactID, principal, liveLimit); err != nil {
		return err
	}
	return pruneOperationTombstonesTx(ctx, tx, artifactID, principal, tombstoneLimit)
}

// retireOperationReceiptsTx drops the results of the live receipts past the
// window, keeping their identity. The cutoff is read first: an UPDATE whose
// own subquery reads the column it is writing is not a race worth reasoning
// about when one extra statement removes it.
func retireOperationReceiptsTx(ctx context.Context, tx *sql.Tx, artifactID string, principal ViewerID, liveLimit int) error {
	cutoff, found, err := receiptRowidAt(ctx, tx, artifactID, principal, false, liveLimit)
	if err != nil || !found {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`UPDATE artifact_state_operations SET retired_at = datetime('now'), result = ''
		  WHERE artifact_id = ? AND user_id = ? AND retired_at IS NULL AND rowid <= ?`,
		artifactID, int64(principal), cutoff)
	return err
}

// pruneOperationTombstonesTx forgets the oldest retired receipts past the
// tombstone bound. rowid is the ordering for both tiers: it is insertion order,
// which is what "newest" means for a receipt, and created_at only has
// second-resolution.
func pruneOperationTombstonesTx(ctx context.Context, tx *sql.Tx, artifactID string, principal ViewerID, tombstoneLimit int) error {
	cutoff, found, err := receiptRowidAt(ctx, tx, artifactID, principal, true, tombstoneLimit)
	if err != nil || !found {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`DELETE FROM artifact_state_operations
		  WHERE artifact_id = ? AND user_id = ? AND retired_at IS NOT NULL AND rowid <= ?`,
		artifactID, int64(principal), cutoff)
	return err
}

// receiptRowidAt returns the rowid of the (limit+1)-th newest receipt of one
// tier, which is the point past which rows are old. No such row means the tier
// is inside its bound and nothing is due.
func receiptRowidAt(ctx context.Context, tx *sql.Tx, artifactID string, principal ViewerID, retired bool, limit int) (int64, bool, error) {
	condition := "retired_at IS NULL"
	if retired {
		condition = "retired_at IS NOT NULL"
	}
	var rowid int64
	err := tx.QueryRowContext(ctx,
		`SELECT rowid FROM artifact_state_operations
		  WHERE artifact_id = ? AND user_id = ? AND `+condition+`
		  ORDER BY rowid DESC LIMIT 1 OFFSET ?`,
		artifactID, int64(principal), limit).Scan(&rowid)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return rowid, true, nil
}
