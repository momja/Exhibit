package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/store"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGalleryPersonalStarAPI(t *testing.T) {
	in := newGrantedInstance(t)
	seedOwnedArtifact(t, in.ro, in.ownerOne, "private-tool", "Private", "body", "")
	write := func(cookie *http.Cookie, method, id, resource, body string) int {
		r := httptest.NewRequest(method, "/api/artifacts/"+id+"/"+resource, strings.NewReader(body))
		r.AddCookie(cookie)
		w := httptest.NewRecorder()
		in.ro.ServeHTTP(w, r)
		return w.Code
	}
	// Empty Starred needs a route to discover tools rather than a link to itself.
	assert.Contains(t, in.get(t, "/", in.cookieTwo).Body.String(), `href="/search">Browse your artifacts</a>`)
	assert.Equal(t, 204, write(in.cookieTwo, "PUT", in.granted, "starred", `{"starred":true}`))
	body := in.get(t, "/", in.cookieTwo).Body.String()
	assert.Contains(t, body, `data-href="/artifacts/`+in.granted+`"`)
	assert.Contains(t, body, ` Unstar</button>`)
	assert.NotContains(t, body, `gallery-overview`)
	assert.Contains(t, body, `<h1 class="gallery-heading font-headline">Starred</h1>`)
	assert.NotContains(t, body, `gallery-filter-trigger`)
	assert.NotContains(t, body, `gallery-filter-section`)
	assert.NotContains(t, in.get(t, "/", in.cookieOne).Body.String(), `data-href="/artifacts/`+in.granted+`"`)
	assert.Equal(t, 204, write(in.cookieTwo, "POST", in.granted, "opened", ``))
	preferences, err := in.ro.cfg.Store.ArtifactPreferences(t.Context(), store.ViewerID(in.ownerTwo), []string{in.granted})
	require.NoError(t, err)
	assert.False(t, preferences[in.granted].LastOpenedAt.IsZero())
	for _, body := range []string{`{}`, `{"starred":null}`, `{"starred":"true"}`} {
		assert.Equal(t, 400, write(in.cookieTwo, "PUT", in.granted, "starred", body))
	}
	assert.Equal(t, 404, write(in.cookieTwo, "PUT", "private-tool", "starred", `{"starred":true}`))
	assert.Equal(t, 404, write(in.cookieTwo, "POST", "private-tool", "opened", ``))
	require.NoError(t, in.ro.cfg.Store.DeleteGrant(t.Context(), in.ownerOne, in.granted, in.ownerTwo))
	assert.NotContains(t, in.get(t, "/", in.cookieTwo).Body.String(), `data-href="/artifacts/`+in.granted+`"`)
	assert.Equal(t, 404, write(in.cookieTwo, "PUT", in.granted, "starred", `{"starred":false}`))
}

func TestActivityOwnerScopeAndConversationLinks(t *testing.T) {
	in := newGrantedInstance(t)
	for _, item := range []struct {
		owner       int64
		id, session string
	}{{in.ownerOne, in.artifactOne, "foreign-session"}, {in.ownerTwo, in.artifactTwo, "my-session"}} {
		body := "version-body-" + item.session
		_, err := in.ro.cfg.Store.CommitVersion(t.Context(), item.owner, item.id, store.VersionChange{Provenance: store.Provenance{Origin: store.VersionAgent, Message: "Update the chart colors", SessionID: item.session}, BodyBlobID: &body})
		require.NoError(t, err)
		require.NoError(t, in.ro.cfg.Store.SaveTranscript(t.Context(), item.owner, store.Transcript{ArtifactID: item.id, SessionID: item.session, Title: "Update the chart colors", SessionFile: piFile}))
	}
	page := in.get(t, "/activity", in.cookieTwo)
	require.Equal(t, 200, page.Code)
	body := page.Body.String()
	assert.Contains(t, body, "Agent change")
	assert.Contains(t, body, "Update the chart colors")
	assert.NotContains(t, body, "Artifact version saved.")
	assert.Contains(t, body, `activity-version">v3`)
	assert.Contains(t, body, "Recent changes")
	assert.Contains(t, body, "It doesn’t track individual edits to saved data, deletions or account changes.")
	assert.NotContains(t, body, "Coming soon")
	assert.NotContains(t, body, "foreign-session")

	// A conversation is an address on its artifact page now, not a page of its
	// own (Exh-xj41), and Activity links to exactly that address.
	path := artifactConversationURL(in.artifactTwo, "my-session", false)
	assert.Contains(t, body, `/artifacts/`+in.artifactTwo+`?modify=1&amp;conversation=my-session`)

	// The owner may open it. There is no agent in this instance, so what renders
	// is the read-only history shell: the stored transcript is theirs to read and
	// reading it starts nothing.
	conversation := in.get(t, path, in.cookieTwo)
	require.Equal(t, 200, conversation.Code)
	assert.Contains(t, conversation.Body.String(), `data-modify-history="true"`)
	assert.Contains(t, conversation.Body.String(), `id="modify-conversation"`)

	// Access is still checked where the artifact always checked it: another
	// owner's request for the same address is the same 404 the artifact page
	// gives, so a conversation link is not an oracle over other libraries.
	assert.Equal(t, 404, in.get(t, path, in.cookieOne).Code)

	// The retired workspace's addresses translate onto these, keeping only which
	// conversation was named (agent_redirect.go).
	legacy := in.get(t, "/agent?artifact="+in.artifactTwo+"&conversation=my-session", in.cookieTwo)
	require.Equal(t, 302, legacy.Code)
	assert.Equal(t, path, legacy.Header().Get("Location"))
	// An expired live link reads its saved conversation without restarting it:
	// the redirect keeps `live`, the detail page declines to observe a session
	// the server cannot confirm, and the shell falls back to the transcript of
	// the same name.
	livePath := artifactConversationURL(in.artifactTwo, "my-session", true)
	live := in.get(t, "/agent?artifact="+in.artifactTwo+"&live=my-session", in.cookieTwo)
	require.Equal(t, 302, live.Code)
	assert.Equal(t, livePath, live.Header().Get("Location"))
	assert.Equal(t, 200, in.get(t, livePath, in.cookieTwo).Code)

	legacyPage := in.get(t, "/shared-by-me", in.cookieTwo)
	assert.Equal(t, 302, legacyPage.Code)
	assert.Equal(t, "/shared", legacyPage.Header().Get("Location"))
}

func TestPersonalStarsOnANoLoginInstance(t *testing.T) {
	ro := newTestRouter(t)
	id := createTestArtifact(t, ro, "Personal tool")
	require.Equal(t, http.StatusNoContent, doJSON(t, ro, "PUT", "/api/artifacts/"+id+"/starred", map[string]any{"starred": true}).Code)
	require.Equal(t, http.StatusNoContent, doJSON(t, ro, "POST", "/api/artifacts/"+id+"/opened", nil).Code)
	assert.Contains(t, getPage(t, ro, "/"), `data-href="/artifacts/`+id+`"`)
}
