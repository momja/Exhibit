package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/momja/Jigsmith/internal/auth"
	"github.com/momja/Jigsmith/internal/blob"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/rendertoken"
	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/momja/Jigsmith/internal/store/storetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// av-syug. av-swzv made owner_id a real predicate on every API query; the page
// routes never got it. They are registered outside the API's auth group,
// sessionGate resolved their user and propagated only a boolean, and
// ownerIDFromCtx quietly answered "owner 1" — so a user whose owner_id was 2
// logged in, loaded `/`, and was served owner 1's library. renderURLs minted
// that page's frame tokens from the same value, so the artifacts rendered too:
// bodies and inlined state, inside the wrong user's gallery.
//
// This file is what keeps the owner attached, and it is a route walk rather
// than a handful of page assertions for the reason csrf_test.go (av-ke2m),
// renderheaders_test.go (av-nr0p) and pagecredential_test.go (av-5imk) are: the
// failure mode is a *new* page nobody thought to check, and it is silent. The
// page renders perfectly; it just renders somebody else's shelf.

// Distinctive markers, so a body match means the leak and not a coincidence.
const (
	ownerOneTitle = "OwnerOneShelfTitle9f3c"
	ownerOneBody  = "OwnerOneBodyMarker9f3c"
	ownerOneState = "OwnerOneStateMarker9f3c"
	ownerTwoTitle = "OwnerTwoShelfTitle9f3c"
	ownerTwoBody  = "OwnerTwoBodyMarker9f3c"
	ownerTwoState = "OwnerTwoStateMarker9f3c"
)

// pageOwnerRoute is one GET route the app origin answers, and the claim being
// made about it: either it reads the library — in which case it must read it as
// the requester, and the walk proves that with two real owners — or it does
// not, in which case the row has to say why.
type pageOwnerRoute struct {
	route string
	// ownerScoped routes are exercised twice, with "{id}" replaced by the
	// session owner's artifact and then by the other owner's. The first
	// request is the non-vacuity control: a route that answers nothing at all
	// would pass the leak assertions trivially.
	ownerScoped bool
	ownPath     string
	foreignPath string
	// scopedByHandler marks routes whose principal scope is proven by a
	// dedicated test instead of this walk's ordinary-library fixture. The
	// SSE handler resolves its own owner; shared galleries need grants and
	// links absent from that fixture. Their tests must also prove that the
	// page group supplies the single-user principal.
	// This still promises principal isolation, backed by coveredBy.
	scopedByHandler bool
	// coveredBy is the test file that pins ownership for a scopedByHandler
	// row, since this walk cannot exercise it directly. Required exactly when
	// scopedByHandler is true, so a handler-scoped exemption is a claim
	// backed by a named test rather than an assertion nobody checks.
	coveredBy string
	// why is required of every row that claims exemption, so "not owner-scoped"
	// is an argument someone made rather than a box left unticked.
	why string
}

// appOriginGETOwnerScope is every GET route the app mux registers. A route
// missing from here fails the walk on purpose.
var appOriginGETOwnerScope = []pageOwnerRoute{
	{route: "/activity", scopedByHandler: true, coveredBy: "galleryredesign_test.go", why: "Owner-scoped version activity and conversations"},
	{route: "/partials/gallery-grid/activity", scopedByHandler: true, coveredBy: "galleryredesign_test.go", why: "Same owner-scoped activity selection"},
	{route: "/.well-known/oauth-authorization-server", why: "Public static metadata; reads no library"},
	{route: "/api/artifacts/{artifactID}/home-widget", why: "Owner-only document and history, covered by home_widget_test.go"},
	{route: "/api/mobile/v1/library/{artifactID}/review", why: "Scoped mobile credential and current viewer checked by home_widget_test.go"},
	{route: "/api/mobile/v1/bindings", why: "Scoped mobile credential and current viewer checked by home_widget_test.go"},
	{route: "/api/mobile/v1/picker", why: "Scoped mobile credential and current viewer checked by home_widget_test.go"},
	{route: "/api/mobile/v1/bindings/{bindingID}/projection", why: "Scoped mobile credential and current viewer checked by home_widget_test.go"},
	{route: "/api/mobile/v1/bindings/{bindingID}/operations/{operationID}", why: "Scoped mobile credential and current viewer checked by home_widget_test.go"},
	{route: "/mobile/open/{bindingID}", scopedByHandler: true, coveredBy: "home_lifecycle_test.go",
		why: "Rechecks session or single-user viewer, live device, grant and active binding before redirect"},
	{route: "/api/home-templates", why: "Templates are server-authored constants. A device reads definitions and history only for owned tools, tested in home_templates_test.go"},
	{route: "/api/mobile/v1/templates", why: "Templates are server-authored constants. A device reads definitions and history only for owned tools, tested in home_templates_test.go"},
	{route: "/api/mobile/v1/library/{artifactID}/home-widget", why: "Templates are server-authored constants. A device reads definitions and history only for owned tools, tested in home_templates_test.go"},
	{route: "/api/mobile/v1/library/{artifactID}/versions", why: "Templates are server-authored constants. A device reads definitions and history only for owned tools, tested in home_templates_test.go"},
	{route: "/api/mobile/v1/agent", why: "Foreground device, owner-scoped chat and conversation history only"},
	{route: "/api/mobile/v1/library/{artifactID}/transcripts", why: "Foreground device, owner-scoped chat and conversation history only"},
	{route: "/api/mobile/v1/library/{artifactID}/transcripts/{sessionID}", why: "Foreground device, owner-scoped chat and conversation history only"},
	{route: "/api/mobile/v1/sessions/{sessionID}/events", why: "Foreground device, owner-scoped chat and conversation history only"},
	{route: "/api/mobile/v1/library/{artifactID}/schedules", why: "Mobile foreground viewer can inspect only their own scheduled saves."},
	{route: "/mobile/authorize", scopedByHandler: true, coveredBy: "mobile_test.go", why: "Requires a browser session and shows its account on the device consent page"},
	{route: "/api/mobile/v1/capabilities", why: "Public protocol negotiation contains no account data"},
	{route: "/api/mobile/v1/library", why: "Only the mobile foreground principal can list its accessible tools, tested in mobile_test.go"},
	{route: "/api/devices", why: "Session-only device management, tested in mobile_test.go"},
	{route: "/oauth/authorize", scopedByHandler: true, coveredBy: "oauth_test.go", why: "Consent reads no artifacts; approval binds the grant to the session owner, or the no-login operator"},
	{route: "/api/library/look", scopedByHandler: true, coveredBy: "library_look_test.go", why: "Reads the authenticated owner’s library default without accepting an owner ID"},
	{route: "/partials/library-look", scopedByHandler: true, coveredBy: "library_look_test.go", why: "Reads the authenticated owner’s library default without accepting an owner ID"},
	{route: "/partials/ai-permissions", scopedByHandler: true, coveredBy: "inference_test.go", why: "Lists only the caller’s own AI permissions (owned approvals and their own consents), with no owner id accepted"},
	{route: "/partials/agent-grants", scopedByHandler: true, coveredBy: "agentgrants_test.go", why: "Lists only the caller’s library grants, with no owner id accepted; tested with two owners and a no-login instance"},
	{route: "/api/agent-grants", why: "API owner-only grant listing, covered by agentgrants_test.go"},
	{route: "/api/agent/connections", scopedByHandler: true, coveredBy: "access_review_test.go", why: "Only a library grant can discover its owner’s services. Artifact details require ownership, even for shared artifacts."},
	{route: "/api/agent/credential", why: "Describes only the authenticated agent credential, covered by agentgrants_test.go"},
	// These selections need grants/links, unlike the ordinary owner library.
	// Their dedicated tests cover both session and single-user principals.
	{route: "/search", scopedByHandler: true, coveredBy: "searchgallery_test.go", why: "Viewer-scoped owned and granted selection; TestSearchGalleryAccessibleCards"},
	{route: "/partials/gallery-grid/search", scopedByHandler: true, coveredBy: "searchgallery_test.go", why: "Same viewer-scoped search as /search"},
	{route: "/shared", scopedByHandler: true, coveredBy: "sharedgallery_test.go", why: "Viewer selection; TestSharedGalleryRoutesResolveSingleUserOwner and TestSharedGalleryRecipientCardsAndRevocation"},
	{route: "/shared-by-me", scopedByHandler: true, coveredBy: "sharedgallery_test.go", why: "Owner shared-only selection; TestSharedGalleryRoutesResolveSingleUserOwner and TestSharedByGallerySelection"},
	{route: "/partials/gallery-grid/shared", scopedByHandler: true, coveredBy: "sharedgallery_test.go", why: "Same viewer selection as /shared"},
	{route: "/partials/gallery-grid/shared-by-me", scopedByHandler: true, coveredBy: "sharedgallery_test.go", why: "Same owner shared-only selection as /shared-by-me"},
	{route: "/artifacts/{artifactID}/widget/viewer/open", ownerScoped: true, ownPath: "/artifacts/{id}/widget/viewer/open", foreignPath: "/artifacts/{id}/widget/viewer/open"},
	// The server-rendered pages and their htmx fragments: everything that
	// reads the library on the visitor's behalf without going through the
	// API's auth group. These are the routes this ticket is about.
	{route: "/", ownerScoped: true, ownPath: "/", foreignPath: "/"},
	{route: "/partials/gallery-grid", ownerScoped: true,
		ownPath: "/partials/gallery-grid", foreignPath: "/partials/gallery-grid"},
	{route: "/connections", ownerScoped: true, ownPath: "/connections?artifact={id}", foreignPath: "/connections?artifact={id}"},
	{route: "/partials/connection-artifacts", ownerScoped: true,
		ownPath: "/partials/connection-artifacts?connection={connection}", foreignPath: "/partials/connection-artifacts?connection={connection}"},
	{route: "/partials/connections", ownerScoped: true, ownPath: "/partials/connections?artifact={id}", foreignPath: "/partials/connections?artifact={id}"},
	{route: "/partials/network-warnings", ownerScoped: true, ownPath: "/partials/network-warnings?artifact={id}", foreignPath: "/partials/network-warnings?artifact={id}"},
	{route: "/partials/network-approval", ownerScoped: true, ownPath: "/partials/network-approval?artifact={id}&mode=new", foreignPath: "/partials/network-approval?artifact={id}&mode=new"},
	{route: "/partials/agent-connection-requests", ownerScoped: true, ownPath: "/partials/agent-connection-requests?artifact={id}", foreignPath: "/partials/agent-connection-requests?artifact={id}"},
	{route: "/artifacts/{artifactID}", ownerScoped: true,
		ownPath: "/artifacts/{id}", foreignPath: "/artifacts/{id}"},
	{route: "/artifacts/{artifactID}/edit", ownerScoped: true,
		ownPath: "/artifacts/{id}/edit", foreignPath: "/artifacts/{id}/edit"},
	{route: "/artifacts/{artifactID}/open", ownerScoped: true,
		ownPath: "/artifacts/{id}/open", foreignPath: "/artifacts/{id}/open"},
	{route: "/artifacts/{artifactID}/widget/open", ownerScoped: true,
		ownPath: "/artifacts/{id}/widget/open", foreignPath: "/artifacts/{id}/widget/open"},
	// The retired agent workspace's address (Exh-xj41). A redirect reads nothing
	// and grants nothing: the artifact page it names repeats every owner check,
	// so there is no library data here to scope.
	{route: "/agent", why: "a redirect to the artifact page; it reads no library data and the destination re-checks ownership (agent_redirect.go)"},
	// The history pane (av-y7td): what was said in earlier conversations about
	// an artifact, which is the owner's and nobody else's.
	{route: "/partials/agent-history", ownerScoped: true,
		ownPath: "/partials/agent-history?artifact={id}", foreignPath: "/partials/agent-history?artifact={id}"},
	{route: "/partials/agent-transcript", ownerScoped: true,
		ownPath: "/partials/agent-transcript?artifact={id}&session=s", foreignPath: "/partials/agent-transcript?artifact={id}&session=s"},
	{route: "/partials/card-widget", ownerScoped: true,
		ownPath: "/partials/card-widget?artifact={id}", foreignPath: "/partials/card-widget?artifact={id}"},
	{route: "/partials/asset-panel", ownerScoped: true,
		ownPath: "/partials/asset-panel?artifact={id}", foreignPath: "/partials/asset-panel?artifact={id}"},
	{route: "/partials/tag-panel", ownerScoped: true,
		ownPath: "/partials/tag-panel?artifact={id}", foreignPath: "/partials/tag-panel?artifact={id}"},
	{route: "/partials/edit-actions", ownerScoped: true,
		ownPath: "/partials/edit-actions?artifact={id}", foreignPath: "/partials/edit-actions?artifact={id}"},
	{route: "/partials/edit-versions", ownerScoped: true,
		ownPath: "/partials/edit-versions?artifact={id}", foreignPath: "/partials/edit-versions?artifact={id}"},
	{route: "/partials/edit-origins", ownerScoped: true,
		ownPath: "/partials/edit-origins?artifact={id}", foreignPath: "/partials/edit-origins?artifact={id}"},
	// The capability badge + popover (av-mf1x). Owner-scoped like the detail
	// page it is swapped into: another tenant without a grant gets the 404
	// the page gives them, while a recipient with a grant reads the posture
	// minus the Manage link (asserted in capability_popover_test.go).
	{route: "/partials/capability-cluster", ownerScoped: true,
		ownPath: "/partials/capability-cluster?artifact={id}", foreignPath: "/partials/capability-cluster?artifact={id}"},
	// The owner's share panel (av-6xjd). Owner-scoped for a reason beyond the
	// usual one: the fragment lists *who else* an artifact was given to, and a
	// guest list is exactly the thing a recipient — let alone another tenant —
	// must not be able to read off somebody's library.
	{route: "/partials/share-panel", ownerScoped: true,
		ownPath: "/partials/share-panel?artifact={id}", foreignPath: "/partials/share-panel?artifact={id}"},
	// An earlier version of an artifact (av-vw7r). History holds what the live
	// document never shows — code since rewritten, data since cleared — so it is
	// the most private thing a fragment can carry: another tenant gets the 404 a
	// missing artifact gets, and the frame it mints names the owner and the
	// version, nobody else (assertFramesName verifies it against the version's
	// scope).
	{route: "/partials/version-viewer", ownerScoped: true,
		ownPath: "/partials/version-viewer?artifact={id}&seq=1", foreignPath: "/partials/version-viewer?artifact={id}&seq=1"},

	// A page that reads nothing. Ingest is entirely a client-side
	// conversation with POST /api/artifacts, which authenticates itself, so
	// /new has no library data to scope. It still sits in the page group —
	// membership is cheap and keeps "page route" and "has an owner" the same
	// set — but there is nothing here to assert.
	{route: "/new", why: "loads the viewer’s theme only, without listing artifacts; covered by TestSharedThemeOnGalleryPages"},

	// Authority-scoped rather than owner-scoped, and the distinction is what
	// av-utap is about. These read the instance's *account directory* — the
	// same list whoever is looking — so there is no "somebody else's library"
	// for them to leak, and an owner is the wrong question to ask of them.
	// The question they do have to answer is the opposite one, that not
	// everyone may see them at all; that is adminOnly's (internal/api/admin.go)
	// and is pinned by admin_test.go.
	{route: "/admin/users", why: "reads the instance's account directory, not a library — guarded by adminOnly (av-utap) rather than scoped by owner"},
	{route: "/api/admin/users/", why: "same directory as JSON; API group plus adminOnly, covered by admin_test.go"},
	{route: "/api/admin/connector-usage", why: "instance-wide anonymous counters; API group plus adminOnly, covered by vendor_usage_test.go"},

	// The other account surface (av-qo05). It reads exactly one users row and
	// no library at all, so it is neither owner-scoped in this walk's sense
	// nor exempt by accident: the row it names is ownerIDFromCtx's, and the
	// route takes no id, so there is nothing to point it at somebody else
	// with. That is what makes a bare session sufficient authorization for it
	// where /admin/users needs adminOnly.
	{route: "/settings", why: "settings read only the session owner; compatibility alias /profile exercises the same handler"},
	{route: "/profile", why: "reads the caller's own users row and no library data; the account it names comes from ownerIDFromCtx, never from the request, so there is no foreign id it could be aimed at"},

	// Static and instance-level surfaces: nothing per-visitor to scope.
	{route: "/assets/*", why: "embedded static assets, identical for every visitor"},
	{route: "/manifest.json", why: "static app manifest, identical for every visitor"},
	{route: "/favicon.ico", why: "static brand mark, identical for every visitor"},
	{route: "/api/settings/public", why: "the instance's own name and description, deliberately readable by anyone"},

	// Owner-independent by design rather than by omission.
	{route: "/s/{shareID}", why: "the share row is the authorization (architecture.md §7); it redirects to the render origin and reads no library"},
	{route: "/s/{shareID}/widget", why: "same share-row authorization as /s/{shareID}, serving the widget blob (av-ei5h); it redirects to the render origin and reads no library"},
	{route: "/api/agent/sessions/{sessionID}/events", scopedByHandler: true, coveredBy: "agent_session_owner_test.go",
		why: "streams one agent session's events by id; it is owner-scoped, but by authorizeEventStream resolving the owner itself (EventSource sets no headers, so it cannot sit in a group that runs the middlewares)"},
	{route: "/api/agent/sessions/{sessionID}/questions/{requestID}", scopedByHandler: true, coveredBy: "agentquestions_test.go",
		why: "reads an in-memory agent session rather than a stored artifact; agentSession uses the request owner with Manager.Get, proven with live questions and two accounts by TestAgentQuestionsArePrivateToSessionOwner"},

	{route: "/api/agent/sessions/{sessionID}/interactions/{requestID}", scopedByHandler: true, coveredBy: "agentinteractions_test.go",
		why: "generic interaction reads and actions use owner-scoped agentSession; live two-account coverage also rejects scoped agent credentials"},

	{route: "/api/agent/sessions/{sessionID}/privacy", scopedByHandler: true, coveredBy: "agent_session_owner_test.go",
		why: "reports what one in-memory agent session is held to about saved data (Exh-uf6a); owner-scoped agentSession, proven with two accounts by TestAgentSessionRoutesRefuseAnotherOwner"},

	// The authenticated API group, which runs authMiddleware +
	// ownerMiddleware. Its owner scoping is av-ep8k's, pinned by
	// owner_scope_test.go; the rows are here so this walk covers the whole
	// mux rather than a subset someone has to keep redrawing.
	{route: "/api/artifacts/", why: "API group: authMiddleware + ownerMiddleware, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/actions", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/agent-diagnostics", scopedByHandler: true, coveredBy: "agent_diagnostics_test.go", why: "Only the exact live Modify grant can request a report from its artifact and owner. TestDiagnosticsRequireTheExactLiveModifyGrant covers the restriction."},
	{route: "/api/artifacts/{artifactID}/state", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/state/events", why: "API group, covered by owner_scope_test.go (StatePrincipalAsViewer)"},
	{route: "/api/artifacts/{artifactID}/connections", scopedByHandler: true, coveredBy: "connections_test.go", why: "API group resolves the viewer and connectionArtifact checks artifact read authority; TestConnectionSurfacesFollowTheSessionViewer verifies own and foreign requests"},
	{route: "/api/artifacts/{artifactID}/agent-connections", scopedByHandler: true, coveredBy: "connections_test.go", why: "agent metadata is restricted to the request owner; TestConnectionSurfacesFollowTheSessionViewer verifies own and foreign requests"},
	{route: "/api/artifacts/{artifactID}/agent-permissions", scopedByHandler: true, coveredBy: "agent_permissions_test.go", why: "Only the exact live browser Modify grant can inspect its own artifact. TestAgentPermissionRoutes and TestPiPermissionDecision check the scope and session binding."},
	{route: "/api/artifacts/{artifactID}/setup", scopedByHandler: true, coveredBy: "access_review_test.go", why: "The signed-in owner and the channel of the original page must agree before the review is visible."},
	{route: "/api/artifacts/{artifactID}/inference", why: "API route: GetArtifactReadableBy the session viewer; a foreign artifact is 404 (inference_test.go)"},
	{route: "/api/artifacts/{artifactID}/relay-grant", scopedByHandler: true, coveredBy: "connections_test.go", why: "relayArtifact resolves session viewer and verifies artifact access; TestConnectionSurfacesFollowTheSessionViewer verifies own and foreign requests"},
	{route: "/api/artifacts/{artifactID}/relay-schedules", scopedByHandler: true, coveredBy: "connections_test.go", why: "same viewer boundary as relay grants, covered by TestConnectionSurfacesFollowTheSessionViewer"},
	{route: "/api/artifacts/{artifactID}/relay-bundle", scopedByHandler: true, coveredBy: "connections_test.go", why: "exports require artifact ownership and include no credentials; covered by TestConnectionSurfacesFollowTheSessionViewer"},
	{route: "/api/connections", scopedByHandler: true, coveredBy: "connections_test.go", why: "connection owner is the resolved session viewer and cannot be chosen in a query; covered by TestConnectionSurfacesFollowTheSessionViewer"},
	{route: "/api/connections/oauth/github/callback", scopedByHandler: true, coveredBy: "connections_test.go", why: "callback resolves the live session and verifies one-shot state bound to browser flow; covered by TestConnectionOAuthCallbackRejectsForgedNavigation"},
	{route: "/api/artifacts/{artifactID}/assets", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/assets/export", why: "Owner-scoped asset archive, covered by assets_export_test.go and sharegrant_page_test.go"},
	{route: "/api/artifacts/{artifactID}/export", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/origins", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/preview", scopedByHandler: true, coveredBy: "artifact_preview_test.go", why: "TestArtifactPreviewRequiresCurrentViewerAndAccess checks the viewer's channel, grant and revocation before a render URL can be issued"},
	{route: "/api/artifacts/{artifactID}/widget", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/shares", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/versions", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/transcripts", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/transcripts/{sessionID}", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/artifacts/{artifactID}/transcripts/{sessionID}/attachments/{attachmentID}", scopedByHandler: true, coveredBy: "modify_files_test.go", why: "Owner-only private Modify conversation file bytes. TestModifyAttachmentRoutesOwnerHeadersDeletionAndLiveProtection proves owner, agent-grant, public and read-only refusals."},
	{route: "/api/agent/key", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/collections/", why: "API group, covered by owner_scope_test.go"},
	{route: "/api/tags/", why: "API group, covered by owner_scope_test.go"},

	// The login flow, registered only when a login is configured. It resolves
	// who the visitor is; it cannot depend on the answer.
	{route: "/auth/login", why: "the login form itself — it runs before anyone has an owner"},
	{route: "/auth/sso", why: "redirect to the identity provider"},
	{route: "/auth/callback", why: "lands the session that supplies the owner"},
	{route: "/auth/logout", why: "revokes the session; reads no library"},
}

const undeclaredOwnerScopeMsg = `GET %s is registered on the app origin but has no row in appOriginGETOwnerScope.

That list is an owner-scoping invariant (av-syug), not bookkeeping. The page routes
sit outside the API's auth group, so nothing about being an http.HandlerFunc gets a
handler the requester's owner — it arrives only because sessionGate resolved it and
ownerMiddleware backstopped it, which is what registering the route inside the page
group in setupRoutes buys. A page that skips that reads ownerIDFromCtx and gets
"nobody", and a page that reads the wrong owner serves another tenant's library and
mints frame tokens that render their artifacts and inline their state.

Add a row. If the route reads library data, set ownerScoped and give it ownPath and
foreignPath ("{id}" is substituted with an artifact belonging to the session owner and
then to another owner); the walk will prove it renders the first and refuses the
second. If it does not, say why in the row.

See docs/security.md §1.6.`

// --- fixture -----------------------------------------------------------

// twoOwnerInstance is an instance with a login and two real users, each with a
// library of their own. Two owners is the whole point: with one, every
// owner-scoping bug is invisible, which is exactly how this one shipped.
type twoOwnerInstance struct {
	ro       *Router
	ownerOne int64
	ownerTwo int64
	// artifactOne belongs to ownerOne — and ownerOne is defaultOwnerID, so it
	// is precisely what a page that fell back to the default would serve.
	artifactOne string
	artifactTwo string
	cookieTwo   *http.Cookie
}

func newTwoOwnerInstance(t *testing.T) twoOwnerInstance {
	t.Helper()
	ro, st := newIdentityTestRouter(t, &stubProvider{})
	ro.cfg.Relay.Enabled = true
	ro.cfg.Relay.SchedulesEnabled = true
	ro.cfg.Connections = connectors.New(connectors.Config{CustomEnabled: true, Store: st.(*store.SQLiteStore), Box: ro.cfg.Secrets})
	ctx := context.Background()

	one, err := st.UpsertUser(ctx, "sub-one", "one@example.test")
	require.NoError(t, err)
	two, err := st.UpsertUser(ctx, "sub-two", "two@example.test")
	require.NoError(t, err)
	require.Equal(t, defaultOwnerID, one.ID,
		"the first user must land on the owner id a single-user library is already filed under")
	require.NotEqual(t, one.ID, two.ID)

	in := twoOwnerInstance{ro: ro, ownerOne: one.ID, ownerTwo: two.ID}
	in.artifactOne = seedOwnedArtifact(t, ro, one.ID, "owner-one-artifact", ownerOneTitle, ownerOneBody, ownerOneState)
	in.artifactTwo = seedOwnedArtifact(t, ro, two.ID, "owner-two-artifact", ownerTwoTitle, ownerTwoBody, ownerTwoState)
	in.cookieTwo = sessionCookieFor(t, st, two.ID, "session-owner-two")
	return in
}

// seedOwnedArtifact writes an artifact directly into the store, because the API
// can only create artifacts for the request's own owner and this fixture needs
// two. It carries a widget so the owner's gallery card renders a real frame —
// the default tile carries no render token, and the token is half of what is
// being asserted.
func seedOwnedArtifact(t *testing.T, ro *Router, owner int64, id, title, bodyMarker, stateMarker string) string {
	t.Helper()
	ctx := context.Background()
	blobID, widgetBlobID := id+"-blob", id+"-widget-blob"

	require.NoError(t, ro.cfg.Blob.Put(ctx, blobID,
		strings.NewReader("<html><body><h1>"+bodyMarker+"</h1><script>fetch('https://"+id+".example/data')</script></body></html>")))
	require.NoError(t, ro.cfg.Blob.Put(ctx, widgetBlobID,
		strings.NewReader("<html><body>"+bodyMarker+" tile</body></html>")))
	require.NoError(t, ro.cfg.Store.PutArtifact(ctx, &store.Artifact{
		ID: id, OwnerID: owner, Title: title,
		SourceBlobID: blobID, WidgetBlobID: widgetBlobID,
		Tier: store.Tier1, SourceText: bodyMarker,
		SourceURL: "https://" + id + ".example/snapshot",
	}))
	if requests := ro.cfg.Connections.Requests(); requests != nil {
		_, err := requests.RequestArtifactConnection(ctx, owner, id, "basic", "Read account balances")
		require.NoError(t, err)
	}
	require.NoError(t, ro.cfg.Store.SetState(ctx, store.OwnerID(owner), id, store.ViewerID(owner), "note", stateMarker))
	// An edit on top of it, which makes what is above an earlier version — one
	// the version viewer (av-vw7r) can look at, with the state it left, and one
	// there is something to refuse a stranger.
	headBlobID := id + "-head-blob"
	require.NoError(t, ro.cfg.Blob.Put(ctx, headBlobID,
		strings.NewReader("<html><body><h1>"+bodyMarker+" (edited)</h1><script>fetch('https://"+id+".example/data')</script></body></html>")))
	_, err := ro.cfg.Store.CommitVersion(ctx, owner, id, store.VersionChange{BodyBlobID: &headBlobID})
	require.NoError(t, err)
	// A conversation kept with it, so the history fragments (av-y7td) have
	// something of the artifact's to render and something to refuse a stranger.
	require.NoError(t, ro.cfg.Store.SaveTranscript(ctx, owner, store.Transcript{
		ArtifactID: id, SessionID: "s", Title: "a conversation", SessionFile: "{}\n"}))
	return id
}

func sessionCookieFor(t *testing.T, st Store, userID int64, id string) *http.Cookie {
	t.Helper()
	require.NoError(t, st.CreateSession(context.Background(), &store.Session{
		ID: id, UserID: userID, ExpiresAt: time.Now().Add(time.Hour),
	}))
	return &http.Cookie{Name: sessionCookieName, Value: id}
}

func (in twoOwnerInstance) get(t *testing.T, path string, c *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if c != nil {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	in.ro.ServeHTTP(w, req)
	return w
}

// responseText is everything a response says that could carry a render URL or a
// leaked marker. The Location header matters: /artifacts/{id}/open answers a
// redirect, and the token is in it.
func responseText(w *httptest.ResponseRecorder) string {
	return w.Body.String() + "\n" + w.Header().Get("Location")
}

// renderURLPattern finds the render-origin URLs a page points its frames and
// redirects at. It stops at "&" so a cache-busting parameter (rendered as
// "&amp;" in markup) is not swallowed into the token.
//
// An earlier version's document (av-vw7r) is /a/<id>/versions/<seq>, and is
// matched too: a pattern that only knew the live shapes would walk straight past
// the one render URL whose token is scoped differently, and say nothing.
var renderURLPattern = regexp.MustCompile(
	`https://render\.test/([aw])/([^/?"'\s&]+)(?:/versions/(\d+))?\?` + rendertoken.Param + `=([^"'\s&]+)`)

type renderCredential struct {
	url        string
	artifactID string
	// version is the version a document shows, "" for the live document. It
	// decides what the token is verified against: a version's token is scoped to
	// that version, not to the artifact.
	version string
	token   string
}

// scope is what the credential's token was minted for.
func (c renderCredential) scope() string {
	if c.version == "" {
		return c.artifactID
	}
	seq, _ := strconv.Atoi(c.version)
	return rendertoken.VersionScope(c.artifactID, seq)
}

func renderCredentialsIn(text string) []renderCredential {
	var out []renderCredential
	for _, m := range renderURLPattern.FindAllStringSubmatch(text, -1) {
		path := m[1] + "/" + m[2]
		if m[3] != "" {
			path += "/versions/" + m[3]
		}
		out = append(out, renderCredential{
			url:        "https://render.test/" + path + "?" + rendertoken.Param + "=" + m[4],
			artifactID: m[2],
			version:    m[3],
			token:      m[4],
		})
	}
	return out
}

// assertFramesName is AC#2 at the seam it is decided: every render token a page
// emitted names the visitor it was rendered for. The render surface refuses a
// token whose owner does not own the artifact, so getting this right is what
// makes a wrong-library bug a blank page instead of a data leak.
func assertFramesName(t *testing.T, ro *Router, w *httptest.ResponseRecorder, want int64, where string) {
	t.Helper()
	for _, c := range renderCredentialsIn(responseText(w)) {
		claims, err := ro.tokens.Verify(c.token, c.scope())
		require.NoError(t, err, "%s minted an unverifiable token", where)
		assert.Equal(t, want, claims.OwnerID,
			"%s minted a frame token naming owner %d instead of the requester (%d). "+
				"renderURLs takes its owner from ownerIDFromCtx, so this is the page's owner being "+
				"wrong — and it is the difference between a listing bug and the render surface "+
				"serving another owner's body and inlined state (av-syug AC#2).",
			where, claims.OwnerID, want)
	}
}

// --- the walk ----------------------------------------------------------

func TestEveryAppOriginGETRouteDeclaresItsOwnerScope(t *testing.T) {
	in := newTwoOwnerInstance(t)
	require.NoError(t, in.ro.cfg.Store.SetArtifactStarred(t.Context(), store.ViewerID(in.ownerOne), in.artifactOne, true))
	require.NoError(t, in.ro.cfg.Store.SetArtifactStarred(t.Context(), store.ViewerID(in.ownerTwo), in.artifactTwo, true))
	cfg := in.ro.cfg
	cfg.MCPURL = "https://agents.example.test/mcp"
	in.ro = NewRouter(cfg)

	declared := map[string]bool{}
	for _, row := range appOriginGETOwnerScope {
		require.False(t, declared[row.route], "duplicate row for %s", row.route)
		if row.ownerScoped {
			require.NotEmpty(t, row.ownPath, "%s: an owner-scoped row needs a path for the owner's own artifact", row.route)
			require.NotEmpty(t, row.foreignPath, "%s: an owner-scoped row needs a path for another owner's artifact", row.route)
		} else {
			require.NotEmpty(t, row.why, "%s: a row claiming exemption has to say why", row.route)
		}
		if row.scopedByHandler {
			require.False(t, row.ownerScoped, "%s: scopedByHandler is the alternative to this walk's own ownerScoped mechanism, not both", row.route)
			require.NotEmpty(t, row.coveredBy, "%s: a handler-scoped row must name the test that actually pins its ownership check", row.route)
		}
		declared[row.route] = true
	}

	seen := map[string]bool{}
	require.NoError(t, chi.Walk(in.ro.Mux, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if method != http.MethodGet || seen[route] {
			return nil
		}
		seen[route] = true
		assert.True(t, declared[route], undeclaredOwnerScopeMsg, route)
		return nil
	}))
	// And the reverse, so the walk can never pass by finding nothing.
	for route := range declared {
		assert.True(t, seen[route],
			"appOriginGETOwnerScope lists %s but the app mux no longer registers it — drop the stale row", route)
	}
}

// Give the conditional actions partial a protected app with an active
// policy. Its owner must still see the panel if the declaration disappears.
func seedProtectedPage(t *testing.T, ro *Router, owner int64, id string) {
	t.Helper()
	ro.cfg.Actions = testActionRunner(t)
	a, err := ro.cfg.Store.GetArtifact(t.Context(), owner, id)
	require.NoError(t, err)
	require.NoError(t, ro.stateStore.SetActionPolicy(t.Context(), owner, id, a.SourceRevision, store.ActionPolicy{SourceRevision: a.SourceRevision}))
}

// AC#1 and AC#2, over every owner-scoped route at once: a logged-in owner sees
// their own library and nothing of anyone else's, and every frame token the
// page emits names them.
func TestPageRoutesRenderTheSessionOwnersLibrary(t *testing.T) {
	in := newTwoOwnerInstance(t)
	seedProtectedPage(t, in.ro, in.ownerOne, in.artifactOne)
	seedProtectedPage(t, in.ro, in.ownerTwo, in.artifactTwo)
	require.NoError(t, in.ro.cfg.Store.SetArtifactStarred(t.Context(), store.ViewerID(in.ownerOne), in.artifactOne, true))
	require.NoError(t, in.ro.cfg.Store.SetArtifactStarred(t.Context(), store.ViewerID(in.ownerTwo), in.artifactTwo, true))

	account := pickerAccount(t, in.ro, in.ownerTwo)
	ownPath := strings.NewReplacer("{id}", in.artifactTwo, "{connection}", account.ID)
	foreignPath := strings.NewReplacer("{id}", in.artifactOne, "{connection}", account.ID)
	exercised := 0
	for _, row := range appOriginGETOwnerScope {
		if !row.ownerScoped {
			continue
		}
		exercised++
		t.Run(row.route, func(t *testing.T) {
			// Their own artifact renders. Without this the assertions below
			// would pass on a route that had stopped answering anything —
			// including one registered outside the page group, where
			// ownerIDFromCtx now resolves to nobody.
			own := in.get(t, ownPath.Replace(row.ownPath), in.cookieTwo)
			require.Less(t, own.Code, 400,
				"%s must still serve the session owner their own artifact; got %d", row.ownPath, own.Code)
			assert.Contains(t, responseText(own), in.artifactTwo,
				"%s did not reference the session owner's own artifact — a route that answers nothing "+
					"passes the leak checks below for the wrong reason", row.ownPath)
			assertFramesName(t, in.ro, own, in.ownerTwo, "GET "+row.ownPath)

			// Another owner's artifact is not theirs to see. Owner one is
			// defaultOwnerID, so this is exactly the request the old silent
			// fallback answered with somebody else's library.
			foreign := in.get(t, foreignPath.Replace(row.foreignPath), in.cookieTwo)
			body := responseText(foreign)
			for marker, what := range map[string]string{
				ownerOneTitle: "title", ownerOneBody: "source", ownerOneState: "stored state",
			} {
				assert.NotContains(t, body, marker,
					"GET %s served owner %d another owner's %s. Page routes carry the session's owner "+
						"(sessionGate + ownerMiddleware, av-syug); a handler that reads a different one "+
						"is a cross-tenant read.", row.foreignPath, in.ownerTwo, what)
			}
			assertFramesName(t, in.ro, foreign, in.ownerTwo, "GET "+row.foreignPath)
		})
	}
	require.GreaterOrEqual(t, exercised, 7,
		"every server-rendered page and fragment that reads the library should be exercised here")
}

// The part that leaks data rather than filenames, end to end.
//
// A page names a principal in every frame token it mints. Before this ticket a
// second user's gallery minted owner 1's, and the render surface then served
// owner 1's body with owner 1's state inlined into the storage shim — inside
// the wrong user's page. So it is not enough to check the markup: the URLs the
// markup carries are followed to the render origin and the documents they
// produce are checked too.
func TestNoRenderURLOnASecondOwnersPageServesAnotherOwnersArtifactOrState(t *testing.T) {
	in := newTwoOwnerInstance(t)
	require.NoError(t, in.ro.cfg.Store.SetArtifactStarred(t.Context(), store.ViewerID(in.ownerOne), in.artifactOne, true))
	require.NoError(t, in.ro.cfg.Store.SetArtifactStarred(t.Context(), store.ViewerID(in.ownerTwo), in.artifactTwo, true))

	// Non-vacuity: the render surface really does hand over owner one's body
	// and inlined state to a token that names owner one. That document is what
	// a page minting the wrong principal puts on somebody else's screen.
	leak := renderGet(t, in.ro, "https://render.test/a/"+in.artifactOne+"?"+
		rendertoken.Param+"="+in.ro.tokens.Mint(in.artifactOne, in.ownerOne))
	require.Equal(t, http.StatusOK, leak.Code)
	require.Contains(t, leak.Body.String(), ownerOneBody)
	require.Contains(t, leak.Body.String(), ownerOneState,
		"the render surface inlines the principal's state; if it did not, this test would be asserting nothing")

	followed := 0
	for _, path := range []string{
		"/",
		"/artifacts/" + in.artifactOne,
		"/artifacts/" + in.artifactOne + "/edit",
		"/artifacts/" + in.artifactOne + "/open",
		"/artifacts/" + in.artifactOne + "?modify=1&conversation=sess-1",
		"/partials/card-widget?artifact=" + in.artifactOne,
		"/partials/version-viewer?artifact=" + in.artifactOne + "&seq=1",
	} {
		page := in.get(t, path, in.cookieTwo)
		for _, c := range renderCredentialsIn(responseText(page)) {
			followed++
			doc := renderGet(t, in.ro, c.url)
			assert.NotContains(t, doc.Body.String(), ownerOneBody,
				"a frame URL on GET %s rendered another owner's artifact body", path)
			assert.NotContains(t, doc.Body.String(), ownerOneState,
				"a frame URL on GET %s inlined another owner's stored state into the storage shim — "+
					"this is the cross-tenant read, not a listing bug (av-syug AC#2)", path)
		}
	}
	// Owner two's own gallery card frame is among these, so a run that
	// followed nothing means the extraction stopped working, not that the
	// pages are clean.
	require.Positive(t, followed, "no render URLs were followed; the walk proved nothing")
}

// AC#3, and the half of the walk a session instance cannot perform.
//
// sessionGate is a mux-level middleware, so on an instance with a login *every*
// route gets the session's owner whether or not anybody meant it to — which
// means the two-owner walk above would pass for a page route registered outside
// the page group. A single-user instance issues no sessions, so there the owner
// comes from ownerMiddleware alone, and a route that skipped the group reads
// "nobody" and renders an empty library. Walking the same rows here is what
// makes group membership an enforced property rather than a convention.
//
// It is also the acceptance criterion in its own right: the self-hoster's
// instance must be untouched by any of this.
func TestSingleUserPagesStillRenderOwnerOnesLibrary(t *testing.T) {
	r := newTestRouter(t)
	r.cfg.Relay.Enabled = true
	r.cfg.Relay.SchedulesEnabled = true
	r.cfg.Connections = connectors.New(connectors.Config{CustomEnabled: true, Store: r.cfg.Store.(*store.SQLiteStore), Box: r.cfg.Secrets})
	// Conditional network and connection fragments need a warning and a pending
	// request to render. Use the same nonempty fixture as the session walk.
	account := pickerAccount(t, r, defaultOwnerID)
	id := seedOwnedArtifact(t, r, defaultOwnerID, "single-user-artifact", "Single User Shelf", "Single user body", "Single user state")
	seedProtectedPage(t, r, defaultOwnerID, id)
	require.NoError(t, r.cfg.Store.SetArtifactStarred(t.Context(), store.ViewerID(defaultOwnerID), id, true))
	paths := strings.NewReplacer("{id}", id, "{connection}", account.ID)

	for _, row := range appOriginGETOwnerScope {
		if !row.ownerScoped {
			continue
		}
		t.Run(row.route, func(t *testing.T) {
			path := paths.Replace(row.ownPath)
			w := httptest.NewRecorder()
			r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
			require.Less(t, w.Code, 400, "GET %s: got %d", path, w.Code)
			assert.Contains(t, responseText(w), id,
				"GET %s rendered nothing of the only library on this instance. On a single-user "+
					"instance the owner comes from ownerMiddleware alone, so this is what a page route "+
					"registered outside the page group looks like (av-syug): ownerIDFromCtx answers "+
					"'nobody' and every scoped read comes back empty. Move the route into the group "+
					"in setupRoutes.", path)
			assertFramesName(t, r, w, defaultOwnerID, "GET "+path)
		})
	}
}

// AC#4. sessionGate now resolves an owner, and it must not shadow the one
// public mode resolves for a visitor who presented nothing. The two answer
// different questions and are reached on different branches: the gate never
// runs on /api/* at all, and ownerMiddleware's "never overwrite an owner
// resolved upstream" rule keeps them composable in either order.
func TestAnonymousPublicVisitorStillResolvesThePublicOwner(t *testing.T) {
	ro := newPublicLoginRouter(t, PublicMode{Enabled: true, OwnerID: otherOwner})

	published := seedOwnedArtifact(t, ro, otherOwner, "published-artifact", ownerTwoTitle, ownerTwoBody, ownerTwoState)
	private := seedOwnedArtifact(t, ro, defaultOwnerID, "private-artifact", ownerOneTitle, ownerOneBody, ownerOneState)

	w := httptest.NewRecorder()
	ro.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/artifacts", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), published,
		"an anonymous read of a public instance resolves PUBLIC_OWNER_ID, login configured or not")
	assert.NotContains(t, w.Body.String(), private,
		"the session default must not shadow the published owner (av-wmp6)")

	// And the pages are still gated: nothing marks a *page* request as a
	// public visitor yet, so an anonymous one is sent to log in. Opening the
	// pages to anonymous readers is av-eu3v/av-epnt's decision to make
	// deliberately, not one this ticket should make by accident.
	page := httptest.NewRecorder()
	ro.ServeHTTP(page, httptest.NewRequest(http.MethodGet, "/", nil))
	assert.Equal(t, http.StatusFound, page.Code)
	assert.Contains(t, page.Header().Get("Location"), "/auth/login")
}

// The two middlewares compose. sessionGate resolves the owner and the marker
// together; ownerMiddleware, running underneath it, leaves the owner alone and
// only supplies one when nobody upstream did.
func TestSessionOwnerReachesTheHandlerAlongsideTheSessionMarker(t *testing.T) {
	in := newTwoOwnerInstance(t)
	require.NoError(t, in.ro.cfg.Store.SetArtifactStarred(t.Context(), store.ViewerID(in.ownerOne), in.artifactOne, true))
	require.NoError(t, in.ro.cfg.Store.SetArtifactStarred(t.Context(), store.ViewerID(in.ownerTwo), in.artifactTwo, true))

	var owner int64
	var marked bool
	handler := in.ro.sessionGate(in.ro.ownerMiddleware(http.HandlerFunc(
		func(_ http.ResponseWriter, r *http.Request) {
			owner, marked = ownerIDFromCtx(r.Context()), sessionAuthed(r.Context())
		})))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(in.cookieTwo)
	handler.ServeHTTP(httptest.NewRecorder(), req)

	assert.Equal(t, in.ownerTwo, owner,
		"ownerMiddleware must not overwrite the owner sessionGate resolved")
	assert.True(t, marked,
		"the owner and the session-authed marker are complementary, not alternatives: "+
			"one decides whose library the page shows (av-syug), the other what credential it may "+
			"embed (av-5imk)")
}

// AC#6, as behaviour. ownerIDFromCtx used to answer defaultOwnerID for a
// request nobody attributed, and that silence is why the page routes shipped
// unscoped for as long as they did. It now fails closed, matching the choice
// the store layer already made for an unset ListOptions.OwnerID.
func TestOwnerIDFromCtxFailsClosed(t *testing.T) {
	assert.Equal(t, noOwner, ownerIDFromCtx(context.Background()),
		"a request nobody attributed has no owner; answering with one is how a cross-tenant "+
			"read becomes invisible (av-syug AC#6)")
	assert.NotEqual(t, defaultOwnerID, noOwner)

	// And the answer is inert rather than merely different: it matches no row,
	// so a handler that somehow reached the store with it gets an empty
	// library instead of somebody's.
	in := newTwoOwnerInstance(t)
	require.NoError(t, in.ro.cfg.Store.SetArtifactStarred(t.Context(), store.ViewerID(in.ownerOne), in.artifactOne, true))
	require.NoError(t, in.ro.cfg.Store.SetArtifactStarred(t.Context(), store.ViewerID(in.ownerTwo), in.artifactTwo, true))
	arts, err := in.ro.cfg.Store.ListArtifacts(context.Background(), store.ListOptions{OwnerID: noOwner, Limit: 100})
	require.NoError(t, err)
	assert.Empty(t, arts, "the unattributed owner must match no artifact")

	a, err := in.ro.cfg.Store.GetArtifact(context.Background(), noOwner, in.artifactOne)
	require.NoError(t, err)
	assert.Nil(t, a)
}

// newPublicLoginRouter builds an instance that is both public and has a login —
// the configuration where the two owner-resolving paths meet.
func newPublicLoginRouter(t *testing.T, public PublicMode) *Router {
	t.Helper()

	st, _ := storetest.Open(t)

	blobDir, err := os.MkdirTemp("", "test-pageowner-blobs-*")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(blobDir) })

	bl, err := blob.NewFSStore(blobDir)
	require.NoError(t, err)

	box, err := secrets.Load("test-secret", "")
	require.NoError(t, err)

	return NewRouter(Config{
		Store: st,

		Blob:         bl,
		AppOrigin:    "https://app.test",
		RenderOrigin: "https://render.test",
		AuthToken:    "secret",
		Secrets:      box,
		Identity:     &stubProvider{identities: []auth.Identity{{ExternalID: "sub-1"}}},
		Public:       public,
	})
}
