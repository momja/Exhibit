package store

import "context"

// DeleteUnchangedConnection removes only the record checked by the recovery
// command. A repair or upgrade that won the race must keep its new credential.
func (s *SQLiteStore) DeleteUnchangedConnection(ctx context.Context, rec *ConnectionRecord) error {
	where, args := unchangedConnection(rec)
	return s.exactlyOneRow(ctx, `DELETE FROM connections WHERE `+where, args...)
}
