package connectors

import (
	"testing"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestOfflineRecoveryFreesManagedCapacityWithoutContactingTheProvider(t *testing.T) {
	s, _ := testService(t)
	f := newComposioFixture(t, s, "https://api.example.test")
	ctx := t.Context()
	db := s.cfg.Store
	limit := Limits{Vendor: 1}
	account, err := s.saveVendor(ctx, 1, "Notes", "notes-cloud", "tenant:exhibit:1", "ca_saved", s.cfg.Vendor.Providers["notes-cloud"], limit)
	require.NoError(t, err)
	_, err = s.Grant(ctx, 1, "app", GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)
	require.ErrorIs(t, ForgetUnreadableConnection(ctx, db, s.cfg.Box, 1, account.ID), ErrInvalid)

	require.NoError(t, db.UpdateConnectionSecret(ctx, 1, account.ID, credentialFormat+"unreadable"))
	require.Equal(t, VendorNeedsReconnect, ErrorCode(s.Revoke(ctx, 1, account.ID)))
	_, err = s.BeginVendor(ctx, 1, "notes-cloud", limit)
	require.ErrorIs(t, err, store.ErrConnectionLimit)
	require.NoError(t, ForgetUnreadableConnection(ctx, db, s.cfg.Box, 1, account.ID))
	grants, err := db.ListConnectionGrants(ctx, 1, "app")
	require.NoError(t, err)
	require.Empty(t, grants)
	f.mu.Lock()
	operations := len(f.operations)
	f.mu.Unlock()
	require.Zero(t, operations)

	session, err := s.BeginVendor(ctx, 1, "notes-cloud", limit)
	require.NoError(t, err)
	_, done, err := s.CompleteVendor(ctx, 1, "direct-service", session.ID, "Notes", limit)
	require.NoError(t, err)
	require.True(t, done)
}

func TestOfflineRecoveryPreservesReadableAccountsAndConcurrentRepairs(t *testing.T) {
	s, _ := testService(t)
	ctx := t.Context()
	db := s.cfg.Store
	newComposioFixture(t, s, "https://api.example.test")
	account, err := s.saveVendor(ctx, 1, "Notes", "notes-cloud", "tenant:exhibit:1", "ca_saved", s.cfg.Vendor.Providers["notes-cloud"], UnlimitedLimits())
	require.NoError(t, err)
	saved, err := db.GetConnection(ctx, 1, account.ID)
	require.NoError(t, err)
	require.NoError(t, db.UpdateConnectionSecret(ctx, 1, account.ID, credentialFormat+"unreadable"))
	unreadable, err := db.GetConnection(ctx, 1, account.ID)
	require.NoError(t, err)
	require.NoError(t, db.RepairConnection(ctx, unreadable, saved.EncryptedSecret, saved.ExternalRef))
	require.ErrorIs(t, db.DeleteUnchangedConnection(ctx, unreadable), store.ErrNotFound)

	// Provider sign-in expired, but revocation can still verify the account.
	require.NoError(t, db.MarkVendorConnectionReconnect(ctx, 1, account.ID))
	require.ErrorIs(t, ForgetUnreadableConnection(ctx, db, s.cfg.Box, 1, account.ID), ErrInvalid)
}

func TestOwnerRemovalNeverContactsProviderOrRemovesVerifiedAccounts(t *testing.T) {
	s, _ := testService(t)
	f := newComposioFixture(t, s, "https://api.example.test")
	ctx := t.Context()
	db := s.cfg.Store
	limit := Limits{Vendor: 1}
	account, err := s.saveVendor(ctx, 1, "Notes", "notes-cloud", "tenant:exhibit:1", "ca_saved", s.cfg.Vendor.Providers["notes-cloud"], limit)
	require.NoError(t, err)
	_, err = s.Grant(ctx, 1, "app", GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)
	handle, err := s.Standin(ctx, 1, "app", account.ID)
	require.NoError(t, err)
	require.ErrorIs(t, s.RemoveUnavailable(ctx, 1, account.ID), ErrInvalid)
	require.NoError(t, db.UpdateConnectionSecret(ctx, 1, account.ID, credentialFormat+"unreadable"))
	require.ErrorIs(t, s.RemoveUnavailable(ctx, 2, account.ID), store.ErrNotFound)
	require.Contains(t, s.standins, handle.Value)
	require.NoError(t, s.RemoveUnavailable(ctx, 1, account.ID))
	require.NotContains(t, s.standins, handle.Value)
	f.mu.Lock()
	operations := len(f.operations)
	f.mu.Unlock()
	require.Zero(t, operations)
	// Removing the broken account releases its slot. An expired sign-in is
	// still verifiable and must go through normal provider revocation.
	replacement, err := s.saveVendor(ctx, 1, "Notes", "notes-cloud", "tenant:exhibit:1", "ca_new", s.cfg.Vendor.Providers["notes-cloud"], limit)
	require.NoError(t, err)
	require.NoError(t, db.MarkVendorConnectionReconnect(ctx, 1, replacement.ID))
	require.ErrorIs(t, s.RemoveUnavailable(ctx, 1, replacement.ID), ErrInvalid)
	_, err = db.GetConnection(ctx, 1, replacement.ID)
	require.NoError(t, err)
}
