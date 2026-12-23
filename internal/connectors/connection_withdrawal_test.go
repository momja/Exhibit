package connectors

import (
	"encoding/json"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// A connection linked outside setup can satisfy a later request without
// recording a separate review decision. Remember both services if an operator
// reuses the same provider key, so a withdrawal on the wrong one is observable.
func recordConnectionRequest(t *testing.T, s *Service, provider string) string {
	t.Helper()
	fingerprint := s.RequestFingerprint(provider)
	require.NotEmpty(t, fingerprint)
	_, err := s.cfg.Store.CommitVersion(t.Context(), 1, "app", store.VersionChange{
		CheckOnly: true, Setup: &store.ArtifactSetup{Connections: []store.SetupConnection{{
			Provider: provider, Fingerprint: fingerprint, Reason: "Show recent activity.",
		}}},
	})
	require.NoError(t, err)
	return "connection:" + provider + ":" + fingerprint
}

func TestConnectionWithdrawalUsesSavedService(t *testing.T) {
	for _, test := range []string{"managed provider removed", "managed alias reused", "direct API moved", "direct provider shadowed"} {
		t.Run(test, func(t *testing.T) {
			s, _ := testService(t)
			ctx := t.Context()
			var account *Connection
			var err error
			switch test {
			case "managed provider removed", "managed alias reused":
				newComposioFixture(t, s, "https://api.example.test")
				account = completeComposio(t, s)
			default:
				s.cfg.OAuthEnabled = true
				account, err = s.save(ctx, 1, "GitHub", "github", "oauth", recipe{Origins: []string{s.cfg.GitHub.APIOrigin}},
					credential{OAuthToken: json.RawMessage(`{"access_token":"fixture"}`)}, UnlimitedLimits())
				require.NoError(t, err)
			}
			_, err = s.Grant(ctx, 1, "app", GrantRequest{ConnectionID: account.ID})
			require.NoError(t, err)
			original := recordConnectionRequest(t, s, account.Provider)
			switch test {
			case "managed provider removed":
				delete(s.cfg.Vendor.Providers, account.Provider)
			case "managed alias reused":
				spec := s.cfg.Vendor.Providers[account.Provider]
				spec.Toolkit = "tasks"
				s.cfg.Vendor.Providers[account.Provider] = spec
			case "direct API moved":
				s.cfg.GitHub.APIOrigin = "https://new.example.test"
			case "direct provider shadowed":
				s.cfg.VendorEnabled = true
				s.cfg.Vendor = VendorConfig{SecretKey: "fixture", Providers: map[string]VendorProvider{
					"github": {Origins: account.Origins, Toolkit: "github"},
				}}
			}
			saved, err := s.cfg.Store.GetConnection(ctx, 1, account.ID)
			require.NoError(t, err)
			require.False(t, s.matchesConnectionRequest(saved), "old account must not satisfy a new service")
			if test == "managed provider removed" {
				require.NoError(t, s.Revoke(ctx, 1, account.ID))
			} else {
				require.NotEqual(t, original, recordConnectionRequest(t, s, account.Provider))
				require.NoError(t, s.Ungrant(ctx, 1, "app", account.ID))
			}
			setup, err := s.cfg.Store.GetArtifactSetup(ctx, 1, "app")
			require.NoError(t, err)
			require.Equal(t, map[string]string{original: "denied"}, setup.Decisions)
		})
	}
}

func TestConnectionWithdrawalNeedsVerifiedIdentity(t *testing.T) {
	for _, test := range []string{"legacy match", "legacy missing", "broken credential"} {
		t.Run(test, func(t *testing.T) {
			s, _ := testService(t)
			ctx := t.Context()
			const provider = "notes-cloud"
			newComposioFixture(t, s, "https://api.example.test")
			spec := s.cfg.Vendor.Providers[provider]
			if test != "broken credential" {
				spec.Toolkit = "" // Older accounts did not always pin the toolkit.
			}
			account, err := s.save(ctx, 1, "Notes", provider, "vendor", recipe{
				VendorEngine: spec.Engine, Origins: spec.Origins, VendorSpec: &spec,
			}, credential{VendorConnectionID: "ca_fixture"}, UnlimitedLimits())
			require.NoError(t, err)
			_, err = s.Grant(ctx, 1, "app", GrantRequest{ConnectionID: account.ID})
			require.NoError(t, err)
			original := recordConnectionRequest(t, s, provider)
			want := map[string]string{}
			switch test {
			case "legacy match":
				want[original] = "denied"
			case "legacy missing":
				delete(s.cfg.Vendor.Providers, provider)
			case "broken credential":
				require.NoError(t, s.cfg.Store.UpdateConnectionSecret(ctx, 1, account.ID, "unreadable"))
			}
			require.NoError(t, s.Ungrant(ctx, 1, "app", account.ID))
			setup, err := s.cfg.Store.GetArtifactSetup(ctx, 1, "app")
			require.NoError(t, err)
			require.Equal(t, want, setup.Decisions)
		})
	}
}
