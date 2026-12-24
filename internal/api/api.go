package api

import (
	"bufio"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/momja/Exhibit/internal/inference"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/auth"
	"github.com/momja/Exhibit/internal/blob"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/connectors"
	"github.com/momja/Exhibit/internal/logging"
	"github.com/momja/Exhibit/internal/portableui"
	"github.com/momja/Exhibit/internal/render"
	"github.com/momja/Exhibit/internal/rendertoken"
	"github.com/momja/Exhibit/internal/secrets"
	"github.com/momja/Exhibit/internal/statefeed"
	"github.com/momja/Exhibit/internal/store"
)

// HostedLogin keeps the hosted provider separate from self-hosted credentials.
type HostedLogin interface {
	Middleware(http.Handler) http.Handler
	Subject(*http.Request) string
	// HandshakeRedirect renews a lapsed session through the provider rather
	// than the login page when it can, reporting whether it redirected.
	HandshakeRedirect(http.ResponseWriter, *http.Request) bool
	Identity(*http.Request) (auth.HostedIdentity, error)
	ResolveEmail(context.Context, string) (string, error)
	RevokeSessions(context.Context, string) (int64, error)
	DeleteUser(context.Context, string) error
	// SessionExpiresIn is how long the request's session token has left.
	SessionExpiresIn(*http.Request) time.Duration
}

// Store is the API persistence composite pending further handler separation.
type Store interface {
	store.ArtifactStore
	store.MobileStore
	store.VersionStore
	store.AssetStore
	store.AttachmentStore
	store.BlobQueueStore
	store.OriginStore
	store.CollectionStore
	store.TagStore
	store.StateStore
	store.AgentStore
	store.InferenceStore
	store.ShareStore
	store.StorageAccountingStore
	store.AgentGrantStore
	store.LifecycleStore
	store.IdentityStore
	store.CredentialStore
	store.AdminStore
	store.EntitlementStore
	store.AccountStore
}

// Config holds the dependencies and configuration for the API router.
type Config struct {
	Actions             ActionRunner // nil disables hosted execution, never bypasses stored protection
	Clerk               HostedLogin
	ClerkPublishableKey string
	ClerkFrontendAPI    string

	Store Store
	// StateFeed delivers saved-data change notices to open artifact pages
	// (Exh-1axc). Nil gets a private broker, which is all a single process
	// needs; it is a field so a test can watch subscriptions attach.
	StateFeed    *statefeed.Broker
	Blob         blob.Store
	AppOrigin    string
	RenderOrigin string
	AuthToken    string
	// MCPURL enables grant issuance and the OAuth authorization server, and
	// names the satellite in connection snippets. The core serves no MCP transport.
	MCPURL string
	Mobile MobileConfig
	// Agent chat support (Exh-yvhp). Agent is nil when the pi harness is
	// unavailable; Secrets seals the BYO provider keys at rest.
	// AgentCredentials resolves the per-session scoped tokens agent sidecars
	// authenticate with (av-e0yj) — the same registry the manager issues
	// from. Nil disables Pi credentials; persisted library grants still work.
	Agent            *agent.Manager
	AgentCredentials *agentscope.Registry
	Secrets          *secrets.Box
	MockEnabled      bool
	// ModifyAttachmentsEnabled opts in to new private Modify conversation
	// file uploads and sends (Exh-b81t). Reading and removing saved files stay
	// available when it is false; see agent_upload_config.go.
	ModifyAttachmentsEnabled bool
	// PlatformAgentKey is the credential this instance runs agent sessions
	// on when it supplies one itself (av-siqf). Nil — the default — is BYOK:
	// each owner's own key out of agent_keys, exactly as before. Non-nil is
	// platform mode, and it is the *only* thing that decides between the two,
	// so the API surface and the page cannot disagree about which is in
	// force. See agentplatform.go.
	PlatformAgentKey *PlatformKey
	// Inference is the artifact AI core (Exh-zue3). Nil, or a disabled
	// service, makes every window.exhibit.ai call unavailable.
	Inference *inference.Service
	// Identity delegates login to an identity provider (av-30rj). Nil — the
	// default — is a single-user instance: no /auth routes, no login gate,
	// the static token and owner 1 exactly as before. Non-nil is the only
	// thing that changes, and swapping one provider for another changes
	// nothing but which constructor filled this field.
	Identity auth.IdentityProvider
	// LocalCredential is the instance's own username and password (av-q30x),
	// the second login path. Nil — the default — is the same single-user
	// instance Identity's nil describes; set, it arms the same session gate
	// and lands the same session, so an instance can be secured with one env
	// var pair and no identity server anywhere.
	//
	// It is not an IdentityProvider and is not meant to become one: see
	// internal/auth/local.go for why a form post does not fit a redirect seam.
	//
	// Since av-rzvf it is one account's password rather than the only one
	// there is: accounts live in the users table, and this is the bootstrap
	// and break-glass credential kept in the environment. cmd/server states
	// the role; auth.go implements the precedence it depends on.
	LocalCredential *auth.Credential
	// LocalUsers reports whether the users table already holds an account
	// with a password (av-rzvf) — the other thing that makes local login a
	// real login path on this instance, and what keeps the gate armed for
	// operator-provisioned accounts when no env credential is set.
	//
	// It is configuration read once at startup rather than a query on the
	// request path: the gate consults it on every request including static
	// assets, and the routes it decides are registered once at construction.
	// The consequence is deliberate — provisioning the *first* account with
	// the CLI on an already-running server takes a restart to arm the gate.
	// Every later account is created on an instance whose gate is already up.
	LocalUsers bool
	// SessionTTL bounds how long a login lasts; zero means
	// DefaultSessionTTL. Logout revokes sooner, server-side.
	SessionTTL time.Duration
	// Public opts the instance into serving a read-only gallery to anonymous
	// visitors (av-4ac9). The zero value — a private instance — is the
	// default, and carrying the configuration here rather than in a table is
	// what lets the server-rendered gallery consult it with no per-request
	// database round trip. See publicmode.go.
	Public PublicMode
	// Entitlements decides whether per-owner limits are in use on this
	// instance, and what an account with none of its own gets (av-2p8z). The
	// zero value is limits switched off: every owner resolves to unlimited,
	// nothing is refused, and no entitlement row is ever read. See
	// entitlements.go, which also explains why an instance that switches them
	// on without a default fails at startup rather than booting.
	Entitlements Entitlements
	// EmbedOrigins are the only sites, besides this app, allowed to frame a
	// share (av-q3iy). Empty — the default — leaves a share framable by
	// anyone, which is what a public link is for; setting it is a lockdown.
	// It is carried here only to reach the render surface, which is where the
	// shares-only decision is argued: see render.Config.EmbedOrigins. Read
	// from the environment by EmbedOriginsFromEnv (embedorigins.go).
	EmbedOrigins            []string
	ShareAttributionEnabled bool
	// Chromium is the operator's headless browser, shared by every server
	// feature that needs one; link previews of shares (av-rclm) are the first.
	// nil — no CHROMIUM_CDP_URL — means there is none, and each feature falls
	// back on its own terms. Read by ChromiumFromEnv (chromium.go).
	Chromium *chromium.Browser
	// MaxRequestBodyBytes bounds every request body the app surface accepts
	// (av-ombn); a larger one is answered 413. Zero means
	// DefaultMaxRequestBodyBytes, never "unbounded". Read from the
	// environment by MaxRequestBodyBytesFromEnv (bodylimit.go), which also
	// carries the measurements behind the default.
	MaxRequestBodyBytes int64
	Relay               RelayConfig
	Connections         *connectors.Service
	// Saved connection provenance and sharing controls outlive acquisition.
	// Network authority always comes from the artifact's origin approvals.
	ConnectionPolicy *connectors.Service
}

// Router wraps chi.Mux and holds the config.
type Router struct {
	*chi.Mux
	sourceThemes portableui.SourceThemes
	cfg          Config
	stateStore   store.StateStore
	actionQueue  actionQueue
	// stateFeed fans committed state writes out to open pages (Exh-1axc).
	stateFeed *statefeed.Broker
	// Only an owner's event stream receives notice of a new MCP revision.
	setupFeed *statefeed.Broker
	// tokens signs the render-origin credentials this surface mints for every
	// frame and link it points at RENDER_ORIGIN (av-c5aq). Held on the Router
	// rather than passed around so a page render mints in memory, with no I/O
	// per card.
	tokens *rendertoken.Signer
	// logins throttles failed local logins (av-t21v). In-process and in-memory
	// on purpose: one binary and one SQLite file is this project's deployment
	// contract, and attempt counters do not earn a table — see
	// loginratelimit.go, which also holds the reasoning for what it keys on.
	logins *loginLimiter
	// Provider return URLs are kept server-side to preserve long OAuth queries.
	loginReturns loginReturnStore
	// sseTickets authenticates the agent event stream, the one route a
	// browser cannot send a header on (av-rgp1). See ssetickets.go.
	sseTickets *sseTicketStore
	// OAuth client registrations are signed; pending codes are bounded memory.
	oauthClientKey [32]byte
	oauthCodes     *oauthCodeStore
	mobile         mobileAuthorization
	relayRuntime   *relayRuntime
	// A reset and a frame state write must not interleave between policy
	// validation and mutation. Deployment is one binary and one SQLite file.
	connectionDataMu sync.Mutex
	// agentSubmissions keeps bounded per-conversation submission_id outcomes
	// for attachment prompt retries (Exh-b81t). Zero value is ready to use.
	agentSubmissions agentSubmissionStore
	// attachmentReservations pins the attachment IDs one in-flight prompt has
	// resolved until admission or refusal (Exh-b81t). Zero value is ready.
	attachmentReservations agentAttachmentReservationStore
}

// compressibleTypes is the explicit set of response content types worth
// compressing. It is spelled out rather than left to chi's default list for
// two reasons: `text/event-stream` must never appear here — the agent surface
// streams SSE and buffering it would stall the stream — and the types that
// dominate our bytes (an artifact render document is `text/html`) should be a
// visible, deliberate choice. Already-compressed payloads are absent on
// purpose: gzipping a PNG, a woff2 or a wasm binary spends CPU to add bytes.
var compressibleTypes = []string{
	"text/html",
	"text/css",
	"text/plain",
	"text/javascript",
	"application/javascript",
	"application/json",
	"image/svg+xml",
}

// compressionLevel is deliberately mid-range. A render document is recomposed
// and recompressed on every view (it carries inlined state and a per-artifact
// CSP, so it cannot be cached), which makes compression CPU a per-request cost
// rather than a one-off. Level 5 keeps nearly all of the size win for a
// fraction of level 9's time.
const compressionLevel = 5

// gzipWriterPool reuses gzip.Writer instances across requests instead of
// allocating one per compressed response.
var gzipWriterPool = sync.Pool{
	New: func() any {
		zw, _ := gzip.NewWriterLevel(io.Discard, compressionLevel)
		return zw
	},
}

// compressor returns the response-compression middleware shared by the app and
// render routers. gzip only: it is stdlib, every client supports it, and brotli
// would mean a new dependency for a modest further gain.
//
// This is a small hand-rolled negotiator rather than chi's
// middleware.Compress: that middleware matches Accept-Encoding with
// strings.Contains, which does not parse quality values — "gzip;q=0" (the
// header a client sends to explicitly refuse gzip) contains "gzip" as a
// substring and so would be compressed anyway. Negotiating correctly needs
// actual quality-value parsing (acceptsGzip below).
func compressor() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A range is a range of the identity bytes; compressing the
			// slice would answer with neither representation's range.
			if !acceptsGzip(r.Header.Get("Accept-Encoding")) || r.Header.Get("Range") != "" {
				next.ServeHTTP(w, r)
				return
			}
			cw := &gzipResponseWriter{ResponseWriter: w}
			defer cw.Close()
			next.ServeHTTP(cw, r)
		})
	}
}

// acceptsGzip reports whether the given Accept-Encoding header value permits
// a gzip response, per RFC 9110 §12.5.3: a coding is acceptable if it has an
// explicit entry with q>0, or no explicit entry but a "*" entry with q>0;
// it is unacceptable if its explicit entry has q=0, or "*;q=0" applies with
// no more specific gzip entry. An empty header means the client sent no
// Accept-Encoding at all, which this codebase treats as "don't compress"
// rather than the identity-only default the RFC technically allows.
func acceptsGzip(header string) bool {
	if header == "" {
		return false
	}
	var gzipQ, starQ float64 = -1, -1
	for _, part := range strings.Split(header, ",") {
		name, q := parseAcceptEncoding(part)
		switch name {
		case "gzip":
			gzipQ = q
		case "*":
			starQ = q
		}
	}
	if gzipQ >= 0 {
		return gzipQ > 0
	}
	return starQ > 0
}

// parseAcceptEncoding splits one Accept-Encoding list element (e.g.
// "gzip;q=0.5") into its lowercased coding name and quality value, which
// defaults to 1 when absent or unparsable.
func parseAcceptEncoding(part string) (name string, q float64) {
	q = 1
	fields := strings.Split(part, ";")
	name = strings.ToLower(strings.TrimSpace(fields[0]))
	for _, param := range fields[1:] {
		val, ok := strings.CutPrefix(strings.TrimSpace(param), "q=")
		if !ok {
			continue
		}
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil {
			q = parsed
		}
	}
	return name, q
}

// gzipResponseWriter wraps an http.ResponseWriter, compressing the body with
// gzip when the response's Content-Type is one of compressibleTypes.
// Compressibility is only knowable once the handler sets Content-Type, so
// the decision is made lazily in WriteHeader like chi's compressResponseWriter.
type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	wroteHeader bool
	compressing bool
}

func (cw *gzipResponseWriter) isCompressible() bool {
	contentType, _, _ := strings.Cut(cw.Header().Get("Content-Type"), ";")
	for _, t := range compressibleTypes {
		if t == contentType {
			return true
		}
	}
	return false
}

func (cw *gzipResponseWriter) WriteHeader(code int) {
	if cw.wroteHeader {
		cw.ResponseWriter.WriteHeader(code)
		return
	}
	cw.wroteHeader = true

	if cw.Header().Get("Content-Encoding") == "" && cw.isCompressible() {
		cw.compressing = true
		zw := gzipWriterPool.Get().(*gzip.Writer)
		zw.Reset(cw.ResponseWriter)
		cw.gz = zw
		cw.Header().Set("Content-Encoding", "gzip")
		cw.Header().Add("Vary", "Accept-Encoding")
		// The content-length after compression is unknown.
		cw.Header().Del("Content-Length")
	}
	cw.ResponseWriter.WriteHeader(code)
}

func (cw *gzipResponseWriter) Write(p []byte) (int, error) {
	if !cw.wroteHeader {
		cw.WriteHeader(http.StatusOK)
	}
	if cw.compressing {
		return cw.gz.Write(p)
	}
	return cw.ResponseWriter.Write(p)
}

// Flush satisfies http.Flusher so streaming handlers (e.g. the agent SSE
// route) still function when passed through this writer, even though SSE's
// content type is never in compressibleTypes and so is never actually
// compressed.
func (cw *gzipResponseWriter) Flush() {
	if cw.compressing {
		cw.gz.Flush()
	}
	if f, ok := cw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (cw *gzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if hj, ok := cw.ResponseWriter.(http.Hijacker); ok {
		return hj.Hijack()
	}
	return nil, nil, errors.New("api: http.Hijacker is unavailable on the underlying ResponseWriter")
}

func (cw *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return cw.ResponseWriter
}

// Close flushes and returns the pooled gzip.Writer, if one was used. It must
// run after the wrapped handler returns (the middleware defers it) so any
// buffered tail bytes reach the client.
func (cw *gzipResponseWriter) Close() error {
	if !cw.compressing {
		return nil
	}
	err := cw.gz.Close()
	gzipWriterPool.Put(cw.gz)
	cw.gz = nil
	return err
}

// NewRouter constructs the chi router with all routes registered.
func NewRouter(cfg Config) *Router {
	if cfg.ConnectionPolicy == nil {
		if cfg.Connections != nil {
			cfg.ConnectionPolicy = cfg.Connections
		} else if st, ok := cfg.Store.(*store.SQLiteStore); ok {
			cfg.ConnectionPolicy = connectors.New(connectors.Config{Store: st, Box: cfg.Secrets})
		}
	}
	if cfg.StateFeed == nil {
		cfg.StateFeed = statefeed.New()
	}
	// The store reports every committed state write; the broker hands each to
	// the open pages following those rows. Bound here rather than in main so
	// every router — tests included — gets a working feed with no extra setup.
	if st, ok := cfg.Store.(*store.SQLiteStore); ok {
		st.OnStateChange(cfg.StateFeed.Publish)
	}
	r := &Router{
		stateFeed:    cfg.StateFeed,
		setupFeed:    statefeed.New(),
		stateStore:   cfg.Store,
		actionQueue:  newActionQueue(16),
		Mux:          chi.NewRouter(),
		cfg:          cfg,
		tokens:       renderSigner(cfg.Secrets),
		logins:       newLoginLimiter(nil),
		mobile:       newMobileAuthorization(),
		sseTickets:   newSSETicketStore(sseTicketTTL),
		relayRuntime: newRelayRuntime(cfg.Secrets),
	}
	if cfg.MCPURL != "" {
		r.oauthClientKey = oauthClientKey(cfg.Secrets)
		r.oauthCodes = newOAuthCodeStore()
	}
	r.setupRoutes()
	return r
}

// renderSigner derives the render-token signing key from the same server secret
// that seals agent provider keys, domain-separated so the two never share key
// material. Deriving rather than configuring keeps the operator's contract at
// one secret (EXHIBIT_SECRET or the generated data/secret.key).
//
// With no Box at all — a process constructed without secrets, which in practice
// means a test — an ephemeral key is generated instead. Tokens then work end to
// end but do not survive a restart, which is the strict answer; the permissive
// one would be an unauthenticated render origin.
func renderSigner(box *secrets.Box) *rendertoken.Signer {
	if box == nil {
		return rendertoken.NewRandomSigner()
	}
	key := box.DeriveKey(rendertoken.KeyPurpose)
	return rendertoken.NewSigner(key)
}

func (ro *Router) setupRoutes() {
	// RequestMiddleware is outermost so that panic recovery (Recoverer)
	// happens inside the wrapped writer and the final structured request
	// log still records the 500 status.
	ro.Use(logging.RequestMiddleware)
	ro.Use(middleware.Recoverer)
	ro.Use(compressor())
	// Every request body is bounded (av-ombn), and this is the one place that
	// says so: registered on the root, ahead of every group, a route added
	// anywhere below inherits it without having to remember it.
	ro.Use(limitRequestBody(ro.cfg.maxRequestBodyBytes()))
	ro.Use(mobileBoundary)
	// Login gate for the server-rendered pages (av-30rj). A pass-through
	// unless an identity provider is configured, so a single-user instance
	// is unaffected.
	if ro.cfg.Clerk != nil {
		ro.Use(ro.cfg.Clerk.Middleware)
	}
	ro.Use(ro.sessionGate)

	// The login flow — registered only when a provider is configured
	// (internal/api/auth.go).
	ro.setupAuthRoutes(ro)
	ro.setupMobileRoutes()

	// Server-rendered pages (av-syug). They carry no Authorization header —
	// a page's own JS authenticates its API calls separately, see
	// pagecredential.go — but they read the library server-side, so they need
	// the one thing the API group's chain supplies beyond authentication:
	// whose library this is.
	//
	// ownerMiddleware alone is what that takes. The credential is already
	// resolved upstream by sessionGate, which puts the session's owner in the
	// context and never reaches here for a visitor who has none (it redirects
	// to /auth/login first); this group only backstops the instances that
	// issue no sessions at all, where the answer is the single-user default.
	//
	// Membership of this group is also the declaration that a route is
	// owner-scoped, which is what av-syug's route walk holds new page routes
	// to: a page that renders artifacts belongs in here, not beside the
	// static assets below.
	ro.Group(func(r chi.Router) {
		r.Use(ro.ownerMiddleware)

		// Gallery UI
		r.Get("/", ro.galleryIndex)
		r.Get("/activity", func(w http.ResponseWriter, r *http.Request) { ro.serveGalleryPage(w, r, activityGallery) })
		r.Get("/partials/gallery-grid/activity", func(w http.ResponseWriter, r *http.Request) { ro.serveGalleryGrid(w, r, activityGallery) })
		r.Get("/search", func(w http.ResponseWriter, r *http.Request) { ro.serveGalleryPage(w, r, searchGallery) })
		r.Get("/partials/gallery-grid/search", func(w http.ResponseWriter, r *http.Request) { ro.serveGalleryGrid(w, r, searchGallery) })
		r.Get("/shared", func(w http.ResponseWriter, r *http.Request) { ro.serveGalleryPage(w, r, sharedGallery) })
		r.Get("/shared-by-me", func(w http.ResponseWriter, r *http.Request) {
			destination := "/shared"
			if r.URL.RawQuery != "" {
				destination += "?" + r.URL.RawQuery
			}
			http.Redirect(w, r, destination, http.StatusFound)
		})
		r.Get("/partials/gallery-grid/shared", func(w http.ResponseWriter, r *http.Request) { ro.serveGalleryGrid(w, r, sharedGallery) })
		r.Get("/partials/gallery-grid/shared-by-me", func(w http.ResponseWriter, r *http.Request) { ro.serveGalleryGrid(w, r, sharedGallery) })
		r.Get("/artifacts/{artifactID}/widget/viewer/open", ro.openReadableGalleryWidget)
		r.Get("/mobile/open/{bindingID}", ro.mobileOpen)
		r.Get("/new", ro.galleryNew)
		r.Get("/artifacts/{artifactID}", ro.galleryDetail)
		r.Get("/artifacts/{artifactID}/edit", ro.galleryEdit)
		// "Open in new tab": mints a fresh render token and redirects to
		// RENDER_ORIGIN/a/:id (av-c5aq). Links go through here rather than
		// carrying a token in the markup, which would be stale by the time
		// anyone clicked it.
		r.Get("/artifacts/{artifactID}/open", ro.openArtifact)
		r.Get("/artifacts/{artifactID}/widget/open", ro.openGalleryWidget)

		// The retired agent workspace's address (Exh-xj41). The conversation
		// lives on the artifact page now; this route only translates the old
		// URLs onto the new ones, and it stays in the page group because it
		// reads and re-emits an artifact's address (agent_redirect.go).
		r.Get(legacyAgentPath, ro.legacyAgentRedirect)

		// The administration surface (av-utap). It sits in the page group
		// like every other page — the group is what supplies an owner — and
		// then behind adminOnly, because carrying an owner is not carrying
		// authority. To anyone who is not an admin this route answers the
		// same 404 an unrouted path does; admin.go says why that, and not a
		// 403, is the right refusal.
		r.With(ro.adminOnly).Get("/admin/users", ro.adminUsersPage)

		// A person's own account (av-qo05). The same page group and the same
		// page furniture as the route above, and deliberately not the same
		// guard: this handler reads ownerIDFromCtx and nothing else, so a
		// session is the whole authorization. Registering the two beside each
		// other is where that difference is visible.
		r.Get("/settings", ro.profilePage)
		r.Get("/profile", ro.profilePage) // compatibility with existing account links
		r.Get("/connections", ro.connectionsPage)
		r.Get("/partials/connections", ro.connectionsPartial)
		r.Get("/partials/connection-artifacts", ro.connectionArtifactsPartial)

		if ro.cfg.MCPURL != "" {
			r.Get(oauthAuthorizePath, ro.authorizePage)
			r.Post(oauthAuthorizePath, ro.authorizeDecision)
		}

		// Server-rendered fragments, swapped into a live page by htmx
		// (av-6m3e). They render the same template partials the full page
		// render uses, and carry no authority the page they belong to
		// doesn't already have — so they sit with the pages, outside the
		// API's auth group and under the same owner resolution.
		r.Get("/partials/gallery-grid", ro.galleryGridPartial)
		r.Get("/partials/network-warnings", ro.networkWarningsPartial)
		r.Get("/partials/network-approval", ro.networkApprovalPartial)
		r.Get("/partials/agent-connection-requests", ro.agentConnectionRequestsPartial)
		// The chat page's history pane (av-y7td): the conversations kept with
		// the artifact, and one of them read back.
		r.Get("/partials/agent-history", ro.agentHistoryPartial)
		r.Get("/partials/agent-transcript", ro.agentTranscriptPartial)
		// An earlier version of an artifact, shown running before a person
		// decides whether to return to it: swapped into the chat's preview pane
		// from the History card, and into the edit page's Versions panel.
		r.Get("/partials/version-viewer", ro.versionViewerPartial)
		r.Get("/partials/edit-actions", ro.editActionsPartial)
		r.Get("/partials/edit-versions", ro.editVersionsPartial)
		r.Get("/partials/edit-origins", ro.editOriginsPartial)
		r.Get("/partials/card-widget", ro.cardWidgetPartial)
		// The edit page's Tags panel, re-rendered after each tag change.
		r.Get("/partials/tag-panel", ro.tagPanelPartial)
		r.Get("/partials/asset-panel", ro.assetPanelPartial)
		// The share panel (av-6xjd), re-rendered after a grant, a revoke or a
		// link change. The detail page holds a live artifact frame, so a
		// reload to show the new list would restart the tool the owner is
		// looking at.
		r.Get("/partials/share-panel", ro.sharePanelPartial)
		r.Get("/partials/agent-grants", ro.agentGrantsPanelPartial)
		r.Get("/partials/ai-permissions", ro.aiPermissionsPartial)
		// The Settings library-look choices (mct-4egj, owner slice),
		// re-rendered after a successful PUT so the radios always show the
		// persisted default. Scoped to exhibit:library-look-changed so
		// unrelated saves never trigger a refresh.
		r.Get("/partials/library-look", ro.libraryLookPartial)
		// The capability badge + popover (av-isb3, av-41se), re-rendered
		// after a runtime origin approval (av-mf1x). Same reason as the
		// share panel: the frame reloads transparently under the widened
		// CSP, and the toolbar must follow without a page reload.
		r.Get("/partials/capability-cluster", ro.capabilityClusterPartial)
	})

	// Embedded static assets (client JS islands, e.g. the CodeMirror editor)
	ro.Handle("/assets/*", assetsHandler())

	// Web app manifest (av-fdcx) — app origin only, public and static like
	// the favicon.
	ro.Get("/manifest.json", ro.manifest)

	// The brand mark as a file (nw-6184) — app origin only, public and
	// static like the manifest, for the requests no page's data-URI icon
	// link covers (the browser's automatic /favicon.ico probe, bookmarks).
	ro.Get("/favicon.ico", ro.favicon)

	// Public share route — no auth required
	ro.Get("/s/{shareID}", ro.serveShare)
	// Public shared-widget route (av-ei5h) — no auth required, same
	// share-row authorization, redirects to the render origin like above.
	ro.Get("/s/{shareID}/widget", ro.serveShareWidget)

	// Discovery and code exchange are public; consent uses the page session.
	if ro.cfg.MCPURL != "" {
		ro.Get(authServerMetadataPath, ro.authServerMetadata)
		ro.Post(oauthRegisterPath, ro.registerOAuthClient)
		ro.Post(oauthTokenPath, ro.exchangeOAuthCode)
	}

	// The instance's public identity (av-4ac9). Registered here, outside the
	// authenticated API group, because a visitor with no credential is
	// precisely who needs it; a private instance answers 404 rather than
	// naming itself. See publicmode.go for that choice.
	ro.Get("/api/settings/public", ro.publicSettings)
	ro.Get("/api/connections/oauth/github/callback", ro.connectionOAuthCallback)

	// The agent SSE event stream. EventSource can't set headers, so the
	// handler authenticates itself rather than going through the API's auth
	// middleware: the browser's session cookie when this instance has a login,
	// and otherwise a single-use, seconds-lived, session-bound ticket minted by
	// an ordinary authenticated request — so the static token never travels in
	// a URL (av-rgp1). Redeeming either resolves the Principal the rest of the
	// handler needs, which is why it can sit outside the page group above.
	ro.Get("/api/agent/sessions/{sessionID}/events", ro.agentEvents)

	// Authenticated API routes
	ro.Group(func(r chi.Router) {
		r.Use(ro.authMiddleware)
		r.Use(ro.ownerMiddleware)

		r.Get("/api/home-templates", ro.homeTemplates)
		r.Post("/api/home-templates", ro.createFromTemplate)
		r.Route("/api/artifacts", func(r chi.Router) {
			r.Get("/", ro.listArtifacts)
			r.Post("/", ro.createArtifact)
			r.Route("/{artifactID}", func(r chi.Router) {
				r.Get("/", ro.getArtifact)
				r.Patch("/", ro.updateArtifact)
				r.Post("/refetch", ro.refetchArtifact)
				r.Post("/duplicate", ro.duplicateArtifact)
				r.Put("/starred", ro.starArtifact)
				r.Post("/opened", ro.artifactOpened)
				r.Delete("/", ro.deleteArtifact)
				// Version history (store/versions.go). Written as a side effect
				// of every change to the body or widget, so the only mutation
				// here is the restore. Owner-only; not in agentSubResources.
				r.Get("/versions", ro.listVersions)
				r.Post("/versions/{seq}/restore", ro.restoreVersion)
				// State: written by the host frame on the artifact's behalf
				// (the sandboxed iframe bridges writes via postMessage), and
				// by the edit page's state inspector (av-hg5f). DELETE is the
				// row-removal contract the shim's removeItem/clear fixes
				// consume too. One route serves both deletes, discriminated
				// by whether a `key` query parameter is present — the key is
				// deliberately NOT a path segment, because a key of ".." is
				// resolved away by the browser before the request is sent and
				// lands on the artifact delete above (av-hh1o).
				r.Get("/state", ro.getState)
				r.Get("/state/events", ro.stateEvents)
				r.Get("/actions", ro.listActions)
				r.With(limitRequestBody(64<<10)).Post("/actions", ro.callAction)
				r.With(limitRequestBody(16<<10)).Put("/actions/approval", ro.approveActions)
				r.Put("/state", ro.setState)
				r.Delete("/state", ro.deleteState)
				r.Post("/state/import", ro.importState)
				// Out-of-line assets (av-20fk). Written by ingest or an
				// owner-only ZIP import. The delete is the owner's escape hatch for the one
				// case no rule can decide — a payload whose feature they
				// edited away — and it takes the asset id as a path segment
				// because that id is ours and opaque, unlike a state key.
				// A single self-contained file (av-vnkt): the artifact with
				// its out-of-line assets folded back in, depending on no
				// origin, no token, and no running instance. This is where
				// the "it's just a file" promise is kept now that payloads
				// live outside the body.
				r.Get("/export", ro.exportArtifact)
				r.Get("/relay-bundle", ro.exportRelayBundle)
				r.Get("/preview", ro.artifactPreview)
				r.Post("/relay", ro.performRelay)
				r.Post("/navigation-check", ro.checkArtifactNavigation)
				// Only the owner can see or answer a connected agent's suggestions.
				r.Get("/setup", ro.artifactAccessReview)
				r.With(limitRequestBody(16<<10)).Put("/setup", ro.artifactAccessReview)
				// Artifact AI calls (Exh-zue3), made by the host page for
				// window.exhibit.ai in the frame. Not in agentSubResources:
				// an agent has its own model and never spends a viewer's
				// allowance through an artifact.
				r.Get("/inference", ro.getInferenceState)
				r.Post("/inference", ro.runInference)
				r.Put("/inference/consent", ro.setInferenceConsent)
				r.Delete("/inference/consent", ro.setInferenceConsent)
				r.Get("/relay-grant", ro.getRelayGrant)
				r.Put("/relay-grant", ro.setRelayGrant)
				r.Get("/relay-schedules", ro.listRelaySchedules)
				r.Post("/relay-schedules", ro.createRelaySchedule)
				r.Delete("/relay-schedules/{scheduleID}", ro.deleteRelaySchedule)
				r.Get("/connections", ro.listArtifactConnections)
				r.Post("/connections", ro.grantArtifactConnection)
				r.Delete("/connections/{connectionID}", ro.deleteArtifactConnection)
				r.Delete("/connection-data", ro.clearConnectionData)
				r.Post("/connections/{connectionID}/standin", ro.connectionStandin)
				r.Get("/agent-permissions", ro.agentPermissions)
				r.Get("/agent-connections", ro.agentConnections)
				r.Post("/agent-connections", ro.agentRequestConnection)
				r.Post("/agent-api-proposals", ro.agentProposeAPIConnector)
				r.Get("/agent-diagnostics", ro.agentDiagnostics)
				r.With(limitRequestBody(4<<10)).Put("/connection-requests/seen", ro.seeConnectionRequests)
				r.Delete("/connection-requests/{requestID}", ro.dismissConnectionRequest)
				r.Get("/assets", ro.listAssets)
				r.Get("/assets/export", ro.exportAssets)
				r.Post("/assets/import", ro.importAssets)
				r.Delete("/assets/{assetID}", ro.deleteAsset)
				// Per-origin network decisions (av-kmwj). Decided one
				// origin at a time, because that is what the runtime
				// permission prompt knows: PATCH above replaces the whole
				// allow set, which the prompt cannot restate without
				// clobbering decisions it never saw — and cannot express a
				// block or a return to undecided at all.
				r.Get("/origins", ro.listOriginDecisions)
				r.Post("/origins", ro.setOriginDecision)
				r.Delete("/origins", ro.deleteOriginDecision)
				r.Get("/home-widget", ro.getHomeWidget)
				r.Put("/home-widget", ro.changeHomeWidget)
				r.Delete("/home-widget", ro.changeHomeWidget)
				r.Post("/home-widget/preview", ro.previewHomeWidget)
				r.Post("/home-widget/generate", ro.generateHomeWidget)
				// The artifact's gallery-card widget (av-fafu) — a second
				// document under the artifact's own security envelope, so it
				// hangs off the artifact rather than being a resource of its
				// own. widget.go explains why it carries no allowlist.
				r.Get("/widget", ro.getWidget)
				r.Put("/widget", ro.putWidget)
				r.Delete("/widget", ro.deleteWidget)
				// Starts a one-shot agent session that writes the widget and
				// returns its id; the caller watches the session's existing
				// SSE stream for the result rather than holding this request
				// open for a whole agent turn.
				r.Post("/widget/generate", ro.generateWidget)
				r.Post("/themes/update", ro.updateArtifactThemes)
				// Artifact-centric collection membership routes
				r.Post("/collections/{collectionID}", ro.addArtifactToCollection)
				r.Delete("/collections/{collectionID}", ro.removeArtifactFromCollection)
				// Artifact-centric tag routes
				r.Post("/tags/{tagID}", ro.addArtifactTag)
				r.Delete("/tags/{tagID}", ro.removeArtifactTag)
				// Owner-only sharing audit and recipient-addressed grant revocation.
				r.Get("/shares", ro.listArtifactShares)
				r.Delete("/grants", ro.deleteGrant)
				// Agent conversations kept with this artifact (av-y7td): the
				// list, and one as what was said in it. Owner-only, and
				// absent from agentSubResources, so a session steered by text
				// Exhibit did not author cannot read the conversations before
				// it.
				r.Get("/transcripts", ro.listTranscripts)
				r.Get("/transcripts/{sessionID}", ro.getTranscript)
				// Private conversation attachments (Exh-b81t): owner-only
				// preview/download and confirmed removal. Deliberately absent
				// from agentSubResources and publicReadable.
				r.Get("/transcripts/{sessionID}/attachments/{attachmentID}", ro.getAgentAttachment)
				r.Delete("/transcripts/{sessionID}/attachments/{attachmentID}", ro.deleteAgentAttachment)
			})
		})

		r.Get("/api/devices", ro.listDevices)
		r.Delete("/api/devices/{deviceID}", ro.revokeDevice)
		r.Get("/api/agent-grants", ro.listAgentGrants)
		r.Post("/api/agent-grants", ro.createAgentGrant)
		r.Delete("/api/agent-grants/{grantID}", ro.deleteAgentGrant)
		// Owner library default look (mct-4egj): distinct routes so the
		// per-artifact PATCH shape stays unchanged. Owner-only; denied to
		// agent grants by scope and by the handler's explicit refusal.
		r.Get("/api/library/look", ro.getLibraryLook)
		r.Put("/api/library/look", ro.setLibraryLook)
		r.Post("/api/library/look", ro.setLibraryLook)
		r.Route("/api/agent", func(r chi.Router) {
			r.Get("/credential", ro.agentCredential)
			r.Get("/connections", ro.mcpConnections)
			// The per-owner key, and only when the owner is the one who
			// supplies it: in platform mode this resource does not exist
			// (av-siqf, agentplatform.go).
			byok := r.With(ro.byokOnly)
			byok.Get("/key", ro.getAgentKey)
			byok.Put("/key", ro.putAgentKey)
			byok.Delete("/key", ro.deleteAgentKey)
			r.Post("/sessions", ro.createAgentSession)
			// Mints a fresh SSE ticket for a session the caller already
			// owns — the reconnect path, since a ticket is single-use.
			r.Post("/sessions/{sessionID}/ticket", ro.agentSessionTicket)
			r.Post("/sessions/{sessionID}/prompt", ro.agentPrompt)
			r.Get("/sessions/{sessionID}/interactions/{requestID}", ro.agentInteraction)
			r.Post("/sessions/{sessionID}/interactions/{requestID}", ro.agentInteractionAction)
			r.Get("/sessions/{sessionID}/questions/{requestID}", ro.agentQuestions)
			r.Post("/sessions/{sessionID}/questions/{requestID}", ro.agentAnswerQuestions)
			r.Post("/sessions/{sessionID}/abort", ro.agentAbort)
			// The conversation's private-data toggle (Exh-uf6a). Agent
			// credentials never reach /api/agent/sessions, so only the owner's
			// browser can change what the agent may read.
			r.Put("/sessions/{sessionID}/privacy", ro.agentPrivacy)
			r.Get("/sessions/{sessionID}/privacy", ro.agentPrivacyReport)
			r.With(limitRequestBody(8<<10)).Post("/sessions/{sessionID}/diagnostics", ro.answerAgentDiagnostics)
			r.Delete("/sessions/{sessionID}", ro.closeAgentSession)
		})
		r.Get("/api/connections", ro.listConnections)
		r.Post("/api/connections", ro.createConnection)
		r.Delete("/api/connections/{connectionID}", ro.deleteConnection)
		r.Post("/api/connections/{connectionID}/remove-unavailable", ro.removeUnavailableConnection)
		r.Post("/api/connections/{connectionID}/reconnect", ro.reconnectConnection)
		r.Post("/api/connections/oauth/github/begin", ro.beginConnectionOAuth)
		r.Post("/api/connections/vendor/begin", ro.beginConnectionVendor)
		r.Post("/api/connections/vendor/complete", ro.completeConnectionVendor)
		r.With(ro.adminOnly).Get("/api/admin/connector-usage", ro.connectorUsage)

		r.Route("/api/collections", func(r chi.Router) {
			r.Get("/", ro.listCollections)
			r.Post("/", ro.createCollection)
			r.Post("/{collectionID}/artifacts/{artifactID}", ro.addArtifactToCollection)
			r.Delete("/{collectionID}/artifacts/{artifactID}", ro.removeArtifactFromCollection)
		})

		r.Route("/api/tags", func(r chi.Router) {
			r.Get("/", ro.listTags)
			r.Post("/", ro.createTag)
			r.Patch("/{tagID}", ro.updateTag)
			r.Delete("/{tagID}", ro.deleteTag)
			r.Post("/{tagID}/artifacts/{artifactID}", ro.addArtifactTag)
			r.Delete("/{tagID}/artifacts/{artifactID}", ro.removeArtifactTag)
		})

		// Administration of other people's accounts (av-utap). Every route
		// in here acts on somebody else, so the group carries adminOnly on
		// top of the API group's own authentication — a session is not
		// authorization for any of it. Routes a person performs on their
		// *own* account are av-g2dx's and belong outside this group.
		r.Route("/api/admin/users", func(r chi.Router) {
			r.Use(ro.adminOnly)
			r.Get("/", ro.listAdminUsers)
			r.Post("/", ro.createAdminUser)
			// One PATCH for password / disabled / is_admin, each optional:
			// the fields are unrelated, and a route per verb would multiply
			// the surface that has to be guarded without splitting anything
			// that is actually separate.
			r.Patch("/{userID}", ro.updateAdminUser)
		})

		// The caller's own account (av-4wyq, epic av-g2dx). Deliberately not
		// inside the group above: that one acts on *other* accounts and
		// carries adminOnly for it, while this route cannot name an account
		// at all — it takes no id, from path or body, and erases whatever the
		// request's own session resolved to. That is the whole authority
		// argument, and registering the two apart is where it is visible.
		r.Delete("/api/account", ro.deleteAccount)

		r.Route("/api/shares", func(r chi.Router) {
			r.Post("/", ro.createShare)
			r.Delete("/{shareID}", ro.deleteShare)
		})
	})

	// Registered last on purpose: chi copies the not-found handler into every
	// subrouter that hasn't set one of its own at the moment NotFound is
	// called, so an earlier registration would leave the /api/* subrouters on
	// chi's default. The handler itself keeps /api/* on the plain-text
	// fallback and renders the styled page for everything else (gallery.go).
	ro.NotFound(ro.notFound)
}

// RenderHandler returns an http.Handler for the render origin.
// It is read-only and serves artifacts in sandboxed iframes. The render store is
// supplied here, not held by the router, so API handlers cannot reach unscoped reads.
func (ro *Router) RenderHandler(st store.RenderStore) http.Handler {
	if st == nil {
		panic("api: RenderHandler requires a render store")
	}
	renderer := render.New(render.Config{
		Store:               st,
		Blob:                ro.cfg.Blob,
		AppOrigin:           ro.cfg.AppOrigin,
		RenderOrigin:        ro.cfg.RenderOrigin,
		RelayEnabled:        ro.cfg.Relay.Enabled,
		UseActions:          ro.useActions,
		NetworkOrigins:      ro.connectionOrigins,
		ConnectionProtected: ro.connectionDocumentProtected,
		DocumentPolicy:      ro.renderDocumentPolicy,
		// The same Signer the app surface mints with: one process, one key,
		// stateless verification — no shared table, no round trip.
		Tokens: ro.tokens,
		// The brand mark the render surface falls back to (nw-6184): the
		// same compiled-in logo the app origin inlines and serves, so both
		// origins wear one artwork.
		FaviconSVG: exhibitLogoSVG,
		// Empty on every instance that has not asked to restrict framing,
		// which leaves a share's frame-ancestors open (av-q3iy).
		EmbedOrigins:            ro.cfg.EmbedOrigins,
		ShareAttributionEnabled: ro.cfg.ShareAttributionEnabled,
		// Link previews (av-rclm): the logo card every preview falls back to,
		// and the browser that draws a live share's widget, if any.
		PreviewImagePNG: previewImagePNG(),
		Snapshotter:     ro.previewSnapshotter(),
	})

	r := chi.NewRouter()
	r.Use(logging.RequestMiddleware)
	r.Use(middleware.Recoverer)
	// This is the surface compression matters most on: a render document is
	// composed per request and served no-store, so every view pays its full
	// size over the wire with no cache to amortise it.
	r.Use(compressor())
	// Every response this mux emits — rendered document, 404 on a rejected
	// token, unrouted path — withholds its Referer, because the URL that
	// produced it carries a render token (av-nr0p).
	r.Use(render.NoReferrer)

	// The brand mark as a file (nw-6184): the fallback icon for every
	// render document without one of its own. No token and no principal —
	// it is the same static artwork for every visitor, like the app
	// origin's twin route.
	r.Get("/favicon.ico", renderer.ServeFavicon)
	// Serve a rendered artifact by id
	r.Get("/a/{artifactID}", renderer.ServeArtifact)
	r.Get("/a/{artifactID}/p/{policy}", renderer.ServeArtifact)
	// One of the artifact's out-of-line assets (av-20fk). Registered before
	// the document route reads as more specific, and chi routes it that way
	// regardless. Deliberately un-tokened and cacheable — see ServeAsset for
	// why those two go together — and it must never redirect, because the CSP
	// source permitting it is path-scoped.
	r.Get("/a/{artifactID}/assets/{assetID}", renderer.ServeAsset)
	// One earlier version of an artifact, to look at and not to keep: its body
	// beside the data it left behind, under a token scoped to that version and
	// with nothing it does persisting. See ServeVersion.
	r.Get("/a/{artifactID}/versions/{seq}", renderer.ServeVersion)
	r.Get("/a/{artifactID}/p/{policy}/versions/{seq}", renderer.ServeVersion)
	// Serve an artifact's gallery-card widget (av-fafu) — same origin, same
	// per-artifact CSP, narrower preamble.
	r.Get("/w/{artifactID}", renderer.ServeWidget)
	r.Get("/w/{artifactID}/p/{policy}", renderer.ServeWidget)
	// Serve share via render origin
	r.Get("/s/{shareID}", renderer.ServeShare)
	// Serve an artifact's widget via its share link (av-ei5h) — share row
	// authorizes, widget blob renders, share framing applies.
	r.Get("/s/{shareID}/widget", renderer.ServeShareWidget)
	// A live share link's preview image (av-rclm): its widget, snapshotted,
	// or the generic card. Share-authorized like the two routes above.
	r.Get("/s/{shareID}/og.png", renderer.ServeSharePreviewImage)
	// The generic preview card, for every link that is not a live share.
	// Static artwork, like the favicon.
	r.Get("/og.png", renderer.ServePreviewImage)

	return r
}
