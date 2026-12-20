package connectors

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestUnreadableGrantDoesNotExposeSettingsOrDisableOtherAccounts(t *testing.T) {
	s, path := testService(t)
	ctx := t.Context()
	var calls atomic.Int32
	unavailable := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer unavailable.Close()
	changed := httptest.NewTLSServer(unavailable.Config.Handler)
	defer changed.Close()
	healthy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer healthy.Close()
	link := func(name, origin string) *Connection {
		t.Helper()
		c, err := s.Create(ctx, 1, CreateRequest{Name: name, Recipe: "bearer", Origin: origin, Secret: "fixture", DailyLimit: 10, CacheMinutes: 5}, UnlimitedLimits())
		require.NoError(t, err)
		_, err = s.Grant(ctx, 1, "app", GrantRequest{ConnectionID: c.ID, PermittedEgress: []string{origin}})
		require.NoError(t, err)
		return c
	}
	good := link("Working", healthy.URL)
	bad := link("Unavailable", unavailable.URL)
	row, err := s.cfg.Store.GetConnection(ctx, 1, bad.ID)
	require.NoError(t, err)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	gate := testGate(t, unavailable.URL, changed.URL, healthy.URL)
	disabled := New(Config{Store: s.cfg.Store, Box: s.cfg.Box})
	reserved, err := s.ReservesOrigin(ctx, 1, "app", changed.URL)
	require.NoError(t, err)
	require.False(t, reserved, "healthy grants allow independent destinations")
	for _, tc := range []struct {
		name, status, policy, sealed string
	}{
		{"pending upgrade", "active", row.RecipeJSON, "legacy:unreadable"},
		{"legacy reconnect", "reconnect", row.RecipeJSON, "legacy:unreadable"},
		{"damaged credential", "active", row.RecipeJSON, credentialFormat + "unreadable"},
		{"mismatched settings", "active", strings.Replace(row.RecipeJSON, "Authorization", "X-Changed", 1), row.EncryptedSecret},
		{"malformed policy", "active", "{", row.EncryptedSecret},
		{"invalid destination", "active", `{"origins":["invalid"]}`, row.EncryptedSecret},
		{"changed destination", "active", strings.Replace(row.RecipeJSON, unavailable.URL, changed.URL, 1), row.EncryptedSecret},
		{"claims healthy destination", "active", strings.Replace(row.RecipeJSON, unavailable.URL, healthy.URL, 1), row.EncryptedSecret},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.ExecContext(ctx, "UPDATE connections SET status=?,recipe_json=?,encrypted_secret=? WHERE id=?", tc.status, tc.policy, tc.sealed, bad.ID)
			require.NoError(t, err)
			check := func(c Connection) {
				t.Helper()
				if c.ID == good.ID {
					require.Equal(t, "active", c.Status)
					require.Equal(t, good.Origins, c.Origins)
					return
				}
				require.Equal(t, bad.ID, c.ID)
				require.Equal(t, VendorNeedsReconnect, c.Status)
				require.True(t, c.ReconnectRecommended)
				require.Empty(t, c.Provider)
				require.Empty(t, c.Engine)
				require.Empty(t, c.Origins)
				require.Empty(t, c.Header)
				require.Zero(t, c.CacheMinutes)
				require.Zero(t, c.DailyLimit)
			}
			list, err := s.List(ctx, 1)
			require.NoError(t, err)
			require.Len(t, list, 2)
			for _, c := range list {
				check(c)
			}
			grants, err := s.Grants(ctx, 1, "app")
			require.NoError(t, err)
			require.Len(t, grants, 2)
			for _, g := range grants {
				check(g.Connection)
				if g.Connection.ID == bad.ID {
					require.Empty(t, g.Consent)
					require.Empty(t, g.PermittedEgress)
				}
			}
			response, err := doRequest(t, s, 1, gate, healthy.URL+"/"+strings.ReplaceAll(tc.name, " ", "-"))
			require.NoError(t, err)
			require.Equal(t, http.StatusNoContent, response.Status)
			for _, target := range []string{unavailable.URL, changed.URL} {
				reserved, err := disabled.ReservesOrigin(ctx, 1, "app", target)
				require.NoError(t, err)
				require.True(t, reserved, "an unverifiable grant cannot establish that a destination is independent")
				_, err = doRequest(t, s, 1, gate, target)
				require.Equal(t, VendorNeedsReconnect, ErrorCode(err))
			}
			require.Zero(t, calls.Load(), "a broken grant must never become an anonymous request")
		})
	}
}

func TestConnectionRequestRequiresVerifiedLinkedAccount(t *testing.T) {
	s, _ := testService(t)
	ctx := t.Context()
	newComposioFixture(t, s, "https://api.example.test")
	account := completeComposio(t, s)
	_, err := s.Grant(ctx, 1, "app", GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)
	row, err := s.cfg.Store.GetConnection(ctx, 1, account.ID)
	require.NoError(t, err)
	requests := s.Requests()
	require.NoError(t, s.cfg.Store.UpdateConnectionSecret(ctx, 1, account.ID, "legacy:unavailable"))
	active, err := s.HasActiveConnection(ctx, 1, account.ID)
	require.NoError(t, err)
	require.False(t, active, "the artifact picker must not offer an unavailable account")
	request, err := requests.RequestArtifactConnection(ctx, 1, "app", account.Provider, "Show my notes")
	require.NoError(t, err)
	require.NotNil(t, request, "a broken grant cannot satisfy an account request")
	pending, err := requests.ListArtifactConnectionRequests(ctx, 1, "app")
	require.NoError(t, err)
	require.Len(t, pending, 1)

	require.NoError(t, s.cfg.Store.UpdateConnectionSecret(ctx, 1, account.ID, row.EncryptedSecret))
	active, err = s.HasActiveConnection(ctx, 1, account.ID)
	require.NoError(t, err)
	require.True(t, active)
	pending, err = requests.ListArtifactConnectionRequests(ctx, 1, "app")
	require.NoError(t, err)
	require.Empty(t, pending, "the verified matching account now satisfies the request")
}
