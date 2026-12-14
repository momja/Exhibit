package store

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDeviceAuth(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	const issuer = "https://test.local"
	user, err := s.CreateLocalUser(ctx, NewLocalUser{ExternalID: "local:app", Email: "app", PasswordHash: "hash"})
	require.NoError(t, err)
	grant, err := s.EnrollDevice(ctx, MobileEnrollment{Issuer: issuer, Label: "iPhone", OwnerID: user.ID})
	require.NoError(t, err)
	for audience, token := range map[string]MobileToken{MobileApp: grant.App, MobileWidget: grant.Widget} {
		identity, err := s.AuthenticateMobile(ctx, issuer, token.Access, false)
		require.NoError(t, err)
		require.Equal(t, audience, identity.Audience)
		require.Equal(t, user.ID, identity.OwnerID)
		_, err = s.AuthenticateMobile(ctx, issuer, token.Refresh, false)
		require.ErrorIs(t, err, ErrMobileDenied)
		_, err = s.AuthenticateMobile(ctx, issuer+"2", token.Access, false)
		require.ErrorIs(t, err, ErrMobileDenied)
		_, err = s.AuthenticateMobile(ctx, issuer, token.Access, true)
		require.ErrorIs(t, err, ErrMobileDenied)
	}
	require.ErrorIs(t, s.RevokeDevice(ctx, user.ID+1, grant.Device.ID), ErrNotFound)
	refreshed, err := s.RefreshMobile(ctx, issuer, grant.App.Refresh, false)
	require.NoError(t, err)
	require.NotEqual(t, grant.App.Access, refreshed.Access)
	_, err = s.AuthenticateMobile(ctx, issuer, grant.App.Access, false)
	require.ErrorIs(t, err, ErrMobileDenied)
	_, err = s.AuthenticateMobile(ctx, issuer, grant.Widget.Access, false)
	require.NoError(t, err)
	_, err = s.RefreshMobile(ctx, issuer, grant.App.Refresh, false)
	require.ErrorIs(t, err, ErrMobileDenied)
	for _, access := range []string{refreshed.Access, grant.Widget.Access} {
		_, err = s.AuthenticateMobile(ctx, issuer, access, false)
		require.ErrorIs(t, err, ErrMobileDenied)
	}
}

func TestLegacyEnrollment(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	const issuer = "https://test.local:8833"
	code, err := s.CreatePairingCode(ctx, issuer)
	require.NoError(t, err)
	enroll := MobileEnrollment{Issuer: issuer, Label: "iPad", OwnerID: 1, PairingCode: code}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Go(func() { _, e := s.EnrollDevice(ctx, enroll); results <- e })
	}
	wg.Wait()
	first, second := <-results, <-results
	if first == nil {
		first, second = second, first
	}
	require.ErrorIs(t, first, ErrMobileDenied)
	require.NoError(t, second)
	devices, err := s.MobileDevices(ctx, 1)
	require.NoError(t, err)
	require.Len(t, devices, 1)
	enroll.PairingCode, err = s.CreatePairingCode(ctx, issuer)
	require.NoError(t, err)
	require.NoError(t, s.CancelPairing(ctx))
	_, err = s.EnrollDevice(ctx, enroll)
	require.ErrorIs(t, err, ErrMobileDenied)
	_, err = s.CreateLocalUser(ctx, NewLocalUser{ExternalID: "local:first", Email: "first", PasswordHash: "hash"})
	require.NoError(t, err)
	devices, err = s.MobileDevices(ctx, 1)
	require.NoError(t, err)
	require.Empty(t, devices)
}
