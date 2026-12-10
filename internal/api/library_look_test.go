package api

import (
	"net/http"
	"testing"

	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLibraryLookGetDefaultsToEmpty(t *testing.T) {
	ro := newTestRouter(t)
	w := doJSON(t, ro, "GET", "/api/library/look", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"look":""}`, w.Body.String())
}

func TestLibraryLookSetRoundTrips(t *testing.T) {
	ro := newTestRouter(t)
	w := doJSON(t, ro, "PUT", "/api/library/look", map[string]any{"look": "studio"})
	require.Equal(t, http.StatusOK, w.Code)
	assert.JSONEq(t, `{"look":"studio"}`, w.Body.String())

	got, err := ro.cfg.Store.GetLibraryLook(t.Context(), store.OwnerID(1))
	require.NoError(t, err)
	assert.Equal(t, "studio", got)

	w = doJSON(t, ro, "PUT", "/api/library/look", map[string]any{"look": ""})
	require.Equal(t, http.StatusOK, w.Code)
}

func TestLibraryLookRejectsUnknown(t *testing.T) {
	ro := newTestRouter(t)
	w := doJSON(t, ro, "PUT", "/api/library/look", map[string]any{"look": "midnight"})
	assert.Equal(t, http.StatusBadRequest, w.Code)
}

func TestLibraryLookRefusesAgentCredentials(t *testing.T) {
	ro, reg := newScopedTestRouter(t)
	id := createArtifact(t, ro, map[string]any{"title": "A", "body": "<html></html>"})
	grant, err := reg.Issue(1, id, "")
	require.NoError(t, err)
	// Denied by scope before the handler runs: library settings are not in
	// agentSubResources, by design.
	w := doWithToken(t, ro, "PUT", "/api/library/look", grant.Token(), map[string]any{"look": "studio"})
	assert.NotEqual(t, http.StatusOK, w.Code)
	got, err := ro.cfg.Store.GetLibraryLook(t.Context(), store.OwnerID(1))
	require.NoError(t, err)
	assert.Equal(t, "", got, "agent write must not change the library default")
}

func TestArtifactPatchLookValidatesAndBlocksAgents(t *testing.T) {
	ro, reg := newScopedTestRouter(t)
	ctx := t.Context()
	require.NoError(t, ro.cfg.Store.PutArtifact(ctx, &store.Artifact{ID: "look-1", OwnerID: 1, Title: "L", SourceBlobID: "b", Tier: store.Tier1}))

	w := doJSON(t, ro, "PATCH", "/api/artifacts/look-1", map[string]any{"look": "folio"})
	require.Equal(t, http.StatusOK, w.Code)
	got, err := ro.cfg.Store.GetArtifact(ctx, 1, "look-1")
	require.NoError(t, err)
	assert.Equal(t, "folio", got.Look)

	w = doJSON(t, ro, "PATCH", "/api/artifacts/look-1", map[string]any{"look": "midnight"})
	assert.Equal(t, http.StatusBadRequest, w.Code)

	// Agent credentials may rewrite the body but never the look.
	grant, err := reg.Issue(1, "look-1", "")
	require.NoError(t, err)
	w = doWithToken(t, ro, "PATCH", "/api/artifacts/look-1", grant.Token(), map[string]any{"look": "studio"})
	assert.Equal(t, http.StatusBadRequest, w.Code)
	got, err = ro.cfg.Store.GetArtifact(ctx, 1, "look-1")
	require.NoError(t, err)
	assert.Equal(t, "folio", got.Look, "agent write must not change the look")
}
