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
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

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
	// MaxPortableOperationReceipts is how many receipts one principal keeps per
	// artifact. Retries arrive within a session, not a year later, so a bounded
	// recent window is enough to make a lost acknowledgement harmless without
	// growing a table nobody prunes.
	MaxPortableOperationReceipts = 256
)

// ErrPortableProtocolInactive refuses a portable commit on an artifact whose
// source declares no portable protocol. It is the store's half of "keep agent
// writes disabled wherever a legacy client can still overwrite participating
// state unconditionally": without a revision-honouring client there is nothing
// for a commit to be safe against.
var ErrPortableProtocolInactive = errors.New("this artifact does not accept portable action commits")

// ErrInvalidStateCommit reports a commit the store will not apply: an empty
// expected revision (which is not an unconditional write), a missing operation
// id or action hash, a key in both Set and Delete, or a size/count over the
// limits above. It is the caller's request that is wrong, so it maps to 400.
var ErrInvalidStateCommit = errors.New("invalid portable state commit")

// ErrStateOperationReused reports an operation id already committed with a
// different action hash. A receipt that matched an unrelated action would let a
// fresh commit be reported as "already done" and silently dropped.
var ErrStateOperationReused = errors.New("that operation id was already committed for a different action")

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
}

// PortableCommitResult reports what a commit did. Revision is the revision after
// it: the one to hold for the next commit, and the one to pass to any reader.
type PortableCommitResult struct {
	Revision string
	// Replayed is true when the operation had already been committed and nothing
	// was applied now. The revision is the one the original commit produced.
	Replayed bool
}

// DetectPortableProtocol reports the portable action protocol level an artifact
// source declares, PortableProtocolLegacy when it declares none.
//
// The rule is one attribute: a `<script>` element whose data-exhibit-protocol
// value parses as an integer. The manifest script's payload is not read — the
// runtime parses that, and detection has to answer exactly one question cheaply
// and without a second parser to disagree with it. Detection is deliberately
// tolerant of the rest of the document: the artifact may be malformed HTML, may
// be mid-edit, and may carry the marker anywhere, and none of that changes what
// its saved state may do.
//
// Levels are forward-compatible: a level above V2 counts as V2 (PortableActions
// Enabled is a threshold, not a table), so a future protocol does not arrive
// looking like a legacy artifact.
func DetectPortableProtocol(source string) int {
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
			if v := attrValue(n, "data-exhibit-protocol"); v != "" {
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

// attrValue reads one attribute off an element, tolerating the namespace Go's
// HTML parser keeps for foreign elements (an svg script is still a script, and
// the attribute name is what matters here).
func attrValue(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

// queryRower is the single-row read both a transaction and the pool satisfy, so
// the resolution below is written once and used by the read and the commit.
type queryRower interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// portableTarget resolves the artifact a viewer is addressing portable state on:
// the authorization answer (the owner, for the owner predicate), whose rows this
// viewer is on, and the protocol level its source declared.
//
// Authorization is readableByViewer, the same predicate GetStateAsViewer uses —
// not ownedArtifact. A viewer who may use a shared artifact may commit its state;
// an artifact they may not reach is ErrNotFound, which is what a nonexistent id
// answers too.
func (s *SQLiteStore) portableTarget(ctx context.Context, q queryRower, viewerID ViewerID, artifactID string) (OwnerID, ViewerID, int, error) {
	var owner int64
	var shareStateMode string
	var protocol int
	err := q.QueryRowContext(ctx,
		`SELECT artifacts.owner_id, artifacts.share_state_mode, artifacts.portable_protocol
		   FROM artifacts WHERE artifacts.id = ? AND `+readableByViewer,
		artifactID, int64(viewerID), int64(viewerID)).Scan(&owner, &shareStateMode, &protocol)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, 0, ErrNotFound
	}
	if err != nil {
		return 0, 0, 0, err
	}
	a := &Artifact{OwnerID: owner, ShareStateMode: shareStateMode}
	return OwnerID(owner), a.StatePrincipal(viewerID), protocol, nil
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

	_, principal, protocol, err := s.portableTarget(ctx, tx, viewerID, artifactID)
	if err != nil {
		return nil, err
	}
	revision, err := stateRevisionTx(ctx, tx, artifactID, principal)
	if err != nil {
		return nil, err
	}
	state, err := stateRowsTx(ctx, tx, artifactID, principal)
	if err != nil {
		return nil, err
	}
	return &PortableState{
		ArtifactID: artifactID,
		Protocol:   protocol,
		Revision:   revision,
		State:      state,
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
// The transaction is the whole answer to "did that commit land": the revision
// check, every key change, the operation receipt and the revision the triggers
// advance are one COMMIT, so a caller never sees half an action, and a retry of
// an operation that did land replays instead of applying twice. See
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

	_, principal, protocol, err := s.portableTarget(ctx, tx, viewerID, artifactID)
	if err != nil {
		return nil, err
	}
	if !PortableActionsEnabled(protocol) {
		return nil, ErrPortableProtocolInactive
	}

	// A receipt is the retry answer, so it comes before the revision check: a
	// command that landed but whose response was lost must replay even though the
	// state has moved on since (it moved on *because* this operation landed).
	recordedRevision, recordedHash, found, err := operationReceiptTx(ctx, tx, artifactID, principal, c.OperationID)
	if err != nil {
		return nil, err
	}
	if found {
		if recordedHash != c.ActionHash {
			return nil, ErrStateOperationReused
		}
		return &PortableCommitResult{Revision: recordedRevision, Replayed: true}, nil
	}

	current, err := stateRevisionTx(ctx, tx, artifactID, principal)
	if err != nil {
		return nil, err
	}
	if current != c.ExpectedRevision {
		return nil, &StateConflictError{Expected: c.ExpectedRevision, Current: current}
	}

	if err := applyPortableCommitTx(ctx, tx, artifactID, principal, c); err != nil {
		return nil, err
	}
	if len(c.Set) == 0 && len(c.Delete) == 0 {
		// Nothing touched artifact_state, so no trigger fired: a commit that names
		// no key still has to leave a new revision behind, both so the receipt
		// records one and so subscribers see the action happened.
		if err := touchStateRevisionTx(ctx, tx, artifactID, principal); err != nil {
			return nil, err
		}
	}
	if err := enforcePortableStateQuotaTx(ctx, tx, artifactID, principal); err != nil {
		return nil, err
	}

	revision, err := stateRevisionTx(ctx, tx, artifactID, principal)
	if err != nil {
		return nil, err
	}
	revisionValue, err := strconv.ParseInt(revision, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("read state revision: %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO artifact_state_operations (artifact_id, user_id, operation_id, action_hash, revision)
		 VALUES (?, ?, ?, ?, ?)`,
		artifactID, int64(principal), c.OperationID, c.ActionHash, revisionValue); err != nil {
		return nil, err
	}
	if err := pruneOperationReceiptsTx(ctx, tx, artifactID, principal); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &PortableCommitResult{Revision: revision}, nil
}

// validatePortableCommit refuses the requests that have no meaning before
// touching the database. Everything here is a property of the commit alone —
// sizes, counts, required identifiers — so a bad commit fails the same way on
// every artifact, and the checks below can assume a well-formed shape.
func validatePortableCommit(c PortableStateCommit) error {
	if c.ExpectedRevision == "" {
		return fmt.Errorf("%w: expected revision is required; read the state and commit against the revision it returned", ErrInvalidStateCommit)
	}
	if c.OperationID == "" || len(c.OperationID) > MaxPortableStateOperationIDBytes {
		return fmt.Errorf("%w: operation id is required and must be at most %d bytes", ErrInvalidStateCommit, MaxPortableStateOperationIDBytes)
	}
	if c.ActionHash == "" || len(c.ActionHash) > MaxPortableStateActionHashBytes {
		return fmt.Errorf("%w: action hash is required and must be at most %d bytes", ErrInvalidStateCommit, MaxPortableStateActionHashBytes)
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

// operationReceiptTx answers whether an operation has already been committed for
// this principal and artifact, and at which revision.
func operationReceiptTx(ctx context.Context, tx *sql.Tx, artifactID string, principal ViewerID, operationID string) (revision, actionHash string, found bool, err error) {
	var stored int64
	err = tx.QueryRowContext(ctx,
		`SELECT action_hash, revision FROM artifact_state_operations
		  WHERE artifact_id = ? AND user_id = ? AND operation_id = ?`,
		artifactID, int64(principal), operationID).Scan(&actionHash, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return strconv.FormatInt(stored, 10), actionHash, true, nil
}

// pruneOperationReceiptsTx trims this principal's receipts to the newest
// MaxPortableOperationReceipts. rowid is the ordering: it is insertion order,
// which is what "newest" means for a receipt, and created_at only has
// second-resolution.
func pruneOperationReceiptsTx(ctx context.Context, tx *sql.Tx, artifactID string, principal ViewerID) error {
	_, err := tx.ExecContext(ctx,
		`DELETE FROM artifact_state_operations
		  WHERE artifact_id = ? AND user_id = ? AND rowid NOT IN (
		    SELECT rowid FROM artifact_state_operations
		     WHERE artifact_id = ? AND user_id = ?
		     ORDER BY rowid DESC LIMIT ?)`,
		artifactID, int64(principal), artifactID, int64(principal), MaxPortableOperationReceipts)
	return err
}
