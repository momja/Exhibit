package store

import "context"

// BackfillConnectionCredentials visits only the records tagged by migration
// 072. Keep the credential and its managed reference in the same transaction,
// without changing grants, budgets, or the service's existing reconnect state.
// An interrupted offline upgrade can resume without resealing completed rows.
func (s *SQLiteStore) BackfillConnectionCredentials(ctx context.Context, upgrade func(*ConnectionRecord) error) error {
	var after string
	for {
		batch, err := s.legacyConnections(ctx, after)
		if err != nil || len(batch) == 0 {
			return err
		}
		if err := s.upgradeConnections(ctx, batch, upgrade); err != nil {
			return err
		}
		after = batch[len(batch)-1].ID
	}
}

func (s *SQLiteStore) legacyConnections(ctx context.Context, after string) ([]*ConnectionRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+connectionColumns+` FROM connections
 WHERE id>? AND encrypted_secret GLOB 'legacy:*' ORDER BY id LIMIT 100`, after)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var batch []*ConnectionRecord
	for rows.Next() {
		row, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		batch = append(batch, row)
	}
	return batch, rows.Err()
}

func (s *SQLiteStore) upgradeConnections(ctx context.Context, batch []*ConnectionRecord, upgrade func(*ConnectionRecord) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, row := range batch {
		before := *row
		if err := upgrade(row); err != nil {
			return err
		}
		if row.EncryptedSecret == before.EncryptedSecret {
			continue
		}
		where, args := unchangedConnection(&before)
		result, err := tx.ExecContext(ctx, `UPDATE connections SET encrypted_secret=?,external_ref=? WHERE `+where,
			append([]any{row.EncryptedSecret, row.ExternalRef}, args...)...)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return ErrNotFound
		}
	}
	return tx.Commit()
}

// Upgrade, revocation and recovery must act on the account and policy they read.
// A concurrent upgrade or repair must never be overwritten or deleted.
func unchangedConnection(rec *ConnectionRecord) (string, []any) {
	return `id=? AND owner_id=? AND kind=? AND provider=? AND engine=? AND external_ref=?
 AND recipe_json=? AND encrypted_secret=? AND status=?`, []any{
			rec.ID, rec.OwnerID, rec.Kind, rec.Provider, rec.Engine, rec.ExternalRef,
			rec.RecipeJSON, rec.EncryptedSecret, rec.Status,
		}
}
