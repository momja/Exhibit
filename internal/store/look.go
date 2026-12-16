package store

import (
	"context"
	"database/sql"
	"errors"
)

// GetLibraryLook resolves an owner's library-default look (mct-4egj).
//
// A missing preference, an empty string and an unrecognized value all fall
// back to the built-in theme. No-login instances can use this setting without
// a users row.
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

// SetLibraryLook saves an owner's default. An empty string restores inheritance.
func (s *SQLiteStore) SetLibraryLook(ctx context.Context, ownerID OwnerID, look string) error {
	if !ValidLook(look) {
		return ErrInvalidLook
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO owner_library_look (owner_id, look) VALUES (?, ?)
		 ON CONFLICT(owner_id) DO UPDATE SET look = excluded.look`,
		int64(ownerID), look)
	return err
}
