package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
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

// The Settings control refreshes from the server after a save: the htmx
// target re-fetches this fragment, so the checked radio is the persisted
// default rather than the optimistic click.
func TestLibraryLookPartialRendersPersistedDefault(t *testing.T) {
	ro := newTestRouter(t)
	get := func() string {
		t.Helper()
		req := httptest.NewRequest("GET", "/partials/library-look", nil)
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Header().Get("Content-Type"), "text/html")
		return w.Body.String()
	}

	frag := get()
	assert.Contains(t, frag, `value="folio" checked`)
	assert.NotContains(t, frag, `name="library-look" value=""`)

	w := doJSON(t, ro, "PUT", "/api/library/look", map[string]any{"look": "studio"})
	require.Equal(t, http.StatusOK, w.Code)
	frag = get()
	assert.Contains(t, frag, `value="studio" checked`)

	w = doJSON(t, ro, "PUT", "/api/library/look", map[string]any{"look": ""})
	require.Equal(t, http.StatusOK, w.Code)
	frag = get()
	assert.Contains(t, frag, `value="folio" checked`)
}

// The full Settings page and the fragment share one template definition:
// the page embeds the htmx wrapper, the fragment renders its body.
func TestLibraryLookSettingsPageWiresScopedRefresh(t *testing.T) {
	ro := newTestRouter(t)
	page := getPage(t, ro, "/settings")
	assert.Contains(t, page, "Applies to the gallery and artifacts that support themes.")
	assert.Contains(t, page, `id="library-look-body"`)
	assert.Contains(t, page, `hx-get="/partials/library-look"`)
	assert.Contains(t, page, `hx-trigger="jigsmith:library-look-changed from:body"`)
}

// A look save rides the artifact PATCH, and the widget document carries the
// resolved look — so the edit page's widget preview must re-fetch on the
// shared artifact-saved event, not only on widget-saved. Scoped to those two
// saves so unrelated settings never trigger a refresh.
func TestWidgetPreviewRefreshesOnArtifactSave(t *testing.T) {
	ro := newTestRouter(t)
	id := createTestArtifact(t, ro, "Look preview")
	page := getPage(t, ro, "/artifacts/"+id+"/edit")
	assert.Contains(t, page, `id="widget-preview-slot"`)
	assert.Contains(t, page, `hx-trigger="jigsmith:widget-saved from:body, jigsmith:artifact-look-changed from:body"`)
}

func TestLibraryLookReadsSessionOwner(t *testing.T) {
	in := newTwoOwnerInstance(t)
	require.NoError(t, in.ro.cfg.Store.SetLibraryLook(t.Context(), store.OwnerID(in.ownerOne), "folio"))
	require.NoError(t, in.ro.cfg.Store.SetLibraryLook(t.Context(), store.OwnerID(in.ownerTwo), "studio"))
	for _, path := range []string{"/api/library/look", "/partials/library-look"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.AddCookie(in.cookieTwo)
		w := httptest.NewRecorder()
		in.ro.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code)
		if path == "/api/library/look" {
			assert.JSONEq(t, `{"look":"studio"}`, w.Body.String())
		} else {
			assert.Contains(t, w.Body.String(), `value="studio" checked`)
			assert.NotContains(t, w.Body.String(), `value="folio" checked`)
		}
	}
}
