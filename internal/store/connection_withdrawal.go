package store

import (
	"context"
	"database/sql"
)

// Disconnecting a saved account and unlinking it from one artifact both
// withdraw access. Remember that choice only for requests matching the
// verified service, never a recipient's account or a reused provider alias.
func rememberConnectionWithdrawal(ctx context.Context, tx *sql.Tx, rec *ConnectionRecord, artifactID, fingerprint string) error {
	if fingerprint == "" {
		return nil
	}
	// Update only a service the artifact has requested. Withdrawing a
	// suggestion retires its display, but the owner can still unlink it.
	_, err := tx.ExecContext(ctx, `UPDATE artifact_setup_decisions SET decision='denied'
		WHERE item=? AND artifact_id IN (
			SELECT a.id FROM artifact_connection_grants g
			JOIN artifacts a ON a.id=g.artifact_id AND a.owner_id=g.viewer_id
			WHERE g.viewer_id=? AND g.connection_id=? AND (?='' OR a.id=?)
		)`, "connection:"+rec.Provider+":"+fingerprint, rec.OwnerID, rec.ID, artifactID, artifactID)
	return err
}

func (s *SQLiteStore) UnlinkConnection(ctx context.Context, rec *ConnectionRecord, artifactID, fingerprint string) error {
	if artifactID == "" {
		return ErrNotFound
	}
	if fingerprint == "" {
		return s.DeleteConnectionGrant(ctx, rec.OwnerID, artifactID, rec.ID)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := rememberConnectionWithdrawal(ctx, tx, rec, artifactID, fingerprint); err != nil {
		return err
	}
	if err := execOwnedTx(ctx, tx, `DELETE FROM artifact_connection_grants WHERE artifact_id=? AND connection_id=? AND viewer_id=?`, artifactID, rec.ID, rec.OwnerID); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *SQLiteStore) RevokeConnection(ctx context.Context, rec *ConnectionRecord, fingerprint string) error {
	if fingerprint == "" {
		return s.DeleteUnchangedConnection(ctx, rec)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := rememberConnectionWithdrawal(ctx, tx, rec, "", fingerprint); err != nil {
		return err
	}
	where, args := unchangedConnection(rec)
	if err := execOwnedTx(ctx, tx, `DELETE FROM connections WHERE `+where, args...); err != nil {
		return err
	}
	return tx.Commit()
}
