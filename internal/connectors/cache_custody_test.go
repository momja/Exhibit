package connectors

import (
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestComposioCacheOmitsOperatorKey(t *testing.T) {
	const origin = "https://api.example.test"
	s, _ := testService(t)
	f := newComposioFixture(t, s, origin)
	provider := s.cfg.Vendor.Providers["notes-cloud"]
	provider.CacheMinutes = 10
	s.cfg.Vendor.Providers["notes-cloud"] = provider
	connection := completeComposio(t, s)
	_, err := s.Grant(t.Context(), 1, "app", GrantRequest{ConnectionID: connection.ID})
	require.NoError(t, err)

	// The fixture returns only {"ok":true}. No secret needs redacting.
	gate := testGate(t, origin)
	req, err := http.NewRequest(http.MethodGet, origin+"/notes", nil)
	require.NoError(t, err)
	for range 2 {
		response, err := doRequest(t, s, 1, gate, req.URL.String())
		require.NoError(t, err)
		require.JSONEq(t, `{"ok":true}`, string(response.Body))
	}
	require.EqualValues(t, 1, f.proxies.Load(), "the second request should hit the cache")
	sealed, err := s.cfg.Store.GetConnectionCache(t.Context(), connection.ID, requestCacheKey(req), s.cfg.Now())
	require.NoError(t, err)
	plain, err := s.cfg.Box.Decrypt(sealed)
	require.NoError(t, err)
	t.Log("Two successful requests, one call to the Composio fixture, one encrypted SQLite cache entry")
	require.False(t, strings.Contains(plain, s.cfg.Vendor.ComposioAPIKey),
		"the cache entry contains the synthetic Composio operator key despite a harmless response")
}
