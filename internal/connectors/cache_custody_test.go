package connectors

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/egress"
	"github.com/momja/Jigsmith/internal/store"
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
	const target = origin + "/notes"
	for range 2 {
		response, err := doRequest(t, s, 1, gate, target)
		require.NoError(t, err)
		require.JSONEq(t, `{"ok":true}`, string(response.Body))
	}
	require.EqualValues(t, 1, f.proxies.Load(), "the second request should hit the cache")
	requireCacheOmits(t, s, connection.ID, target, s.cfg.Vendor.ComposioAPIKey)
	t.Log("Two successful requests, one call to the Composio fixture, one encrypted SQLite cache entry")
}

// Check both the stored JSON (including headers) and the body, which the
// envelope represents as base64. Never include the cache contents in failures.
func requireCacheOmits(t *testing.T, s *Service, connectionID, target string, secrets ...string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, target, nil)
	require.NoError(t, err)
	hash := requestCacheKey(req)
	sealed, err := s.cfg.Store.GetConnectionCache(t.Context(), connectionID, hash, s.cfg.Now())
	require.NoError(t, err)
	rec, err := s.cfg.Store.GetConnection(t.Context(), 1, connectionID)
	require.NoError(t, err)
	plain, err := s.openCache(rec, hash, sealed)
	require.NoError(t, err)
	var cached egress.Response
	require.NoError(t, json.Unmarshal([]byte(plain), &cached))
	for _, secret := range secrets {
		require.False(t, strings.Contains(plain, secret), "cache metadata contains a synthetic secret")
		require.False(t, bytes.Contains(cached.Body, []byte(secret)), "cached body contains a synthetic secret")
	}
}

func TestCacheScrubsProviderEchoesWithoutSavingCredentialsOrHandles(t *testing.T) {
	c := credential{
		Value: "fixture-access-token", BasePath: "/private-api",
		OAuthToken: json.RawMessage(`{"access_token":"fixture-access-token","refresh_token":"fixture-refresh-token"}`),
	}
	response := &egress.Response{
		Status: http.StatusOK, URL: "https://api.example.test/private-api/data",
		Header: http.Header{"Etag": {"fixture-access-token"}},
		Body:   []byte("fixture-access-token fixture-refresh-token [credential redacted]"),
	}
	raw, err := encodeConnectionCache(response, recipe{Scheme: "Bearer "}, c)
	require.NoError(t, err)
	cached, err := decodeCachedResponse(string(raw))
	require.NoError(t, err)
	for _, secret := range []string{c.Value, "fixture-refresh-token", c.BasePath, standinPrefix} {
		require.False(t, bytes.Contains(raw, []byte(secret)) || bytes.Contains(cached.Body, []byte(secret)),
			"cache entry contains a synthetic credential, private base or stand-in")
	}
	require.NotEmpty(t, cached.Marker)
	require.Equal(t, "https://api.example.test/data", cached.URL)
	require.Equal(t, cached.Marker, cached.Header.Get("Etag"))
	require.Equal(t, cached.Marker+" "+cached.Marker+" [credential redacted]", string(cached.Body))
	require.Equal(t, c.Value, response.Header.Get("Etag"), "cache preparation must leave the live response alone")
}

func TestConnectionCacheBoundToOwnerConnectionAndRequest(t *testing.T) {
	s, _ := testService(t)
	rec := &store.ConnectionRecord{OwnerID: 1, ID: "notes"}
	const body = "fixture response"
	sealed, err := s.sealCache(rec, "first", []byte(body))
	require.NoError(t, err)
	plain, err := s.openCache(rec, "first", sealed)
	require.NoError(t, err)
	require.Equal(t, body, plain)

	other := *rec
	other.OwnerID++
	_, err = s.openCache(&other, "first", sealed)
	require.Error(t, err, "different owner")
	other = *rec
	other.ID = "calendar"
	_, err = s.openCache(&other, "first", sealed)
	require.Error(t, err, "different connection")
	other = *rec
	other.ExternalRef = "ca_other"
	_, err = s.openCache(&other, "first", sealed)
	require.Error(t, err, "different managed account")
	_, err = s.openCache(rec, "second", sealed)
	require.Error(t, err, "different request")
	legacy, err := s.cfg.Box.Encrypt(body)
	require.NoError(t, err)
	_, err = s.openCache(rec, "first", legacy)
	require.Error(t, err, "legacy cache entries must not be used")
}
