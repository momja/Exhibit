// The gallery pages (index, artifact detail, artifact edit) are html/template
// files under templates/ (epi-q0u2); this file holds their handlers and the
// view models the templates consume. The pages' stylesheets and scripts are
// static assets built from web/gallery/ and served under /assets/gallery/;
// per-request values reach the scripts through a small inline bootstrap
// <script> each template renders.
package api

import (
	"crypto/hmac"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/momja/Exhibit/internal/artifacticon"
	"github.com/momja/Exhibit/internal/color"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/portableui"
	"github.com/momja/Exhibit/internal/rendertoken"
	"github.com/momja/Exhibit/internal/scanner"
	"github.com/momja/Exhibit/internal/store"
	"github.com/momja/Exhibit/internal/tile"
)

// renderURLs mints the render-origin URLs one page render points its frames at.
// It carries the signing key and the owner the page is being rendered for, so
// every URL on the page is minted in memory during that render: a gallery of
// forty cards costs forty HMACs and zero round trips (av-c5aq AC#6).
//
// It is deliberately per-request rather than a Router field, because the owner
// is a property of the request, not of the process — which is what keeps this
// correct once sessions replace the fixed owner id.
type renderURLs struct {
	origin string
	// signer must never be nil: mint dereferences it unconditionally on every
	// call. NewRouter is the only production constructor and always populates
	// it via renderSigner, which itself never returns nil (an ephemeral key
	// stands in when no secrets Box is configured). A Router built any other
	// way — direct struct literal, a future constructor — must preserve that.
	signer *rendertoken.Signer
	// ownerID is the owner of the artifacts these URLs address — the principal
	// that authorizes the read at the render surface, which refuses a token
	// whose owner does not own the artifact. viewerID is whose state rows the
	// document inlines (av-6axy).
	//
	// They hold the same value for every URL a page mints about its own
	// library, and differ in exactly one place: a recipient opening an artifact
	// a grant names them on (av-awr4), where the owner still authorizes and the
	// recipient's own rows are what renders. ownedBy is the only way to make
	// them differ, so "these URLs point at somebody else's artifact" is a
	// statement a call site has to make out loud.
	ownerID  int64
	viewerID int64
	// anonymous mints tokens that render the owner's artifact for nobody: no
	// state inlined, no write-through (av-wmp6). It is set when the request
	// being served is a public instance's unauthenticated visitor.
	//
	// The choice lives here, at the one place render URLs are minted, so that
	// "a public visitor's frames carry no state" follows from the request
	// rather than from every call site remembering to ask. A page that learns
	// to serve public visitors (av-eu3v, av-epnt) inherits the property by
	// marking the request; it cannot get the token flavour wrong separately.
	anonymous                   bool
	navigationWithoutCredential bool
	// The callback is request-scoped like the minted viewer credential. A
	// failed policy read selects the protective wrapper, never an open frame.
	widgetProtected func(string) (bool, error)
	documentPolicy  func(string) (string, bool, error)
}

// renderURLs relies on ro.tokens being non-nil (see the signer field's
// comment); NewRouter guarantees that for every Router this package
// constructs.
func (ro *Router) renderURLs(r *http.Request) renderURLs {
	viewer := ownerIDFromCtx(r.Context())
	return renderURLs{
		origin:                      ro.cfg.RenderOrigin,
		signer:                      ro.tokens,
		ownerID:                     viewer,
		viewerID:                    viewer,
		anonymous:                   publicVisitor(r.Context()),
		navigationWithoutCredential: publicVisitor(r.Context()) || (!ro.loginEnabled() && ro.cfg.AuthToken == ""),
		widgetProtected: func(artifact string) (bool, error) {
			return ro.hasConnectionDataPolicies(r.Context(), viewer, artifact)
		},
		documentPolicy: func(artifact string) (string, bool, error) {
			return ro.renderDocumentPolicy(r.Context(), viewer, artifact)
		},
	}
}

// ownedBy re-points these URLs at an artifact somebody else owns, keeping this
// request's visitor as the state principal (av-awr4).
//
// It exists because a grant separates two things the rest of the page has no
// reason to tell apart: the artifact is read under its *owner's* authority —
// the render surface verifies the token's owner against the artifact's row —
// while the state inlined into it belongs to whoever is looking. Calling it
// with the request's own owner is a no-op, which is why the detail page can
// call it unconditionally and stay correct for the owner.
func (u renderURLs) ownedBy(ownerID int64) renderURLs {
	u.ownerID = ownerID
	return u
}

// mint signs one render-origin credential for id, as whoever this page is being
// rendered for.
func (u renderURLs) mint(id string) string {
	if u.anonymous {
		return u.signer.MintAnonymous(id, u.ownerID)
	}
	// MintViewer with the two principals equal encodes no principal at all, so
	// this is byte-identical to Mint for every page that renders its own
	// library — there is no owner/recipient branch here to get wrong.
	return u.signer.MintViewer(id, u.ownerID, u.viewerID)
}

// artifactChannel is the value the render preamble inlines for this viewer.
func (u renderURLs) artifactChannel(id string) string {
	if u.signer == nil || u.anonymous || u.viewerID <= 0 {
		return ""
	}
	return u.signer.ArtifactChannel(id, u.viewerID)
}

func (ro *Router) artifactChannelMatches(r *http.Request, artifactID, channel string) bool {
	expected := ro.tokens.ArtifactChannel(artifactID, int64(stateViewer(r)))
	return hmac.Equal([]byte(channel), []byte(expected))
}

// artifact returns a tokened iframe URL. Links use openArtifact, which mints
// a fresh token when the visitor clicks.
func (u renderURLs) artifact(id string) string {
	policy, err := u.policyPath(id)
	if err != nil {
		return u.origin + "/a/" + id + "?" + rendertoken.Param + "=invalid"
	}
	return u.artifactWithPolicy(id, policy)
}

func (u renderURLs) artifactWithPolicy(id, policy string) string {
	scope := id
	if policy != "" {
		scope = rendertoken.PolicyScope(scope, policy)
	}
	return u.origin + "/a/" + id + policySuffix(policy) + "?" + rendertoken.Param + "=" + u.mint(scope)
}

func (u renderURLs) policyPath(id string) (string, error) {
	if u.documentPolicy == nil || u.anonymous {
		return "", nil
	}
	policy, _, err := u.documentPolicy(id)
	return policy, err
}

func policySuffix(policy string) string {
	if policy == "" {
		return ""
	}
	return "/p/" + policy
}

// version returns the tokened URL of one earlier version of an artifact, for an
// iframe src. The token is scoped to that version (rendertoken.VersionScope), so
// it opens that document and no other: not the artifact's live document, whose
// token the artifact itself can read out of its location.href, and not another
// version.
//
// It is minted as the owner and never as a viewer. History is the owner's — what
// the code used to be, and the data it used to hold, including data since
// cleared — and a grant carries none of it, so there is no recipient or
// anonymous spelling of this to get wrong; the render surface refuses a version
// token that names anybody else all the same.
func (u renderURLs) version(id string, seq int) string {
	scope := rendertoken.VersionScope(id, seq)
	policy, err := u.policyPath(id)
	if err != nil {
		return u.origin + "/a/" + id + "/versions/" + strconv.Itoa(seq) + "?" + rendertoken.Param + "=invalid"
	}
	if policy != "" {
		scope = rendertoken.PolicyScope(scope, policy)
	}
	return u.origin + "/a/" + id + policySuffix(policy) + "/versions/" + strconv.Itoa(seq) + "?" + rendertoken.Param + "=" + u.signer.Mint(scope, u.ownerID)
}

// widget returns the tokened URL of an artifact's widget document.
func (u renderURLs) widget(id string) string {
	policy, err := u.policyPath(id)
	if err != nil {
		return u.origin + "/w/" + id + "?" + rendertoken.Param + "=invalid"
	}
	scope := id
	if policy != "" {
		scope = rendertoken.PolicyScope(scope, policy)
	}
	return u.origin + "/w/" + id + policySuffix(policy) + "?" + rendertoken.Param + "=" + u.mint(scope)
}

// cacheBust appends the per-render stamp that makes a browser actually refetch
// a frame after a save. It is a second parameter, not the first, because the
// token is already there — the render URLs above always carry a query string.
func cacheBust(url string) string {
	return url + "&r=" + strconv.FormatInt(time.Now().UnixNano(), 10)
}

func (ro *Router) galleryIndex(w http.ResponseWriter, r *http.Request) {
	// Existing library bookmarks retain their search/filter selection.
	if r.URL.Query().Has("q") || r.URL.Query().Has("tag") || r.URL.Query().Has("collection") {
		http.Redirect(w, r, "/search?"+r.URL.RawQuery, http.StatusFound)
		return
	}
	ro.serveGalleryPage(w, r, starredGallery)
}

func (ro *Router) serveGalleryPage(w http.ResponseWriter, r *http.Request, gallery galleryDefinition) {
	grid, err := ro.loadGalleryGrid(r, gallery, 0)
	if errors.Is(err, errGalleryFilter) {
		http.Error(w, messages.Text(requestLocale(r), "server.api.gallery.invalidFilter"), http.StatusBadRequest)
		return
	}
	if err != nil {
		serverError(w, r, "gallery index list artifacts", err)
		return
	}
	sharedWith, sharedBy, err := ro.cfg.Store.SpaceCounts(r.Context(), store.ViewerID(ownerIDFromCtx(r.Context())))
	if err != nil {
		serverError(w, r, "gallery space counts", err)
		return
	}

	creds := ro.pageCredentials(r)
	if gallery.ReadOnly {
		creds.ReadOnly = true
	}
	look, err := ro.libraryTheme(r)
	if err != nil {
		serverError(w, r, "gallery library look", err)
		return
	}
	page, err := renderGalleryRegion(galleryTemplate(r), grid, newGallerySpaces(gallery.PagePath, sharedWith, sharedBy), creds, ro.adminRequest(r), look)
	if err != nil {
		serverError(w, r, "gallery index render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Add("Vary", "HX-Request")
	w.Header().Add("Vary", "HX-Target")
	w.Header().Add("Vary", "HX-History-Restore-Request")
	w.Header().Add("Vary", "Cookie")
	fmt.Fprint(w, page)
}

// galleryNew serves the add-artifact form in the viewer’s library theme.
func (ro *Router) galleryNew(w http.ResponseWriter, r *http.Request) {
	theme, err := ro.libraryTheme(r)
	if err != nil {
		serverError(w, r, "add artifact theme", err)
		return
	}
	page, err := renderNewPage(ro.pageCredentials(r), ro.cfg.Agent == nil, theme)
	if err != nil {
		serverError(w, r, "gallery new render", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, page)
}

// galleryDetail serves the viewer page — the one app-origin page a non-owner
// can reach (av-awr4).
//
// A grant is not a link: it puts no secret in the URL, so a recipient opens the
// artifact at the same /artifacts/:id the owner does, and there is no second
// address and no second template. What differs is what the page *offers*, and
// that is one narrowing (forArtifactOwnedBy) rather than a parallel render
// path — the same shape public mode already uses to suppress edit controls from
// request context.
//
// The read goes through GetArtifactReadableBy, the deny-by-default accessor
// av-lrae added beside the owner-scoped one. It is the only route that calls it
// today, and deliberately: widening the owner predicate itself would have
// handed a recipient the DELETE and the body rewrite along with the read. A
// viewer with no grant gets (nil, nil) — the 404 page, indistinguishable from
// an artifact that never existed.
func (ro *Router) galleryDetail(w http.ResponseWriter, r *http.Request) {
	// A response for this URL depends on both the viewer and revocable access.
	w.Header().Set("Cache-Control", "no-store")
	id := urlParamID(r, "artifactID")
	viewerID := ownerIDFromCtx(r.Context())
	// An MCP edit can commit between the artifact and setup reads. Retry the
	// viewer check too, before deriving any page state from the old version.
	for range 2 {
		a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), store.ViewerID(viewerID), id)
		if err != nil {
			serverError(w, r, "gallery detail lookup", err)
			return
		}
		if a == nil {
			ro.notFound(w, r)
			return
		}
		creds := ro.pageCredentials(r).forArtifactOwnedBy(viewerID, a.OwnerID)
		var review *accessReview
		if !creds.ReadOnly && creds.StateWritable {
			review, err = ro.browserReview(r, a, true)
			if errors.Is(err, store.ErrSetupConflict) {
				continue
			}
			if err != nil {
				serverError(w, r, "artifact access review", err)
				return
			}
		}
		ro.reviewAccounts(r.Context(), viewerID, review)
		ro.serveDetailPage(w, r, a, creds, review)
		return
	}
	http.Error(w, messages.Text(requestLocale(r), "server.api.accessReview.changed"), http.StatusConflict)
}

func (ro *Router) serveDetailPage(w http.ResponseWriter, r *http.Request, a *store.Artifact, creds pageCredentials, review *accessReview) {
	// Never embed source in the detail page (av-02xs). Large responses can
	// stall Safari, and a grant does not include source access. Only a saved
	// theme override requires a server-side check of the source's opt-in.
	viewerID := ownerIDFromCtx(r.Context())

	// The share panel is read only for the owner, and the read is skipped
	// entirely for anybody else — a recipient may use the artifact, and who
	// else was given it is not part of what a grant carries.
	var share *sharePanelView
	if !creds.ReadOnly {
		view, err := ro.sharePanel(r, a)
		if err != nil {
			serverError(w, r, "gallery detail shares", err)
			return
		}
		share = &view
	}

	policy, err := ro.relayPolicy(r.Context(), viewerID, a)
	if err != nil {
		serverError(w, r, "relay policy", err)
		return
	}
	protected, err := ro.hasConnectionDataPolicies(r.Context(), viewerID, a.ID)
	if err != nil {
		serverError(w, r, "connection protection", err)
		return
	}
	// Modify needs an agent: without one there is no conversation to open, and
	// the bar keeps the source editor's pencil (Exh-64uv). Ownership is decided
	// again, with every other owner-only control, inside renderDetailPageEntry.
	modify := ro.cfg.Agent != nil
	var previewPeriod string
	if modify && !creds.ReadOnly && viewerID == a.OwnerID {
		previewPeriod = ro.cfg.Agent.PreviewPeriod(a.ID)
	}
	// A live link names a running session, and the shell may only observe one
	// the server has already checked: same owner (Manager.Get is owner-scoped)
	// and the same artifact (ArtifactID). An id that fails either test is not
	// passed on as a session at all — the page reads the raw `live` as a
	// transcript id instead, which is what a link to a settled or expired run
	// should fall back to (Exh-xj41).
	liveSession := ""
	requestedLive := r.URL.Query().Get("live")
	// saved_session is the address a page records for the conversation it is
	// sending into (Exh-f6ok), so a reload can attach to the turn it left
	// running rather than lose it. It passes the same two checks, and the page
	// is told it is its own conversation coming back, not another tab's.
	reloadSession := false
	if requestedLive == "" && r.URL.Query().Get("conversation") == "" {
		if saved := r.URL.Query().Get("saved_session"); saved != "" {
			requestedLive = saved
			reloadSession = true
		}
	}
	if modify && requestedLive != "" && !creds.ReadOnly {
		// A process the native app is running is not this page's to attach to
		// (Exh-uf6a): it follows the artifact's setting and has no lock.
		if session := ro.cfg.Agent.Get(viewerID, requestedLive); session != nil && session.ArtifactID() == a.ID && !session.OnAnyDevice() {
			liveSession = session.ID
		}
	}
	// An explicit conversation or live link still deserves its history shell on
	// an instance with no agent: the transcript is stored, reading it starts
	// nothing, and the alternative is a bookmark that silently does nothing.
	// Continue stays unavailable there, because there is no process to continue
	// with.
	historyOnly := !creds.ReadOnly && !modify && (requestedLive != "" || r.URL.Query().Get("conversation") != "")
	var start *connectionChatStart
	if modify && !creds.ReadOnly && viewerID == a.OwnerID && r.URL.Query().Get("modify") == "1" && r.URL.Query().Get("build") != "1" && requestedLive == "" && r.URL.Query().Get("conversation") == "" {
		start, err = ro.connectionChat(r.Context(), a, r.URL.Query().Get("connection"))
		if err != nil {
			serverError(w, r, "check linked account", err)
			return
		}
	}
	// Availability is the only Home Screen fact on a tool page. Do not
	// hydrate a definition, preview or device selection in the web viewer.
	hasHome := false
	if creds.StateWritable && a.VersionSeq > 0 {
		v, err := ro.cfg.Store.GetVersion(r.Context(), a.OwnerID, a.ID, a.VersionSeq)
		if err != nil {
			serverError(w, r, "read widget availability", err)
			return
		}
		hasHome = v != nil && v.Home.BlobID != ""
	}
	page, err := renderDetailPageEntry(a, ro.renderURLs(r).ownedBy(a.OwnerID), creds, share, detailEntry{
		PreviewPeriod: previewPeriod,
		Review:        review,
		ResumeReview:  review.resume(r.URL.Query().Get("review_access")),
		Connection:    start,
		HasHome:       hasHome,
		Theme:         ro.sourceThemes.Look(r.Context(), ro.cfg.Store, ro.cfg.Blob, a),
		LiveSession:   liveSession,
		ReloadSession: reloadSession && liveSession != "",
		HistoryOnly:   historyOnly,
	}, detailNetworkPolicy{Token: policy, Protected: protected, Modify: modify, AttachmentsEnabled: ro.cfg.ModifyAttachmentsEnabled})
	if err != nil {
		serverError(w, r, "gallery detail render", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if ro.cfg.Relay.Enabled || ro.connectionPolicy() != nil {
		w.Header().Set("Content-Security-Policy", ro.renderURLs(r).framePolicy(a.ID))
	}
	fmt.Fprint(w, page)
}

func (ro *Router) galleryEdit(w http.ResponseWriter, r *http.Request) {
	id := urlParamID(r, "artifactID")
	ownerID := ownerIDFromCtx(r.Context())
	// Read before the source. A job that saves and settles in between is then
	// still followed to its result, not missed beside an out-of-date page.
	themeJob := ro.runningThemeUpdate(ownerID, id)
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "gallery edit lookup", err)
		return
	}
	if a == nil {
		ro.notFound(w, r)
		return
	}
	src, err := ro.readBlobString(r.Context(), a.SourceBlobID)
	if err != nil {
		serverError(w, r, "gallery edit blob", err)
		return
	}
	canGenerate, generateHint := ro.artifactAgentAvailability(r)
	libraryLook, err := ro.libraryTheme(r)
	if err != nil {
		serverError(w, r, "gallery edit library look", err)
		return
	}
	w.Header().Add("Vary", "HX-Target")
	target := r.Header.Get("HX-Target")
	if target == "div#theme-update-controls" || target == "theme-update-controls" {
		fragment, err := renderPage(requestLocale(r), "themeUpdateControls", newThemeControls(src, a.Look, libraryLook, canGenerate, generateHint, themeJob))
		if err != nil {
			fragmentServerError(w, r, "render theme update controls", err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprint(w, fragment)
		return
	}

	decisions, err := ro.cfg.Store.ListOriginDecisions(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "gallery edit origin decisions", err)
		return
	}

	library, err := ro.cfg.Store.ListTags(r.Context(), ownerID)
	if err != nil {
		serverError(w, r, "gallery edit list tags", err)
		return
	}

	versions, err := ro.cfg.Store.ListVersions(r.Context(), ownerID, id)
	if err != nil {
		serverError(w, r, "gallery edit versions", err)
		return
	}

	actionView, err := ro.settingsForActions(r, a, strings.NewReader(src))
	if err != nil {
		serverError(w, r, "load action settings", err)
		return
	}
	// The index row names the saved-data count before the inspector's cold
	// load; protected data reads as protected instead of a count. A count
	// query only — values can be megabytes each.
	stateCount, stateKnown := 0, false
	if actionView == nil || !actionView.Protected {
		stateCount, err = ro.cfg.Store.CountStateKeys(r.Context(), store.OwnerID(ownerID), id, store.ViewerID(ownerID))
		if err != nil {
			serverError(w, r, "gallery edit state count", err)
			return
		}
		stateKnown = true
	}
	page, err := renderEditPage(a, decisions, library, src, ro.widgetSource(r, a), ro.pageCredentials(r), ro.renderURLs(r), canGenerate, generateHint, versions, editorReturn(r, a), editPageInstance{
		InferenceEnabled: ro.cfg.Inference.Enabled(),
		HostedActions:    ro.cfg.Actions != nil,
		ActionSettings:   actionView,
		LibraryLook:      libraryLook,
		StateKeys:        stateCount,
		StateKnown:       stateKnown,
		ThemeJob:         themeJob,
	})
	if err != nil {
		serverError(w, r, "gallery edit render", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, page)
}

// openURL is the app-origin path that opens an artifact top-level on the render
// origin. Pages link here instead of linking to RENDER_ORIGIN directly.
func openURL(artifactID string) string {
	return "/artifacts/" + pathEscapeID(artifactID) + "/open"
}

// pathEscapeID escapes one identifier for a URL path segment. Ids are UUIDs,
// so this is belt-and-braces; it is here so that nothing builds a path by
// concatenation and then has to remember whether that id was safe.
func pathEscapeID(id string) string {
	return url.PathEscape(id)
}

// artifactConversationURL is the canonical address of one conversation on its
// artifact's page (Exh-xj41): the read-only transcript of a saved session, or a
// live observation of a running one. Every producer — Activity, a legacy
// /agent redirect, the Modify panel — spells it through this one function, so
// a link cannot be live in one place and readable in another.
func artifactConversationURL(artifactID, sessionID string, live bool) string {
	parameter := "conversation"
	if live {
		parameter = "live"
	}
	// Written out rather than through url.Values: Encode sorts its keys, which
	// would spell the entry flag second, and "modify=1" first is the reading the
	// design documents and the shell's entry parser expects to only have to
	// remove.
	return "/artifacts/" + pathEscapeID(artifactID) + "?modify=1&" + parameter + "=" + url.QueryEscape(sessionID)
}

// openArtifact is the "Open in new tab" door: it mints a fresh render token and
// redirects to the render origin (av-c5aq).
//
// A link is not a frame. A frame's src is fetched the moment the page renders,
// so a token baked into the markup is always fresh; a link sits in an open tab
// until someone clicks it, which may be an hour later — long past any TTL short
// enough to be worth having. Minting on the redirect makes the token's lifetime
// start at the click, so the TTL can stay minutes without the affordance
// breaking. It also keeps the token out of the page source, where a "copy link
// address" would spread a credential.
// It reads through the same grant-aware accessor the detail page does
// (av-awr4), because this is the door the detail page's own affordances lead
// to: the toolbar's "Open in new tab", and the capability banner's remedy for
// a frame the sandbox cannot run. A recipient whose page offers those and
// whose /open then 404s has a broken page, and the reason would be invisible.
// It grants nothing extra — a top-level render of an artifact they may already
// read, under that artifact's own unchanged CSP.
func (ro *Router) openArtifact(w http.ResponseWriter, r *http.Request) {
	if !trustedFrameRefresh(w, r) {
		return
	}
	id := urlParamID(r, "artifactID")
	urls := ro.renderURLs(r)
	a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), store.ViewerID(urls.viewerID), id)
	if err != nil {
		serverError(w, r, "open artifact lookup", err)
		return
	}
	if a == nil {
		ro.notFound(w, r)
		return
	}
	if r.URL.Query().Get("direct") == "1" {
		// The app may have been open before this artifact acquired private
		// connection data. Its old controls must not open that data top-level.
		w.Header().Set("Cache-Control", "no-store")
		protected, err := ro.hasConnectionDataPolicies(r.Context(), urls.viewerID, a.ID)
		if err != nil {
			http.Error(w, messages.Text(requestLocale(r), "server.api.status.connectionPolicyUnavailable"), http.StatusServiceUnavailable)
			return
		}
		if protected {
			http.Error(w, messages.Text(requestLocale(r), "server.api.gallery.connectedDataAvailableIsolatedExhibitPreview"), http.StatusForbidden)
			return
		}
	}
	// The token is minted as the artifact's owner because that is who the
	// render surface checks it against; the visitor stays the state principal.
	// For an owner opening their own artifact the two are the same value and
	// this is the token it always was.
	//
	// The old belt-to-the-braces `a.OwnerID != urls.ownerID` check is gone with
	// the owner-scoped read it braced. It cannot be restated here: a recipient
	// legitimately opens an artifact they do not own, so the comparison it made
	// is no longer a statement about authority. The accessor is what authorizes
	// now, and it says so in SQL.
	urls = urls.ownedBy(a.OwnerID)
	// The Location header carries a credential and a deadline; a cached
	// redirect would hand out a token that has already expired.
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, urls.artifact(a.ID), http.StatusFound)
}

// widgetSource reads an artifact's widget body for the edit page's editor, or
// "" when it has none. An unreadable widget blob is treated as absent rather
// than as an error: the edit page's job is to let the user fix the artifact,
// and failing the whole page over its tile would take that away.
func (ro *Router) widgetSource(r *http.Request, a *store.Artifact) string {
	if a.WidgetBlobID == "" {
		return ""
	}
	rc, err := ro.cfg.Blob.Get(r.Context(), a.WidgetBlobID)
	if err != nil {
		return ""
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err != nil {
		return ""
	}
	return string(body)
}

// fragmentNotFound answers a /partials/* lookup for an artifact that is gone
// (deleted, or outside the caller's library) with a 404 carrying the
// user-facing fragmentError partial. htmx 4 swaps 4xx responses, so the pane
// shows this notice instead of keeping a stale view with no explanation.
func fragmentNotFound(w http.ResponseWriter, r *http.Request) {
	loc := requestLocale(r)
	fragment, err := renderPage(loc, "fragmentError", messages.Text(loc, "server.api.gallery.fragmentNotFound"))
	if err != nil {
		http.Error(w, messages.Text(loc, "server.api.status.artifactNotFound"), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprint(w, fragment)
}

// fragmentServerError answers a /partials/* failure (a store or render error
// behind the fragment) with a 500 carrying the generic fragmentError partial.
// htmx swaps it into the pane in place of the stale view. The real error is
// logged server-side only: unlike serverError it never reaches the response
// body, so no internal string can land in the DOM through a swap.
func fragmentServerError(w http.ResponseWriter, r *http.Request, label string, err error) {
	slog.ErrorContext(r.Context(), label,
		slog.String("err", err.Error()),
		slog.String("method", r.Method),
		slog.String("path", r.URL.Path),
	)
	fragment, ferr := renderPage(requestLocale(r), "fragmentError", messages.Text(requestLocale(r), "server.api.gallery.fragmentFailed"))
	if ferr != nil {
		http.Error(w, messages.Text(requestLocale(r), "server.api.gallery.internalServerError"), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusInternalServerError)
	fmt.Fprint(w, fragment)
}

// cardWidgetPartial re-renders one artifact's tile as a standalone fragment
// (av-fafu). The edit page's widget panel swaps it in after a save so the
// preview updates without a page reload — which would drop the CodeMirror
// buffer beside it — and without page JS assembling markup the cardWidget
// template already owns. Same rule as the agent preview fragment (av-6m3e):
// one definition per component.
//
// The frame URL carries a cache-busting stamp because the browser only
// re-requests a frame whose src changed, no-store or not.
func (ro *Router) cardWidgetPartial(w http.ResponseWriter, r *http.Request) {
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), r.URL.Query().Get("artifact"))
	if err != nil {
		fragmentServerError(w, r, "card widget partial lookup", err)
		return
	}
	if a == nil {
		// The pane swaps this 404's user-facing fragment in place of the
		// tile it had, so the visitor learns the artifact is gone.
		fragmentNotFound(w, r)
		return
	}
	view := newWidgetView(a, ro.renderURLs(r))
	if view.URL != "" {
		view.URL = cacheBust(view.URL)
	}
	fragment, err := renderPage(requestLocale(r), "cardWidget", view)
	if err != nil {
		fragmentServerError(w, r, "card widget partial render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, fragment)
}

// tagPanelPartial re-renders the edit page's Tags panel body after a tag
// change, so the page's editors keep their unsaved buffers.
func (ro *Router) tagPanelPartial(w http.ResponseWriter, r *http.Request) {
	ownerID := ownerIDFromCtx(r.Context())
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, r.URL.Query().Get("artifact"))
	if err != nil {
		fragmentServerError(w, r, "tag panel partial lookup", err)
		return
	}
	if a == nil {
		fragmentNotFound(w, r)
		return
	}
	library, err := ro.cfg.Store.ListTags(r.Context(), ownerID)
	if err != nil {
		fragmentServerError(w, r, "tag panel partial list tags", err)
		return
	}
	fragment, err := renderPage(requestLocale(r), "tagPanelBody", newTagPanelView(a, library))
	if err != nil {
		fragmentServerError(w, r, "tag panel partial render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, fragment)
}

// sharePanelPartial re-renders the owner's share panel (av-6xjd) after a
// grant, a revoke, or a change to the public link.
//
// It exists for the reason the widget preview fragment does: the detail page
// holds a live artifact frame, and a reload to show the new guest list would
// restart the tool the owner is looking at. Rendering the same named partial
// the full page render used is what keeps one definition of the list — the
// alternative is page JS rebuilding rows in a second language, over
// attacker-influenced names it would then have to escape by hand.
//
// GetArtifact, not the grant-aware accessor: this panel is the owner's, and a
// recipient asking for it gets the 404 a nonexistent artifact gets.
func (ro *Router) sharePanelPartial(w http.ResponseWriter, r *http.Request) {
	ownerID := ownerIDFromCtx(r.Context())
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, r.URL.Query().Get("artifact"))
	if err != nil {
		fragmentServerError(w, r, "share panel partial lookup", err)
		return
	}
	if a == nil {
		// The panel swaps this 404's user-facing fragment in place of the
		// panel it had. Same 404 a nonexistent artifact gets, so a
		// recipient learns nothing about an artifact outside their shares.
		fragmentNotFound(w, r)
		return
	}
	view, err := ro.sharePanel(r, a)
	if err != nil {
		fragmentServerError(w, r, "share panel partial shares", err)
		return
	}
	fragment, err := renderPage(requestLocale(r), "sharePanelBody", view)
	if err != nil {
		fragmentServerError(w, r, "share panel partial render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, fragment)
}

// capabilityClusterPartial re-renders one artifact's posture after a runtime
// origin approval (av-mf1x), so the detail page stops describing the
// allowlist as it was at page load. The prompt transparently reloads the
// frame under the widened CSP; this fragment is what keeps the chrome beside
// it from disagreeing, without a full reload that would drop the artifact's
// in-frame state and without page JS rebuilding the badge in a second
// language.
//
// It renders artifactPosture: the posture mark that prefixes the title in the
// floating controls and the receipt in the info card the title opens
// (Exh-ghuv). Those are two regions of the page, and each selects its half of
// this one fragment.
//
// The read goes through GetArtifactReadableBy, like the detail page itself:
// the cluster reports what the tool running in the visitor's browser may
// reach, which a recipient has the same stake in as the owner. What differs
// is the popover's Manage link — ShowManage follows the same ReadOnly
// narrowing the full page render uses, so the fragment and the page cannot
// disagree about who may change the posture. A viewer with no grant gets
// the same 404 the page gives them.
func (ro *Router) capabilityClusterPartial(w http.ResponseWriter, r *http.Request) {
	viewerID := ownerIDFromCtx(r.Context())
	a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), store.ViewerID(viewerID), r.URL.Query().Get("artifact"))
	if err != nil {
		fragmentServerError(w, r, "capability cluster partial lookup", err)
		return
	}
	if a == nil {
		// The info card swaps this 404's user-facing fragment in place of the
		// receipt it had, so the visitor learns the artifact is gone.
		fragmentNotFound(w, r)
		return
	}
	creds := ro.pageCredentials(r).forArtifactOwnedBy(viewerID, a.OwnerID)
	fragment, err := renderPage(requestLocale(r), "artifactPosture", newCapabilityView(a, !creds.ReadOnly))
	if err != nil {
		fragmentServerError(w, r, "capability cluster partial render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, fragment)
}

// sharePanel reads one artifact's sharing state for the owner's panel.
func (ro *Router) sharePanel(r *http.Request, a *store.Artifact) (sharePanelView, error) {
	shares, err := ro.cfg.Store.ListArtifactShares(r.Context(), a.OwnerID, a.ID)
	if err != nil {
		return sharePanelView{}, err
	}
	view := sharePanelView{
		ArtifactID:         a.ID,
		ArtifactTitle:      a.Title,
		ArtifactURL:        strings.TrimRight(ro.cfg.AppOrigin, "/") + "/artifacts/" + url.PathEscape(a.ID),
		Shares:             newArtifactSharesView(shares, ro.shareLinkURL),
		LoginEnabled:       ro.loginEnabled(),
		StateModeShared:    a.ShareStateMode == store.ShareStateShared,
		Attribution:        a.ShareAttribution,
		AttributionDefault: ro.cfg.ShareAttributionEnabled,
	}
	if view.Shares.Link != nil {
		view.WidgetEmbed = `<iframe src="` + ro.shareWidgetURL(view.Shares.Link.ID) +
			`" width="320" height="132" style="border:0"></iframe>`
	}
	return view, nil
}

// notFound serves the app's HTML 404 (av-at2v). It is both the mux's fallback
// for unrouted paths and what the gallery pages call for a missing artifact,
// so a 404 looks the same however it was arrived at.
//
// /api/* is deliberately excluded: chi propagates this handler into every
// subrouter, and those routes have JSON/text clients that must keep getting
// the plain error they always got, not a page.
func (ro *Router) notFound(w http.ResponseWriter, r *http.Request) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		http.NotFound(w, r)
		return
	}
	// Use the viewer's theme even when the requested artifact belongs to someone else.
	theme := store.LookFolio
	if principalResolved(r.Context()) {
		if look, err := ro.libraryTheme(r); err == nil {
			theme = look
		} else {
			slog.WarnContext(r.Context(), "reading viewer theme for not found page", "error", err)
		}
	}
	page, err := renderNotFoundPage(requestLocale(r), r.URL.Path, theme)
	if err != nil {
		serverError(w, r, "not found render", err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprint(w, page)
}

// notFoundPageData feeds the 404 page. RequestedPath is attacker-controlled
// URL text — html/template's contextual escaping is the whole defence, so it
// must reach the page as a template value and never as concatenated markup.
// LogoImage is the hanging variant of the mark as an image source: the page
// inlines the flat mark in its header and draws the hero from this data URI,
// so the two artworks never share a document (logo.go).
type notFoundPageData struct {
	GalleryTheme  string
	Header        appHeaderView
	Favicon       template.URL
	LogoImage     template.URL
	RequestedPath string
	ArtifactPath  bool
}

func renderNotFoundPage(loc messages.Locale, requestedPath, theme string) (string, error) {
	return renderPage(loc, "notfound", notFoundPageData{
		GalleryTheme:  theme,
		Header:        notFoundHeader(),
		Favicon:       template.URL(exhibitLogoDataURI),
		LogoImage:     template.URL(exhibitHangingLogoDataURI),
		RequestedPath: requestedPath,
		ArtifactPath:  strings.HasPrefix(requestedPath, "/artifacts/"),
	})
}

// tagView is a tag as the templates consume it: color already normalized to
// a well-formed #rrggbb (tag colors are user-authored free text; Normalize
// falls back to the default for anything malformed).
type tagView struct {
	ID    string
	Name  string
	Color string
}

func tagViews(tags []*store.Tag) []tagView {
	views := make([]tagView, len(tags))
	for i, t := range tags {
		views[i] = tagView{ID: t.ID, Name: t.Name, Color: color.Normalize(t.Color)}
	}
	return views
}

// tagPanelView feeds tagPanelBody. Available is the owner's tags not yet on
// the artifact.
type tagPanelView struct {
	ArtifactID string
	Tags       []tagView
	Available  []tagView
	Presets    []string
}

// The inline creator and edit sheet share one local color working copy UI.
type tagColorPickerView struct {
	Prefix       string
	Presets      []string
	DefaultColor string
}

func newTagColorPickerView(prefix string, presets []string) tagColorPickerView {
	return tagColorPickerView{
		Prefix: prefix, Presets: presets, DefaultColor: color.Normalize(store.DefaultTagColor),
	}
}

func newTagPanelView(a *store.Artifact, library []*store.Tag) tagPanelView {
	attached := make(map[string]bool, len(a.Tags))
	for _, t := range a.Tags {
		attached[t.ID] = true
	}
	available := []*store.Tag{}
	for _, t := range library {
		if !attached[t.ID] {
			available = append(available, t)
		}
	}
	return tagPanelView{
		ArtifactID: a.ID,
		Tags:       tagViews(a.Tags),
		Available:  tagViews(available),
		Presets:    color.Presets,
	}
}

// newCapabilityView builds the data the capabilityCluster (badge, av-isb3)
// and capabilityPopover (av-41se) partials render, from one artifact. Every
// caller — the gallery card, the detail page, the capability-cluster
// fragment — goes through here so the badge has exactly one definition of
// what an artifact's posture is (av-mf1x): a field added to the partial but
// not to this constructor would render stale-or-absent in one surface and
// current in another, which is the drift this helper exists to prevent.
func newCapabilityView(a *store.Artifact, showManage bool) capabilityView {
	allowlist := a.NetworkAllowlist
	if allowlist == nil {
		allowlist = []string{}
	}
	return capabilityView{
		ArtifactID:          a.ID,
		NetworkAllowlist:    allowlist,
		DownloadsApproved:   a.DownloadsApproved,
		ClipboardApproved:   a.ClipboardApproved,
		LinksApproved:       a.LinksApproved,
		CameraApproved:      a.CameraApproved,
		MicrophoneApproved:  a.MicrophoneApproved,
		GeolocationApproved: a.GeolocationApproved,
		InferenceApproved:   a.InferenceApproved,
		NetworkUnrestricted: a.NetworkUnrestricted,
		ShowManage:          showManage,
	}
}

// newCardCapabilityView is the gallery card's form of the same view
// (av-uvc6): glyphs only, with the artifact's sharing folded into the one
// trigger and its popover. The card is the only surface that carries
// sharing here. The detail page renders this cluster for recipients too, and
// who else holds a grant is not part of what a grant carries (spec 7).
func newCardCapabilityView(a *store.Artifact) capabilityView {
	v := newCapabilityView(a, true)
	v.Compact = true
	v.Share = newShareBadgeView(a)
	return v
}

// capabilityView is the data the capabilityCluster (badge, av-isb3) and
// capabilityPopover (av-41se) partials render. It's shared verbatim by the
// gallery card and the artifact detail/viewer page so the popover looks and
// behaves identically in both places. ShowManage gates the popover's footer
// "Manage security settings" link: true for both app-origin pages here.
// The render surface (internal/render) — which serves /s/:shareID — never
// composes gallery templates at all, so no caller there needs ShowManage;
// the field exists so a caller without an owner session can render the same
// partial without the link, and TestCapabilityPopoverManageLinkGatedByShowManage
// exercises exactly that.
type capabilityView struct {
	ArtifactID          string
	NetworkAllowlist    []string
	DownloadsApproved   bool
	ClipboardApproved   bool
	LinksApproved       bool
	CameraApproved      bool
	MicrophoneApproved  bool
	GeolocationApproved bool
	// InferenceApproved is the owner's AI approval (Exh-zue3).
	InferenceApproved bool
	// NetworkUnrestricted (Exh-rxbp) replaces the network count: the artifact
	// may reach any site, and its allowlist is not consulted.
	NetworkUnrestricted bool
	ShowManage          bool
	// Compact is the gallery card's form (av-uvc6): glyphs with no
	// "Sandboxed" label, and no trigger at all for a sandboxed artifact that
	// is not shared. There, as for sharing, the absence is the signal. The
	// detail toolbar keeps the labelled form.
	Compact bool
	// Share folds the card's sharing marker (av-6xjd) into the same trigger
	// and popover: its glyph follows the capability glyphs, and the popover
	// gains a Sharing section. Zero everywhere but the gallery card.
	Share shareBadgeView
}

// Sandboxed reports the posture with nothing granted: an empty allowlist and
// no capability approved. Both partials branch on it, so it is defined once.
func (v capabilityView) Sandboxed() bool {
	return len(v.NetworkAllowlist) == 0 && !v.NetworkUnrestricted && !v.DownloadsApproved && !v.ClipboardApproved &&
		!v.LinksApproved && !v.CameraApproved && !v.MicrophoneApproved && !v.GeolocationApproved && !v.InferenceApproved
}

// HasTrigger reports whether the cluster renders at all. Only the compact
// form can come up empty: a sandboxed, private artifact has nothing to report
// on a card.
func (v capabilityView) HasTrigger() bool {
	return !v.Compact || !v.Sandboxed() || v.Share.Level != ""
}

// widgetView is a card's tile (av-fafu). Exactly one of its two states
// renders: a live widget frame when the artifact has a widget document, or the
// server-rendered default tile when it doesn't.
//
// The default is deliberately not an iframe or an image. An artifact without a
// widget is the common case, and a gallery of forty cards must not pay forty
// frame loads (or a thumbnail pipeline) to say "nothing to show here" — a
// monogram on a tint derived from the artifact's own id costs one <div> and is
// stable for the life of the artifact, so a card keeps the same face every
// visit and stays recognizable at a glance.
type widgetView struct {
	// URL is the render-origin widget document, empty when there is no widget.
	URL string
	// ReloadURL marks gallery widgets whose live documents are unloaded away
	// from the viewport. Re-entry mints a fresh render credential here.
	ReloadURL string
	// Monogram and Hue drive the default tile. Hue is always one of tile.Palette; the
	// stylesheet feeds it to hsl(), so saturation and lightness stay a
	// presentation decision.
	Monogram string
	Hue      int
	// Title is the owning artifact's title, used for the frame's accessible
	// name — an iframe needs one, and "<artifact> widget" is what it is.
	Title   string
	Wrapped bool
}

// sharePanelView is the owner's share panel (av-6xjd) — the three independent
// controls that decide who can open an artifact, and the list of who currently
// can.
//
// StateModeShared is a bool rather than the raw mode string because the panel
// offers a choice between exactly two answers and a template comparing strings
// would be a third place the enum's spelling has to be right.
type sharePanelView struct {
	ArtifactID    string
	ArtifactTitle string
	ArtifactURL   string
	// LoginEnabled: only an instance with a login has grants, so only there
	// does the panel speak about people you add opening the public link.
	LoginEnabled       bool
	Shares             artifactSharesView
	StateModeShared    bool
	Attribution        string
	AttributionDefault bool
	// WidgetEmbed is the ready-to-paste iframe snippet for the artifact's
	// shared tile (av-ei5h). Empty when there is no public link, since the
	// URL inside it would not resolve. An artifact with no widget still gets
	// one: the link serves its default tile (av-cp7j), and a widget added
	// later replaces that tile under the same URL. Panel-only, like
	// everything here: the JSON shares route keeps its own shape.
	WidgetEmbed string
}

// LinkField is the one link the panel hands out (mct-r8if). With Public view
// off it is the artifact page, which opens only for people signed in with
// access. With it on it is the public link, whose share ID is the credential:
// replacing or switching it off cuts off everyone holding only that URL,
// while people with access still reach the artifact page through it.
func (view sharePanelView) LinkField() copyFieldView {
	value := view.ArtifactURL
	if view.Shares.Link != nil {
		value = view.Shares.Link.URL
	}
	return copyFieldView{ID: "share-artifact-url", Label: messages.Text(messages.EnglishUS, "server.api.gallery.artifactLink"), Value: value, CopyLabel: messages.Text(messages.EnglishUS, "server.api.gallery.copyLink")}
}

func (view sharePanelView) WidgetEmbedField() copyFieldView {
	return copyFieldView{ID: "share-widget-embed", Label: messages.Text(messages.EnglishUS, "server.api.gallery.widgetEmbed"), CopyLabel: messages.Text(messages.EnglishUS, "server.api.gallery.copyWidgetEmbed"), Value: view.WidgetEmbed, HideLabel: true}
}

// shareBadgeView is the gallery card's sharing marker (av-6xjd, designed on
// av-v991's 2026-08-06 note). Since av-uvc6 it renders inside the card's
// capability cluster: Icon is a glyph in the trigger, and Label and Detail
// head the popover's Sharing section.
//
// **One badge, naming the strongest thing true**, because the states are a
// ladder ordered by how much authority has left the owner's hands, not four
// independent flags:
//
//	private          no share row at all
//	shared with N    named accounts can run it, each on their own data
//	public link      anyone holding a URL can run it, and sees the owner's data
//	shared data      somebody named can CHANGE the owner's data
//
// **Private gets no marker.** The absence is the signal: a library of forty
// cards must not render forty badges, and marking the default trains people to
// ignore the marker. Level is "" for that case and the partial renders
// nothing.
//
// It is ambient — always visible on the card, never hover-only — because the
// failure it exists for is the share made eight months ago that nobody has
// thought about since. A marker you have to go looking for does not help
// somebody who has forgotten.
type shareBadgeView struct {
	// Level is "", "granted", "public" or "shared-data"; it drives the class
	// and is what a test asserts on.
	Level string
	Icon  string
	Label string
	// Detail is the full sentence, in the popover's Sharing section. Unlike
	// Label it names *every* fact that is true, since the label can only
	// carry the strongest one and "public link" would otherwise hide the
	// three people who also hold grants.
	Detail string
}

// shareBadgeDetail is one whole message per combination of facts, never
// sentences joined, so a translation can word each combination as a whole.
func shareBadgeDetail(loc messages.Locale, grants int, sharedData, link bool) string {
	switch {
	case grants == 0:
		return messages.Text(loc, "server.api.gallery.sharePublicLink")
	case sharedData && link:
		return messages.Text(loc, "server.api.gallery.shareGrantsSharedDataAndLink", "count", grants)
	case sharedData:
		return messages.Text(loc, "server.api.gallery.shareGrantsSharedData", "count", grants)
	case link:
		return messages.Text(loc, "server.api.gallery.shareGrantsOwnDataAndLink", "count", grants)
	}
	return messages.Text(loc, "server.api.gallery.shareGrantsOwnData", "count", grants)
}

func newShareBadgeView(a *store.Artifact) shareBadgeView {
	grants, link := a.ShareGrantCount, a.SharePublicLink
	if grants == 0 && !link {
		return shareBadgeView{}
	}

	loc := messages.EnglishUS
	badge := shareBadgeView{Detail: shareBadgeDetail(loc, grants, a.ShareStateMode == store.ShareStateShared, link)}
	switch {
	// Write beats read: a named person changing the owner's saved data is
	// more authority given away than a stranger reading it, which is the
	// order av-v991's ladder puts them in. The public link, when there is
	// also one, is still stated in Detail.
	case grants > 0 && a.ShareStateMode == store.ShareStateShared:
		badge.Level, badge.Icon, badge.Label = "shared-data", "ph-users-three", messages.Text(loc, "server.api.gallery.shareLabelSharedData")
	// A link, not a globe: the card's cluster puts this glyph beside the
	// capability glyphs, where a globe already means network origins.
	case link:
		badge.Level, badge.Icon, badge.Label = "public", "ph-link-simple", messages.Text(loc, "server.api.gallery.shareLabelPublicLink")
	default:
		badge.Level, badge.Icon, badge.Label = "granted", "ph-user-circle", messages.Text(loc, "server.api.gallery.shareLabelGranted", "count", grants)
	}
	return badge
}

// galleryCard is one artifact card on the index page. The tagDots partial
// reads Tags from it directly; the capabilityCluster partial reads Capability
// to render the posture and sharing glyphs and their popover (av-isb3,
// av-41se, av-uvc6), and nothing at all for a sandboxed, private artifact;
// Widget renders the card's tile (av-fafu).
type galleryCard struct {
	Starred      bool
	ReadOnly     bool
	OwnerName    string
	OwnerInitial string
	ArtifactID   string
	Title        string
	Tags         []tagView
	Capability   capabilityView
	Widget       widgetView
	Actions      actionMenuView
}

// newWidgetView builds a card's tile view model, minting the tile frame's
// render token as it goes.
func newWidgetView(a *store.Artifact, urls renderURLs) widgetView {
	v := widgetView{
		Monogram: tile.Monogram(a.Title),
		Hue:      tile.Hue(a.ID),
		Title:    a.Title,
	}
	if a.WidgetBlobID != "" {
		v.URL = urls.widget(a.ID)
		if urls.widgetProtected != nil && !urls.anonymous {
			protected, err := urls.widgetProtected(a.ID)
			v.Wrapped = protected || err != nil
		}
	}
	return v
}

func newGalleryWidgetView(a *store.Artifact, urls renderURLs) widgetView {
	v := newWidgetView(a, urls)
	if v.URL != "" {
		v.ReloadURL = "/artifacts/" + a.ID + "/widget/open"
	}
	return v
}

// The brand palette lives in web/gallery/tokens.css (av-xgik): pages link it
// instead of the old per-template inline :root injection. The UI accent is ink
// (Exh-plvh) and no longer mirrors internal/color/brand.go, whose pigments
// still color the server-rendered SVG logo.

type galleryPageData struct {
	Header appHeaderView
	// Favicon is a data: URI (base64 SVG); typed template.URL because
	// html/template rejects the data: scheme in URL contexts by default.
	Favicon      template.URL
	Grid         galleryGridData
	Spaces       []gallerySpace
	GalleryTheme string
	pageCredentials
}

// A history restore requests the same content region as a space link. Other
// htmx callers selecting from a full page still receive the complete document.
func galleryTemplate(r *http.Request) string {
	target := r.Header.Get("HX-Target")
	if r.Header.Get("HX-Request") != "" && (target == "div#gallery-content" || target == "gallery-content" || r.Header.Get("HX-History-Restore-Request") == "true") {
		return "gallerySpaceUpdate"
	}
	return "gallery"
}

func renderGalleryRegion(name string, grid galleryGridData, spaces []gallerySpace, creds pageCredentials, isAdmin bool, theme string) (string, error) {
	return renderPage(creds.locale(), name, galleryPageData{
		Favicon:         template.URL(exhibitLogoDataURI),
		Header:          galleryHeader(grid, isAdmin, creds.Clerk),
		Grid:            grid,
		Spaces:          spaces,
		GalleryTheme:    theme,
		pageCredentials: creds,
	})
}

// newPageData feeds the add-artifact form, which creates artifacts through the API.
type newPageData struct {
	GalleryTheme string
	Header       appHeaderView
	Favicon      template.URL
	pageCredentials
	// AgentUnavailable is whether this instance has no agent at all, in which
	// case "Build with agent" cannot run and says so rather than leading to a
	// form whose submission is refused (Exh-xj41). Both import modes stay
	// usable: a brief is a promise the agent will build when one exists, and
	// nothing about importing needs it.
	AgentUnavailable bool
}

func renderNewPage(creds pageCredentials, agentUnavailable bool, theme string) (string, error) {
	return renderPage(creds.locale(), "new", newPageData{
		GalleryTheme:     theme,
		Header:           subpageHeader(messages.Text(creds.locale(), "server.api.gallery.addArtifact")),
		Favicon:          template.URL(exhibitLogoDataURI),
		AgentUnavailable: agentUnavailable,
		pageCredentials:  creds,
	})
}

// detailPageData feeds the viewer page. It carries two distinct render-origin
// URLs rather than the bare origin, because the two have different lifetimes:
// FrameURL embeds a render token and is consumed immediately (the iframe loads
// with the page), while OpenURL is an app-origin redirect a visitor may click
// long after the page was rendered — so its token is minted at click time
// instead of going stale in the markup (av-c5aq).
type detailPageData struct {
	Review        *accessReview
	HoldForReview bool
	ResumeReview  bool
	Header        appHeaderView
	// Favicon is a data: URI (base64 SVG); typed template.URL because
	// html/template rejects the data: scheme in URL contexts by default.
	Favicon template.URL
	ID      string
	Title   string
	Theme   string
	// VersionSeq is the artifact's head sequence at render time, which the
	// Modify shell writes to #modify-mode as data-version-seq (Exh-64uv): the
	// baseline a mark or a request is admitted against before any send re-reads
	// the head.
	VersionSeq      int
	FrameURL        string
	ArtifactChannel string
	OpenURL         string
	SourceURL       string
	SourceRevision  string
	Capability      capabilityView
	// Modify is whether this page renders the owner's Modify chrome
	// (Exh-64uv): the pill, the conversation, the composer and the glow. False
	// for a recipient and on an instance with no agent, where every one of
	// those controls would lead to a request the server refuses.
	Modify bool
	// ModifyLiveSession is a running session the server has confirmed belongs
	// to this owner and this artifact (Exh-xj41). It is the only session
	// identifier the shell is willing to observe as live: an id from the URL
	// alone is just a transcript name. Empty means "not confirmed".
	ModifyLiveSession string
	ModifyConnection  *connectionChatStart
	// ModifyReloadSession says that live session is the one this page's own
	// address recorded (saved_session, Exh-f6ok): a reload of the owner's own
	// conversation, which the page takes back once its turn has settled.
	ModifyReloadSession bool
	// ModifyHistory is the read-only history shell an explicit conversation or
	// live link gets on an instance with no agent (Exh-xj41): the transcript is
	// stored and reading it starts nothing, so a bookmark should open it rather
	// than do nothing. Agent inputs stay suppressed — there is no process to
	// prompt and no session to continue.
	ModifyHistory bool
	// ModifyPrivate is the artifact's default for agents and its saved data
	// (Exh-uf6a), where the Modify pill's Private toggle starts.
	ModifyPrivate bool
	// ModifyAttachmentsEnabled is the operator's opt-in for new conversation
	// file uploads/sends in Modify (Exh-b81t). The template binds it as
	// #modify-mode[data-attachments-enabled="true"]; reading and removing
	// saved files stay available when it is false.
	ModifyAttachmentsEnabled bool
	PreviewPeriod            string
	// ViewerPreference scopes browser preferences to the visitor, including on
	// shared artifacts. It grants no artifact authority and contains no token.
	ViewerPreference string
	// SharedState is share_state_mode == 'shared': every viewer of this
	// artifact is on the owner's rows, so somebody else may be writing them
	// while this page is open. It drives the page's state resync (av-v991) and
	// nothing else — the frame's document already resolved whose rows to
	// inline, server-side, and this is only the page learning that it is worth
	// asking again.
	SharedState bool
	pageCredentials
	// Share is the owner's share panel (av-6xjd), and it is nil for anybody
	// else. Nil rather than an empty struct, because "this visitor has no
	// share panel" and "this artifact is shared with nobody" are different
	// facts and the template must not be able to confuse them: a recipient
	// must not learn the guest list, and an owner with no shares yet must
	// still get the controls.
	//
	// The gate is creds.ReadOnly, narrowed per artifact by
	// forArtifactOwnedBy — the same flag every other owner-only control on
	// this page hangs off, and deliberately not a second one, because two
	// flags are two things to keep in agreement and the disagreement is the
	// bug.
	Share               *sharePanelView
	RelayPolicy         string
	ConnectionProtected bool
	PublicNavigation    bool
}

// ModifyChrome is whether this page renders the conversation furniture at all
// (Exh-xj41): the owner's Modify mode, or the read-only history shell an
// explicit conversation link opens on an instance with no agent. One accessor
// rather than an `or` in five template guards, so the sheets, the scripts and
// the markup cannot disagree about whether the conversation exists.
func (data detailPageData) ModifyChrome() bool { return data.Modify || data.ModifyHistory }

type detailNetworkPolicy struct {
	Token     string
	Protected bool
	// Modify enables the agent for owners. Read-only viewers never get it.
	Modify bool
	// AttachmentsEnabled is the operator opt-in for new Modify file uploads
	// (Exh-b81t). The template binds it on #modify-mode; reading and removal
	// work regardless.
	AttachmentsEnabled bool
}

// detailEntry carries the artifact theme and any owner-only conversation to open.
type detailEntry struct {
	PreviewPeriod string
	Review        *accessReview
	ResumeReview  bool
	Connection    *connectionChatStart
	HasHome       bool
	Theme         string
	LiveSession   string
	ReloadSession bool
	HistoryOnly   bool
}

// renderDetailPageEntry builds the viewer page for whoever this request is.
//
// creds.ReadOnly is the single switch between the owner's page and a
// recipient's (av-awr4). Everything the template withholds — the edit link, the
// source, the agent, the export, refetch, the allowlist and capability
// controls — hangs off it, and so does the popover's Manage link and the page
// script's willingness to approve anything. The capability *cluster* itself
// stays: it reports what this tool may reach, which is a fact about the
// artifact running in the recipient's browser and exactly what the CSP-block
// explanation refers back to. What goes is the link to change it.
func renderDetailPageEntry(a *store.Artifact, urls renderURLs, creds pageCredentials, share *sharePanelView, entry detailEntry, policy detailNetworkPolicy) (string, error) {
	viewerPreference := strconv.FormatInt(urls.viewerID, 10)
	if urls.anonymous {
		viewerPreference = "anonymous"
	}
	// Modify is the owner's own chrome: a grant is read access to somebody
	// else's tool, so a recipient gets none of it whatever the instance runs.
	modify := policy.Modify && !creds.ReadOnly
	// The history shell is the same owner-only chrome without the agent behind
	// it: an explicit conversation or live link on an instance with no agent.
	history := entry.HistoryOnly && !creds.ReadOnly
	header := artifactHeader(a, creds.ReadOnly, share != nil, modify)
	header.Floating.HasHome = entry.HasHome && creds.StateWritable
	header.Floating.RelayEnabled = creds.RelayEnabled
	header.Floating.ConnectionProtected = policy.Protected
	if creds.ReadOnly {
		entry.Review = nil
	}
	header.Floating.ReviewAccess = entry.Review.HasItems()
	header.Floating.CanReview = entry.Review != nil
	return renderPage(creds.locale(), "detail", detailPageData{
		Review:                   entry.Review,
		HoldForReview:            header.Floating.ReviewAccess && (entry.ResumeReview || entry.Review.NeedsReview()),
		ResumeReview:             entry.ResumeReview,
		Header:                   header,
		Favicon:                  template.URL(artifacticon.DataURI(a.Tags)),
		Share:                    share,
		RelayPolicy:              policy.Token,
		ConnectionProtected:      policy.Protected,
		PublicNavigation:         (urls.anonymous || urls.navigationWithoutCredential) && !policy.Protected,
		ID:                       a.ID,
		Title:                    a.Title,
		Theme:                    entry.Theme,
		VersionSeq:               a.VersionSeq,
		Modify:                   modify,
		ModifyLiveSession:        entry.LiveSession,
		ModifyConnection:         entry.Connection,
		ModifyReloadSession:      entry.ReloadSession && entry.LiveSession != "",
		ModifyHistory:            history,
		ModifyPrivate:            modify && a.AgentStatePrivate,
		ModifyAttachmentsEnabled: modify && policy.AttachmentsEnabled,
		PreviewPeriod:            entry.PreviewPeriod,
		FrameURL:                 urls.artifact(a.ID),
		ArtifactChannel:          urls.artifactChannel(a.ID),
		OpenURL:                  openURL(a.ID),
		SourceURL:                a.SourceURL,
		SourceRevision:           store.ContentRevision(a.SourceBlobID),

		ViewerPreference: viewerPreference,
		// Read through the same constant the store resolves the mode with, so
		// the page and the render agree about what 'shared' is spelled as.
		SharedState: a.ShareStateMode == store.ShareStateShared,
		// The popover's Manage link points at the edit page, which a
		// recipient cannot reach: it is a link to a 404 rather than a
		// control they might have used.
		Capability:      newCapabilityView(a, !creds.ReadOnly),
		pageCredentials: creds,
	})
}

type editPageData struct {
	Header          appHeaderView
	Return          editNavigation
	AssetPanel      assetPanelView
	NetworkWarnings []scanner.Warning
	// Favicon is a data: URI (base64 SVG); typed template.URL because
	// html/template rejects the data: scheme in URL contexts by default.
	Favicon        template.URL
	ID             string
	Title          string
	Src            string
	SourceRevision string
	WidgetRevision string
	pageCredentials
	// An origin has three states here, not two (exhibit-x87): Allowlist holds
	// the decision='allow' origins (the ones the render CSP is built from);
	// Blocked holds the decision='block' origins — explicit "don't ask again"
	// answers from the runtime prompt, which never widen the CSP but must stay
	// visible and overridable rather than silently reading as undecided;
	// Unapproved holds the origins the current body references (per
	// networkFootprint) that carry no decision at all, surfaced as one-click
	// "Allow" rows. Unapproved is never merged into Allowlist server-side;
	// that would auto-seed the allowlist from the scan, which spec §6.2
	// forbids.
	Allowlist           []string
	Blocked             []string
	Unapproved          []string
	NetworkFootprint    []string
	DownloadsApproved   bool
	ClipboardApproved   bool
	LinksApproved       bool
	CameraApproved      bool
	MicrophoneApproved  bool
	GeolocationApproved bool
	// AI (Exh-zue3): the approval, and whether the instance offers AI at all.
	InferenceApproved bool
	InferenceEnabled  bool
	HostedActions     bool
	ActionSettings    *actionSettings
	// NetworkUnrestricted is the owner's "any site" switch (Exh-rxbp).
	NetworkUnrestricted bool
	// AgentStatePrivate is the owner's default for agents and this
	// artifact's saved data (Exh-uf6a). Its control always shows: a grant
	// issued earlier keeps working after the instance stops advertising MCP.
	AgentStatePrivate bool
	// The gallery widget (av-fafu): its source for the editor, and the same
	// tile view the library renders for the live preview beside it. WidgetSrc
	// is "" when the artifact has no widget, which is also when Widget renders
	// the default tile — so the two always agree without a third flag.
	WidgetSrc     string
	Widget        widgetView
	ThemeControls themeControls
	HasHome       bool
	// TagPanel feeds the Tags panel; Presets feeds the edit-tag modal.
	TagPanel tagPanelView
	Presets  []string
	// Versions is the artifact's history, newest first, for the Versions panel.
	Versions []versionView
	// SettingsNav is the grouped index linking to each section below.
	SettingsNav settingsNavView
}

// versionView is one row of the Versions panel.
type versionView struct {
	Seq     int
	Label   string
	Message string
	// When is the timestamp in a form a person reads; WhenISO is the same
	// instant for the <time> element's machine-readable attribute.
	When    string
	WhenISO string
	Current bool
	// HasState says the version carries a snapshot of the saved data it left
	// behind, which a restore puts back along with the code.
	HasState bool
}

// versionOriginLabel says what produced a version, in the panel's words. An
// origin this build does not know is shown as it is stored.
func versionOriginLabel(loc messages.Locale, origin string) string {
	switch origin {
	case store.VersionInitial:
		return messages.Text(loc, "server.api.gallery.versionInitial")
	case store.VersionEdit:
		return messages.Text(loc, "server.api.gallery.versionEdit")
	case store.VersionAgent:
		return messages.Text(loc, "server.api.gallery.versionAgent")
	case store.VersionRefetch:
		return messages.Text(loc, "server.api.gallery.versionRefetch")
	case store.VersionRestore:
		return messages.Text(loc, "server.api.gallery.versionRestore")
	}
	return origin
}

func newVersionViews(loc messages.Locale, versions []store.Version) []versionView {
	out := make([]versionView, 0, len(versions))
	for _, v := range versions {
		label := versionOriginLabel(loc, v.Origin)
		out = append(out, versionView{
			Seq:      v.Seq,
			Label:    label,
			Message:  v.Message,
			When:     messages.Date(loc, v.CreatedAt.UTC(), messages.DateTimeUTC),
			WhenISO:  v.CreatedAt.UTC().Format(time.RFC3339),
			Current:  v.Current,
			HasState: v.HasState,
		})
	}
	return out
}

// editPageInstance is what the edit page needs to know about the instance
// rather than the artifact. Optional so tests of the artifact half need not
// spell it out.
type editPageInstance struct {
	HostedActions    bool
	ActionSettings   *actionSettings
	InferenceEnabled bool
	// LibraryLook is the owner's default presentation (mct-4egj), resolved
	// by the caller via GetLibraryLook. Empty inherits to Folio.
	LibraryLook string
	// StateKeys/StateKnown are the saved-data key count for the index row,
	// counted by the caller (see galleryEdit); unknown stays blank.
	StateKeys  int
	StateKnown bool
	ThemeJob   *themeUpdateJob
}

type themeControls struct {
	Look, LibraryLook, EffectiveLook string
	SupportsThemes                   bool
	CanRunAgent                      bool
	GenerateHint                     string
	// Job is the theme update running now, or nil.
	Job *themeUpdateJob
}

func newThemeControls(src, look, libraryLook string, available bool, hint string, job *themeUpdateJob) themeControls {
	supported := portableui.SupportsThemes(src)
	if !supported {
		// Leave the stored preference alone in case the owner restores the markup.
		look = ""
	}
	return themeControls{
		Look:           look,
		LibraryLook:    store.ResolveLook("", libraryLook),
		EffectiveLook:  store.ResolveLook(look, libraryLook),
		SupportsThemes: supported,
		CanRunAgent:    available,
		GenerateHint:   hint,
		Job:            job,
	}
}

// otherFeatures counts the allowed feature grants the Permissions index
// value names as a count (AI names itself separately). See
// permissionsValue in settingsnav.go.
func otherFeatures(a *store.Artifact) int {
	n := 0
	for _, allowed := range []bool{a.DownloadsApproved, a.ClipboardApproved, a.LinksApproved, a.CameraApproved, a.MicrophoneApproved, a.GeolocationApproved} {
		if allowed {
			n++
		}
	}
	return n
}

func renderEditPage(a *store.Artifact, decisions []store.OriginDecision, library []*store.Tag, src, widgetSrc string, creds pageCredentials, urls renderURLs, canGenerate bool, generateHint string, versions []store.Version, navigation editNavigation, instance ...editPageInstance) (string, error) {
	var inst editPageInstance
	if len(instance) > 0 {
		inst = instance[0]
	}
	if navigation.URL == "" {
		navigation = editNavigation{URL: "/search", Label: messages.Text(creds.locale(), "server.api.galleryspaces.search")}
	}
	// Only origins with no decision at all are "referenced, not approved" —
	// a blocked origin is a decision already made and belongs in Blocked.
	footprint := networkFootprint(src, urls.origin)
	origins := newEditOriginsView(footprint, decisions)
	tagPanel := newTagPanelView(a, library)
	tagNames := make([]string, len(tagPanel.Tags))
	for i, tag := range tagPanel.Tags {
		tagNames[i] = tag.Name
	}
	controls := newThemeControls(src, a.Look, inst.LibraryLook, canGenerate, generateHint, inst.ThemeJob)
	showActions := inst.HostedActions || inst.ActionSettings != nil
	navActions := inst.ActionSettings
	hasHome := len(versions) > 0 && versions[0].Home.BlobID != ""
	return renderPage(creds.locale(), "edit", editPageData{
		Header:           editorHeader(a.ID, navigation),
		Return:           navigation,
		NetworkWarnings:  scanner.Warnings(src, a.SourceURL),
		Favicon:          template.URL(exhibitLogoDataURI),
		ID:               a.ID,
		Title:            a.Title,
		Src:              src,
		SourceRevision:   store.ContentRevision(a.SourceBlobID),
		WidgetRevision:   store.ContentRevision(a.WidgetBlobID),
		pageCredentials:  creds,
		Allowlist:        origins.Allowlist,
		Blocked:          origins.Blocked,
		Unapproved:       origins.Unapproved,
		NetworkFootprint: footprint,
		WidgetSrc:        widgetSrc,
		Widget:           newWidgetView(a, urls),
		HasHome:          hasHome,
		ThemeControls:    controls,
		TagPanel:         tagPanel,
		SettingsNav: newSettingsNav(settingsNavInput{
			locale: creds.locale(), networkUnrestricted: a.NetworkUnrestricted,
			allowlist: len(origins.Allowlist), unapproved: len(origins.Unapproved), otherFeatures: otherFeatures(a),
			inferenceApproved: a.InferenceApproved, agentStatePrivate: a.AgentStatePrivate,
			controls: controls, tagNames: tagNames,
			hasWidget: widgetSrc != "", hasHome: hasHome,
			homeCompatible: hasHome && versions[0].Home.Compatible(versions[0].BodyBlobID),
			versions:       len(versions), showActions: showActions, actions: navActions,
			stateCount: inst.StateKeys, stateKnown: inst.StateKnown,
			stateProtected: inst.ActionSettings != nil && inst.ActionSettings.Protected,
		}),
		Versions:            newVersionViews(creds.locale(), versions),
		Presets:             color.Presets,
		DownloadsApproved:   a.DownloadsApproved,
		ClipboardApproved:   a.ClipboardApproved,
		LinksApproved:       a.LinksApproved,
		CameraApproved:      a.CameraApproved,
		MicrophoneApproved:  a.MicrophoneApproved,
		GeolocationApproved: a.GeolocationApproved,
		InferenceApproved:   a.InferenceApproved,
		InferenceEnabled:    inst.InferenceEnabled,
		HostedActions:       inst.HostedActions,
		ActionSettings:      inst.ActionSettings,
		NetworkUnrestricted: a.NetworkUnrestricted,
		AgentStatePrivate:   a.AgentStatePrivate,
	})
}

// diffOrigins returns the origins in footprint that appear in none of the
// decided sets, preserving footprint's order. Used to surface "referenced, not
// approved" rows on the edit page without ever writing them to the allowlist.
func diffOrigins(footprint []string, decided ...[]string) []string {
	have := make(map[string]bool)
	for _, set := range decided {
		for _, o := range set {
			have[o] = true
		}
	}
	out := []string{}
	for _, o := range footprint {
		if !have[o] {
			out = append(out, o)
		}
	}
	return out
}
