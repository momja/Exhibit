package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/api"
	"github.com/momja/Jigsmith/internal/blob"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/rendertoken"
	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
)

// An open page refreshes saved data with its policy token, which makes the
// server read the artifact's connections too. None of that may need the writer.
func TestSavedDataRefreshDoesNotWaitForWriter(t *testing.T) {
	ctx := t.Context()
	s, err := store.OpenSQLite(filepath.Join(t.TempDir(), "app.db"))
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	blobs, err := blob.NewFSStore(t.TempDir())
	require.NoError(t, err)
	box, err := secrets.Load("test-secret", "")
	require.NoError(t, err)
	connections := connectors.New(connectors.Config{CustomEnabled: true, Store: s, Box: box})
	tokens := rendertoken.NewSigner(box.DeriveKey(rendertoken.KeyPurpose))
	router := api.NewRouter(api.Config{
		Store: s, Blob: blobs, Secrets: box, Connections: connections,
		AppOrigin: "http://app.test", RenderOrigin: "http://render.test", AuthToken: "secret", LocalUsers: true,
	})

	owner, err := s.CreateLocalUser(ctx, store.NewLocalUser{ExternalID: "local:owner", PasswordHash: "unused"})
	require.NoError(t, err)
	require.NoError(t, s.CreateSession(ctx, &store.Session{ID: "cookie", UserID: owner.ID, ExpiresAt: time.Now().Add(time.Hour)}))
	require.NoError(t, blobs.Put(ctx, "body", strings.NewReader("<p>Tool</p>")))
	require.NoError(t, s.PutArtifact(ctx, &store.Artifact{ID: "tool", OwnerID: owner.ID, Title: "Tool", SourceBlobID: "body", Tier: store.Tier1}))
	require.NoError(t, s.SetState(ctx, store.OwnerID(owner.ID), "tool", store.ViewerID(owner.ID), "k", "saved"))
	account, err := connections.Create(ctx, owner.ID, connectors.CreateRequest{
		Name: "Account", Recipe: "bearer", Origin: "https://api.example.test", Secret: "private",
	}, connectors.UnlimitedLimits())
	require.NoError(t, err)
	_, err = connections.Grant(ctx, owner.ID, "tool", connectors.GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)

	get := func(path, policy string) *httptest.ResponseRecorder {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		r := httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil)
		r.AddCookie(&http.Cookie{Name: "jigsmith_session", Value: "cookie"})
		r.Header.Set("X-Jigsmith-State-Channel", tokens.ArtifactChannel("tool", owner.ID))
		if policy != "" {
			r.Header.Set("X-Jigsmith-Relay-Policy", policy)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, r)
		return w
	}
	w := get("/api/artifacts/tool/preview", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var preview struct{ Policy string }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &preview))
	require.NotEmpty(t, preview.Policy)

	// The backfill calls back inside its transaction, so the writer is busy
	// for the whole request.
	refreshed := false
	require.NoError(t, s.BackfillConnectionCredentials(ctx, func(*store.ConnectionRecord) error {
		w = get("/api/artifacts/tool/state", preview.Policy)
		refreshed = true
		return nil
	}, func(key string) (string, error) { return key, nil }))
	require.True(t, refreshed)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.JSONEq(t, `{"k":"saved"}`, w.Body.String())
}
