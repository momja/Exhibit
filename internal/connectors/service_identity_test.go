package connectors

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConnectionRequestRecognizesReturningServices(t *testing.T) {
	ctx := t.Context()
	s, _ := testService(t)
	s.cfg.VendorEnabled = true
	linear := VendorProvider{Name: "Linear", Engine: "composio", Toolkit: "linear", AuthConfigID: "ac_private",
		Origins: []string{"https://api.linear.app", "https://uploads.linear.app"}}
	s.cfg.Vendor = VendorConfig{ComposioAPIKey: "fixture", SecretKey: "fixture", Providers: map[string]VendorProvider{"team": linear}}
	req, err := s.Requests().RequestArtifactConnection(ctx, 1, "app", "team", "Show my issues")
	require.NoError(t, err)
	require.NotContains(t, req.ID, "ac_private")
	delete(s.cfg.Vendor.Providers, "team")
	rows, err := s.Requests().ListArtifactConnectionRequests(ctx, 1, "app")
	require.NoError(t, err)
	require.Len(t, rows, 1, "a temporarily unavailable app can still be dismissed")

	linear.Name = "Linear at work"
	linear.AuthConfigID = "ac_rotated"
	linear.Origins = []string{"https://uploads.linear.app", "https://API.LINEAR.APP:443"}
	s.cfg.Vendor.Providers["team"] = linear
	retry, err := s.Requests().RequestArtifactConnection(ctx, 1, "app", "team", "Another explanation")
	require.NoError(t, err)
	require.Equal(t, req.ID, retry.ID)
	require.Equal(t, req.Reason, retry.Reason)

	linear.Engine = "nango"
	s.cfg.Vendor.Providers["team"] = linear
	rows, err = s.Requests().ListArtifactConnectionRequests(ctx, 1, "app")
	require.NoError(t, err)
	require.Empty(t, rows)
}

func TestConnectionRequestRetiresChangesBeforeQuota(t *testing.T) {
	ctx := t.Context()
	s, _ := testService(t)
	s.cfg.VendorEnabled = true
	s.cfg.OAuthEnabled = true
	s.cfg.GitHub.ClientID, s.cfg.GitHub.ClientSecret = "fixture", "fixture"
	s.cfg.Vendor = VendorConfig{SecretKey: "fixture", Providers: make(map[string]VendorProvider)}
	app := VendorProvider{Toolkit: "linear", Origins: []string{"https://api.linear.app"}}
	for i := range 5 {
		id := fmt.Sprintf("service-%d", i)
		s.cfg.Vendor.Providers[id] = app
		_, err := s.Requests().RequestArtifactConnection(ctx, 1, "app", id, "Show my issues")
		require.NoError(t, err)
	}
	for _, provider := range []string{"github", "bearer"} {
		_, err := s.Requests().RequestArtifactConnection(ctx, 1, "app", provider, "Use this built-in")
		require.NoError(t, err)
	}
	// The eighth suggestion predates service binding. Its key alone cannot
	// establish which app the person was asked to connect.
	_, err := s.cfg.Store.RequestArtifactConnection(ctx, 1, "app", "basic", "Old explanation")
	require.NoError(t, err)
	s.cfg.Vendor.Providers["github"] = app
	s.cfg.Vendor.Providers["bearer"] = app
	app.Origins = []string{"https://replacement.example.test"}
	s.cfg.Vendor.Providers["service-0"] = app
	_, err = s.Requests().RequestArtifactConnection(ctx, 1, "app", "api-key", "Use a key")
	require.NoError(t, err)
	// Check the committed rows directly. Listing via the service would
	// perform its own cleanup and mask a failure at insertion.
	rows, err := s.cfg.Store.ListArtifactConnectionRequests(ctx, 1, "app")
	require.NoError(t, err)
	var providers []string
	for _, row := range rows {
		providers = append(providers, row.Provider)
	}
	require.ElementsMatch(t, []string{"service-1", "service-2", "service-3", "service-4", "api-key"}, providers)
}
