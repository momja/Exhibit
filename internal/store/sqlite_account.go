// Erasing an account and the library it owns (av-4wyq, epic av-g2dx).
//
// This is sqlite_users.go's opposite number the way /profile is admin.go's: the
// mutators there are an admin acting on somebody else's account, and the one
// here is a person acting on their own. It is also the most destructive
// statement group in the system, so it is written in one place, against the
// schema as it actually is, with a test that fails when the schema grows a
// table this file has not been taught about (sqlite_account_test.go).
package store

import (
	"context"
	"database/sql"
	"time"
)

// AccountSummary is what deleting an account would destroy, counted so the
// confirmation can say it rather than gesture at it.
//
// Shares are here for a reason the other counts do not share. An artifact and
// its state belong to the person deleting them; a share is access somebody
// *else* may be relying on — a link anyone may hold, or a grant on their
// account — with no way to be told it stopped working. Revoking them all at
// once is the right behaviour — the alternative is orphaned shares pointing
// at a library that no longer exists — but it is the one consequence of this
// operation that lands on a third party, so the number is surfaced instead
// of discovered.
//
// StorageBytes is here for a plainer reason (av-fw1b): it is the size of what
// is about to be erased, and it is the same number /profile shows in ordinary
// use. Nothing refuses on it.
type AccountSummary struct {
	Artifacts int64 `json:"artifacts"`
	Shares    int64 `json:"shares"`
	// StorageBytes is the account's total stored bytes — bodies and widgets
	// today, and whatever else blob_references grows to name. Derived from
	// the rows, so deleting the account takes it to zero by construction
	// rather than by a decrement anybody has to remember.
	StorageBytes int64 `json:"storage_bytes"`
}

func accountSummaryQuery() string {
	// Enumerate the owner's artifacts first, then look up shares by artifact_id.
	// A correlated ownedArtifact check here would scan every share in the instance.
	return `
        SELECT (SELECT COUNT(*) FROM artifacts WHERE owner_id = ?),
               (SELECT COUNT(*) FROM share_links
                 WHERE artifact_id IN (SELECT id FROM artifacts WHERE owner_id = ?)) +
               (SELECT COUNT(*) FROM share_grants
                 WHERE artifact_id IN (SELECT id FROM artifacts WHERE owner_id = ?))`
}

// GetAccountSummary counts the owner's artifacts, the live shares over them,
// and the bytes they are holding.
func (s *SQLiteStore) GetAccountSummary(ctx context.Context, userID int64) (AccountSummary, error) {
	var sum AccountSummary
	err := s.db.QueryRowContext(ctx, accountSummaryQuery(),
		userID, userID, userID).Scan(&sum.Artifacts, &sum.Shares)
	if err != nil {
		return sum, err
	}
	sum.StorageBytes, err = s.StorageUsage(ctx, userID)
	return sum, err
}

// DeleteAccount erases everything this instance holds for userID and returns
// the blob ids it queued for deletion, for the caller to drain.
//
// # Why it returns blob ids rather than deleting them
//
// The store owns rows; the blob store owns bytes, behind its own interface
// (architecture §3.3). Collecting the ids *inside* the transaction is what
// makes the pair reliable: an artifact created between a separate "list my
// blobs" call and this one would have its row deleted here and its bytes
// missed, and there is no later reader that could ever find them again.
//
// The caller drains them after this returns, which is the same row-first order
// DeleteArtifact takes and for the same reason: bytes-first risks a live row
// pointing at a body that no longer exists, and only that failure is
// unrepairable. What makes the window safe is that the returned ids are also
// written to pending_blob_deletions in this transaction (av-8gyd), so a crash
// before the caller drains leaves the work for the next startup rather than
// leaking the files.
//
// # What it deletes, and what deletes itself
//
// Written against the schema rather than a remembered list, and leaning on the
// cascades that already exist instead of duplicating them — a duplicate delete
// is a second place to update when the schema moves, and the one that gets
// forgotten is the one that leaves data behind.
//
//   - `artifacts` (owner_id) — takes artifact_tags, artifact_collections,
//     artifact_network_origins, share_links, share_grants, agent_transcripts and artifact_state
//     with it by ON DELETE CASCADE, and keeps artifacts_fts in step through
//     the triggers migration 010 installed.
//   - `tags`, `collections`, `agent_keys`, `agent_grants` (owner_id) — no cascade reaches
//     these, since nothing about an artifact owns them; deleted here.
//   - `connections` (owner_id), `artifact_connection_grants` (viewer_id),
//     and `artifact_connection_data_policies` (viewer_id)
//     belong to this account even on another owner's artifact. Connection
//     deletion cascades to encrypted cache and quota rows. The API revokes
//     remote OAuth accounts before entering this local erasure transaction.
//   - `blob_sizes` (blob_id) — the recorded length of each blob the account's
//     rows named, deleted last and only for ids no surviving row references
//     (av-fw1b). Not owner-scoped: a length is a fact about bytes, and with
//     refcounted shared assets the same id can be named by another owner.
//   - `users` (id) — takes `sessions` by ON DELETE CASCADE, which is what
//     signs the account out everywhere rather than only in the browser that
//     asked, and takes every `artifact_state` row this user wrote through
//     migration 014's AFTER DELETE trigger. That trigger matters more than it
//     looks: it reaches state rows on **another owner's** artifact, which is
//     the one place a user's data lives outside their own library.
//
// # Refusal
//
// ErrLastAdmin when the account is the instance's only enabled admin, the same
// answer SetUserAdmin and SetUserDisabled give — and for a stronger version of
// the same reason. Demoting the last admin leaves an instance nobody can
// administer; deleting them leaves that *and* no row to promote back. An
// operator who really means it still has the CLI. ErrNotFound when there is no
// such account.
func (s *SQLiteStore) DeleteAccount(ctx context.Context, userID int64) ([]string, error) {
	return s.deleteAccount(ctx, userID, false, 0)
}

// DeleteHostedAccount adds a permanent identity fence and pending Clerk user
// deletion to the ordinary erasure, atomically with the administrator guard.
// The fence survives successful provider deletion and contains no library data.
// sessionCutoff is the largest provider session creation time observed during
// revocation, so even provider timestamps ahead of our wall clock are fenced.
func (s *SQLiteStore) DeleteHostedAccount(ctx context.Context, userID int64, sessionCutoff int64) ([]string, error) {
	return s.deleteAccount(ctx, userID, true, sessionCutoff)
}

func (s *SQLiteStore) deleteAccount(ctx context.Context, userID int64, hosted bool, sessionCutoff int64) ([]string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }() // no-op once committed

	guard := lastEnabledAdminGuard
	if hosted {
		guard = lastEnabledHostedAdminGuard
		// The guard below may refuse deletion; rollback also removes this fence.
		if _, err := tx.ExecContext(ctx, `INSERT INTO hosted_account_deletions (external_id, deleted_at_ms, delete_identity)
			SELECT external_id, ?, 1 FROM users WHERE id=? AND substr(external_id,1,6)='clerk:'
			ON CONFLICT(external_id) DO UPDATE SET deleted_at_ms=MAX(deleted_at_ms,excluded.deleted_at_ms), delete_identity=1, identity_deleted=0`, max(time.Now().UnixMilli(), sessionCutoff), userID); err != nil {
			return nil, err
		}
		guard = "substr(external_id,1,6)='clerk:' AND (" + guard + ")"
	}

	// Collect blob ids while the rows that name them still exist.
	blobIDs, err := artifactBlobIDs(ctx, tx, userID)
	if err != nil {
		return nil, err
	}

	// The users row carries the guard against losing the last enabled admin.
	// A refusal rolls back the hosted deletion fence above along with
	// everything else in this transaction.
	res, err := tx.ExecContext(ctx,
		"DELETE FROM users WHERE id = ?1 AND "+guard, userID)
	if err != nil {
		return nil, err
	}
	if n, err := res.RowsAffected(); err != nil {
		return nil, err
	} else if n == 0 {
		// Nothing was deleted, so the row is still there to be asked about:
		// refused (ErrLastAdmin) or absent (ErrNotFound).
		return nil, refusedOrMissing(ctx, tx, userID)
	}

	// Then the owner-scoped tables no cascade reaches. `artifacts` is first so
	// its cascades run before the tables they might have referenced go.
	for _, stmt := range []string{
		"DELETE FROM artifacts WHERE owner_id = ?",
		"DELETE FROM tags WHERE owner_id = ?",
		"DELETE FROM collections WHERE owner_id = ?",
		"DELETE FROM agent_keys WHERE owner_id = ?",
		"DELETE FROM agent_grants WHERE owner_id = ?",
		"DELETE FROM artifact_connection_grants WHERE viewer_id = ?",
		"DELETE FROM artifact_connection_data_policies WHERE viewer_id = ?",
		"DELETE FROM connections WHERE owner_id = ?",
		// Portable state bookkeeping (mct-ioe4): the revisions and operation
		// receipts this user accumulated, on their own artifacts and on other
		// people's shared ones. Last, after the users row above has already run
		// migration 014's trigger over their state rows: that trigger's per-row
		// deletes advance revisions, so this has to be the statement that has the
		// final word. Their own artifacts' rows went with the artifacts.
		"DELETE FROM artifact_state_revisions WHERE user_id = ?",
		"DELETE FROM artifact_state_operations WHERE user_id = ?",
	} {
		if _, err := tx.ExecContext(ctx, stmt, userID); err != nil {
			return nil, err
		}
	}

	// Every row that named those blobs is gone, so the refcount each id is
	// judged against is final: enqueue the ones nothing references any more
	// (av-8gyd). It happens inside this transaction for the same reason
	// collecting the ids did — after the commit nothing in the database can
	// name them, so a crash before the files are unlinked would leak them with
	// no way left to find them.
	queued, err := enqueueUnreferencedBlobs(ctx, tx, blobIDs...)
	if err != nil {
		return nil, err
	}

	// The lengths recorded for those blobs, last, once every row that could
	// have referenced them is gone — forgetBlobSizesTx keeps any id another
	// owner still references, which is the whole reason it is a reference
	// check rather than a delete by id (av-fw1b). Same argument as the ids
	// themselves: after this commits nothing can name these rows again.
	if err := forgetBlobSizesTx(ctx, tx, blobIDs); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return queued, nil
}

// artifactBlobIDs is every blob id an owner's artifacts name: the body and
// widget of each artifact and of every version of it, and every out-of-line
// asset any of them vendored (av-20fk).
//
// A change writes a new blob rather than overwriting the old one, so an
// artifact's current body is only the newest of a series, and the older ones
// are named by version rows alone. Assets are different in kind and are the
// reason this reads separate queries: they are rows, not columns, there are
// arbitrarily many of them per artifact, and they are by far the largest bytes
// an account holds — a vendored wasm module is most of what a
// snapshot weighs. Leaving them out would mean an erased account's payloads
// stayed on the volume with nothing left in the database able to name them,
// which is precisely the permanent leak the deletion queue exists to make
// impossible.
func artifactBlobIDs(ctx context.Context, tx *sql.Tx, userID int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT blob_id FROM blob_references WHERE owner_id = ?`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
