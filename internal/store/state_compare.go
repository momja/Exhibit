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

// applied reports whether this edit's outcome is already in place. A browser
// resends an edit whose response it lost (Exh-3qkq), and if the first attempt
// committed, the predecessor the edit names is gone.
//
// A set must find its own Write on the row. Its value alone is not enough: two
// people who each count 3 to 4 save the same value, and accepting the second
// would lose a count. A removal asks only that the data be gone, so finding it
// gone, whoever removed it, is the outcome it asked for, and accepting it
// changes nothing.
func (e StateEdit) applied(ctx context.Context, tx *sql.Tx, id string, principal ViewerID) (bool, error) {
	if e.Value != nil {
		if e.Write == "" {
			return false, nil
		}
		var found bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM artifact_state
			WHERE artifact_id=? AND user_id=? AND key=? AND write_id=?)`, id, principal, *e.Key, e.Write).Scan(&found)
		return found, err
	}
	gone := StateMatch{}
	if e.Key == nil {
		gone.All = map[string]string{}
	}
	err := gone.check(ctx, tx, id, principal, e.Key)
	if errors.Is(err, ErrStateChanged) {
		return false, nil
	}
	return err == nil, err
}

// CompareStateAsViewer resolves the grant and row principal together with both
// preconditions. No gap between testing a predecessor and overwriting it.
func (s *SQLiteStore) CompareStateAsViewer(ctx context.Context, viewer ViewerID, artifactID string, edit StateEdit) error {
	return s.writeStateAsViewer(ctx, viewer, artifactID, edit.Version, func(tx *sql.Tx, principal ViewerID) error {
		if edit.Expected != nil {
			if done, err := edit.applied(ctx, tx, artifactID, principal); err != nil || done {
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
			if err == nil {
				_, err = tx.ExecContext(ctx, `UPDATE artifact_state SET write_id=NULLIF(?, '')
					WHERE artifact_id=? AND user_id=? AND key=?`, edit.Write, artifactID, principal, *edit.Key)
			}
		case edit.Key != nil:
			_, err = tx.ExecContext(ctx, `DELETE FROM artifact_state WHERE artifact_id=? AND user_id=? AND key=?`, artifactID, principal, *edit.Key)
		default:
			_, err = tx.ExecContext(ctx, `DELETE FROM artifact_state WHERE artifact_id=? AND user_id=?`, artifactID, principal)
		}
		return err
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
