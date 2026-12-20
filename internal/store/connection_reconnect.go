package store

import "context"

// RepairConnection replaces only credential material. Identity, policy, grants,
// schedules and quota counters survive. A flow begun before deletion, a policy
// change or another credential replacement cannot resurrect or overwrite it.
func (s *SQLiteStore) RepairConnection(ctx context.Context, expected *ConnectionRecord, encrypted, externalRef string) error {
	return s.RepairConnectionForProvider(ctx, expected, encrypted, externalRef, expected.Provider)
}

// An old grant can be repaired under its pinned policy even if its provider
// key now identifies a different app. Only a compatible repair resolves a request.
func (s *SQLiteStore) RepairConnectionForProvider(ctx context.Context, expected *ConnectionRecord, encrypted, externalRef, provider string) error {
	return s.RepairConnectionForSetup(ctx, expected, encrypted, externalRef, provider, nil)
}

func (s *SQLiteStore) RepairConnectionForSetup(ctx context.Context, expected *ConnectionRecord, encrypted, externalRef, provider string, setup *ConnectionSetup) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := setup.check(ctx, tx, expected); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `UPDATE connections SET encrypted_secret=?,external_ref=?,status='active'
 WHERE id=? AND owner_id=? AND kind=? AND provider=? AND engine=? AND external_ref=? AND recipe_json=? AND encrypted_secret=? AND status IN ('active','reconnect')`, encrypted, externalRef, expected.ID, expected.OwnerID, expected.Kind, expected.Provider, expected.Engine, expected.ExternalRef, expected.RecipeJSON, expected.EncryptedSecret)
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
	if _, err := tx.ExecContext(ctx, "DELETE FROM connection_cache WHERE connection_id=?", expected.ID); err != nil {
		return err
	}
	// Restoring a named service also restores use of its existing grants.
	// A recipient's accounts must never clear another person's suggestions.
	// Native recipes identify authentication methods, not specific services.
	if expected.Kind != "native" && provider == expected.Provider {
		if _, err := tx.ExecContext(ctx, `DELETE FROM artifact_connection_requests
 WHERE owner_id=? AND provider=? AND artifact_id IN (
   SELECT artifact_id FROM artifact_connection_grants WHERE viewer_id=? AND connection_id=?
 )`, expected.OwnerID, expected.Provider, expected.OwnerID, expected.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}
