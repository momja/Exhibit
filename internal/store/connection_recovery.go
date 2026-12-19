package store

import "context"

// DeleteUnchangedConnection removes only the record checked by the recovery
// command. A repair or upgrade that won the race must keep its new credential.
func (s *SQLiteStore) DeleteUnchangedConnection(ctx context.Context, rec *ConnectionRecord) error {
	return s.exactlyOneRow(ctx, `DELETE FROM connections
 WHERE id=? AND owner_id=? AND kind=? AND provider=? AND engine=? AND external_ref=?
   AND recipe_json=? AND encrypted_secret=? AND status=?`,
		rec.ID, rec.OwnerID, rec.Kind, rec.Provider, rec.Engine, rec.ExternalRef,
		rec.RecipeJSON, rec.EncryptedSecret, rec.Status)
}
