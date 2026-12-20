package connectors

import (
	"context"

	"github.com/momja/Exhibit/internal/secrets"
	"github.com/momja/Exhibit/internal/store"
)

// VerifiedNative is used during account erasure when connectors are disabled.
// Only a verified native account can be dropped without provider cleanup.
func (s *Service) VerifiedNative(rec *store.ConnectionRecord) bool {
	_, verified := s.verifiedPolicy(rec)
	return verified && rec.Kind == "native"
}

// ForgetUnreadableConnection is for offline use after the operator has
// independently confirmed remote revocation. An unverified record cannot tell
// us whether it was local or managed. Readable accounts still need Revoke,
// even when their provider marked them as needing a new sign-in.
func ForgetUnreadableConnection(ctx context.Context, db *store.SQLiteStore, box *secrets.Box, ownerID int64, id string) error {
	rec, err := db.GetConnection(ctx, ownerID, id)
	if err != nil {
		return err
	}
	if _, _, readable := legacyCredential(box, rec); readable {
		return ErrInvalid
	}
	_, _, err = New(Config{Box: box}).readCredential(rec)
	if err == nil {
		return ErrInvalid
	}
	if ErrorCode(err) != VendorNeedsReconnect {
		return err
	}
	return db.DeleteUnchangedConnection(ctx, rec)
}
