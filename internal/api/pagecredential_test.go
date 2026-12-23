package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/momja/Exhibit/internal/auth"
	"github.com/momja/Exhibit/internal/blob"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/secrets"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// av-5imk. Every server-rendered page used to embed `AUTH_TOKEN` — the
// operator's full-authority service credential — in its bootstrap <script>,
// whoever was looking at it. On an instance with an identity provider that
// undid the one property av-30rj chose opaque server-side sessions to get:
// logout deletes the session row, but it cannot delete a token out of page
// source the visitor has already loaded. Access survived logout, over every
// artifact, every collection, the share table and the BYO provider key, and
// could be withdrawn only by rotating the secret for everyone.
//
// The fix is that the credential is derived from the request
// (pagecredential.go). This file is what keeps it derived, and it is written
// as a route walk rather than a handful of page assertions for the reason
// csrf_test.go (av-ke2m) and renderheaders_test.go (av-nr0p) are: the failure
// mode is a *new* page that nobody thought to check, and it is silent — the
// page works perfectly while it leaks.

// pageRoute is one GET route the app origin answers, plus a concrete path to
// request it at. The path is what makes the walk an actual test rather than an
// inventory: every route is fetched and its response body inspected.
type pageRoute struct {
	route string
	// path is the concrete URL to request. "{id}" is replaced with a real
	// artifact's id so the artifact pages render fully — a 404 page would
	// contain no token no matter how badly the credential logic were broken.
	path string
}

// appOriginGETRoutePaths is every GET route the app mux registers. A route
// missing from here fails the walk below on purpose: a page route that ships
// without a row is a page nobody checked for the leak this file exists to
// prevent.
var appOriginGETRoutePaths = []pageRoute{
	{route: "/api/mobile/v1/library/{artifactID}/schedules", path: "/api/mobile/v1/library/{id}/schedules"},
	{route: "/api/mobile/v1/agent", path: "/api/mobile/v1/agent"},
	{route: "/api/mobile/v1/library/{artifactID}/transcripts", path: "/api/mobile/v1/library/{id}/transcripts"},
	{route: "/api/mobile/v1/library/{artifactID}/transcripts/{sessionID}", path: "/api/mobile/v1/library/{id}/transcripts/none"},
	{route: "/api/mobile/v1/sessions/{sessionID}/events", path: "/api/mobile/v1/sessions/none/events"},
	{route: "/api/home-templates", path: "/api/home-templates"},
	{route: "/api/mobile/v1/templates", path: "/api/mobile/v1/templates"},
	{route: "/api/mobile/v1/library/{artifactID}/home-widget", path: "/api/mobile/v1/library/{id}/home-widget"},
	{route: "/api/mobile/v1/library/{artifactID}/versions", path: "/api/mobile/v1/library/{id}/versions"},
	{route: "/mobile/open/{bindingID}", path: "/mobile/open/none"},
	{route: "/api/artifacts/{artifactID}/home-widget", path: "/api/artifacts/{id}/home-widget"},
	{route: "/api/mobile/v1/library/{artifactID}/review", path: "/api/mobile/v1/library/{id}/review"},
	{route: "/api/mobile/v1/bindings", path: "/api/mobile/v1/bindings"},
	{route: "/api/mobile/v1/picker", path: "/api/mobile/v1/picker"},
	{route: "/api/mobile/v1/bindings/{bindingID}/projection", path: "/api/mobile/v1/bindings/none/projection"},
	{route: "/api/mobile/v1/bindings/{bindingID}/operations/{operationID}", path: "/api/mobile/v1/bindings/none/operations/none"},
	{route: "/mobile/authorize", path: "/mobile/authorize"},
	{route: "/api/devices", path: "/api/devices"},
	{route: "/api/mobile/v1/capabilities", path: "/api/mobile/v1/capabilities"},
	{route: "/api/mobile/v1/library", path: "/api/mobile/v1/library"},
	{route: "/.well-known/oauth-authorization-server", path: "/.well-known/oauth-authorization-server"},
	{route: "/oauth/authorize", path: "/oauth/authorize"},
	{route: "/search", path: "/search?q=owner"},
	{route: "/activity", path: "/activity"},
	{route: "/partials/gallery-grid/activity", path: "/partials/gallery-grid/activity"},
	{route: "/partials/gallery-grid/search", path: "/partials/gallery-grid/search?q=owner"},
	{route: "/shared", path: "/shared"},
	{route: "/shared-by-me", path: "/shared-by-me"},
	{route: "/partials/gallery-grid/shared", path: "/partials/gallery-grid/shared"},
	{route: "/partials/gallery-grid/shared-by-me", path: "/partials/gallery-grid/shared-by-me"},
	{route: "/artifacts/{artifactID}/widget/viewer/open", path: "/artifacts/{id}/widget/viewer/open"},
	// The server-rendered pages — the ones that carry a bootstrap <script>,
	// and therefore the whole point of this file.
	{route: "/", path: "/"},
	{route: "/new", path: "/new"},
	{route: "/agent", path: "/agent?artifact={id}"},
	{route: "/artifacts/{artifactID}", path: "/artifacts/{id}"},
	{route: "/artifacts/{artifactID}/edit", path: "/artifacts/{id}/edit"},
	{route: "/artifacts/{artifactID}/open", path: "/artifacts/{id}/open"},
	{route: "/artifacts/{artifactID}/widget/open", path: "/artifacts/{id}/widget/open"},
	// The account list (av-utap). It carries a bootstrap like the other pages,
	// and it is the one whose leak would matter most: its script resets other
	// people's passwords, so a service token embedded beside the session
	// cookie would be authority over the whole user directory that the
	// admin's own logout could not take back.
	{route: "/admin/users", path: "/admin/users"},
	// A person's own account (av-qo05). It carries the same bootstrap, and
	// the leak would be the mirror image of the one above: not authority over
	// everyone else's account, but a credential over your own that outlives
	// the logout you performed because you were worried about it.
	{route: "/profile", path: "/profile"},
	{route: "/settings", path: "/settings"},
	{route: "/partials/agent-grants", path: "/partials/agent-grants"},
	{route: "/api/library/look", path: "/api/library/look"},
	{route: "/partials/library-look", path: "/partials/library-look"},
	{route: "/partials/ai-permissions", path: "/partials/ai-permissions"},
	{route: "/api/agent-grants", path: "/api/agent-grants"},
	{route: "/api/agent/credential", path: "/api/agent/credential"},
	{route: "/connections", path: "/connections?artifact={id}"},
	{route: "/partials/connection-artifacts", path: "/partials/connection-artifacts?connection={connection}"},
	{route: "/partials/connections", path: "/partials/connections?artifact={id}"},
	{route: "/partials/network-warnings", path: "/partials/network-warnings?artifact={id}"},
	{route: "/partials/network-approval", path: "/partials/network-approval?artifact={id}&mode=new"},
	{route: "/partials/agent-connection-requests", path: "/partials/agent-connection-requests?artifact={id}"},

	// htmx fragments: page markup by another name, so they are held to the
	// same rule as the pages they are swapped into.
	{route: "/partials/gallery-grid", path: "/partials/gallery-grid"},
	{route: "/partials/agent-history", path: "/partials/agent-history?artifact={id}"},
	{route: "/partials/agent-transcript", path: "/partials/agent-transcript?artifact={id}&session=s"},
	{route: "/partials/card-widget", path: "/partials/card-widget?artifact={id}"},
	{route: "/partials/tag-panel", path: "/partials/tag-panel?artifact={id}"},
	{route: "/partials/edit-actions", path: "/partials/edit-actions?artifact={id}"},
	{route: "/partials/edit-versions", path: "/partials/edit-versions?artifact={id}"},
	{route: "/partials/edit-origins", path: "/partials/edit-origins?artifact={id}"},
	{route: "/partials/asset-panel", path: "/partials/asset-panel?artifact={id}"},
	{route: "/partials/capability-cluster", path: "/partials/capability-cluster?artifact={id}"},
	{route: "/partials/share-panel", path: "/partials/share-panel?artifact={id}"},
	{route: "/partials/version-viewer", path: "/partials/version-viewer?artifact={id}&seq=1"},

	// Static and public surfaces. They embed nothing per-request, which is
	// exactly the claim being checked.
	{route: "/assets/*", path: "/assets/gallery/api.js"},
	{route: "/manifest.json", path: "/manifest.json"},
	{route: "/favicon.ico", path: "/favicon.ico"},
	{route: "/s/{shareID}", path: "/s/some-share"},
	{route: "/s/{shareID}/widget", path: "/s/some-share/widget"},
	{route: "/api/settings/public", path: "/api/settings/public"},

	// The authenticated API. A JSON response has no business echoing the
	// service token either, and including the group means the walk covers the
	// whole mux rather than a subset someone has to keep re-drawing.
	{route: "/api/artifacts/", path: "/api/artifacts"},
	{route: "/api/artifacts/{artifactID}/", path: "/api/artifacts/{id}"},
	{route: "/api/artifacts/{artifactID}/actions", path: "/api/artifacts/{id}/actions"},
	{route: "/api/artifacts/{artifactID}/agent-diagnostics", path: "/api/artifacts/{id}/agent-diagnostics"},
	{route: "/api/artifacts/{artifactID}/state", path: "/api/artifacts/{id}/state"},
	{route: "/api/artifacts/{artifactID}/state/events", path: "/api/artifacts/{id}/state/events"},
	{route: "/api/agent/connections", path: "/api/agent/connections"},
	{route: "/api/artifacts/{artifactID}/setup", path: "/api/artifacts/{id}/setup"},
	{route: "/api/artifacts/{artifactID}/connections", path: "/api/artifacts/{id}/connections"},
	{route: "/api/artifacts/{artifactID}/agent-connections", path: "/api/artifacts/{id}/agent-connections"},
	{route: "/api/artifacts/{artifactID}/agent-permissions", path: "/api/artifacts/{id}/agent-permissions"},
	{route: "/api/artifacts/{artifactID}/relay-bundle", path: "/api/artifacts/{id}/relay-bundle"},
	{route: "/api/artifacts/{artifactID}/relay-grant", path: "/api/artifacts/{id}/relay-grant"},
	{route: "/api/artifacts/{artifactID}/inference", path: "/api/artifacts/{id}/inference"},
	{route: "/api/artifacts/{artifactID}/relay-schedules", path: "/api/artifacts/{id}/relay-schedules"},
	{route: "/api/connections", path: "/api/connections"},
	{route: "/api/connections/oauth/github/callback", path: "/api/connections/oauth/github/callback"},
	{route: "/api/artifacts/{artifactID}/assets", path: "/api/artifacts/{id}/assets"},
	{route: "/api/artifacts/{artifactID}/assets/export", path: "/api/artifacts/{id}/assets/export"},
	{route: "/api/artifacts/{artifactID}/export", path: "/api/artifacts/{id}/export"},
	{route: "/api/artifacts/{artifactID}/origins", path: "/api/artifacts/{id}/origins"},
	{route: "/api/artifacts/{artifactID}/preview", path: "/api/artifacts/{id}/preview"},
	{route: "/api/artifacts/{artifactID}/widget", path: "/api/artifacts/{id}/widget"},
	{route: "/api/artifacts/{artifactID}/shares", path: "/api/artifacts/{id}/shares"},
	{route: "/api/artifacts/{artifactID}/versions", path: "/api/artifacts/{id}/versions"},
	{route: "/api/artifacts/{artifactID}/transcripts", path: "/api/artifacts/{id}/transcripts"},
	{route: "/api/artifacts/{artifactID}/transcripts/{sessionID}", path: "/api/artifacts/{id}/transcripts/s"},
	{route: "/api/agent/key", path: "/api/agent/key"},
	{route: "/api/agent/sessions/{sessionID}/questions/{requestID}", path: "/api/agent/sessions/none/questions/none"},
	{route: "/api/agent/sessions/{sessionID}/interactions/{requestID}", path: "/api/agent/sessions/none/interactions/none"},
	{route: "/api/agent/sessions/{sessionID}/privacy", path: "/api/agent/sessions/none/privacy?stream_id=none"},
	// SSE. With no agent manager configured it answers "not enabled" and
	// returns, so walking it does not park the test on an open stream.
	{route: "/api/agent/sessions/{sessionID}/events", path: "/api/agent/sessions/none/events"},
	{route: "/api/collections/", path: "/api/collections"},
	{route: "/api/tags/", path: "/api/tags"},
	{route: "/api/admin/users/", path: "/api/admin/users"},
	{route: "/api/admin/connector-usage", path: "/api/admin/connector-usage"},

	// The login flow, registered only when a login is configured. Requested
	// last, because logging out is one of them.
	//
	// /auth/login is the one page here that renders markup rather than
	// redirecting (av-q30x gave it a form), so it is exactly the kind of route
	// this walk exists for. /auth/sso only redirects to the provider.
	{route: "/auth/login", path: "/auth/login"},
	{route: "/auth/sso", path: "/auth/sso"},
	{route: "/auth/callback", path: "/auth/callback"},
	{route: "/auth/logout", path: "/auth/logout"},
}

const undeclaredPageRouteMsg = `GET %s is registered on the app origin but has no row in appOriginGETRoutePaths.

That list is a credential invariant (av-5imk), not bookkeeping. A server-rendered
page authenticates its own API calls with a credential its bootstrap <script>
carries, and the wrong answer there is the operator's AUTH_TOKEN — a full-authority
service credential that logout cannot revoke and that only a secret rotation can
withdraw. The failure is silent: the page works perfectly while it leaks.

Add {route: "%[1]s", path: "<a concrete URL to request it at>"} to the list. The
walk will fetch it and assert the response body does not contain the token. If it
does, derive the page's credential from the request via Router.pageCredentials
instead of reading ro.cfg.AuthToken.

See docs/security.md §1.5.`

// pageCredentialToken is deliberately not a word that appears in page markup,
// so a body match means the token and nothing else.
const pageCredentialToken = "operator-service-token-9f3c1a"

// newPageCredentialRouter builds an instance with the distinctive token above,
// optionally behind an identity provider, and returns it with one stored
// artifact for the artifact-scoped routes to render.
func newPageCredentialRouter(t *testing.T, idp auth.IdentityProvider, opts ...func(*Config)) (*Router, string) {
	t.Helper()

	f, err := os.CreateTemp("", "test-pagecred-*.db")
	require.NoError(t, err)
	f.Close()
	t.Cleanup(func() { os.Remove(f.Name()) })

	st, err := store.OpenSQLite(f.Name())
	require.NoError(t, err)
	t.Cleanup(func() { st.Close() })

	blobDir, err := os.MkdirTemp("", "test-pagecred-blobs-*")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(blobDir) })

	bl, err := blob.NewFSStore(blobDir)
	require.NoError(t, err)

	box, err := secrets.Load("test-secret", "")
	require.NoError(t, err)

	cfg := Config{
		Store: st,

		Blob:         bl,
		AppOrigin:    "https://app.test",
		RenderOrigin: "https://render.test",
		AuthToken:    pageCredentialToken,
		MCPURL:       "https://agents.example.test/mcp",
		Secrets:      box,
		Identity:     idp,
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	ro := NewRouter(cfg)

	// Ingest through the API with the static token, so the artifact exists
	// however the pages are later authenticated.
	body, _ := json.Marshal(map[string]any{
		"title":             "Walked Artifact",
		"body":              "<html><body><h1>hi</h1></body></html>",
		"network_allowlist": []string{},
	})
	req := httptest.NewRequest("POST", "/api/artifacts", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+pageCredentialToken)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	ro.ServeHTTP(w, req)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())

	var created struct {
		Artifact struct{ ID string } `json:"artifact"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	require.NotEmpty(t, created.Artifact.ID)

	// An edit on top of it, so the version viewer's row (av-vw7r) has an earlier
	// version to render a frame for rather than the current one's refusal — a
	// walk that only ever saw the refusal would pass without having looked at the
	// page it is there to check.
	edit, _ := json.Marshal(map[string]any{"body": "<html><body><h1>edited</h1></body></html>"})
	req = httptest.NewRequest("PATCH", "/api/artifacts/"+created.Artifact.ID, bytes.NewReader(edit))
	req.Header.Set("Authorization", "Bearer "+pageCredentialToken)
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	ro.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	return ro, created.Artifact.ID
}

// walkAppOriginGETRoutes checks the declaration against the mux in both
// directions — no route without a row, no row without a route — and returns the
// declared rows so the callers below can request them.
func walkAppOriginGETRoutes(t *testing.T, routers ...*Router) []pageRoute {
	t.Helper()

	declared := map[string]bool{}
	for _, row := range appOriginGETRoutePaths {
		require.False(t, declared[row.route], "duplicate row for %s", row.route)
		require.NotEmpty(t, row.path, "%s: a row needs a concrete path to request", row.route)
		declared[row.route] = true
	}

	seen := map[string]bool{}
	for _, ro := range routers {
		require.NoError(t, chi.Walk(ro.Mux, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
			if method != http.MethodGet || seen[route] {
				return nil
			}
			seen[route] = true
			assert.True(t, declared[route], undeclaredPageRouteMsg, route)
			return nil
		}))
	}
	for route := range declared {
		assert.True(t, seen[route],
			"appOriginGETRoutePaths lists %s but the app mux no longer registers it — drop the stale row", route)
	}
	return appOriginGETRoutePaths
}

// TestNoPageHandsASessionVisitorTheServiceToken is the ticket, as a test.
//
// It logs in, then requests every GET route the app origin answers with that
// session's cookie, and asserts none of the responses contains the static
// token. A page that embedded it would be handing a logged-in user a
// credential their own logout cannot take back.
func TestNoPageHandsASessionVisitorTheServiceToken(t *testing.T) {
	idp := &stubProvider{identities: []auth.Identity{{ExternalID: "sub-1", Email: "a@example.test"}}}
	ro, artifactID := newPageCredentialRouter(t, idp)
	account := enablePickerAccount(t, ro)
	paths := strings.NewReplacer("{id}", artifactID, "{connection}", account.ID)
	ro.cfg.Actions = testActionRunner(t)

	rendered := 0
	for _, row := range walkAppOriginGETRoutes(t, ro) {
		path := paths.Replace(row.path)
		// A fresh session per request: /auth/logout is one of the routes
		// being walked, and it revokes the cookie it is given.
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(runLogin(t, ro))
		preview := row.route == "/api/artifacts/{artifactID}/preview"
		if preview {
			// Exercise the successful response that carries both preview credentials.
			req.Header.Set("X-Exhibit-State-Channel", ro.tokens.ArtifactChannel(artifactID, defaultOwnerID))
		}
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, req)
		if preview {
			require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		}

		body := w.Body.String()
		assert.NotContains(t, body, pageCredentialToken,
			"GET %s handed a session-authenticated visitor the service token.\n"+
				"Its bootstrap must carry Router.pageCredentials(r), which emits nothing here: "+
				"the session cookie already authenticates the page's own fetches, and a bearer "+
				"token embedded beside it survives the logout that deletes the session (av-5imk).",
			path)
		if strings.Contains(body, "const TOKEN = ") {
			rendered++
			assert.Contains(t, body, `const TOKEN = "";`,
				"GET %s renders a bootstrap, so it must state the empty credential explicitly — "+
					"its page JS branches on TOKEN being falsy", path)
		}
	}
	// The walk must not pass by rendering no bootstraps at all.
	assert.GreaterOrEqual(t, rendered, 5,
		"expected every server-rendered page to emit a TOKEN bootstrap; only %d did", rendered)
}

// The single-user instance is the one this feature must not touch. It has no
// identity provider, therefore no session and no second credential — the static
// token is the only thing its page JS can authenticate with, and its page
// visitor is by construction the operator who already holds it.
func TestSingleUserPageStillCarriesTheStaticToken(t *testing.T) {
	ro, artifactID := newPageCredentialRouter(t, nil)

	for _, path := range []string{"/", "/new", "/artifacts/" + artifactID, "/artifacts/" + artifactID + "/edit"} {
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		require.Equal(t, http.StatusOK, w.Code, path)
		assert.Contains(t, w.Body.String(), `const TOKEN = "`+pageCredentialToken+`";`,
			"GET %s on an instance with no identity provider must behave exactly as it always "+
				"has: the static token is its only credential (av-5imk)", path)
		assert.Contains(t, w.Body.String(), "const READ_ONLY = false;", path)
	}
}

// The three cases, at the one function that decides them. The walk above
// covers the two an HTTP request can currently produce; nothing marks a *page*
// request as a public visitor yet (av-wmp6 marks API requests only), so the
// anonymous case is asserted here, where it can be constructed.
func TestPageCredentialsPerVisitor(t *testing.T) {
	single, _ := newPageCredentialRouter(t, nil)
	withIdentity, _ := newPageCredentialRouter(t, &stubProvider{})

	req := func(ctx context.Context) *http.Request {
		return httptest.NewRequest("GET", "/", nil).WithContext(ctx)
	}
	anonymous := withPrincipal(context.Background(), Principal{Kind: PrincipalPublic, ReadOnly: true})
	session := withPrincipal(context.Background(), Principal{Kind: PrincipalSession})

	assert.Equal(t, pageCredentials{Locale: messages.EnglishUS, Token: pageCredentialToken, StateWritable: true},
		single.pageCredentials(req(context.Background())),
		"single-user: the static token is the only credential the instance has")

	assert.Equal(t, pageCredentials{Locale: messages.EnglishUS, StateWritable: true},
		withIdentity.pageCredentials(req(session)),
		"session-authenticated: the cookie is the credential, so the page is handed none")

	assert.Equal(t, pageCredentials{Locale: messages.EnglishUS, ReadOnly: true},
		single.pageCredentials(req(anonymous)),
		"anonymous: no credential, and the page's JS refuses writes locally rather than erroring")
	assert.Equal(t, pageCredentials{Locale: messages.EnglishUS, ReadOnly: true},
		withIdentity.pageCredentials(req(anonymous)),
		"anonymous, identity configured: same answer — nothing about the instance grants a stranger authority")

	// The dangerous middle case: a provider is configured but this request
	// resolved no session. That is a public visitor or a hole in sessionGate,
	// and the static token is not the right answer to either — nor is a page
	// whose JS believes its writes will land, since the state routes would
	// 401 a request with no credential behind it.
	assert.Equal(t, pageCredentials{Locale: messages.EnglishUS, StateWritable: false},
		withIdentity.pageCredentials(req(context.Background())),
		"identity configured, no session resolved: withhold the token and the writability")

	// The same middle case, reached the other way. An instance whose login is a
	// local credential issues sessions exactly as a provider-backed one does, so
	// a page render that resolved none is the same two possibilities and
	// deserves the same answer. It did not get it while the test was spelled
	// "is there an identity provider?" — and since av-jviu seeds an account on
	// first boot, this is now the configuration a self-hoster actually runs.
	withLocal, _ := newPageCredentialRouter(t, nil, func(c *Config) { c.LocalUsers = true })
	assert.Equal(t, pageCredentials{Locale: messages.EnglishUS, StateWritable: false},
		withLocal.pageCredentials(req(context.Background())),
		"local login configured, no session resolved: withhold, exactly as for a provider")
	assert.Equal(t, pageCredentials{Locale: messages.EnglishUS, StateWritable: true},
		withLocal.pageCredentials(req(session)),
		"local login, session-authenticated: the cookie is the credential")

	// ReadOnly comes from the resolved Principal's own field, not from
	// re-deriving "is this an anonymous public visitor" — a non-public,
	// non-anonymous Principal that is nonetheless read-only (the shape a
	// shared artifact's viewer will have, av-7k7b) must still come out
	// read-only rather than being missed because it isn't PrincipalPublic.
	readOnlySession := withPrincipal(context.Background(), Principal{Kind: PrincipalSession, ReadOnly: true})
	assert.Equal(t, pageCredentials{Locale: messages.EnglishUS, ReadOnly: true},
		withIdentity.pageCredentials(req(readOnlySession)),
		"session-authenticated but read-only: no token (the cookie is the credential), and ReadOnly must still be honored")

	// StateWritable is not ReadOnly inverted, and this is where the two part
	// company (av-v991). A visitor writes an artifact's saved data when they
	// have a principal to write it as, so the anonymous cases above are false
	// and everyone else is true. The recipient — read-only about the artifact,
	// state-writable within it — is made by forArtifactOwnedBy below, which is
	// why it is asserted there rather than here.
	assert.False(t, single.pageCredentials(req(anonymous)).StateWritable,
		"an anonymous visitor has no principal whose rows a write could land in")
	assert.True(t, withIdentity.pageCredentials(req(session)).StateWritable,
		"a signed-in person does")
}

// The SSE stream is the one API call a page cannot credential with a header —
// EventSource sets none — so it is also the one that a page carrying no token
// would silently lose. It authenticates on the session cookie instead.
func TestEventStreamAcceptsTheSessionCookie(t *testing.T) {
	idp := &stubProvider{identities: []auth.Identity{{ExternalID: "sub-1", Email: "a@example.test"}}}
	ro, _ := newPageCredentialRouter(t, idp)

	// No credential at all is still refused.
	w := httptest.NewRecorder()
	ro.ServeHTTP(w, httptest.NewRequest("GET", "/api/agent/sessions/none/events", nil))
	assert.Equal(t, http.StatusUnauthorized, w.Code)

	// The session cookie authenticates it, so the handler gets as far as
	// looking for the session (absent here: no agent manager is configured).
	req := httptest.NewRequest("GET", "/api/agent/sessions/none/events", nil)
	req.AddCookie(runLogin(t, ro))
	w = httptest.NewRecorder()
	ro.ServeHTTP(w, req)
	assert.NotEqual(t, http.StatusUnauthorized, w.Code,
		"an EventSource opened by a session-authenticated page carries only the cookie (av-5imk); "+
			"refusing it would break the agent surface on every instance with an identity provider")

	// The static token in the query string does *not* work, on this or any
	// instance (av-rgp1). A single-user instance's page opens the same stream
	// with a session-bound ticket instead.
	req = httptest.NewRequest("GET", "/api/agent/sessions/none/events?token="+pageCredentialToken, nil)
	w = httptest.NewRecorder()
	ro.ServeHTTP(w, req)
	assert.Equal(t, http.StatusUnauthorized, w.Code,
		"the service token is not a stream credential: a URL reaches logs and history")

	ticket, err := ro.sseTickets.Issue("none", defaultOwnerID)
	require.NoError(t, err)
	req = httptest.NewRequest("GET", "/api/agent/sessions/none/events?ticket="+url.QueryEscape(ticket), nil)
	w = httptest.NewRecorder()
	ro.ServeHTTP(w, req)
	assert.NotEqual(t, http.StatusUnauthorized, w.Code)
}

// authorizationHeaderKeyRe matches "Authorization" used as an object/header
// key, whichever quote style (or none, for a shorthand key) wraps it — a
// literal 'Authorization' check would miss "Authorization" or `Authorization`.
// Requiring the colon or comma that follows a key keeps it from flagging the
// word appearing elsewhere (a comment, a longer identifier).
var authorizationHeaderKeyRe = regexp.MustCompile(`Authorization['"` + "`" + `]?\s*[:,]`)

// The page scripts must spend the credential through one function, because a
// call site that builds its own Authorization header is exactly the defect
// pageCredentials cannot prevent from the server side.
func TestPageScriptsUseTheSharedAPIClient(t *testing.T) {
	ro := newTestRouter(t)

	api := galleryAsset(t, ro, "/assets/gallery/api.js")
	assert.Contains(t, api, "window.apiFetch")
	assert.Contains(t, api, "window.apiEventSource")

	for _, name := range []string{"index.js", "new.js", "detail.js", "edit.js", "modify-session.js", "state.js"} {
		js := galleryAsset(t, ro, "/assets/gallery/"+name)
		assert.False(t, authorizationHeaderKeyRe.MatchString(js),
			"%s builds its own Authorization header; call apiFetch instead, which knows which "+
				"of the three credential cases this page render landed in (av-5imk)", name)
		assert.NotContains(t, js, "new EventSource(",
			"%s opens an SSE stream directly; call apiEventSource instead, which appends the "+
				"token only when the page was given one (av-5imk)", name)
	}
}

// The recipient's shape, and the reason StateWritable is a separate field
// (av-v991). forArtifactOwnedBy only ever REMOVES authority, and what it
// removes is authority over the artifact — its body, its allowlist, its
// capability approvals. The data the artifact saves while somebody uses it is
// not the artifact, and taking that away too would leave a granted tool
// forgetting everything on every reload, which is not a shared tool at all.
func TestANonOwnerKeepsTheStateWriteAndLosesEverythingElse(t *testing.T) {
	owner := pageCredentials{Token: "t", StateWritable: true}

	own := owner.forArtifactOwnedBy(7, 7)
	assert.False(t, own.ReadOnly, "an owner looking at their own artifact is unchanged")
	assert.True(t, own.StateWritable)

	granted := owner.forArtifactOwnedBy(7, 9)
	assert.True(t, granted.ReadOnly, "somebody else's artifact is not theirs to change")
	assert.True(t, granted.StateWritable, "what they type into it is still theirs")

	// And the removal only ever removes: a visitor who could not write state
	// before does not acquire it by looking at their own library.
	anonymous := pageCredentials{ReadOnly: true}
	assert.False(t, anonymous.forArtifactOwnedBy(7, 7).StateWritable)
}
