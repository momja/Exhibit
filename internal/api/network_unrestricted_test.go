package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/messages"
)

// Exh-rxbp: switching the allowlist off is a strict boolean, set by the owner
// from Jigsmith's own page. A cross-site browser request is refused before
// anything is written, and switching it on keeps the allowlist.
func TestPatchNetworkUnrestricted(t *testing.T) {
	r := newTestRouter(t)
	id := createArtifact(t, r, map[string]any{
		"title": "A", "body": "<html><body>a</body></html>", "network_allowlist": []string{"https://cdn.example.com"},
	})
	patch := func(body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/artifacts/"+id, strings.NewReader(body))
		req.Header.Set("Authorization", authHeader())
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}
	unrestricted := func() bool {
		a, err := r.cfg.Store.GetArtifact(context.Background(), defaultOwnerID, id)
		require.NoError(t, err)
		return a.NetworkUnrestricted
	}

	w := patch(`{"network_unrestricted":"yes"}`, nil)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = patch(`{"network_unrestricted":true}`, map[string]string{"Origin": "https://render.example.test", "Sec-Fetch-Site": "same-site"})
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.False(t, unrestricted())

	w = patch(`{"network_unrestricted":true}`, map[string]string{"Sec-Fetch-Site": "same-origin"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.True(t, unrestricted())
	assert.Contains(t, w.Body.String(), `"network_unrestricted":true`)
	a, err := r.cfg.Store.GetArtifact(context.Background(), defaultOwnerID, id)
	require.NoError(t, err)
	assert.Equal(t, []string{"https://cdn.example.com"}, a.NetworkAllowlist, "the allowlist is kept")

	w = patch(`{"network_unrestricted":false}`, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.False(t, unrestricted())
}

// The posture surfaces show the world-map globe with no count, so a library
// card is not left reading "1 site" for an artifact that can reach every site.
// The popover says it in words.
func TestCapabilityViewNamesUnrestrictedNetwork(t *testing.T) {
	r := newTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "A", "body": "<html><body>a</body></html>"})
	require.NoError(t, r.cfg.Store.UpdateArtifact(context.Background(), defaultOwnerID, id, map[string]any{"network_unrestricted": true}))
	a, err := r.cfg.Store.GetArtifact(context.Background(), defaultOwnerID, id)
	require.NoError(t, err)

	v := newCardCapabilityView(a)
	assert.False(t, v.Sandboxed(), "an unrestricted artifact is not contained")
	assert.True(t, v.HasTrigger())

	var out strings.Builder
	require.NoError(t, pageTemplatesFor(messages.EnglishUS).ExecuteTemplate(&out, "capabilityCluster", v))
	assert.Contains(t, out.String(), "ph-globe-hemisphere-west")
	assert.Contains(t, out.String(), "Network — any site")
	assert.NotContains(t, out.String(), "capability-count", "the glyph carries no label or count")
}

// While approval is off the site lists change nothing, so the edit page loads
// with them hidden, and shows them when approval is on.
func TestEditPageHidesOriginDecisionsWhileUnrestricted(t *testing.T) {
	r := newTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "A", "body": "<html><body>a</body></html>", "network_allowlist": []string{"https://cdn.example.com"}})
	editPage := func() string {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/artifacts/"+id+"/edit", nil))
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}

	assert.Contains(t, editPage(), `<div id="origin-decisions">`)

	require.NoError(t, r.cfg.Store.UpdateArtifact(context.Background(), defaultOwnerID, id, map[string]any{"network_unrestricted": true}))
	page := editPage()
	assert.Contains(t, page, `<div id="origin-decisions" hidden>`)
	assert.Contains(t, page, "https://cdn.example.com", "the kept allowlist is still rendered, only hidden")
}
