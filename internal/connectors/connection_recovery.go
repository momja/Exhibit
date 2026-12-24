package connectors

import (
	"context"
	"errors"
	"sync"

	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
)

// Revoke disconnects a verified account, including any provider authorization.
func (s *Service) Revoke(ctx context.Context, ownerID int64, id string) error {
	return s.removeConnection(ctx, ownerID, id, s.revokeVerified)
}

// RemoveUnavailable is the owner's explicit, local-only choice for a row
// shown as RecoveryRequired. Never use it as a fallback if revocation fails.
func (s *Service) RemoveUnavailable(ctx context.Context, ownerID int64, id string) error {
	return s.removeConnection(ctx, ownerID, id, s.deleteUnavailable)
}

func (s *Service) removeConnection(ctx context.Context, ownerID int64, id string, remove func(context.Context, *store.ConnectionRecord) error) error {
	// Only allocate a lock for an owned connection, then recheck after
	// waiting for an in-flight request or credential repair.
	if _, err := s.cfg.Store.GetConnection(ctx, ownerID, id); err != nil {
		return err
	}
	lock, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	rec, err := s.cfg.Store.GetConnection(ctx, ownerID, id)
	if err != nil {
		return err
	}
	if err := remove(ctx, rec); err != nil {
		return err
	}
	s.clearStandins(id)
	s.locks.Delete(id)
	return nil
}

func (s *Service) deleteUnavailable(ctx context.Context, rec *store.ConnectionRecord) error {
	if s.cfg.Box == nil {
		return ErrDisabled
	}
	// Check the same credential as the directory. Neither the stored
	// account kind nor an expired sign-in establishes that it is unavailable.
	_, _, err := s.readCredential(rec)
	if err == nil {
		return ErrInvalid
	}
	if !errors.Is(err, ErrNeedsReconnect) {
		return err
	}
	return s.cfg.Store.DeleteUnchangedConnection(ctx, rec)
}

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
	return New(Config{Store: db, Box: box}).deleteUnavailable(ctx, rec)
}
