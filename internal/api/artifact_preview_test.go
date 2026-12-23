package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/momja/Jigsmith/internal/rendertoken"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestArtifactPreviewRenewsSourcePolicy(t *testing.T) {
	for _, name := range []string{"ordinary", "private"} {
		t.Run(name, func(t *testing.T) {
			var ro *Router
			var id string
			if name == "private" {
				ro, _, id, _ = resetSafetyFixture(t)
			} else {
				ro = newTestRouter(t)
				id = createOwnArtifact(t, ro)
			}
			type preview struct {
				URL            string
				Policy         string
				Approvals      map[string]bool
				SourceRevision string `json:"source_revision"`
				VersionSeq     int    `json:"version_seq"`
			}
			refresh := func() preview {
				t.Helper()
				r := httptest.NewRequest(http.MethodGet, "/api/artifacts/"+id+"/preview", nil)
				r.Header.Set("Authorization", authHeader())
				r.Header.Set("X-Jigsmith-State-Channel", ro.tokens.ArtifactChannel(id, 1))
				w := httptest.NewRecorder()
				ro.ServeHTTP(w, r)
				require.Equal(t, http.StatusOK, w.Code, w.Body.String())
				require.Equal(t, "no-store", w.Header().Get("Cache-Control"))
				var p preview
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
				require.NotEmpty(t, p.Policy)
				assert.NotContains(t, p.URL, p.Policy)
				return p
			}
			before := refresh()
			assert.False(t, before.Approvals["clipboard_approved"])
			patchArtifact(t, ro, id, map[string]any{"body": "<h1>The new version</h1>", "clipboard_approved": true})
			after := refresh()
			assert.Equal(t, map[string]bool{
				"clipboard_approved": true, "downloads_approved": false, "links_approved": false,
				"camera_approved": false, "microphone_approved": false, "geolocation_approved": false,
			}, after.Approvals)
			a, err := ro.cfg.Store.GetArtifact(t.Context(), 1, id)
			require.NoError(t, err)
			assert.Equal(t, store.ContentRevision(a.SourceBlobID), after.SourceRevision)
			assert.Greater(t, after.VersionSeq, before.VersionSeq)
			assert.NotEqual(t, before.Policy, after.Policy)
			oldURL, err := url.Parse(before.URL)
			require.NoError(t, err)
			newURL, err := url.Parse(after.URL)
			require.NoError(t, err)
			assert.Equal(t, oldURL.Path, newURL.Path)
			if name == "private" {
				assert.Contains(t, newURL.Path, "/p/")
			}
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, after.URL, nil)
			req.Header.Set("Sec-Fetch-Dest", "iframe")
			ro.RenderHandler(testRenderStore(ro)).ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
			assert.Contains(t, w.Body.String(), "The new version")
			assert.NotContains(t, w.Body.String(), after.Policy)
			assert.Equal(t, http.StatusConflict, navigationCall(t, ro, id, "https://example.com", before.Policy).Code)
			assert.Equal(t, http.StatusOK, navigationCall(t, ro, id, "https://example.com", after.Policy).Code)
			assert.Equal(t, http.StatusConflict, stateFrameRequest(ro, id, http.MethodGet, "", "", before.Policy).Code)
			assert.Equal(t, http.StatusOK, stateFrameRequest(ro, id, http.MethodGet, "", "", after.Policy).Code)
		})
	}
}

func TestArtifactPreviewRequiresCurrentViewerAndAccess(t *testing.T) {
	in := newGrantedInstance(t)
	get := func(channel, site, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/api/artifacts/"+in.granted+"/preview", nil)
		r.AddCookie(in.cookieTwo)
		r.Header.Set("X-Jigsmith-State-Channel", channel)
		r.Header.Set("Sec-Fetch-Site", site)
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		in.ro.ServeHTTP(w, r)
		return w
	}
	channel := in.ro.tokens.ArtifactChannel(in.granted, in.ownerTwo)
	assert.Equal(t, http.StatusForbidden, get("", "same-origin", "").Code)
	assert.Equal(t, http.StatusForbidden, get(in.ro.tokens.ArtifactChannel(in.granted, in.ownerOne), "same-origin", "").Code)
	assert.Equal(t, http.StatusForbidden, get(channel, "same-site", "").Code)
	assert.Equal(t, http.StatusForbidden, get(channel, "", "null").Code)
	w := get(channel, "same-origin", "")
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.NotContains(t, w.Body.String(), `"approvals"`, "the owner’s decisions stay on the owner page")
	var p struct{ URL string }
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &p))
	u, err := url.Parse(p.URL)
	require.NoError(t, err)
	claims, err := in.ro.tokens.Verify(u.Query().Get(rendertoken.Param), in.granted)
	require.NoError(t, err)
	assert.Equal(t, in.ownerOne, claims.OwnerID)
	assert.Equal(t, in.ownerTwo, claims.ViewerID)
	require.NoError(t, in.ro.cfg.Store.DeleteGrant(t.Context(), in.ownerOne, in.granted, in.ownerTwo))
	assert.Equal(t, http.StatusNotFound, get(channel, "same-origin", "").Code)
}
