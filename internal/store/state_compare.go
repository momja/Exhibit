package store

import (
	"context"
	"database/sql"
	"errors"
)

var ErrStateChanged = errors.New("saved data changed elsewhere, keep your edits and reload before saving")

// StateMatch describes the original bytes the browser actually edited. A nil
// Value means an absent key, distinct from a saved empty string. Clear compares
// the complete original namespace so a newly inserted key also blocks it.
type StateMatch struct {
	Value *string           `json:"value"`
	All   map[string]string `json:"all"`
}

// Write names one edit from the browser, unique to it and kept across the
// times it is sent. Empty for an edit that is never resent.
type StateEdit struct {
	Key, Value *string
	Expected   *StateMatch
	Version    int
	Write      string
}

func (m StateMatch) check(ctx context.Context, tx *sql.Tx, id string, principal ViewerID, key *string) error {
	if key != nil {
		var value string
		err := tx.QueryRowContext(ctx, `SELECT value FROM artifact_state WHERE artifact_id=? AND user_id=? AND key=?`, id, principal, *key).Scan(&value)
		if errors.Is(err, sql.ErrNoRows) {
			if m.Value == nil {
				return nil
			}
			return ErrStateChanged
		}
		if err != nil {
			return err
		}
		if m.Value == nil || *m.Value != value {
			return ErrStateChanged
		}
		return nil
	}
	if m.All == nil {
		return ErrStateChanged
	}
	rows, err := tx.QueryContext(ctx, `SELECT key,value FROM artifact_state WHERE artifact_id=? AND user_id=?`, id, principal)
	if err != nil {
		return err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return err
		}
		if expected, ok := m.All[k]; !ok || expected != v {
			return ErrStateChanged
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if n != len(m.All) {
		return ErrStateChanged
	}
	return nil
}

// applied reports whether this edit already committed. A browser resends an
// edit whose response it lost (Exh-3qkq), and if the first attempt committed,
// the predecessor it names is gone, or has come back after a change made since.
// Only its receipt tells the two apart: two people who each count 3 to 4 send
// the same value from the same predecessor, and only the first counted. A
// receipt older than a week counts for nothing, pruned yet or not. Receipts
// belong to the person saving, not to the rows they save to, which a shared
// board's editors have in common and a change of sharing mode swaps.
func (e StateEdit) applied(ctx context.Context, tx *sql.Tx, id string, saver ViewerID) (bool, error) {
	if e.Write == "" {
		return false, nil
	}
	var found bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM artifact_state_writes
		WHERE artifact_id=? AND user_id=? AND write_id=? AND saved_at >= datetime('now', ?))`,
		id, saver, e.Write, stateWriteReceiptAge).Scan(&found)
	return found, err
}

// stateWriteReceiptAge is how long a receipt is kept: a week, seven times as
// long as a page keeps resending one edit (web/gallery/detail.js), so a device
// whose clock was set back still finds it, and short enough that a
// person's receipts stay few.
const stateWriteReceiptAge = "-7 days"

func (e StateEdit) recordReceipt(ctx context.Context, tx *sql.Tx, id string, saver ViewerID) error {
	if e.Write == "" {
		return nil
	}
	// Pruned first, so an edit resent under an expired name records afresh.
	if _, err := tx.ExecContext(ctx, `DELETE FROM artifact_state_writes
		WHERE artifact_id=? AND user_id=? AND saved_at < datetime('now', ?)`, id, saver, stateWriteReceiptAge); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO artifact_state_writes (artifact_id, user_id, write_id)
		VALUES (?, ?, ?)`, id, saver, e.Write)
	return err
}

// CompareStateAsViewer resolves the grant and row principal together with both
// preconditions. No gap between testing a predecessor and overwriting it.
func (s *SQLiteStore) CompareStateAsViewer(ctx context.Context, viewer ViewerID, artifactID string, edit StateEdit) error {
	return s.writeStateAsViewer(ctx, viewer, artifactID, edit.Version, func(tx *sql.Tx, principal ViewerID) error {
		if edit.Expected != nil {
			if done, err := edit.applied(ctx, tx, artifactID, viewer); err != nil || done {
				return err
			}
			if err := edit.Expected.check(ctx, tx, artifactID, principal, edit.Key); err != nil {
				return err
			}
		}
		var err error
		switch {
		case edit.Value != nil && edit.Key != nil:
			err = upsertState(ctx, tx, artifactID, principal, *edit.Key, *edit.Value)
		case edit.Key != nil:
			_, err = tx.ExecContext(ctx, `DELETE FROM artifact_state WHERE artifact_id=? AND user_id=? AND key=?`, artifactID, principal, *edit.Key)
		default:
			_, err = tx.ExecContext(ctx, `DELETE FROM artifact_state WHERE artifact_id=? AND user_id=?`, artifactID, principal)
		}
		if err != nil {
			return err
		}
		return edit.recordReceipt(ctx, tx, artifactID, viewer)
	})
}

// Ordinary writes and scheduled snapshots use the same transaction for
// resolving access, checking the artifact head and notifying after commit.
func (s *SQLiteStore) writeStateAsViewer(ctx context.Context, viewer ViewerID, artifactID string, version int, update func(*sql.Tx, ViewerID) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	owner, principal, err := resolveStateTarget(ctx, tx, viewer, artifactID)
	if err != nil {
		return err
	}
	if err := checkStateWrite(ctx, tx, owner, artifactID, version); err != nil {
		return err
	}
	if err := update(tx, principal); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.noteStateChanged(artifactID, int64(principal))
	return nil
}
