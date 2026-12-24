package api

// The portable design system's integration with the export boundaries
// (mct-4egj): the downloaded file and the portable bundle embed the
// resolved look's stylesheet, so a file opened years later keeps the
// presentation it was exported with. Unmarked bodies pass through
// byte-identical — the export's self-containment invariant is unchanged.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/bundle"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const portableMarkedExportBody = `<!DOCTYPE html><html><head><meta charset="utf-8"><style>.author{color:blue}</style></head><body><article class="jigsmith-ui-v1"><h1>Field notes</h1></article></body></html>`

func postMarkedArtifact(t *testing.T, r *Router) string {
	t.Helper()
	_, resp := postArtifact(t, r, map[string]any{
		"body": portableMarkedExportBody, "title": "Notes", "network_allowlist": []string{},
	})
	return resp.Artifact.ID
}

// The downloaded file embeds the resolved look and stays self-contained:
// the style element is local markup, and the AI stand-in is still the
// first script in the file.
func TestPortableExportEmbedsResolvedLook(t *testing.T) {
	r := newTestRouter(t)
	id := postMarkedArtifact(t, r)
	ctx := context.Background()
	require.NoError(t, r.cfg.Store.SetLibraryLook(ctx, store.OwnerID(1), "studio"))

	w := exportGet(t, r, id)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	doc := w.Body.String()
	assert.Contains(t, doc, `data-jigsmith-ui="v1"`)
	assert.Contains(t, doc, `data-look="studio"`)
	assert.Contains(t, doc, ".author{color:blue}", "author styles survive the export")
	firstScript := strings.Index(doc, "<script")
	styleAt := strings.Index(doc, "data-jigsmith-ui")
	assert.GreaterOrEqual(t, firstScript, 0)
	assert.Greater(t, styleAt, firstScript, "the stand-in stays the first script")
	assertSelfContained(t, doc, id)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))
}

// The artifact override beats the library default in the export, and an
// empty override inherits it.
func TestPortableExportResolvesArtifactThenLibrary(t *testing.T) {
	r := newTestRouter(t)
	id := postMarkedArtifact(t, r)
	ctx := context.Background()
	require.NoError(t, r.cfg.Store.SetLibraryLook(ctx, store.OwnerID(1), "studio"))
	require.NoError(t, r.cfg.Store.UpdateArtifact(ctx, 1, id, map[string]any{"look": "folio"}))

	doc := exportGet(t, r, id).Body.String()
	assert.Contains(t, doc, `data-look="folio"`, "artifact override wins")

	require.NoError(t, r.cfg.Store.UpdateArtifact(ctx, 1, id, map[string]any{"look": ""}))
	doc = exportGet(t, r, id).Body.String()
	assert.Contains(t, doc, `data-look="studio"`, "empty override inherits the library default")
}

// A look change after download changes nothing about the file already
// handed out: the stylesheet was embedded, not referenced.
func TestPortableExportKeepsItsLookAfterSettingsChange(t *testing.T) {
	r := newTestRouter(t)
	id := postMarkedArtifact(t, r)
	ctx := context.Background()

	before := exportGet(t, r, id).Body.String()
	assert.Contains(t, before, `data-look="folio"`)

	require.NoError(t, r.cfg.Store.SetLibraryLook(ctx, store.OwnerID(1), "studio"))
	require.NoError(t, r.cfg.Store.UpdateArtifact(ctx, 1, id, map[string]any{"look": "studio"}))
	after := exportGet(t, r, id).Body.String()
	assert.Contains(t, after, `data-look="studio"`)
	assert.NotEqual(t, before, after, "new exports follow new settings")
}

// Unmarked bodies export exactly as before, whatever the settings hold.
func TestPortableExportLeavesUnmarkedBodiesAlone(t *testing.T) {
	r := newTestRouter(t)
	const src = `<!DOCTYPE html><html><head></head><body>hello</body></html>`
	_, resp := postArtifact(t, r, map[string]any{
		"body": src, "title": "Plain", "network_allowlist": []string{},
	})
	ctx := context.Background()
	require.NoError(t, r.cfg.Store.SetLibraryLook(ctx, store.OwnerID(1), "studio"))

	doc := exportGet(t, r, resp.Artifact.ID).Body.String()
	assert.NotContains(t, doc, "data-jigsmith-ui")
}

// The bundle's page is the export with the look embedded: the local runner
// serves it byte-for-byte, so the runner shows the exported presentation.
func TestPortableBundleEmbedsResolvedLook(t *testing.T) {
	r := newTestRouter(t)
	r.cfg.Relay.Enabled = true
	id := postMarkedArtifact(t, r)
	ctx := context.Background()
	require.NoError(t, r.cfg.Store.SetLibraryLook(ctx, store.OwnerID(1), "studio"))

	files := zipFiles(t, doJSON(t, r, http.MethodGet, "/api/artifacts/"+id+"/relay-bundle", nil))
	page, ok := files["index.html"]
	require.True(t, ok, "bundle has a page")
	assert.Contains(t, page, `data-jigsmith-ui="v1"`)
	assert.Contains(t, page, `data-look="studio"`)
	assert.Contains(t, page, ".author{color:blue}", "author styles survive the bundle")
}

// An unmarked bundle page gains no style element.
func TestPortableBundleLeavesUnmarkedBodiesAlone(t *testing.T) {
	r := newTestRouter(t)
	r.cfg.Relay.Enabled = true
	id := createOwnArtifact(t, r)
	require.NoError(t, r.cfg.Store.SetLibraryLook(t.Context(), 1, "grove"))
	require.NoError(t, r.cfg.Store.UpdateArtifact(t.Context(), 1, id, map[string]any{"look": "iris"}))

	files := zipFiles(t, doJSON(t, r, http.MethodGet, "/api/artifacts/"+id+"/relay-bundle", nil))
	assert.NotContains(t, files["index.html"], "data-jigsmith-ui")
	var manifest bundle.Manifest
	require.NoError(t, json.Unmarshal([]byte(files["jigsmith.json"]), &manifest))
	assert.Equal(t, "grove", manifest.Look)
}

// The bundle records the resolved look so the local runner's own toolbar and
// Connections form can wear it. The manifest carries the ID, never style text.
func TestPortableBundleRecordsTheResolvedLook(t *testing.T) {
	r := newTestRouter(t)
	r.cfg.Relay.Enabled = true
	id := postMarkedArtifact(t, r)
	ctx := context.Background()
	require.NoError(t, r.cfg.Store.SetLibraryLook(ctx, store.OwnerID(1), store.LookStudio))

	bundleLook := func() string {
		t.Helper()
		files := zipFiles(t, doJSON(t, r, http.MethodGet, "/api/artifacts/"+id+"/relay-bundle", nil))
		var manifest bundle.Manifest
		require.NoError(t, json.Unmarshal([]byte(files["jigsmith.json"]), &manifest))
		assert.Contains(t, files["index.html"], `data-look="`+manifest.Look+`"`, "the page and the runner agree on the look")
		return manifest.Look
	}
	assert.Equal(t, store.LookStudio, bundleLook(), "the library default reaches the runner")
	require.NoError(t, r.cfg.Store.UpdateArtifact(ctx, 1, id, map[string]any{"look": store.LookKiln}))
	assert.Equal(t, store.LookKiln, bundleLook(), "the artifact override wins")
}
