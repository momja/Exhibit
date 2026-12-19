package store

import "context"

// DeleteUnchangedConnection removes only the record checked for revocation
// or recovery. A concurrent repair must keep its new credential.
func (s *SQLiteStore) DeleteUnchangedConnection(ctx context.Context, rec *ConnectionRecord) error {
	where, args := unchangedConnection(rec)
	return s.exactlyOneRow(ctx, `DELETE FROM connections WHERE `+where, args...)
}
