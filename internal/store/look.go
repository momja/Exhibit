package store

import (
	"context"
	"database/sql"
	"errors"
)

// GetLibraryLook resolves an owner's library-default look (mct-4egj).
//
// Empty means inherit: no row, or a row holding '', reads as "" rather than as
// an error, so a no-login instance (owner 1 with no users row) and an owner
// who never chose still render Folio. A stored value outside ValidLook is
// treated as inherit rather than propagated, so a future value cannot brick
// reads of the library.
func (s *SQLiteStore) GetLibraryLook(ctx context.Context, ownerID OwnerID) (string, error) {
	var look string
	err := s.db.QueryRowContext(ctx,
		`SELECT look FROM owner_library_look WHERE owner_id = ?`, int64(ownerID)).Scan(&look)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !ValidLook(look) {
		return "", nil
	}
	return look, nil
}

// SetLibraryLook upserts an owner's library-default look. Empty clears it back
// to inherit (the row is kept as '' so no-login owners keep a valid
// preference without a users row). Anything ValidLook rejects is refused.
func (s *SQLiteStore) SetLibraryLook(ctx context.Context, ownerID OwnerID, look string) error {
	if !ValidLook(look) {
		return errors.New("look must be empty, \"folio\" or \"studio\"")
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO owner_library_look (owner_id, look) VALUES (?, ?)
		 ON CONFLICT(owner_id) DO UPDATE SET look = excluded.look`,
		int64(ownerID), look)
	return err
}
