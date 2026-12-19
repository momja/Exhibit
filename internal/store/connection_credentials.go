package store

import (
	"context"
	"database/sql"
	"errors"
)

// BackfillConnectionCredentials normally visits only the records tagged by
// migration 072. A change of server key must also check previously upgraded
// connections and move all agent keys in the same transaction.
func (s *SQLiteStore) BackfillConnectionCredentials(ctx context.Context, upgrade func(*ConnectionRecord) error, rekeyAgent func(string) (string, error)) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var after *string
	for {
		batch, err := connectionUpgradeBatch(ctx, tx, after, rekeyAgent != nil)
		if err != nil {
			return err
		}
		if len(batch) == 0 {
			break
		}
		if err := upgradeConnections(ctx, tx, batch, upgrade); err != nil {
			return err
		}
		after = &batch[len(batch)-1].ID
	}
	if rekeyAgent != nil {
		if err := upgradeAgentKeys(ctx, tx, rekeyAgent); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func connectionUpgradeBatch(ctx context.Context, tx *sql.Tx, after *string, all bool) ([]*ConnectionRecord, error) {
	query := `SELECT ` + connectionColumns + ` FROM connections WHERE (? OR encrypted_secret GLOB 'legacy:*')`
	args := []any{all}
	if after != nil {
		query += " AND id>?"
		args = append(args, *after)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY id LIMIT 100", args...)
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

func upgradeConnections(ctx context.Context, tx *sql.Tx, batch []*ConnectionRecord, upgrade func(*ConnectionRecord) error) error {
	for _, row := range batch {
		before := *row
		if err := upgrade(row); err != nil {
			return err
		}
		if row.EncryptedSecret == before.EncryptedSecret {
			continue
		}
		where, args := unchangedConnection(&before)
		if err := execOwnedTx(ctx, tx, `UPDATE connections SET encrypted_secret=?,external_ref=? WHERE `+where,
			append([]any{row.EncryptedSecret, row.ExternalRef}, args...)...); err != nil {
			return err
		}
	}
	return nil
}

// Only the encrypted value changes. Preserve the owner's model settings and
// timestamp, including for owners who have never created a connection.
func upgradeAgentKeys(ctx context.Context, tx *sql.Tx, rekey func(string) (string, error)) error {
	const selectKey = "SELECT owner_id,key_ciphertext FROM agent_keys"
	row := tx.QueryRowContext(ctx, selectKey+" ORDER BY owner_id LIMIT 1")
	for {
		var ownerID int64
		var sealed string
		err := row.Scan(&ownerID, &sealed)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		replacement, err := rekey(sealed)
		if err != nil {
			return err
		}
		if replacement != sealed {
			if err := execOwnedTx(ctx, tx, `UPDATE agent_keys SET key_ciphertext=? WHERE owner_id=? AND key_ciphertext=?`, replacement, ownerID, sealed); err != nil {
				return err
			}
		}
		row = tx.QueryRowContext(ctx, selectKey+" WHERE owner_id>? ORDER BY owner_id LIMIT 1", ownerID)
	}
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
