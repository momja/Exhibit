package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAgentConnectionPresentation(t *testing.T) {
	ro, registry := newScopedTestRouter(t)
	enableCalendarConnections(ro)
	id, other := createOwnArtifact(t, ro), createOwnArtifact(t, ro)
	grant, err := registry.Issue(1, id, "")
	require.NoError(t, err)
	path := "/api/artifacts/" + id
	suggest := func() string {
		t.Helper()
		w := doWithToken(t, ro, http.MethodPost, path+"/agent-connections", grant.Token(), map[string]string{
			"provider": "team-calendar", "reason": "Show tomorrow's meetings.",
		})
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
		var result struct {
			Request store.ArtifactConnectionRequest
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
		return result.Request.ID
	}
	open := func(held bool) {
		t.Helper()
		w := doJSON(t, ro, "GET", "/artifacts/"+id, nil)
		require.Equal(t, 200, w.Code)
		require.Equal(t, held, strings.Contains(w.Body.String(), "data-review-src="))
		require.Contains(t, w.Body.String(), "review-access-open")
	}
	request := suggest()
	open(true)
	// Browser prefetch, hidden chat, and directory reads cannot count as seen.
	for _, url := range []string{"/partials/agent-connection-requests?artifact=" + id, "/connections?artifact=" + id} {
		w := doJSON(t, ro, "GET", url, nil)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Body.String(), request)
		require.NotContains(t, w.Body.String(), "handoff=review")
	}
	seen := map[string]any{"requests": []string{request}}
	for _, ids := range [][]string{nil, make([]string, store.MaxConnectionRequests+1)} {
		w := doJSON(t, ro, "PUT", path+"/connection-requests/seen", map[string]any{"requests": ids})
		require.Equal(t, http.StatusBadRequest, w.Code)
	}
	w := doWithToken(t, ro, "PUT", path+"/connection-requests/seen", grant.Token(), seen)
	require.Equal(t, http.StatusForbidden, w.Code)
	w = doJSON(t, ro, "PUT", "/api/artifacts/"+other+"/connection-requests/seen", seen)
	require.Equal(t, http.StatusNoContent, w.Code)
	open(true)
	for range 2 {
		w = doJSON(t, ro, "PUT", path+"/connection-requests/seen", seen)
		require.Equal(t, http.StatusNoContent, w.Code)
	}
	require.Equal(t, request, suggest(), "a tool retry keeps the same request")
	open(false)
	requests, err := ro.cfg.Connections.Requests().ListArtifactConnectionRequests(t.Context(), 1, id)
	require.NoError(t, err)
	require.Len(t, requests, 1, "presentation does not resolve the suggestion")
	grants, err := ro.cfg.Connections.Grants(t.Context(), 1, id)
	require.NoError(t, err)
	require.Empty(t, grants)
	setup, err := ro.cfg.Store.GetArtifactSetup(t.Context(), 1, id)
	require.NoError(t, err)
	require.Nil(t, setup, "the agent must not change an MCP declaration")
	require.Equal(t, 204, doJSON(t, ro, "DELETE", path+"/connection-requests/"+request, nil).Code)
	require.NotEqual(t, request, suggest())
	require.Equal(t, 204, doJSON(t, ro, "PUT", path+"/connection-requests/seen", seen).Code)
	open(true) // A late response for the dismissed request cannot hide its replacement.
}

func TestSharedServiceDecisions(t *testing.T) {
	ro, _ := managedSignInFixture(t)
	for _, decision := range []string{"defer", "decline"} {
		t.Run(decision, func(t *testing.T) {
			setup := artifactAccountSetup(t, ro, "team-calendar")
			id := setup.ArtifactID
			require.Equal(t, http.StatusOK, submitReview(t, ro, ownerReview(t, ro, id), "", "seen").Code)
			_, err := ro.cfg.Connections.Requests().RequestArtifactConnection(t.Context(), defaultOwnerID, id, "team-calendar", "Plan the week.")
			require.NoError(t, err)
			open := func() string {
				t.Helper()
				w := doJSON(t, ro, http.MethodGet, "/artifacts/"+id, nil)
				require.Equal(t, http.StatusOK, w.Code)
				return w.Body.String()
			}
			require.Contains(t, open(), "data-review-src=", "seeing the MCP dialog alone didn't present this request")
			v := ownerReview(t, ro, id)
			key := ""
			if decision == "decline" {
				key = v.Items[0].Key
			}
			require.Equal(t, http.StatusOK, submitReview(t, ro, v, key, decision).Code)
			require.NotContains(t, open(), "data-review-src=", "a suggestion cannot override an explicit choice")
		})
	}
}

func TestAgentConnectionPresentationPrivate(t *testing.T) {
	in := newGrantedInstance(t)
	ro, id := in.ro, in.granted
	enableCalendarConnections(ro)
	requests := ro.cfg.Connections.Requests()
	request, err := requests.RequestArtifactConnection(t.Context(), in.ownerOne, id, "team-calendar", "My private agenda")
	require.NoError(t, err)
	path := "/artifacts/" + id
	share, err := ro.cfg.Store.CreateAnonymousLink(t.Context(), in.ownerOne, id)
	require.NoError(t, err)
	for _, res := range []*httptest.ResponseRecorder{
		in.get(t, path+"?review_access=connections", in.cookieTwo),
		renderGet(t, ro, ro.shareURL(share.ID)),
		doWithCookie(t, ro, "GET", "/api"+path+"/export", in.cookieOne, nil),
	} {
		require.Equal(t, http.StatusOK, res.Code)
		for _, private := range []string{request.ID, request.Reason, `id="access-review"`, `id="review-access-open"`, "data-review-src="} {
			require.NotContains(t, res.Body.String(), private)
		}
	}
	seen := map[string]any{"requests": []string{request.ID}}
	w := doWithCookie(t, ro, "PUT", "/api"+path+"/connection-requests/seen", in.cookieTwo, seen)
	require.Equal(t, http.StatusNotFound, w.Code, "another viewer must retire the owner's private review")
	w = doWithCookie(t, ro, "DELETE", "/api"+path+"/connection-requests/"+request.ID, in.cookieTwo, nil)
	require.Equal(t, http.StatusNotFound, w.Code, "a changed session must also retire the review on dismissal")
	owner := in.get(t, path, in.cookieOne)
	require.Contains(t, owner.Body.String(), "data-review-src=")
	pending, err := requests.ListArtifactConnectionRequests(t.Context(), in.ownerOne, id)
	require.NoError(t, err)
	require.Contains(t, pending, *request, "the recipient cannot consume the owner's suggestion")
}

func TestAgentConnectionToolsExposeMetadataAndQueueOnly(t *testing.T) {
	ro, registry := newScopedTestRouter(t)
	s := ro.cfg.Store.(*store.SQLiteStore)
	ro.cfg.Relay.Enabled = true
	ro.cfg.Connections = connectors.New(connectors.Config{CustomEnabled: true, Store: s, Box: ro.cfg.Secrets})
	connection, err := ro.cfg.Connections.Create(context.Background(), 1, connectors.CreateRequest{
		Name: "Reading list API", Recipe: "api-key", Origin: "https://api.example", Secret: "never-in-agent-context",
	}, connectors.UnlimitedLimits())
	require.NoError(t, err)
	id := createArtifact(t, ro, map[string]any{"title": "Reading list", "body": "<h1>Reading list</h1>"})
	other := createArtifact(t, ro, map[string]any{"title": "Other", "body": "<h1>Other</h1>"})
	grant, err := registry.Issue(1, id, "")
	require.NoError(t, err)
	path := "/api/artifacts/" + id + "/agent-connections"

	w := doWithToken(t, ro, http.MethodGet, path, grant.Token(), nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "Reading list API")
	assert.Contains(t, w.Body.String(), "https://api.example")
	assert.NotContains(t, w.Body.String(), "never-in-agent-context")
	assert.NotContains(t, w.Body.String(), "encrypted_secret")
	assert.NotContains(t, w.Body.String(), "recipe_json")
	assert.NotContains(t, w.Body.String(), connection.ID)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	w = doWithToken(t, ro, http.MethodPost, path, grant.Token(), map[string]any{"provider": "basic", "reason": "Show account balances"})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var response struct {
		Request store.ArtifactConnectionRequest `json:"request"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	assert.Equal(t, "basic", response.Request.Provider)
	requests, err := s.ListArtifactConnectionRequests(context.Background(), 1, id)
	require.NoError(t, err)
	require.Len(t, requests, 1)
	grants, err := s.ListConnectionGrants(context.Background(), 1, id)
	require.NoError(t, err)
	assert.Empty(t, grants, "requesting setup never grants access")

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		w = doWithToken(t, ro, method, "/api/artifacts/"+other+"/agent-connections", grant.Token(), map[string]any{"provider": "basic", "reason": "Wrong artifact"})
		assert.Equal(t, http.StatusForbidden, w.Code)
	}
	w = doWithToken(t, ro, http.MethodDelete, "/api/artifacts/"+id+"/connection-requests/"+response.Request.ID, grant.Token(), nil)
	assert.Equal(t, http.StatusForbidden, w.Code, "an agent cannot dismiss the person's prompts")
	w = doJSON(t, ro, http.MethodDelete, "/api/artifacts/"+id+"/connection-requests/"+response.Request.ID, nil)
	require.Equal(t, http.StatusNoContent, w.Code)
}

func TestAgentConnectionRequestsRequireAnEnabledProviderAndRelay(t *testing.T) {
	ro := newTestRouter(t)
	id := createArtifact(t, ro, map[string]any{"title": "App", "body": "<h1>App</h1>"})
	path := "/api/artifacts/" + id + "/agent-connections"
	w := doJSON(t, ro, http.MethodGet, path, nil)
	assert.Equal(t, http.StatusNotFound, w.Code)
	ro.cfg.Relay.Enabled = true
	ro.cfg.Connections = connectors.New(connectors.Config{CustomEnabled: true, Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets})
	for _, body := range []map[string]any{
		{"provider": "attacker-recipe", "reason": "Not shipped policy"},
		{"provider": "github", "reason": "Disabled phase"},
		{"provider": "basic", "reason": ""},
		{"provider": "vendor", "reason": "Use a generic service"},
		{"provider": "basic", "reason": "Choose this account", "connection_id": "private-account"},
		{"provider": "basic", "reason": "Supply a password", "secret": "never-echo-this"},
	} {
		w = doJSON(t, ro, http.MethodPost, path, body)
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
		assert.NotContains(t, w.Body.String(), "never-echo-this")
	}
}

func enableCalendarConnections(ro *Router) {
	ro.cfg.Relay.Enabled = true
	ro.cfg.Connections = connectors.New(connectors.Config{
		Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets, VendorEnabled: true,
		Vendor: connectors.VendorConfig{SecretKey: "private-operator-key", Providers: map[string]connectors.VendorProvider{
			"team-calendar": {Name: "Google Calendar", Toolkit: "googlecalendar", Origins: []string{"https://calendar.example.test"}},
		}},
	})
}

func saveCalendarAccount(t *testing.T, ro *Router, id, name string) *store.ConnectionRecord {
	t.Helper()
	return seedSavedConnection(t, ro, store.ConnectionRecord{
		ID: id, OwnerID: 1, Name: name, Provider: "team-calendar", Kind: "vendor", Engine: "nango", ExternalRef: "private-ref-" + id,
		RecipeJSON: `{"origins":["https://calendar.example.test"],"vendor_provider":"team-calendar","vendor_spec":{"engine":"nango","origins":["https://calendar.example.test"]}}`,
	}, `{"vendor_connection_id":"private-ref-`+id+`"}`)
}

func TestAgentConnectionSuggestionLifecycle(t *testing.T) {
	ctx := context.Background()
	ro, registry := newScopedTestRouter(t)
	enableCalendarConnections(ro)
	s := ro.cfg.Store.(*store.SQLiteStore)
	id := createOwnArtifact(t, ro)
	other := createOwnArtifact(t, ro)
	grant, err := registry.Issue(1, id, "")
	require.NoError(t, err)
	path := "/api/artifacts/" + id + "/agent-connections"
	suggest := func(status int) string {
		t.Helper()
		w := doWithToken(t, ro, http.MethodPost, path, grant.Token(), map[string]string{"provider": "team-calendar", "reason": "Show my meetings."})
		require.Equal(t, status, w.Code, w.Body.String())
		return w.Body.String()
	}
	list := func() map[string]agentConnectionMetadata {
		t.Helper()
		w := doWithToken(t, ro, http.MethodGet, path, grant.Token(), nil)
		require.Equal(t, http.StatusOK, w.Code)
		assert.Contains(t, w.Body.String(), `"name":"Google Calendar","enabled":true,"origins":["https://calendar.example.test"]`)
		for _, private := range []string{"private-operator-key", "private-ref", "account-work", "account-home", "vendor_spec", "encrypted_secret"} {
			assert.NotContains(t, w.Body.String(), private)
		}
		var got struct{ Connections []agentConnectionMetadata }
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		byName := map[string]agentConnectionMetadata{}
		for _, c := range got.Connections {
			byName[c.Name] = c
		}
		return byName
	}
	notice := func() string {
		t.Helper()
		w := doJSON(t, ro, http.MethodGet, "/partials/agent-connection-requests?artifact="+id, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), "private-ref")
		// A suggestion should offer exactly the same account choices and
		// actions whether reached through Modify or the directory.
		if rows := strings.TrimSpace(w.Body.String()); rows != "" {
			directory := doJSON(t, ro, http.MethodGet, "/partials/connections?artifact="+id, nil)
			require.Equal(t, http.StatusOK, directory.Code)
			require.True(t, strings.Contains(directory.Body.String(), rows), "the directory and conversation disagree about %s", rows)
			require.Contains(t, rows, "Agent suggestion")
		}
		return w.Body.String()
	}

	require.Empty(t, list())
	first := suggest(http.StatusAccepted)
	assert.JSONEq(t, first, suggest(http.StatusAccepted))
	assert.Contains(t, notice(), "provider=vendor%3Ateam-calendar#connection-setup")
	page := doJSON(t, ro, http.MethodGet, "/partials/connections?artifact="+id, nil)
	require.Equal(t, http.StatusOK, page.Code)
	assert.NotContains(t, page.Body.String(), `aria-label="Connect Google Calendar"`)
	assert.NotContains(t, page.Body.String(), `class="connect-empty"`, "the only available app is already offered in a request")
	work := saveCalendarAccount(t, ro, "account-work", "Work")
	home := saveCalendarAccount(t, ro, "account-home", "Home")
	_, err = ro.cfg.Connections.Grant(ctx, 1, other, connectors.GrantRequest{ConnectionID: work.ID})
	require.NoError(t, err)
	accounts := list()
	require.Len(t, accounts, 2)
	assert.False(t, accounts["Work"].Linked)
	assert.False(t, accounts["Home"].Linked)
	html := notice()
	for _, c := range []*store.ConnectionRecord{work, home} {
		assert.Contains(t, html, "connection="+c.ID+"#connection-access")
		assert.Contains(t, html, `aria-label="Review `+c.Name+`"`)
	}
	assert.Contains(t, html, "Add another account")
	assert.Contains(t, html, "provider=vendor%3Ateam-calendar#connection-setup")
	grants, err := s.ListConnectionGrants(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, grants)
	relay, err := s.GetRelayGrant(ctx, 1, id)
	require.NoError(t, err)
	assert.False(t, relay.Allowed)
	origins, err := s.ListOriginDecisions(ctx, 1, id)
	require.NoError(t, err)
	assert.Empty(t, origins)
	_, err = ro.cfg.Connections.Grant(ctx, 1, id, connectors.GrantRequest{ConnectionID: work.ID})
	require.NoError(t, err)
	accounts = list()
	assert.True(t, accounts["Work"].Linked)
	assert.False(t, accounts["Home"].Linked)
	assert.JSONEq(t, `{"status":"already_linked"}`, suggest(http.StatusOK))
	assert.Empty(t, notice())
	pending, err := s.ListArtifactConnectionRequests(ctx, 1, id)
	require.NoError(t, err)
	assert.Empty(t, pending)

	require.NoError(t, s.MarkVendorConnectionReconnect(ctx, 1, work.ID))
	accounts = list()
	assert.True(t, accounts["Work"].Linked)
	assert.Equal(t, "needs_reconnect", accounts["Work"].Status)
	suggest(http.StatusAccepted)
	html = notice()
	assert.Contains(t, html, `aria-label="Reconnect Work"`)
	assert.Contains(t, html, "reconnect="+work.ID+"#connection-setup")
	assert.NotContains(t, html, home.ID)
	assert.NotContains(t, html, "Add another account")
	unlinked := createOwnArtifact(t, ro)
	_, err = ro.cfg.Connections.Requests().RequestArtifactConnection(ctx, 1, unlinked, "team-calendar", "Show my other meetings")
	require.NoError(t, err)
	require.NoError(t, s.RepairConnection(ctx, work, work.EncryptedSecret, work.ExternalRef))
	pending, err = s.ListArtifactConnectionRequests(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, pending, "a repair frees up the suggestion slot")
	pending, err = s.ListArtifactConnectionRequests(ctx, 1, unlinked)
	require.NoError(t, err)
	require.Len(t, pending, 1, "an unrelated suggestion remains pending")
	assert.Empty(t, notice(), "repair restored the existing grant")
	require.NoError(t, ro.cfg.Connections.Ungrant(ctx, 1, id, work.ID))
	assert.False(t, list()["Work"].Linked)
	assert.Empty(t, notice(), "unlinking must not revive a resolved suggestion")
	suggest(http.StatusAccepted)
	assert.Contains(t, notice(), "connection="+work.ID+"#connection-access")
	require.NoError(t, s.DeleteConnection(ctx, 1, work.ID))
	assert.NotContains(t, list(), "Work")
	assert.NotContains(t, notice(), work.ID)
	require.NoError(t, s.DeleteConnection(ctx, 1, home.ID))
	assert.Contains(t, notice(), "provider=vendor%3Ateam-calendar#connection-setup")

	ro.cfg.Connections = connectors.New(connectors.Config{Store: s, Box: ro.cfg.Secrets})
	suggest(http.StatusBadRequest)
	html = notice()
	assert.Contains(t, html, "Unavailable here.")
	assert.Contains(t, html, `<bdi>Connection</bdi>`)
	assert.Contains(t, html, `data-search="Connection"`)
	assert.Contains(t, html, `aria-label="Dismiss Connection"`)
	assert.NotContains(t, html, "href=")
	assert.NotContains(t, html, "team-calendar")
}

func TestAgentConnectionSuggestionEscapesNamesAndSeparatesAccounts(t *testing.T) {
	directory := connectionApps(nil, []connectors.VendorProviderInfo{{ID: "notes", Name: `Notes <img src=x>`}})
	var accounts []connectors.Connection
	for _, id := range []string{"first", "second"} {
		accounts = append(accounts, connectors.Connection{
			ID: id, Name: "Personal", Provider: "notes", Kind: "vendor", Status: "active",
		})
	}
	pending := []store.ArtifactConnectionRequest{{Provider: "notes", ArtifactID: "mine", Reason: "Show my notes."}}
	rows := directory.suggestions(messages.EnglishUS, pending, connectionCards(accounts), nil, "")
	html, err := renderPage(messages.EnglishUS, "agentConnectionRequests", rows)
	require.NoError(t, err)
	assert.Contains(t, html, "Notes &lt;img")
	assert.NotContains(t, html, "<img")
	assert.Contains(t, html, "Review Personal (1)")
	assert.Contains(t, html, "Review Personal (2)")
}

func TestAgentConnectionSuggestionDistinguishesCustomDestinations(t *testing.T) {
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	s := ro.cfg.Store.(*store.SQLiteStore)
	ro.cfg.Connections = connectors.New(connectors.Config{CustomEnabled: true, Store: s, Box: ro.cfg.Secrets})
	id := createOwnArtifact(t, ro)
	account := func(name, origin string) string {
		c, err := ro.cfg.Connections.Create(t.Context(), 1, connectors.CreateRequest{Name: name, Recipe: "bearer", Origin: origin, Secret: "test-only"}, connectors.UnlimitedLimits())
		require.NoError(t, err)
		return c.ID
	}
	books := account("Reading list", "https://books.example")
	events := account("Events", "https://events.example")
	w := doJSON(t, ro, http.MethodPost, "/api/artifacts/"+id+"/agent-connections", map[string]any{"provider": "bearer", "reason": "Show upcoming events."})
	require.Equal(t, http.StatusAccepted, w.Code)
	requests, err := s.ListArtifactConnectionRequests(t.Context(), 1, id)
	require.NoError(t, err)
	require.Len(t, requests, 1)
	requestID := requests[0].ID
	w = doJSON(t, ro, http.MethodGet, "/partials/agent-connection-requests?artifact="+id, nil)
	require.Contains(t, w.Body.String(), "<bdi>Custom connection</bdi>")
	require.Contains(t, w.Body.String(), "Reading list · books.example")
	require.Contains(t, w.Body.String(), "Use a different site")
	require.Contains(t, w.Body.String(), "request="+requestID+"&amp;advanced=1&amp;provider=bearer#connection-setup")

	// A regular reconnect page sends custom credentials to Advanced.
	// That extra step must keep the same suggestion and return destination.
	basic := doJSON(t, ro, http.MethodGet, "/connections?artifact="+id+"&request="+requestID+"&handoff=review&reconnect="+events, nil)
	require.Equal(t, http.StatusOK, basic.Code)
	require.Contains(t, basic.Body.String(), "handoff=review&amp;request="+requestID+"&amp;advanced=1&amp;reconnect="+events+"#connection-setup")
	repair := doJSON(t, ro, http.MethodGet, "/connections?artifact="+id+"&request="+requestID+"&advanced=1&reconnect="+events, nil)
	require.Equal(t, http.StatusOK, repair.Code)
	require.Contains(t, repair.Body.String(), "Reconnect Events")
	require.Contains(t, repair.Body.String(), `data-connections-request-id-value="`+requestID+`"`)

	// Connecting Books independently must leave the Events suggestion alone,
	// even though both accounts use a bearer token.
	_, err = ro.cfg.Connections.Grant(t.Context(), 1, id, connectors.GrantRequest{ConnectionID: books})
	require.NoError(t, err)
	w = doJSON(t, ro, http.MethodPost, "/api/artifacts/"+id+"/agent-connections", map[string]any{"provider": "bearer", "reason": "Show upcoming events."})
	require.Equal(t, http.StatusAccepted, w.Code)
	w = doJSON(t, ro, http.MethodGet, "/partials/agent-connection-requests?artifact="+id, nil)
	require.Contains(t, w.Body.String(), "Events · events.example")
	require.Contains(t, w.Body.String(), "connection="+events)
	require.NotContains(t, w.Body.String(), books)
	require.Contains(t, w.Body.String(), "request="+requestID)
	review := doJSON(t, ro, http.MethodGet, "/connections?artifact="+id+"&request="+requestID+"&connection="+events, nil)
	require.Contains(t, review.Body.String(), `data-connections-request-id-value="`+requestID+`"`)
	require.Contains(t, review.Body.String(), "Show upcoming events.")
	grant := doJSON(t, ro, http.MethodPost, "/api/artifacts/"+id+"/connections", map[string]any{"connection_id": events, "request_id": requestID})
	require.Equal(t, http.StatusCreated, grant.Code)
	requests, err = s.ListArtifactConnectionRequests(t.Context(), 1, id)
	require.NoError(t, err)
	require.Empty(t, requests)
}
