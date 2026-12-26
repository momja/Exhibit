package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/momja/Jigsmith/internal/rendertoken"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// av-nr0p. A render URL carries a credential in its query string (av-c5aq), so
// every response the render origin emits must withhold its Referer — otherwise
// an honest artifact fetching a font from an allowlisted CDN hands that CDN the
// render URL, token and all, in its access log.
//
// Both halves of the table matter. The success rows are the ones an artifact
// runs in; the failure rows are there because a rejected token still travelled
// in the URL that produced the 404, and a header that only appears when the
// render succeeded protects the case that was already fine.
func TestRenderOriginWithholdsTheReferrer(t *testing.T) {
	r := newTestRouter(t)
	id := createTestArtifact(t, r, "Run Log")
	require.Equal(t, http.StatusOK, putWidgetReq(t, r, id, "<b>42 km</b>").Code)
	shareID := createShare(t, r, id)
	tok := r.tokens.Mint(id, defaultOwnerID)
	// Saving the widget above was version 2, so version 1 is an earlier one and
	// can be looked at.
	versionTok := r.tokens.Mint(rendertoken.VersionScope(id, 1), defaultOwnerID)
	neverMadeTok := r.tokens.Mint(rendertoken.VersionScope(id, 99), defaultOwnerID)

	cases := []struct {
		name, route, target string
		wantCode            int
	}{
		{"artifact", "/a/{artifactID}", "/a/" + id + "?" + rendertoken.Param + "=" + tok, http.StatusOK},
		{"artifact, no token", "/a/{artifactID}", "/a/" + id, http.StatusNotFound},
		{"artifact, bad token", "/a/{artifactID}", "/a/" + id + "?" + rendertoken.Param + "=bogus", http.StatusNotFound},
		{"artifact, unknown id", "/a/{artifactID}", "/a/does-not-exist", http.StatusNotFound},
		{"bound artifact, bad token", "/a/{artifactID}/p/{policy}", "/a/" + id + "/p/obsolete?t=bogus", http.StatusNotFound},
		{"widget", "/w/{artifactID}", "/w/" + id + "?" + rendertoken.Param + "=" + tok, http.StatusOK},
		{"widget, no token", "/w/{artifactID}", "/w/" + id, http.StatusNotFound},
		{"widget image, direct open", "/w/{artifactID}/image", "/w/" + id + "/image", http.StatusForbidden},
		{"bound widget, bad token", "/w/{artifactID}/p/{policy}", "/w/" + id + "/p/obsolete?t=bogus", http.StatusNotFound},
		{"share", "/s/{shareID}", "/s/" + shareID, http.StatusOK},
		{"share, unknown id", "/s/{shareID}", "/s/does-not-exist", http.StatusNotFound},
		// The shared widget (av-ei5h) carries no token — the share row is
		// the authorization — but it is still on this surface, so both the
		// success and the miss must withhold the Referer like every row here.
		{"share widget", "/s/{shareID}/widget", "/s/" + shareID + "/widget", http.StatusOK},
		{"share widget, unknown id", "/s/{shareID}/widget", "/s/does-not-exist/widget", http.StatusNotFound},
		// An earlier version (av-vw7r) carries its own token, scoped to that
		// version. Its misses matter as much as its success: the URL that was
		// refused still carried a credential, and the artifact's own token —
		// which the artifact can read — opens nothing here.
		{"version", "/a/{artifactID}/versions/{seq}",
			"/a/" + id + "/versions/1?" + rendertoken.Param + "=" + versionTok, http.StatusOK},
		{"version, no token", "/a/{artifactID}/versions/{seq}", "/a/" + id + "/versions/1", http.StatusNotFound},
		{"version, the artifact's own token", "/a/{artifactID}/versions/{seq}",
			"/a/" + id + "/versions/1?" + rendertoken.Param + "=" + tok, http.StatusNotFound},
		{"version, never made", "/a/{artifactID}/versions/{seq}",
			"/a/" + id + "/versions/99?" + rendertoken.Param + "=" + neverMadeTok, http.StatusNotFound},
		{"bound version, bad token", "/a/{artifactID}/p/{policy}/versions/{seq}", "/a/" + id + "/p/obsolete/versions/1?t=bogus", http.StatusNotFound},
		// The asset route (av-20fk) takes no render token — its unguessable
		// asset id is the credential — but it is still on this surface and
		// still must not put the URL that reached it into a third party's
		// logs. An unknown id is the only case available here: the fixture
		// artifact has no assets.
		{"asset, unknown id", "/a/{artifactID}/assets/{assetID}",
			"/a/" + id + "/assets/does-not-exist", http.StatusNotFound},
		// The brand mark as a file (nw-6184): no token and no principal,
		// the same static artwork for every visitor — but still on this
		// surface, so it withholds the Referer like every row here.
		{"favicon", "/favicon.ico", "/favicon.ico", http.StatusOK},
		// The link-preview images (av-rclm): a crawler fetches them with no
		// credential, and the share id in the path is the authorization, so
		// both the live link and the miss withhold the Referer like the
		// share document itself.
		{"share preview image", "/s/{shareID}/og.png", "/s/" + shareID + "/og.png", http.StatusOK},
		{"share preview image, unknown id", "/s/{shareID}/og.png", "/s/does-not-exist/og.png", http.StatusNotFound},
		{"generic preview image", "/og.png", "/og.png", http.StatusOK},
	}

	covered := map[string]bool{}
	for _, tc := range cases {
		covered[tc.route] = true
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := renderGet(t, r, tc.target)
			require.Equal(t, tc.wantCode, w.Code, w.Body.String())
			assert.Equal(t, "no-referrer", w.Header().Get("Referrer-Policy"),
				"%s leaks its render token to every origin the document contacts", tc.target)
		})
	}

	// The table above is a list, and a list of routes goes stale the moment
	// someone adds a fourth one. Walk the mux and require that every route it
	// answers has a row here, so the omission fails loudly instead of shipping a
	// bare route.
	routes, ok := r.RenderHandler(testRenderStore(r)).(chi.Routes)
	require.True(t, ok, "render mux no longer exposes its routes")
	seen := map[string]bool{}
	require.NoError(t, chi.Walk(routes, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		route = strings.TrimSuffix(route, "/")
		seen[route] = true
		assert.True(t, covered[route], "render route %s %s has no Referrer-Policy row in this test", method, route)
		return nil
	}))
	// And the reverse, so the walk can never pass by finding nothing.
	assert.Len(t, seen, len(covered))
}
