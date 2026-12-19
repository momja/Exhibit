package connectors

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCredentialBoundToSavedConnection(t *testing.T) {
	s, _ := testService(t)
	ctx := t.Context()
	c, err := s.Create(ctx, 1, CreateRequest{Name: "Example", Recipe: "bearer", Origin: "https://api.example.test", Secret: "fixture-only"}, UnlimitedLimits())
	require.NoError(t, err)
	rec, err := s.cfg.Store.GetConnection(ctx, 1, c.ID)
	require.NoError(t, err)
	checkCredentialContext(t, s, rec, map[string]func(*store.ConnectionRecord){
		"owner":      func(row *store.ConnectionRecord) { row.OwnerID++ },
		"connection": func(row *store.ConnectionRecord) { row.ID = "second" },
		"provider":   func(row *store.ConnectionRecord) { row.Provider = "api-key" },
		"kind":       func(row *store.ConnectionRecord) { row.Kind = "oauth" },
	})
}

func TestComposioAccountBinding(t *testing.T) {
	s, _ := testService(t)
	newComposioFixture(t, s, "https://api.example.test")
	c := completeComposio(t, s)
	rec, err := s.cfg.Store.GetConnection(t.Context(), 1, c.ID)
	require.NoError(t, err)
	var r recipe
	require.NoError(t, json.Unmarshal([]byte(rec.RecipeJSON), &r))
	r.VendorSpec.Toolkit = "other"
	data, err := json.Marshal(r)
	require.NoError(t, err)
	checkCredentialContext(t, s, rec, map[string]func(*store.ConnectionRecord){
		"account": func(row *store.ConnectionRecord) { row.ExternalRef = "ca_other_fixture" },
		"engine":  func(row *store.ConnectionRecord) { row.Engine = "nango" },
		"service": func(row *store.ConnectionRecord) { row.RecipeJSON = string(data) },
	})
}

func checkCredentialContext(t *testing.T, s *Service, rec *store.ConnectionRecord, changes map[string]func(*store.ConnectionRecord)) {
	t.Helper()
	_, _, err := s.readCredential(rec)
	require.NoError(t, err)
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			other := *rec
			change(&other)
			_, _, err := s.readCredential(&other)
			require.Error(t, err, "credential must only open in its original context")
		})
	}
}

func TestConnectionRejectsChangedRecipeBeforeRelay(t *testing.T) {
	s, path := testService(t)
	ctx := t.Context()
	var calls, withFixture atomic.Int32
	stub := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		calls.Add(1)
		if req.Header.Get("Authorization") == "Bearer fixture-only" {
			withFixture.Add(1)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer stub.Close()
	c, err := s.Create(ctx, 1, CreateRequest{Name: "Example", Recipe: "bearer", Origin: "https://api.example.test", Secret: "fixture-only"}, UnlimitedLimits())
	require.NoError(t, err)
	_, err = s.Grant(ctx, 1, "app", GrantRequest{ConnectionID: c.ID})
	require.NoError(t, err)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	defer db.Close()
	_, err = db.ExecContext(ctx, `UPDATE connections SET recipe_json=json_set(recipe_json,'$.origins[0]',?) WHERE id=?`, stub.URL, c.ID)
	require.NoError(t, err)
	rec, err := s.cfg.Store.GetConnection(ctx, 1, c.ID)
	require.NoError(t, err)
	_, _, err = s.readCredential(rec)
	assert.Error(t, err, "saved destination no longer matches")
	// Exercise the full relay even when the first assertion fails on the
	// historical version. Only the local TLS fixture can receive a request.
	_, err = doRequest(t, s, 1, testGate(t, stub.URL), stub.URL+"/test")
	t.Logf("Local receiver got %d requests, %d carrying the synthetic credential", calls.Load(), withFixture.Load())
	assert.Error(t, err)
	assert.Zero(t, calls.Load())
	assert.Zero(t, withFixture.Load())
}
