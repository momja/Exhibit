// Package render provides the render surface: a read-only HTTP handler that
// serves artifact HTML documents wrapped in a per-artifact CSP and the
// storage shim. It runs on RENDER_ORIGIN, separate from the app origin.
package render

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	stdhtml "html"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"golang.org/x/net/html"

	"github.com/momja/Jigsmith/internal/actions"
	"github.com/momja/Jigsmith/internal/artifacticon"
	"github.com/momja/Jigsmith/internal/blob"
	"github.com/momja/Jigsmith/internal/inference/standin"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/portableui"
	"github.com/momja/Jigsmith/internal/rendertoken"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/momja/Jigsmith/internal/tile"
)

// Config holds the dependencies for the render surface.
type Config struct {
	WidgetImages *WidgetImages
	Store        store.RenderStore
	Blob         blob.Store
	AppOrigin    string
	RenderOrigin string
	RelayEnabled bool
	UseActions   func(context.Context, int64, string) bool
	// Resolve the artifact's independent origin approvals for its CSP. A
	// connector supplies authentication without narrowing these destinations.
	NetworkOrigins func(context.Context, int64, string, []string) ([]string, error)
	// Private connected state is served only in a trusted app-owned frame.
	// A top-level page has no parent policy constraining self-navigation.
	ConnectionProtected func(context.Context, int64, string, bool) (bool, error)
	DocumentPolicy      func(context.Context, int64, string) (string, bool, error)
	// FaviconSVG is the Jigsmith brand mark served at /favicon.ico (nw-6184).
	// Artifact documents get their own tag-colored icon link. This static
	// fallback covers automatic browser probes and other render pages. The
	// api package supplies its compiled-in favicon
	// (internal/api/logo-favicon.svg) — one artwork, both origins — and an empty
	// value answers 404, so a Renderer built without it fails closed.
	FaviconSVG string
	// Tokens verifies the short-lived (artifact, owner) credential that /a/:id
	// and /w/:id require (av-c5aq). It is how this surface learns who it is
	// serving without holding a session — see internal/rendertoken for why a
	// cookie here would be readable by the artifact itself. A nil Signer fails
	// those two routes closed; the /s/* share routes never consult it.
	Tokens *rendertoken.Signer
	// EmbedOrigins narrows who may put a **share** in an iframe (av-q3iy).
	// Empty — the default, and every instance that has not asked otherwise —
	// means a share says `frame-ancestors *`: anyone may frame it. Set, the
	// share's framers become the app origin plus exactly these, and every other
	// site is refused. So this is a lockdown, not a widening; it is the only
	// configuration on this surface whose *presence* takes something away.
	//
	// Why open is the default. A share is a public link — that is the whole of
	// what a share is — and a public link that refuses to be embedded
	// contradicts its own purpose: an operator's own landing page showing an
	// artifact from their own instance is the ordinary case, and it should not
	// have to begin by discovering an environment variable. The header buys
	// almost nothing back here, because frame-ancestors is the *second* lock on
	// this door and not the first. The first is that every postMessage the
	// render preamble sends targets APP_ORIGIN rather than '*', so a page on
	// another origin receives nothing from the shim however it framed the
	// document — and, in the same stroke, a share framed elsewhere cannot
	// persist state, because its write-through is addressed to a parent that is
	// not the framer. No cookie is ever set on the render origin, so there is
	// no session for a hostile framer to clickjack, and a share render holds no
	// privileged control a stolen click could spend. Denying by default would
	// therefore be configuration for its own sake, paid for by every operator
	// who wanted the obvious thing.
	//
	// Shares only, deliberately, in both directions. /a/:id and /w/:id carry a
	// render token naming a principal and inline that principal's state
	// (av-c5aq, av-q0ub): they are documents *about a specific person*, reached
	// through a credential the app minted into a frame it controls, and no
	// third-party page has business holding one. They are framed by the app
	// origin alone whatever this holds — neither opened by an empty value nor
	// narrowed by a populated one.
	EmbedOrigins            []string
	ShareAttributionEnabled bool
	// PreviewImagePNG is the generic link-preview card (av-rclm): Jigsmith's
	// logo at the size of a widget snapshot. It is what a share's og:image
	// shows when there is no snapshot to show, and what /og.png serves. The
	// api package supplies the PNG its asset build rasterized from the
	// brand logo; empty leaves previews without an image.
	PreviewImagePNG []byte
	// Snapshotter draws a live share's widget for its link preview
	// (av-rclm). nil — every instance that runs no snapshot browser — means
	// every preview uses PreviewImagePNG.
	Snapshotter Snapshotter
}

// Renderer handles render-origin requests.
type Renderer struct {
	sourceThemes portableui.SourceThemes
	cfg          Config
	previews     *previewCache
}

// New creates a Renderer with the given config.
func New(cfg Config) *Renderer {
	return &Renderer{cfg: cfg, previews: newPreviewCache(cfg.Snapshotter)}
}

// NoReferrer sets `Referrer-Policy: no-referrer` on every response the render
// surface emits (av-nr0p).
//
// A render URL carries a credential in its query string (`?t=`, av-c5aq), and
// `Referer` is how a URL escapes the browser to a third party without anyone
// asking it to: an honest artifact loading a font from an allowlisted CDN would
// otherwise put its own render URL — token included — into that CDN's access
// logs. `no-referrer` is the only value that holds no matter what the document
// says, and the document is untrusted here: an artifact writes its own <head>
// and can ask for `<meta name="referrer" content="unsafe-url">`. A response
// header outranks the meta, which is what takes the choice away from the
// artifact. The browser's own default (`strict-origin-when-cross-origin`) would
// cover most of this in practice, but it is a default — it has changed before,
// it is not uniform across engines, and every other property of this surface
// (CSP, sandbox, no-store) is stated explicitly rather than inherited.
//
// It is middleware rather than a line beside the CSP in serveDoc because the
// header has to survive the paths that never reach a document: a rejected token
// 404s with the token still in the URL that produced it. Middleware also means
// a route added to the render mux later is covered the day it is added.
func NoReferrer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// ServeFavicon answers automatic browser probes with the static brand mark.
// Artifact documents explicitly link their tag-colored icon instead.
func (rd *Renderer) ServeFavicon(w http.ResponseWriter, r *http.Request) {
	if rd.cfg.FaviconSVG == "" {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.notFound"), http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = io.WriteString(w, rd.cfg.FaviconSVG)
}

// ServeArtifact serves the artifact identified by {artifactID} from the URL,
// to the principal named by the request's render token.
func (rd *Renderer) ServeArtifact(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "artifactID")
	a, viewer, ok := rd.authorize(w, r, id)
	if !ok {
		return
	}
	// The app's own pages and nothing else: this document names a principal and
	// inlines their state, so it is never framed off the gallery whatever
	// EMBED_ORIGINS says. nil is that policy, not an absent one — see
	// Config.EmbedOrigins for why the share route is the one that is open.
	rd.serveArtifactDoc(w, r, a, viewer, nil)
}

// authorize is the front door for the two token-gated routes. It verifies the
// request's token against the artifact id in the URL, loads the artifact, and
// confirms the token's owner is the artifact's owner.
//
// Order matters: the token is checked before the store is touched, so an
// unauthenticated caller cannot use response timing or status to learn whether
// an id exists. And every failure past that point answers 404, not 403 — "your
// token is wrong" and "there is no such artifact" must look identical from
// outside, or the surface becomes an id oracle for other tenants' libraries.
func (rd *Renderer) authorize(w http.ResponseWriter, r *http.Request, id string) (*store.Artifact, rendertoken.Claims, bool) {
	return rd.authorizeScope(w, r, id, id)
}

// authorizeScope is authorize for a token scoped to something other than the
// artifact's live document: scope is what the token was minted for and is what
// the signature is checked against, while id is still the artifact it must
// resolve to. The live routes pass the id for both; a version's route passes
// rendertoken.VersionScope, which is what keeps a token for one from opening
// the other.
func (rd *Renderer) authorizeScope(w http.ResponseWriter, r *http.Request, id, scope string) (*store.Artifact, rendertoken.Claims, bool) {
	policyPath := chi.URLParam(r, "policy")
	if policyPath != "" {
		scope = rendertoken.PolicyScope(scope, policyPath)
	}
	if rd.cfg.Tokens == nil {
		// No signer configured: nothing can present a valid token, so nothing
		// may render. Failing closed is the point — an open render surface is
		// the vulnerability this gate exists to close.
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.notFound"), http.StatusNotFound)
		return nil, rendertoken.Claims{}, false
	}
	viewer, err := rd.cfg.Tokens.Verify(r.URL.Query().Get(rendertoken.Param), scope)
	if err != nil {
		slog.InfoContext(r.Context(), "render token rejected",
			slog.String("artifact_id", id), slog.String("err", err.Error()))
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.notFound"), http.StatusNotFound)
		return nil, rendertoken.Claims{}, false
	}
	// Scoped by the token's owner (av-ep8k): the render surface now has an
	// owner to read as, so this is an ordinary owner-scoped read rather than
	// one of the explicitly-named unscoped accessors. A cross-tenant id is
	// therefore already indistinguishable from a nonexistent one here.
	a, err := rd.cfg.Store.GetArtifact(r.Context(), viewer.OwnerID, id)
	if err != nil {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.internalError"), http.StatusInternalServerError)
		return nil, rendertoken.Claims{}, false
	}
	// The owner check is belt to the signature's braces: the token already
	// names one artifact, so this can only fire if something minted a token for
	// an artifact its owner does not own. Cheap, and it keeps the cross-tenant
	// guarantee true even if a future minting call site gets the owner wrong.
	if a == nil || a.OwnerID != viewer.OwnerID {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.notFound"), http.StatusNotFound)
		return nil, rendertoken.Claims{}, false
	}
	if rd.cfg.DocumentPolicy != nil && !viewer.Anonymous {
		current, protected, err := rd.cfg.DocumentPolicy(r.Context(), viewer.ViewerID, id)
		if err != nil {
			http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.connectionPolicyIsUnavailable"), http.StatusServiceUnavailable)
			return nil, rendertoken.Claims{}, false
		}
		if (protected || policyPath != "") && !hmac.Equal([]byte(current), []byte(policyPath)) {
			http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.artifactAccessChangedReopenItThroughJigsmith"), http.StatusForbidden)
			return nil, rendertoken.Claims{}, false
		}
	}
	return a, viewer, true
}

// ServeShare serves an artifact via its anonymous share link. The row's
// existence is the whole lifetime: a share is live until it is deleted
// (av-8ipt), so revoking one is DELETE /api/shares/:id and nothing here
// expires on a clock.
//
// It is the *link* and never a grant, which since av-lrae is a distinction
// this table can express. A share row is the authorization only where there is
// nobody at the door to check, and a grant names somebody — so serving one
// here would turn its id back into a capability URL and undo the reason grants
// exist. Concretely: three people granted an artifact would be three
// unguessable URLs serving it to anyone with no account, and an owner
// switching the public link off would revoke none of them while believing
// otherwise. The accessor refuses rather than this handler filtering, so the
// case is unrepresentable on the unscoped read surface (store.go); a grant's
// id arrives here as nothing, and answers what a nonexistent one answers.
//
// Its 404 is the one share-route miss that is a page rather than a line of
// text: a link preview of a dead link names Jigsmith and nothing else
// (av-rclm), and is the same page whichever kind of dead it is.
func (rd *Renderer) ServeShare(w http.ResponseWriter, r *http.Request) {
	shareID := chi.URLParam(r, "shareID")
	a, err := rd.lookupShare(r.Context(), shareID)
	switch {
	case errors.Is(err, errNoShare):
		rd.serveShareNotFound(w)
		return
	case err != nil:
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.internalError"), http.StatusInternalServerError)
		return
	}
	// The share row is the authorization (architecture.md §7), so this route
	// carries no token and has no principal of its own. State is inlined for
	// the artifact's owner: a share publishes the artifact *as its owner sees
	// it*, which is what a link recipient with no account can be shown. Both
	// principals are therefore named here explicitly (av-6axy): the owner
	// authorizes the read and is also, on this route alone, the viewer whose
	// rows are inlined. Leaving the viewer unset would inline nobody's — the
	// fail-closed direction, and still the wrong document.
	//
	// Deliberately NOT the anonymous viewer that a public-instance visitor gets
	// (av-wmp6), even though both are strangers with no credential. A share is
	// a decision its owner made about one artifact; public mode is one env var
	// over a whole library. The blast radius differs by orders of magnitude, so
	// the defaults do too.
	//
	// Share routes are also the only ones whose documents any site may frame
	// (av-q3iy), and the ones an operator can narrow with EMBED_ORIGINS — shares only,
	// because a share is the render document that already carries neither a
	// principal nor a credential. Config.EmbedOrigins holds the argument.
	//
	// It is also the one document carrying link-preview tags (av-rclm): the
	// destination for a crawler following a public artifact link without a
	// credential.
	rd.serveDoc(w, r, a,
		document{blobID: a.SourceBlobID, kind: kindArtifact, headMeta: rd.previewTags(a, shareID), publicShare: true, attribution: a.ShowShareAttribution(rd.cfg.ShareAttributionEnabled)},
		rendertoken.Claims{OwnerID: a.OwnerID, ViewerID: a.OwnerID},
		shareFrameAncestors(rd.cfg.AppOrigin, rd.cfg.EmbedOrigins))
}

// resolveShare is the front door for the share-authorized routes. It loads
// the anonymous link row — the whole authorization on these routes
// (architecture.md §7) — and the artifact it names, both owner-independent
// by design, not by oversight. The accessor reads share_links only; grants
// have no id and cannot authorize a capability URL (Exh-grj9). Every miss
// answers 404, never 403, like the token-gated authorize above.
func (rd *Renderer) resolveShare(w http.ResponseWriter, r *http.Request, shareID string) (*store.Artifact, bool) {
	a, err := rd.lookupShare(r.Context(), shareID)
	switch {
	case errors.Is(err, errNoShare):
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.notFound"), http.StatusNotFound)
		return nil, false
	case err != nil:
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.internalError"), http.StatusInternalServerError)
		return nil, false
	}
	return a, true
}

// errNoShare is every way an id can fail to be a live link: never issued,
// revoked, a grant's, or naming an artifact that is gone. Callers answer all
// of them alike, so they are one error.
var errNoShare = errors.New("no such share link")

// lookupShare resolves a share id to the artifact its anonymous link names.
func (rd *Renderer) lookupShare(ctx context.Context, shareID string) (*store.Artifact, error) {
	sh, err := rd.cfg.Store.GetAnonymousShareUnscoped(ctx, shareID)
	if err != nil {
		return nil, err
	}
	if sh == nil {
		return nil, errNoShare
	}
	a, err := rd.cfg.Store.GetArtifactUnscoped(ctx, sh.ArtifactID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, errNoShare
	}
	return a, nil
}

// shareFrameAncestors is the whole of the share routes' framing policy
// (av-q3iy): with nothing configured a share may be framed by anyone, and
// EMBED_ORIGINS turns that into the app origin plus the sites it names.
//
// `*` is written out rather than achieved by omitting the directive, though a
// missing frame-ancestors permits the same set. The directive is the statement
// that this was decided — a policy with a hole in it reads identically to one
// that forgot, and the next person to add a route here should have to answer
// the question rather than inherit the answer by default.
//
// The app origin is prepended to a configured set because the gallery framing
// its own share must never be something an operator can switch off by naming
// their landing page. It is not prepended to `*`, which already covers it. An
// entry that repeats the app origin is dropped rather than emitted twice —
// cosmetic, since CSP reads the directive as a set, but that entry is the
// natural way to write "my gallery and nobody else" and the header it produces
// should not look like a bug.
func shareFrameAncestors(appOrigin string, embedOrigins []string) []string {
	if len(embedOrigins) == 0 {
		return []string{"*"}
	}
	framers := make([]string, 0, len(embedOrigins)+1)
	framers = append(framers, appOrigin)
	for _, o := range embedOrigins {
		if o != appOrigin {
			framers = append(framers, o)
		}
	}
	return framers
}

// ServeShareWidget serves an artifact's widget through its anonymous share
// link (av-ei5h) — the glanceable tile, embeddable off-site. It is ServeShare
// and ServeWidget composed: the share row authorizes (no token, owner's state
// inlined) and the widget blob renders (narrowed preamble, no bridges, no
// devices). An artifact with no widget serves the default tile instead
// (av-cp7j), the same face its gallery card shows, because an embed has no
// fallback of its own and would otherwise show a bare 404.
func (rd *Renderer) ServeShareWidget(w http.ResponseWriter, r *http.Request) {
	a, ok := rd.resolveShare(w, r, chi.URLParam(r, "shareID"))
	if !ok {
		return
	}
	if a.WidgetBlobID == "" {
		rd.serveDefaultTile(w, a, shareFrameAncestors(rd.cfg.AppOrigin, rd.cfg.EmbedOrigins))
		return
	}
	// Share framing, not /w/:id's app-only framing: a shared widget's point
	// is embedding off the gallery, under the same EMBED_ORIGINS lockdown as
	// the shared artifact. Same disclosure as that document — the owner's live
	// numbers to anyone holding the link — in a more scrapable shape, which is
	// inherent to publishing a tile.
	rd.serveDoc(w, r, a, document{blobID: a.WidgetBlobID, kind: kindWidget, publicShare: true},
		rendertoken.Claims{OwnerID: a.OwnerID, ViewerID: a.OwnerID},
		shareFrameAncestors(rd.cfg.AppOrigin, rd.cfg.EmbedOrigins))
}

// serveDefaultTile serves the monogram tile for an artifact with no widget
// (av-cp7j). It is a static document of our own making: no artifact bytes, no
// state, no preamble and no script, so its CSP permits inline style and
// the grain's data: image, nothing else. That is narrower than any widget render, which is the right
// direction for a document that exists to say "nothing to show here". Only
// framing follows the caller, since this stands in for a real widget on
// whatever page embeds it.
func (rd *Renderer) serveDefaultTile(w http.ResponseWriter, a *store.Artifact, frameAncestors []string) {
	w.Header().Set("Content-Security-Policy", strings.Join([]string{
		"default-src 'none'",
		"style-src 'unsafe-inline'",
		"img-src data:", // the grain, an inlined SVG: no egress
		strings.Join(append([]string{"frame-ancestors"}, frameAncestors...), " "),
	}, "; "))
	w.Header().Set("Permissions-Policy", buildPermissionsPolicy(devicePolicy{}))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// no-store like every render document: the monogram follows the title,
	// and adding a widget must replace this tile on the next load.
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(tile.Document(a.ID, a.Title))
}

// ServeWidget serves an artifact's widget (av-fafu) — the small, informative
// document its gallery card renders. It is the same read path as the artifact
// itself, differing only in which blob it reads and which preamble it injects
// (widget mode: state readable, writes and capability bridges absent). An
// artifact with no widget 404s; the gallery renders its default tile instead
// and never points a frame here.
func (rd *Renderer) ServeWidget(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "artifactID")
	a, viewer, ok := rd.authorize(w, r, id)
	if !ok {
		return
	}
	if a.WidgetBlobID == "" {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.notFound"), http.StatusNotFound)
		return
	}
	// Token-gated like /a/:id, and framed only by the gallery card that owns
	// it, so the app origin alone here too.
	rd.serveDoc(w, r, a, document{blobID: a.WidgetBlobID, kind: kindWidget}, viewer, nil)
}

// ServeVersion serves one earlier version of an artifact, to be looked at and
// not kept: its body as it was, beside the data that version left behind — the
// same snapshot a restore would put back, so what a person sees here is what
// restoring it gives them.
//
// It is the render surface's one document that is not the artifact as it is, and
// it is held to a stricter envelope than the others because of what it can
// reach. History holds what the live document never shows: code that has since
// been rewritten and data the owner has since cleared. So:
//
//   - The token is scoped to this version (rendertoken.VersionScope). A token for
//     the live document — which the artifact can read out of its own location.href
//     — does not open history, and a version's token does not open the live
//     document. Version tokens are only ever minted for the owner, and a token
//     naming anybody else's principal is refused here too: the page that offers
//     this is the owner's, and a recipient's grant does not carry history.
//   - Nothing it does persists. See kindVersion: the shim does not write
//     through, and the response is sandboxed by its own headers, so even opened
//     top-level — where a document has a real origin and real IndexedDB — it
//     gets neither.
//   - It is framed by the app origin alone, like every token-gated document.
//
// The current version is not served: it has no snapshot, and the artifact's own
// page already shows it. Every refusal is the same 404 a bad token gets.
func (rd *Renderer) ServeVersion(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "artifactID")
	seq, err := strconv.Atoi(chi.URLParam(r, "seq"))
	if err != nil || seq < 1 {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.notFound"), http.StatusNotFound)
		return
	}
	a, viewer, ok := rd.authorizeScope(w, r, id, rendertoken.VersionScope(id, seq))
	if !ok {
		return
	}
	// Belt to the minting site's braces, as authorize's owner check is: nothing
	// mints a version token for anyone but the owner, and this keeps that true
	// if a future call site gets it wrong.
	if viewer.Anonymous || viewer.ViewerID != viewer.OwnerID {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.notFound"), http.StatusNotFound)
		return
	}
	view, err := rd.cfg.Store.GetVersionView(r.Context(), viewer.OwnerID, a.ID, seq)
	switch {
	case errors.Is(err, store.ErrNotFound), errors.Is(err, store.ErrAlreadyCurrent):
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.notFound"), http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.internalError"), http.StatusInternalServerError)
		return
	}
	rd.serveDoc(w, r, a, document{blobID: view.BodyBlobID, kind: kindVersion, state: view.State, assets: view.Assets}, viewer, nil)
}

// serveArtifactDoc serves the artifact's own body — the full, interactive tool.
func (rd *Renderer) serveArtifactDoc(w http.ResponseWriter, r *http.Request, a *store.Artifact, viewer rendertoken.Claims, frameAncestors []string) {
	rd.serveDoc(w, r, a, document{blobID: a.SourceBlobID, kind: kindArtifact}, viewer, frameAncestors)
}

// docKind says which of the render surface's documents serveDoc is composing.
// The security envelope is the same for all of them — the artifact's CSP, the
// opaque-origin sandbox, no-store — because it is a property of the artifact and
// not of the document. The kind only selects what *narrows* from it.
type docKind int

const (
	// kindArtifact is the artifact's own body: the full, interactive tool.
	kindArtifact docKind = iota
	// kindWidget is its gallery tile (av-fafu): a view of the artifact's state
	// that cannot edit it, with no capability bridges and no devices.
	kindWidget
	// kindVersion is an earlier body shown with the data it left behind: to look
	// at, and never to keep. It reads state and never writes it — the shim does
	// not write through, the document is sandboxed by its own CSP, and it is
	// denied both devices — but it is otherwise the artifact: it runs, and what
	// it does inside its own frame works. It is the tool as it was, not a
	// picture of it.
	kindVersion
)

// document is one thing for serveDoc to render: a blob of the artifact's, in a
// kind. state is the data a version view inlines — the snapshot that version
// left behind — and is unused by the other kinds, which read the viewer's live
// rows.
type document struct {
	assets      []store.ArtifactAsset
	blobID      string
	kind        docKind
	state       map[string]string
	publicShare bool
	attribution bool
	// headMeta is markup for the very top of <head>: a share's link-preview
	// tags (av-rclm), and empty on every other route.
	headMeta string
}

// serveDoc reads blobID, wraps it in the artifact's security envelope (CSP from
// the artifact's allowlist, render preamble with the artifact's state inlined),
// and writes the resulting document.
//
// The artifact and its widget deliberately share this one path. The security
// envelope is a property of the *artifact*, not of which document is being
// served: same allowlist, same CSP, same opaque-origin sandbox. widget only
// selects the narrower preamble, so a widget's authority can only ever be a
// subset of its artifact's — there is no second policy to keep in sync.
// viewer is who this document is being rendered *for*: the claims of a
// verified render token, or (on a share) the artifact's own owner. It carries
// both principals (av-6axy). viewer.OwnerID authorized the read; it is
// viewer.ViewerID that answers "whose state should be inlined here" — since
// av-q0ub artifact_state is keyed by (artifact_id, user_id, key), and that is
// the user_id — or, when the viewer is anonymous, the answer "nobody's".
//
// frameAncestors is who may frame *this* document — the complete set, with nil
// meaning the app origin alone (av-6nbo, av-q3iy). It is a parameter rather
// than something read off the config here so that the routes decide it and the
// decision is visible at each of them: the two token-gated routes hand over
// nil, and the share route hands over what shareFrameAncestors resolved. Both
// serveDoc and buildCSP hold no policy about framing at all.
func (rd *Renderer) serveDoc(w http.ResponseWriter, r *http.Request, a *store.Artifact, doc document, viewer rendertoken.Claims, frameAncestors []string) {
	widget, versionView := doc.kind == kindWidget, doc.kind == kindVersion
	protected := false
	if rd.cfg.ConnectionProtected != nil && !viewer.Anonymous {
		var err error
		protected, err = rd.cfg.ConnectionProtected(r.Context(), viewer.ViewerID, a.ID, doc.publicShare)
		if err != nil {
			http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.connectionSharingPolicyIsUnavailable"), http.StatusServiceUnavailable)
			return
		}
	}
	if protected && !privateFrameRequest(r, rd.cfg.AppOrigin) {
		// Browser scripts cannot forge this Fetch Metadata header. Reject
		// before reading source or state, including on direct widget/version
		// opens. CSP has no supported top-level navigation restriction.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprintf(w, `<!doctype html><html lang="%s"><head><meta charset="utf-8"><meta name="color-scheme" content="light dark"><title>%s</title></head><body><h1>%s</h1><p>%s</p><p><a href="%s/artifacts/%s">%s</a></p></body></html>`,
			messages.EnglishUS,
			stdhtml.EscapeString(messages.Text(messages.EnglishUS, "runtime.render.private.title")),
			stdhtml.EscapeString(messages.Text(messages.EnglishUS, "runtime.render.private.heading")),
			stdhtml.EscapeString(messages.Text(messages.EnglishUS, "runtime.render.private.privatePreview")),
			stdhtml.EscapeString(strings.TrimSuffix(rd.cfg.AppOrigin, "/")), stdhtml.EscapeString(url.PathEscape(a.ID)),
			stdhtml.EscapeString(messages.Text(messages.EnglishUS, "runtime.render.private.open")),
		)
		return
	}
	rc, err := rd.cfg.Blob.Get(r.Context(), doc.blobID)
	if err != nil {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.artifactBodyNotFound"), http.StatusNotFound)
		return
	}
	defer rc.Close()

	bodyBytes, err := io.ReadAll(rc)
	if err != nil {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.failedToReadArtifactBody"), http.StatusInternalServerError)
		return
	}

	if widget && !doc.publicShare && !protected {
		rd.cfg.WidgetImages.Observe(doc.blobID, bodyBytes)
	}

	// Out-of-line assets (av-20fk). The manifest redirects the page's own
	// fetch of each vendored payload to this artifact's asset route, and the
	// CSP gains that path so the redirected fetch is permitted. Read failure
	// is not fatal: the artifact renders, and its fetch reaches the network
	// exactly as it would have before any of this existed.
	assets := doc.assets
	if !versionView {
		assets, err = rd.cfg.Store.ArtifactAssetsUnscoped(r.Context(), a.ID)
	}
	if err != nil {
		slog.WarnContext(r.Context(), "render asset read failed",
			slog.String("artifact_id", a.ID), slog.String("err", err.Error()))
		assets = nil
	}
	manifest := make(map[string]string, len(assets))
	for _, as := range assets {
		manifest[as.SourceURL] = rd.assetBaseURL(a.ID) + as.ID
	}
	assetBase := ""
	if len(manifest) > 0 {
		assetBase = rd.assetBaseURL(a.ID)
	}

	allowed := a.NetworkAllowlist
	if rd.cfg.NetworkOrigins != nil && !viewer.Anonymous {
		allowed, err = rd.cfg.NetworkOrigins(r.Context(), viewer.ViewerID, a.ID, allowed)
		if err != nil {
			http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.connectionPolicyIsUnavailable"), http.StatusServiceUnavailable)
			return
		}
	}
	// An owner who switched the allowlist off (Exh-rxbp) gets scheme sources in
	// place of origins, under exactly the directives the allowlist builds.
	// Only the CSP changes: the relay and the permission reporter keep the
	// real allowlist, which is what they were built around, and the reporter
	// has nothing to report while every network request is permitted.
	cspSources := allowed
	if a.NetworkUnrestricted {
		cspSources = unrestrictedNetworkSources
	}
	csp := buildCSP(cspSources, rd.cfg.AppOrigin, assetBase, frameAncestors...)
	if versionView || protected {
		// The page that embeds a version frame gives it sandbox="allow-scripts
		// allow-forms" and nothing reaches the frame's storage from there — but
		// "nothing persists" is this document's whole promise, so it is also made
		// by the document. Without this a version URL opened top-level would have
		// a real origin, and with it real IndexedDB, cookies and Cache API shared
		// with every other artifact on the render origin: places an old version
		// could keep data that no restore would ever undo. The directive gives it
		// an opaque origin however it is loaded, and is the same two tokens the
		// frame is given.
		csp += "; " + versionSandbox
	}
	if doc.attribution {
		csp += "; " + versionSandbox
	}
	w.Header().Set("Content-Security-Policy", csp)
	// A widget's authority is a strict subset of its artifact's (av-fafu), so a
	// tile is denied devices and location whatever the artifact holds — it renders
	// unattended, behind pointer-events:none, in a card the user did not open.
	// A version view is denied them for the opposite reason: it is opened on
	// purpose, but it is a look at code the artifact used to have, and an
	// approval is a decision about the artifact as it is now. (AI is the
	// exception: only the owner can open a version view, and it spends their
	// own allowance.)
	devices := devicePolicy{}
	if doc.kind == kindArtifact {
		devices = devicePolicyOf(a)
	}
	permissions := buildPermissionsPolicy(devices)
	w.Header().Set("Permissions-Policy", permissions)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	// The render doc is dynamic: it inlines the artifact's live state and the
	// per-artifact CSP. It must never be cached, or an iframe can load a stale
	// document (old shim/state) after a redeploy or state change.
	w.Header().Set("Cache-Control", "no-store")

	// Inline the state so the shim's cache is ready before any artifact script
	// runs (avoids the async-hydration race). Degrade to an empty cache if it
	// can't be read — the artifact still renders.
	//
	// The two principals are read off different things on purpose (av-q0ub).
	// Authorization comes from the artifact this handler already resolved, so
	// the read stays owner-scoped without a third unscoped accessor. Selection
	// comes from the token's viewer claim (av-6axy) — a principal of its own on
	// the wire, defaulting to the owner when the token names none, which is
	// every token minted today. They are equal on every route that exists, and
	// the point of keeping them separate is that a shared artifact opened by
	// someone else (av-7k7b) inlines *that viewer's* rows, not the owner's.
	//
	// An anonymous viewer (a public instance's unauthenticated visitor,
	// av-wmp6) is that separation taken to its limit: there is no user_id to
	// select by, so there is no state to inline. The query is skipped rather
	// than issued and discarded — "nobody's rows" is not a row set the store
	// should be asked for.
	//
	// Which rows the viewer claim selects is the artifact's answer, not this
	// handler's (av-v991): StatePrincipal maps the token's viewer through
	// share_state_mode, so 'shared' inlines the owner's board for everybody
	// looking at it and 'own' inlines each viewer's own. It is the same
	// function the write path resolves through, which is what keeps a shared
	// artifact from being read off one set of rows and written to another. The
	// store refuses if the mode is no longer the one on the artifact this handler
	// read: the rows could be ones the viewer may not see, or ones the
	// protections chosen above do not cover.
	//
	// A version view is the exception to all of the above and the simplest case:
	// its data is not anybody's live rows but the snapshot that version left
	// behind, which the caller read in the same query as the body. It is the
	// owner's by construction (ServeVersion refuses any other principal), so
	// there is no viewer to select between.
	var state map[string]string
	var stateErr error
	switch {
	case versionView:
		state = doc.state
	case doc.publicShare:
		// A public link shows the owner's rows in either mode, so a switch
		// changes nothing for its visitors.
		state, stateErr = rd.cfg.Store.GetState(r.Context(), store.OwnerID(a.OwnerID), a.ID, store.ViewerID(a.OwnerID))
	case !viewer.Anonymous:
		state, stateErr = rd.cfg.Store.GetRenderState(r.Context(), a, store.ViewerID(viewer.ViewerID))
	}
	if errors.Is(stateErr, store.ErrStateModeChanged) {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.artifactAccessChangedReopenItThroughJigsmith"), http.StatusForbidden)
		return
	}
	if stateErr != nil {
		slog.WarnContext(r.Context(), "render state read failed",
			slog.String("artifact_id", a.ID), slog.String("err", stateErr.Error()))
		state = nil
	}

	// What the network permission reporter may and may not prompt about
	// (av-kmwj). Read under the artifact's own owner, not the viewer's: a
	// decision is made about the artifact, and on a share the viewer has no
	// library of their own to have made one in. A read failure keeps the
	// allowlist (which came off the artifact row, not this query) and drops
	// only the refusals — the worst that costs is one prompt the user has
	// already answered, which is a far better failure than not rendering.
	origins, err := rd.originPolicyFor(r, a)
	if err != nil {
		slog.WarnContext(r.Context(), "render origin decisions read failed",
			slog.String("artifact_id", a.ID), slog.String("err", err.Error()))
		origins = originPolicy{Allowed: a.NetworkAllowlist}
	}
	origins.Allowed = allowed

	body := string(bodyBytes)
	var iconChange *lineChange
	if !widget {
		body, iconChange = injectFavicon(body, artifacticon.DataURI(a.Tags))
	}
	withIcon := body
	// The portable design system (mct-4egj): one opt-in stylesheet for
	// documents carrying the jigsmith-ui-v1 class, resolved from the
	// artifact's override and its owner's library default. Unmarked
	// documents pass through byte-identical. It goes in ahead of the
	// preamble so the shim keeps its first-script guarantee, and author
	// styles later in <head> still win ties under the stylesheet's layer.
	var attributionLook string
	if doc.attribution {
		body, attributionLook = portableui.MaterializeWithChrome(r.Context(), rd.cfg.Store, a, body)
	} else if widget {
		body = rd.sourceThemes.MaterializeWidget(r.Context(), rd.cfg.Store, rd.cfg.Blob, a, body)
	} else {
		body = portableui.Materialize(r.Context(), rd.cfg.Store, a, body)
	}
	artifactChannel := ""
	if !viewer.Anonymous && viewer.ViewerID > 0 {
		artifactChannel = rd.cfg.Tokens.ArtifactChannel(a.ID, viewer.ViewerID)
	}
	// Modify is the owner's tool (Exh-64uv, design §3). A grant recipient's
	// render is authenticated but is not the owner's, so it must not carry a
	// capture branch that answers questions about its disposable markup.
	ownerView := !viewer.Anonymous && viewer.ViewerID == viewer.OwnerID
	var actionBridge string
	if !widget && !versionView && artifactChannel != "" && !doc.publicShare &&
		actions.Declared(body) && rd.cfg.UseActions != nil && rd.cfg.UseActions(r.Context(), a.OwnerID, a.ID) {
		actionBridge = strings.Replace(actionBridgeScript, "%SHARED_STATE%", strconv.FormatBool(a.ShareStateMode == store.ShareStateShared), 1)
	}
	relay := rd.cfg.RelayEnabled && !widget && !versionView && !viewer.Anonymous && doc.headMeta == ""
	preview := previewDocument{channel: artifactChannel, version: a.VersionSeq}
	if ownerView && !widget && !versionView && !doc.publicShare {
		// Map back to the saved source in reverse order of application.
		preview.rewrites = [2]*lineChange{themeLineChange(withIcon, body), iconChange}
		if relay {
			preview.extraLines = 1 + strings.Count(relayJS, "\n")
		}
	}
	out := injectPreambleWithHostMode(body, a.ID, rd.cfg.AppOrigin, state, origins, widget, viewer.Anonymous, versionView, ownerView, manifest, doc.attribution, doc.publicShare, actionBridge, preview)
	if relay {
		out = injectRelay(out, rd.cfg.AppOrigin, a.ID, allowed)
	}
	if doc.headMeta != "" && !doc.attribution {
		// Ahead of the preamble, and of any og: tags the artifact wrote for
		// itself: a crawler reads the first, and may read no further.
		out = prependToHead(out, doc.headMeta)
	}
	if doc.attribution {
		// Public shares have no principal or navigation-check authority. Only
		// unprotected data may use the local wrapper, and only with the owner's
		// persisted link approval. Missing/failed policy resolution fails closed.
		navigationAllowed := false
		if doc.publicShare && a.LinksApproved && rd.cfg.DocumentPolicy != nil {
			_, privateData, policyErr := rd.cfg.DocumentPolicy(r.Context(), a.OwnerID, a.ID)
			navigationAllowed = policyErr == nil && !privateData
		}
		out = rd.attributedShare(out, a, doc.headMeta, attributionLook, navigationAllowed)
	}
	slog.DebugContext(r.Context(), "rendered artifact",
		slog.String("artifact_id", a.ID),
		slog.Int64("owner", viewer.OwnerID),
		slog.Int64("principal", viewer.ViewerID),
		slog.Bool("anonymous", viewer.Anonymous),
		slog.Bool("widget", widget),
		slog.Bool("version", versionView),
		slog.Int("body_bytes", len(bodyBytes)),
		slog.Int("allowlist", len(a.NetworkAllowlist)),
		slog.Int("blocked", len(origins.Blocked)),
		slog.Int("state_keys", len(state)),
		slog.String("csp", csp),
		slog.String("permissions_policy", permissions),
	)
	fmt.Fprint(w, out)
}

// Fetch Metadata is available only in potentially trustworthy contexts. Plain
// HTTP development origins (including remote Tailscale hostnames) omit it.
// There, a navigation's browser-controlled Referer must name the trusted app.
// An artifact has an opaque origin and the render surface sends no-referrer,
// so it cannot manufacture an app-origin referrer for a top-level navigation.
// HTTPS deployments always require the stronger destination header.
func privateFrameRequest(r *http.Request, appOrigin string) bool {
	if destination := r.Header.Get("Sec-Fetch-Dest"); destination != "" {
		return destination == "iframe"
	}
	app, err := url.Parse(appOrigin)
	if err != nil || app.Scheme != "http" || app.Host == "" || app.User != nil {
		return false
	}
	referrer, err := url.Parse(r.Header.Get("Referer"))
	return err == nil && referrer.Scheme == app.Scheme && referrer.User == nil && strings.EqualFold(referrer.Host, app.Host)
}

// versionSandbox is the CSP sandbox directive a version document carries. The
// tokens are the ones the app's frame for it carries (allow-scripts, so the tool
// runs; allow-forms, so a form in it can be filled in and its submission stays
// governed by form-action), and deliberately not allow-same-origin: that
// omission is the whole point.
const versionSandbox = "sandbox allow-scripts allow-forms"

// originPolicy is what the network permission reporter needs to know about an
// artifact's origin decisions (av-kmwj). Two lists rather than one, because the
// reporter has three cases to tell apart and only two of them are silent:
//
//   - Allowed: already in the CSP. A violation naming one of these is a request
//     that was redirected elsewhere, and the redirect target is hidden from
//     both frames by the spec. Approving it again would change nothing, so the
//     reporter explains instead of prompting.
//   - Blocked: an explicit "don't ask again". Silent, permanently.
//   - Anything else is undecided, which is exactly what the prompt is for.
type originPolicy struct {
	Allowed []string
	Blocked []string
}

// originPolicyFor reads the artifact's decisions into the two lists the
// preamble inlines. Allowed is taken from the artifact's allowlist rather than
// re-derived here, so the reporter's idea of "already permitted" is by
// construction the same set buildCSP emitted — the whole point of the check is
// that those two agree.
func (rd *Renderer) originPolicyFor(r *http.Request, a *store.Artifact) (originPolicy, error) {
	decisions, err := rd.cfg.Store.ListOriginDecisions(r.Context(), a.OwnerID, a.ID)
	if err != nil {
		return originPolicy{}, err
	}
	policy := originPolicy{Allowed: a.NetworkAllowlist}
	for _, d := range decisions {
		if d.Decision == store.DecisionBlock {
			policy.Blocked = append(policy.Blocked, d.Origin)
		}
	}
	return policy, nil
}

// unrestrictedNetworkSources stand in for the allowlist when the owner has
// switched it off (Exh-rxbp). Scheme sources rather than '*': '*' does not
// match ws:/wss: in every engine still in use, and naming the four network
// schemes says exactly what is permitted — any host over the network, and
// still nothing the local, no-egress bucket does not already allow.
var unrestrictedNetworkSources = []string{"http:", "https:", "ws:", "wss:"}

// buildCSP generates a per-artifact Content-Security-Policy header value
// from the artifact's network allowlist. appOrigin is who may embed this page
// in an iframe unless the caller names someone else (see below, and
// Config.EmbedOrigins). The storage shim needs no connect-src
// of its own: it reads inlined state and writes via postMessage to the host
// frame.
//
// Every source in this policy falls into one of two buckets, and which bucket a
// new source belongs to is the only question worth asking when adding one:
//
//   - Network-reaching sources (a remote origin an artifact fetches, imports,
//     or submits to) are egress. They are gated by scan → approve → allowlist
//     per docs/product_requirement_doc.md §6.2, so they appear only as the
//     appended `origins` below. An empty allowlist means an artifact reaches
//     nothing.
//   - Local, no-egress sources ('unsafe-inline', 'unsafe-eval', data:, blob:)
//     execute or render bytes the artifact already carries or the visitor
//     already picked locally. Nothing leaves the browser, so gating them behind
//     per-artifact approval buys no security while breaking canonical
//     single-file patterns. These are unconditional — present whether or not
//     the artifact has an allowlist.
//
// Applying that split directive by directive:
//   - style-src 'unsafe-inline' always permits inline <style> blocks and style=""
//     attributes — the default way a single-file artifact carries its CSS.
//     Allowlisted origins are appended so a <link rel=stylesheet> to an approved
//     origin is honored.
//   - img-src and font-src always permit data: URIs so an artifact that inlines its
//     own images or fonts (e.g. @font-face { src: url(data:...) }) renders with zero
//     network egress.
//   - media-src always permits blob: so a <video>/<audio> element can play back a
//     file the artifact loaded locally via <input type=file> + URL.createObjectURL
//     — the object never leaves the browser.
//   - script-src always permits blob: and data: so a script the artifact builds at
//     runtime can execute. Given 'unsafe-inline' and 'unsafe-eval' are already
//     present (an artifact is a single file of its own code), these grant no
//     capability the policy doesn't already allow.
//   - worker-src is explicit rather than left to fall back to script-src, and
//     always permits blob: and data:. A Worker built from a blob:/data: URL is the
//     standard way to start one from an opaque-origin sandbox (e.g. ffmpeg.wasm);
//     a missing worker-src silently produces a worker whose body never runs — no
//     console error, no rejected promise, just a hang.
//   - connect-src always permits blob: and data: alongside the allowlist. Reading
//     back a blob: object URL the artifact itself minted, or a data: URI it built,
//     is fetch used as local I/O — the bytes are already in the agent, nothing
//     leaves the browser. (ffmpeg.wasm's core loads its own .wasm this way.) An
//     artifact with no approved origins still gets no *network* reach: the
//     allowlist portion is what governs egress, and it stays empty.
//   - form-action is built from the same allowlist as connect-src. This matters
//     because form-action does NOT fall back to default-src — a sandbox that
//     grants allow-forms without an explicit form-action would let an artifact
//     submit a <form> to any origin, a network-egress vector the allowlist would
//     otherwise govern. form-action is pinned to 'self' even with an empty
//     allowlist: a form with no/empty action submits to the current document (the
//     render URL itself), which is zero-egress and needs no approval.
//   - connect-src additionally carries this artifact's own asset path when it
//     has out-of-line assets (av-20fk) — a *system* source, not an allowlist
//     entry. Those bytes used to sit in the document as data: URIs, which cost
//     no approval; moving them one hop away changed the addressing and nothing
//     else. The question the two-bucket rule actually asks — can the artifact
//     reach content the user did not approve, or send anything to a third
//     party — has the same answer either way: no. It is therefore never
//     written to artifact_network_origins and never appears in the allowlist
//     editor, so a fully vendored wasm artifact keeps an empty footprint and
//     there is no row a user can revoke to break their own artifact. The
//     source is path-scoped to the artifact's own id, so it grants no reach
//     over any other artifact's assets — and the route it names must never
//     redirect, because CSP drops path matching across a redirect and would
//     turn this scoped grant into a silent failure.
//
// frame-ancestors is in neither bucket: it governs who may embed *this*
// document rather than what the document may reach, so the two-bucket rule has
// nothing to say about it. frameAncestors is the directive's complete source
// list and is variadic because nearly every call site wants the default —
// appOrigin alone, the answer for the two token-gated routes and every caller
// that does not care. Only the share route passes anything, and it passes
// whatever shareFrameAncestors resolved (av-q3iy). This function therefore
// decides nothing about framing; Config.EmbedOrigins is where the reasoning
// lives, including why a share is open by default and why this header is the
// second lock on that door rather than the first.
func buildCSP(allowlist []string, appOrigin, assetBase string, frameAncestors ...string) string {
	origins := strings.Join(allowlist, " ")

	framers := frameAncestors
	if len(framers) == 0 {
		framers = []string{appOrigin}
	}

	// withOrigins appends the approved (network-reaching) origins to a directive's
	// unconditional, no-egress sources.
	withOrigins := func(directive string) string {
		if origins == "" {
			return directive
		}
		return directive + " " + origins
	}

	// Only emitted when the artifact actually has assets, so an artifact
	// without them keeps a byte-identical policy to before this existed.
	//
	// It reaches every directive an asset can load under, not just connect-src:
	// the runtime pass's payloads arrive by fetch, but markup assets (av-oz40)
	// are loaded by the element referencing them — an <img> under img-src, an
	// @font-face under font-src, a vendored stylesheet under style-src. A
	// directive left out here fails exactly the way a missing worker-src does:
	// the element simply never loads, with the artifact looking broken for a
	// reason the allowlist editor cannot explain.
	withAssets := func(directive string) string {
		if assetBase == "" {
			return directive
		}
		return directive + " " + assetBase
	}

	return strings.Join([]string{
		"default-src 'none'",
		withOrigins(withAssets("script-src 'unsafe-inline' 'unsafe-eval' blob: data:")),
		withOrigins("worker-src blob: data:"),
		withOrigins(withAssets("style-src 'unsafe-inline'")),
		withOrigins(withAssets("img-src data:")),
		withOrigins(withAssets("font-src data:")),
		withOrigins(withAssets("media-src blob:")),
		withOrigins(withAssets("connect-src blob: data:")),
		withOrigins("form-action 'self'"),
		strings.Join(append([]string{"frame-ancestors"}, framers...), " "),
	}, "; ")
}

// devicePolicy is the part of an artifact's approvals that a render
// document's Permissions-Policy header is built from: the capabilities a
// browser grants per origin, which is why each needs a per-document answer
// (below). The zero value denies all of them, and is what a widget and the
// default tile get.
type devicePolicy struct {
	Camera      bool // av-mv3k
	Microphone  bool // av-mv3k
	Geolocation bool // av-f446
}

// devicePolicyOf reads an artifact's device approvals. It is the one place the
// header learns which artifact columns it is built from.
func devicePolicyOf(a *store.Artifact) devicePolicy {
	return devicePolicy{
		Camera:      a.CameraApproved,
		Microphone:  a.MicrophoneApproved,
		Geolocation: a.GeolocationApproved,
	}
}

// buildPermissionsPolicy generates the per-artifact Permissions-Policy header
// for a render document from the artifact's camera, microphone (av-mv3k) and
// geolocation (av-f446) approvals. It names those three features and nothing
// else: every other Permissions-Policy feature keeps its browser default, so
// this header answers one question and cannot quietly become a second policy
// surface beside the CSP.
//
// It exists because a browser permission is granted **per origin**, and every
// artifact on this instance shares one render origin. Without this header, a
// visitor who allowed the camera for one artifact opened top-level has allowed
// it for every artifact on that origin, forever, with no per-artifact decision
// anywhere in the loop — precisely the situation the ingest allowlist exists to
// prevent for the network. Permissions Policy is per *document*, so it splits
// the origin's single grant back into one decision per artifact, and it is the
// browser that enforces it: `camera=()` makes getUserMedia reject, and
// `geolocation=()` makes getCurrentPosition fail, even when the origin's
// permission is already granted.
//
// Note this governs the *top-level* render (a direct open, a share) — the one
// context where Jigsmith lets an artifact reach a device or a location. In the
// embedded frame a capture device is refused to the opaque origin whatever any
// policy says, and location is refused because the frame carries no allow=
// delegation (security.md §4, Location, records why there is none). The media
// and geolocation gates in bridgeScript report the attempt instead, and every
// half reads these same flags, so the decision the host prompt records is the
// decision this header enforces.
//
// 'self' rather than the render origin spelled out: the document's own origin
// is exactly what is being permitted, and writing it as a literal would make
// this header depend on RENDER_ORIGIN being configured to the host the document
// was actually served from.
func buildPermissionsPolicy(devices devicePolicy) string {
	feature := func(name string, allowed bool) string {
		if allowed {
			return name + "=(self)"
		}
		return name + "=()"
	}
	return strings.Join([]string{
		feature("camera", devices.Camera),
		feature("microphone", devices.Microphone),
		feature("geolocation", devices.Geolocation),
	}, ", ")
}

// assetBaseURL is the path-scoped CSP source and URL prefix for one artifact's
// out-of-line assets. The trailing slash is what makes it a path *prefix* in a
// CSP source expression rather than an exact-file match.
func (rd *Renderer) assetBaseURL(artifactID string) string {
	return rd.cfg.RenderOrigin + "/a/" + artifactID + "/assets/"
}

// assetManifestScript redirects the page's own fetches of vendored payloads to
// this artifact's asset route.
//
// Substitution is by interception rather than by rewriting the artifact's
// source, and the manifest is injected here rather than stored in the body.
// Both choices are load-bearing:
//
//   - Interception survives minification, alternate quoting, and a URL the
//     page assembles at run time, none of which a literal rewrite of the
//     source could follow. It matches on the *resolved* URL at call time.
//   - Injecting at render means an agent rewriting the whole document — the
//     normal operation in the preview loop — cannot break asset loading,
//     because there is nothing in the document to break. The stored body keeps
//     the literals it was ingested with, and the assets table is the single
//     source of truth rather than being copied into every stored body.
//
// It is deliberately tiny and total: anything it does not recognise — a
// non-GET, an unparseable input, a URL not in the manifest — falls through to
// the real fetch untouched, so installing it can only add behaviour.
//
// A matched request is re-issued against the asset URL rather than answered
// locally. That is what buys the cache: the asset route is immutable and
// long-lived, so the second view of an artifact (and every iteration of the
// agent preview loop, which reloads this frame on each save) does not
// re-transfer the payload — while the render document around it stays
// no-store, as it must.
func assetManifestScript(manifest map[string]string) string {
	if len(manifest) == 0 {
		return ""
	}
	// json.Marshal escapes <, > and & to their \u00NN forms, so no manifest
	// value can terminate the enclosing <script> element.
	payload, err := json.Marshal(manifest)
	if err != nil {
		return ""
	}
	return `<script>
(function () {
  var M = ` + string(payload) + `;
  var nativeFetch = window.fetch;
  if (typeof nativeFetch !== 'function') return;

  window.fetch = function (input, init) {
    try {
      // Only GET is served from the manifest: a POST to the same URL is a
      // different request and must reach the network.
      var method = (init && init.method) || (input && input.method) || 'GET';
      if (String(method).toUpperCase() === 'GET') {
        var raw = typeof input === 'string' ? input : (input && input.url) || String(input);
        var resolved = new URL(raw, document.baseURI).href;
        if (Object.prototype.hasOwnProperty.call(M, resolved)) {
          // The response carries the asset's real Content-Type from our own
          // route — WebAssembly.instantiateStreaming rejects anything that is
          // not exactly application/wasm.
          //
          // A Request argument is rebuilt on the new URL rather than reduced
          // to it: headers, credentials, mode, integrity and the abort signal
          // live on the Request, and a caller that passed one and no init
          // would otherwise have all of them dropped. GET only, so there is no
          // body to re-stream.
          if (typeof Request === 'function' && input instanceof Request) {
            return nativeFetch(new Request(M[resolved], input), init);
          }
          return nativeFetch(M[resolved], init);
        }
      }
    } catch (e) { /* fall through to the real fetch */ }
    return nativeFetch(input, init);
  };
})();
</script>`
}

// ServeAsset serves one out-of-line asset (av-20fk).
//
// This is the only route on the render surface without a render token, and the
// only one that is not Cache-Control: no-store. Both follow from the same
// fact: it serves immutable bytes and nothing else — no state, no policy, no
// document. A short-lived token here would change the URL on every render and
// destroy the cross-view caching that is half the reason these payloads left
// the body in the first place, so the credential is the asset id itself: 128
// random bits, reachable only by someone who already knows the artifact id
// too, and the row is looked up under that artifact so one artifact can never
// address another's bytes.
//
// It must never redirect. The CSP source that permits this fetch is
// path-scoped, and CSP drops path matching across a redirect — a redirect here
// would turn a working grant into a silent block.
func (rd *Renderer) ServeAsset(w http.ResponseWriter, r *http.Request) {
	artifactID := chi.URLParam(r, "artifactID")
	assetID := chi.URLParam(r, "assetID")

	asset, err := rd.cfg.Store.GetArtifactAssetUnscoped(r.Context(), artifactID, assetID)
	if err != nil {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.internalError"), http.StatusInternalServerError)
		return
	}
	if asset == nil {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.notFound"), http.StatusNotFound)
		return
	}

	rc, err := rd.cfg.Blob.Get(r.Context(), asset.BlobID)
	if err != nil {
		http.Error(w, messages.Text(messages.EnglishUS, "runtime.render.notFound"), http.StatusNotFound)
		return
	}
	defer rc.Close()

	// The frame that fetches this is sandboxed without allow-same-origin, so
	// its Origin is the opaque "null" — which only `*` matches. Credentials
	// are never sent with it, and there are none to send: the bytes are
	// authorized by the unguessable id in the path, not by a session.
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Content-Type", asset.ContentType)
	w.Header().Set("Content-Length", strconv.FormatInt(asset.SizeBytes, 10))
	// Immutable and content-addressed: the bytes behind an asset id never
	// change, because a changed payload is a new asset in a new generation.
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	// The bytes are opaque binaries, but say so rather than let a browser
	// decide for itself what a payload might be.
	w.Header().Set("X-Content-Type-Options", "nosniff")

	if _, err := io.Copy(w, rc); err != nil {
		slog.WarnContext(r.Context(), "asset write failed",
			slog.String("artifact_id", artifactID), slog.String("asset_id", assetID),
			slog.String("err", err.Error()))
	}
}

// shimScript is the shim injected before any artifact scripts run. It
// intercepts the two Web Storage namespaces — localStorage, whose backing is
// swapped to the server, and (framed only) sessionStorage, which stays in
// memory for the life of the frame — and bridges the capabilities the sandbox
// denies — downloads (the sandbox omits allow-downloads) and clipboard
// read/write (opaque-origin permissions policy) — to the host frame, where
// they run only after user approval, and gates the ones it denies that the
// host does not re-grant (camera/microphone, av-mv3k; location, av-f446).
// Framed-only, it also
// (av-02xs) shims
// fetch() of data: URLs into locally constructed Responses — WebKit refuses
// large data: fetches from an opaque-origin sandbox, which Safari artifacts
// otherwise hang on.
//
// A canvas-leak mitigation (willReadFrequently + CSS overrides behind a state
// flag) was trialed here in av-02xs deploy 1 and removed: it did NOT stop the
// Chromium per-frame putImageData leak (verified live at 7.3GB->10GB with the
// mitigation active), and it degraded pixel-art rendering for no benefit.
//
// State also travels the other way (av-v991). The inlined cache is a snapshot,
// and on an artifact whose share_state_mode is 'shared' somebody else is
// writing the same rows; the host frame refetches and posts the current map
// back in, which the shim applies to the cache in place and reports as real
// 'storage' events. Same channel as persistState, reversed — so there is no
// endpoint on this origin, no connect-src source and no credential in this
// document, and the render surface stays read-only.
//
// WIDGET (av-fafu) narrows the same shim for a widget render. A widget is a
// *view* of an artifact: it reads the artifact's state and shows one fact from
// it. So in widget mode writes stop at the in-memory cache — the write-through
// to the host is short-circuited — and bridgeScript below is not spliced in at
// all. Both are subtractions from the one preamble rather than a second shim,
// which is what makes "a widget's authority is a strict subset of its
// artifact's" a property you can read off this file instead of a claim two
// files have to keep agreeing on. A widget that calls setItem still behaves
// like Storage within its own frame — it just cannot outlive the render.
//
// ANONYMOUS (av-wmp6) narrows it the same way for a viewer with no identity:
// the public instance's unauthenticated visitor. Their document already inlines
// no state — there is no principal whose rows to inline — and this is the same
// fact from the write side. It belongs here, in the preamble, rather than in
// the host frame for two reasons. It is one fact about one document, and
// keeping both halves of it in one template is what makes "no principal means
// no state, in or out" readable in a single place instead of inferred from two
// files. And the host's bridge is shared machinery serving every frame on the
// page: teaching it to drop messages per frame would mean tracking each frame's
// principal, and its failure mode is the silent one this ticket exists to
// remove (mutating routes stay authenticated, so the write would 401 into a
// swallowed .catch and the tool would look like it saved). Not persisting is
// honest; persisting into a void is not. The API's auth remains the
// enforcement — this only stops the frame from lying to the visitor about it.
//
// VERSION_VIEW (a version view) is the third narrowing and the one where the API's
// auth is NOT the enforcement, which is why it cannot lean on the argument
// above. The host that frames a version is the owner's own page, authenticated
// as the owner, so a write that reached it would be performed; nothing about
// the document's principal would refuse it. What keeps a version view from
// persisting anything is therefore three independent things, each of which is
// enough alone for the writes this shim makes: this flag (the shim does not
// post them), the host (it treats a version frame as a different element from
// its artifact frame, and only listens to the latter — which also covers a
// message the artifact forges itself rather than sending through this shim),
// and the response's own CSP sandbox (the document has no real origin, however
// it is loaded). The state it reads is the snapshot the render surface inlined,
// and a setItem still behaves like Storage within the frame — it just cannot
// outlive it.
//
// It does not drop those writes silently, though. A tool that saves quietly
// looks exactly like one that has, so the first write the view refuses is
// reported to the host (warnUnsaved below), which says so in its own chrome. It
// is the one message from a version frame that the host listens for, and it is
// not a write: it names no key and carries no value. The host hears it through a
// listener of its own whose only effect is revealing a fixed sentence, not
// through the bridges that serve the artifact frame, so a notice forged by hand
// is no worse than the notice appearing.
const shimTemplate = `<script>
(function() {
  var ARTIFACT_ID = %q;
  var VERSION_SEQ = %d;
  var API_ORIGIN = %q;
  var WIDGET = %t;
  var ANONYMOUS = %t;
  var VERSION_VIEW = %t;

  // The artifact's origin decisions, inlined rather than fetched for the same
  // reason the state cache is: the reporter below has to know them before the
  // artifact's first blocked request, which can happen on the first line of
  // its first script.
  //
  // ALLOWED_ORIGINS is the same set the CSP above was built from. The reporter
  // needs it to recognise a violation it must not offer to fix: an origin the
  // policy already permits, blocked anyway, is a request that was redirected
  // somewhere else (av-kmwj). BLOCKED_ORIGINS never reaches the CSP at all —
  // it only decides what stays quiet.
  var ALLOWED_ORIGINS = %s;
  var BLOCKED_ORIGINS = %s;

  // State is inlined by the render surface at request time, so getItem is
  // correct on the first *synchronous* read. Fetching it asynchronously would
  // race the artifact's own startup reads (which run before a fetch resolves).
  var cache = %s;
  var localWriteGeneration = 0;
  // Compare against the exact value this document read. A sync can update the
  // cache without updating a form the tool is still editing. Only a new read
  // or a local write advances that form's predecessor.
  var observed = Object.assign(Object.create(null), cache);
  function observe(key, value) {
    if (value === null) delete observed[key];
    else observed[key] = value;
  }

  // Every write names the document it came from, and the host asks for the
  // name as the document starts and once it has loaded. The host frame sees one window whatever
  // document it holds, and its load event comes after the writes a document
  // makes while it starts, so this name is how the host tells a refused
  // document's later writes from a new document's (Exh-3qkq).
  var DOCUMENT = Array.prototype.map.call(crypto.getRandomValues(new Uint32Array(4)), function(n) {
    return n.toString(36);
  }).join('');

  // Writes go to the trusted host frame (same-origin with the API and
  // authenticated) via postMessage. The sandbox gives this iframe an opaque
  // 'null' origin, so it cannot call the API cross-origin itself. targetOrigin
  // is pinned to API_ORIGIN so the message can only reach our own host.
  //
  // op is explicit ('set' | 'delete' | 'clear') rather than inferred from
  // key/value, because a delete must be unambiguously distinct from setting a
  // key to '' — storing an empty string is legitimate and must stay possible.
  // clear has no key at all, so it gets its own op rather than a sentinel key.
  function persistState(op, key, value) {
    if (WIDGET) return;                    // a widget renders state, never edits it
    if (ANONYMOUS) return;                 // no principal to persist for; the API would refuse
    if (VERSION_VIEW) {                    // a version view shows data it must never change,
      warnUnsaved();                       //   and says so, rather than looking as if it saved
      return;
    }
    if (window.parent === window) return; // top-level: no host to persist through
    localWriteGeneration++;
    var msg = { __avState: true, artifactId: ARTIFACT_ID, document: DOCUMENT, version: VERSION_SEQ, op: op };
    if (op === 'clear') {
      msg.expected = { all: observed };
      observed = Object.create(null);
    } else {
      msg.expected = { value: Object.prototype.hasOwnProperty.call(observed, key) ? observed[key] : null };
      observe(key, op === 'delete' ? null : value);
    }
    if (key !== undefined) msg.key = key;
    if (value !== undefined) msg.value = value;
    window.parent.postMessage(msg, API_ORIGIN);
  }

  // The notice a version view sends in place of a write: this frame was asked to
  // persist something and did not. It is exactly the condition under which the
  // live shim would have posted __avState, so "a change that would have been
  // saved" has one definition rather than two that could drift.
  //
  // The message is empty on purpose — no op, no key, no value. The host has one
  // use for it, revealing a sentence of its own, so it needs to know that a write
  // was refused and nothing about what it was. Sent once per load: a tool that
  // autosaves would otherwise post it on every tick, and the host's notice stays
  // up until the view closes. Top-level there is no host to tell.
  var warnedUnsaved = false;
  function warnUnsaved() {
    if (warnedUnsaved || window.parent === window) return;
    warnedUnsaved = true;
    window.parent.postMessage({ __avVersionUnsaved: true }, API_ORIGIN);
  }

  // makeStorage builds one Storage-shaped object over its OWN cache. Each Web
  // Storage namespace gets its own call, so a key written to one is invisible
  // to the other — they are distinct namespaces with distinct lifetimes, and
  // artifacts are written against that ('draft' in sessionStorage is this
  // session's scratch copy; 'draft' in localStorage is the saved one).
  // persist, when given, bridges a mutation onward; the namespace that passes
  // null keeps every write inside this frame.
  function makeStorage(initial, persist) {
    var store = initial;
    return {
      getItem: function(key) {
        var value = Object.prototype.hasOwnProperty.call(store, key) ? store[key] : null;
        if (persist) observe(key, value);
        return value;
      },
      setItem: function(key, value) {
        store[key] = String(value);
        if (persist) persist('set', key, String(value));
      },
      removeItem: function(key) {
        delete store[key];
        if (persist) persist('delete', key);
      },
      clear: function() {
        // The keys are deleted rather than the local rebound to {}. Rebinding
        // would leave store and the object the frame was built over as two
        // different things, and the resync below writes into the latter — so
        // after one clear() an artifact would stop seeing anything anyone
        // else wrote, silently and for the life of the frame (av-v991).
        Object.keys(store).forEach(function(k) { delete store[k]; });
        if (persist) persist('clear');
      },
      key: function(n) {
        // Index the array rather than testing the value for truthiness: ""
        // is a legitimate stored key, and '|| null' would report it missing.
        var keys = Object.keys(store);
        return n >= 0 && n < keys.length ? keys[n] : null;
      },
      get length() {
        return Object.keys(store).length;
      }
    };
  }

  // localStorage is the persisted namespace: its cache is the state inlined
  // above and every mutation writes through to the host frame. Installed
  // unconditionally — the native getter throws on the sandbox's opaque origin,
  // and top-level it still serves the inlined reads.
  try {
    Object.defineProperty(window, 'localStorage', { value: makeStorage(cache, persistState), writable: false });
  } catch(e) {}

  // ---- Resync (av-v991) ----
  // The state inlined above is a snapshot of the instant this document was
  // served. On a 'shared' artifact somebody else is writing the same rows, and
  // on any artifact the same person may be writing them from another device,
  // so the host frame refetches and posts the current map in here. This is
  // persistState's channel reversed — frame -> host for writes, host -> frame
  // for updates — which is why there is no endpoint, no connect-src source and
  // no credential in this document: the host holds the session and does the
  // fetching on the app origin, and the render surface stays read-only.
  //
  // Applying it means mutating the cache IN PLACE. It is the very object
  // makeStorage closed over, so an assignment here would update a map nothing
  // reads — the same trap clear() used to fall into, and the reason that fix
  // had to land first.
  //
  // Listeners reread localStorage after a change. The server rejects whole-key
  // writes from an obsolete predecessor. The host preserves the local draft.
  function applyStateSync(incoming) {
    if (!incoming || typeof incoming !== 'object') return 0;
    var changes = [];
    // Deletions first, while cache still holds the old values to report.
    Object.keys(cache).forEach(function(k) {
      if (!Object.prototype.hasOwnProperty.call(incoming, k)) {
        changes.push({ key: k, oldValue: cache[k], newValue: null });
        delete cache[k];
      }
    });
    Object.keys(incoming).forEach(function(k) {
      var value = String(incoming[k]);
      var had = Object.prototype.hasOwnProperty.call(cache, k);
      if (had && cache[k] === value) return;
      changes.push({ key: k, oldValue: had ? cache[k] : null, newValue: value });
      cache[k] = value;
    });
    changes.forEach(function(c) { fireStorageEvent(c.key, c.oldValue, c.newValue); });
    return changes.length;
  }

  // A real 'storage' event per changed key. This is the platform's own "another
  // tab wrote this" contract, so an artifact written against the standard gets
  // multi-player with no new API and no cooperation from whoever wrote it.
  //
  // storageArea is deliberately omitted. StorageEventInit types it as
  // 'Storage?', and this shim's namespace is a plain object, so passing it
  // throws before the event exists ("Failed to convert value to 'Storage'",
  // measured in Chromium 149; the WebIDL says every engine must). Listeners
  // read key and newValue; storageArea is essentially never touched, and an
  // event that is never dispatched is worth far less than a missing field.
  function fireStorageEvent(key, oldValue, newValue) {
    var ev;
    try {
      ev = new StorageEvent('storage', {
        key: key, oldValue: oldValue, newValue: newValue, url: String(location.href)
      });
    } catch (e) {
      // No StorageEvent constructor: a plain event carrying the same three
      // properties still reaches a listener that reads them.
      ev = new Event('storage');
      ev.key = key;
      ev.oldValue = oldValue;
      ev.newValue = newValue;
    }
    window.dispatchEvent(ev);
  }

  // Framed and with a principal: the two conditions under which a resync can
  // arrive at all. An anonymous render (av-wmp6) inlines no state and persists
  // none, so there is nothing to keep in step; top-level there is no host.
  // Widgets do get this — receiving an update is a read, and reading state to
  // show one fact from it is the whole of what a widget does.
  //
  // A version view does not, and for the opposite reason: its cache is a
  // snapshot of how the data *was*, and a resync is the host posting in how it
  // is *now*. Applying one would overwrite the very thing the view exists to
  // show, so it is refused here whatever a host might send.
  if (window.parent !== window && !ANONYMOUS && !VERSION_VIEW) {
    // Whether anything in this frame is listening for 'storage'. The shim can
    // guarantee getItem returns fresh data; it cannot re-render an artifact
    // that read storage once at startup and never looked again. So the host is
    // told, and offers a reload control in ITS OWN chrome for the artifacts
    // that need one — never in the artifact's DOM, which the artifact could
    // forge, and never as a silent reload: this document is no-store (a full
    // re-fetch), sessionStorage is in-memory by design and would die, and so
    // would anything the artifact holds in a variable, including a half-typed
    // input.
    //
    // Counting registrations means wrapping addEventListener, which is why it
    // is scoped to the framed case rather than installed for every render: the
    // wrapper is a pass-through, but a pass-through nobody needs is still a
    // difference between the preview and the artifact opened directly.
    var storageListeners = 0;
    try {
      var nativeAddEventListener = window.addEventListener;
      window.addEventListener = function(type) {
        if (type === 'storage') storageListeners++;
        return nativeAddEventListener.apply(this, arguments);
      };
    } catch (e) {}
    var listeningForStorage = function() {
      return storageListeners > 0 || typeof window.onstorage === 'function';
    };

    window.addEventListener('message', function(e) {
      // The host is a real origin, so unlike the messages this frame sends,
      // both halves of its identity are checkable.
      if (e.origin !== API_ORIGIN || e.source !== window.parent) return;
      var d = e.data;
      if (!d || d.artifactId !== ARTIFACT_ID) return;
      // The host asks each document its name as it starts and once it has
      // loaded, to know which one is on screen (Exh-3qkq).
      if (d.__avStateDocumentCheck === true) {
        window.parent.postMessage({ __avStateDocument: true, artifactId: ARTIFACT_ID,
          check: d.check, document: DOCUMENT }, API_ORIGIN);
        return;
      }
      if (d.__avStateSyncRequest !== true || typeof ARTIFACT_CHANNEL !== 'string' || !ARTIFACT_CHANNEL) return;
      var writeGeneration = localWriteGeneration;
      var response = new MessageChannel();
      response.port1.onmessage = function(event) {
        response.port1.close();
        // A local edit can cross the host's reply in transit. Keep the
        // edit and ask the host to catch up once its writes have settled.
        if (writeGeneration !== localWriteGeneration) {
          window.parent.postMessage({
            __avStateSynced: true, artifactId: ARTIFACT_ID, changed: 0, superseded: true
          }, API_ORIGIN);
          return;
        }
        var changed = applyStateSync(event.data);
        window.parent.postMessage({
          __avStateSynced: true, artifactId: ARTIFACT_ID,
          changed: changed, live: listeningForStorage()
        }, API_ORIGIN);
      };
      window.parent.postMessage({ __avStateSyncPort: true, artifactId: ARTIFACT_ID,
        request: d.request, channel: ARTIFACT_CHANNEL, document: DOCUMENT }, API_ORIGIN, [response.port2]);
    });
    // A slow image can hold the load event back long after a person can type
    // here, so the host hears of a new document before its own code runs, and
    // asks its name.
    window.parent.postMessage({ __avStateDocumentStarted: true, artifactId: ARTIFACT_ID }, API_ORIGIN);
  }
%s
%s
})();
</script>`

// bridgeScript is the capability half of the render preamble: the bridges and
// polyfills that give an artifact back what the opaque-origin sandbox takes
// away (downloads, clipboard, external links, file pickers) and the gates and
// diagnostics for what it does not give back (camera/microphone, location,
// module workers).
//
// It is a separate string, spliced into shimTemplate's trailing %s, because a
// widget render omits it entirely rather than shipping it disabled (av-fafu).
// Omission is both the honest encoding of "a widget has none of these
// capabilities" and the cheap one: a gallery page renders one widget document
// per card, and none of them should carry a download bridge they can't use.
//
// ---- Framed-only installs ----
// Everything below belongs to the sandboxed, opaque-origin frame the gallery
// embeds: the sessionStorage namespace, the capability diagnostic, and the
// bridges and polyfills that stand in for what that sandbox denies. Opened
// top-level (a direct render-origin visit or a share) there is no host frame
// and no sandbox — the document has a real origin where all of this works
// natively — so none of it installs.
var localizedFrameLocalScript = messages.ExpandScript(messages.EnglishUS, frameLocalScript)
var bridgeScript = localizedFrameLocalScript + messages.ExpandScript(messages.EnglishUS, capabilityBridgeScript)

// A frame fires load even for a refused render. Only live viewer documents
// confirm their version to the app before it dismisses an update offer.
const previewReadyScript = `
  if (window.parent !== window && ARTIFACT_CHANNEL) {
    window.addEventListener('message', function(e) {
      if (e.origin !== API_ORIGIN || e.source !== window.parent) return;
      if (!e.data || e.data.__avPreviewCheck !== true || e.data.artifactId !== ARTIFACT_ID) return;
      window.parent.postMessage({ __avPreviewReady: true, artifactId: ARTIFACT_ID,
        channel: ARTIFACT_CHANNEL, version: VERSION_SEQ }, API_ORIGIN);
    });
  }
`

// aiBridgeScript is window.jigsmith.ai's real bridge (Exh-zue3). It is spliced
// after the capability bridges only for a framed render with a viewer behind
// it — the artifact page, the agent preview, an owner's version preview —
// and never for a widget, a public link or an anonymous visitor, which keep
// the unavailable stand-in. Omission rather than a flag, as for widgets: a
// document that cannot spend anybody's allowance does not carry the code.
const aiBridgeSource = `
  // ---- AI bridge (Exh-zue3) ----
  // window.jigsmith.ai.complete() and decide() post the call to the host frame
  // pinned to the app origin, like a state write; the host makes the
  // authenticated request, raises any first-use prompt in its own chrome, and
  // posts the answer back. This frame gets no endpoint, no credential and no
  // connect-src source. An anonymous visitor keeps the stand-in installed
  // above: there is nobody to pay, and the endpoint refuses them anyway.
  if (window.parent !== window && !ANONYMOUS) {
    // The host answers only calls carrying this channel, which binds a call
    // to this viewer's frame for this artifact on the host page. It is not a
    // secret from the artifact — its own script can read it, and already acts
    // as itself — so it does not stop an artifact from handing it to a page it
    // navigates to; it stops a stray document and a stale page.
    var ARTIFACT_CHANNEL = %ARTIFACT_CHANNEL%;
    // A call is sent only once the host has said it is listening
    // (__avAIHostReady): the host's module can attach after this frame's
    // first call, and a call lost then would never settle. Queued calls are
    // flushed exactly once, never re-sent, because a delivered complete() may
    // already have been billed. A call with no host after AI_HOST_WAIT_MS
    // settles unavailable.
    var AI_HOST_WAIT_MS = 10000;
    var aiHostReady = false;
    var aiQueue = [];
    window.addEventListener('message', function(e) {
      if (e.origin !== API_ORIGIN || e.source !== window.parent) return;
      if (!e.data || e.data.__avAIHostReady !== true || aiHostReady) return;
      aiHostReady = true;
      aiQueue.splice(0).forEach(function(send) { send(); });
    });
    var aiError = function(code, message) {
      var err = new Error(message);
      err.name = 'JigsmithAIError';
      err.code = code;
      return err;
    };
    var callAI = function(op, payload) {
      return new Promise(function(resolve, reject) {
        var msg = { __avInference: true, artifactId: ARTIFACT_ID, channel: ARTIFACT_CHANNEL, op: op };
        if (payload !== undefined) {
          try { msg.payload = JSON.parse(JSON.stringify(payload)); }
          catch (err) {
            reject(aiError('invalid_request', __JIGSMITH_MESSAGE__("runtime.ai.invalidRequest")));
            return;
          }
        }
        var send = function() {
          // The reply port belongs to this call's document. A navigation can
          // reuse the frame window but cannot receive anything on this port.
          var response = new MessageChannel();
          response.port1.onmessage = function(e) {
            response.port1.close();
            var d = e.data;
            if (d.ok) { resolve(d.value); return; }
            var error = d.error || {};
            reject(aiError(error.code || 'provider_error', error.message || __JIGSMITH_MESSAGE__("runtime.ai.requestFailed")));
          };
          window.parent.postMessage(msg, API_ORIGIN, [response.port2]);
        };
        if (aiHostReady) { send(); return; }
        aiQueue.push(send);
        setTimeout(function() {
          var at = aiQueue.indexOf(send);
          if (at < 0) return;
          aiQueue.splice(at, 1);
          reject(aiError('unavailable', __JIGSMITH_MESSAGE__("runtime.ai.unavailable")));
        }, AI_HOST_WAIT_MS);
      });
    };
    window.jigsmith.ai.available = function() { return callAI('available'); };
    window.jigsmith.ai.complete = function(request) { return callAI('complete', request); };
    window.jigsmith.ai.decide = function(request) { return callAI('decide', request); };
  }
`

// barScript is the frame's half of the artifact bar (Exh-i8q4,
// docs/artifact-bar.md §4). The host's controls sit in a bar along the bottom
// of the detail page and shrink while the artifact is being used, the way a
// mobile browser's toolbar does. The host cannot see scrolling, presses or the
// document's markup inside the sandboxed, opaque-origin frame, so this script
// tells it, and the host tells the frame how tall the bar is in return.
//
// Frame → host, posted to API_ORIGIN like every other preamble message:
//
//	{__avBar: 'scroll', dir: 'down'|'up'|'top'|'end'[, delta, top, remaining]}
//	{__avBar: 'settle'}
//	{__avBar: 'use'}
//	{__avBar: 'mode', mode: 'overlay'|'band'}
//
// Host → frame: {__avBarHeight: n[, trackScroll: true][, ask: true]}, which sets --jigsmith-bar on
// the root element for an artifact that opted into overlay mode. ask is set
// once, when the host's controls connect, and the frame answers it with its
// mode: the frame's own announcement may have gone out before the host was
// listening.
//
// None of these messages carries authority. They name no key, no value and no
// origin, and the host acts on them only by resizing its own bar or the band
// it reserves below the frame. An artifact that forges one can therefore only
// change its own presentation, which it could do with its own CSS anyway;
// a foreign page that forges __avBarHeight is refused by the origin and source
// check below. That is why the script carries no flag and no channel.
//
// Spliced in for framed, host-present, non-widget renders: not for widgets
// (a tile has no bar), not for /s/:id share documents (whatever frames them
// is not Jigsmith's detail page) and not for the attributed no-host share.
// Version views and the agent preview do receive it; their hosts do not
// listen, so it is inert there.
const barScript = `
  // ---- Artifact bar (Exh-i8q4) ----
  if (window.parent !== window) {
    (function() {
      var barPost = function(msg) {
        msg.artifactId = ARTIFACT_ID;
        window.parent.postMessage(msg, API_ORIGIN);
      };

      // Only the phone viewer asks for distance. A pause with a finger
      // down is still a drag; after release let momentum finish, too.
      var trackScroll = false, touching = false, scrolling = false, settleTimer;
      var fingerY, fingerAtLastScroll, scrolledSincePress = false;
      function settleAfterScroll() {
        clearTimeout(settleTimer);
        if (!scrolling || touching) return;
        settleTimer = setTimeout(function() {
          scrolling = false;
          barPost({ __avBar: 'settle' });
        }, 100);
      }
      function touchChanged(e) {
        touching = e.touches.length > 0;
        fingerY = fingerAtLastScroll = touching ? e.touches[0].clientY : null;
        settleAfterScroll();
      }
      window.addEventListener('touchstart', touchChanged, { capture: true, passive: true });
      window.addEventListener('touchmove', function(e) {
        if (trackScroll && e.touches.length === 1) fingerY = e.touches[0].clientY;
      }, { capture: true, passive: true });
      window.addEventListener('touchend', touchChanged, { capture: true, passive: true });
      window.addEventListener('touchcancel', touchChanged, { capture: true, passive: true });

      // The bar's band is this frame's viewport, so every state change resizes
      // this window, and the browser moves the page to match: it re-clamps the
      // position, and WebKit re-anchors it as well. That movement is Jigsmith's,
      // not the person's, and reporting it drove the bar that caused it — at the
      // end of a long artifact the two kept setting each other off several times
      // a second (Exh-zhq4). A resize is that movement's own signal in here: a
      // band's worth of movement, right after one, only updates the position.
      // BAND_PX is the most a band moves the page by at any text size (never
      // much over 100px, docs/artifact-bar.md §2) plus room for an artifact whose
      // own page grows with the frame; a page of scrolling or a keyboard step is
      // far larger and is never mistaken for it.
      var resizedAt = -Infinity;
      window.addEventListener('resize', function() { resizedAt = Date.now(); }, { passive: true });
      var BAND_SETTLE_MS = 50, BAND_PX = 120;
      var lastTop = new WeakMap();
      var lastDir = '';
      // The scrollers the person has taken to their end, and the one that moved
      // last. Nothing below the end is worth the bar shrinking for, or the band
      // handing room back that the next push scrolls through, or a press that
      // uncovers nothing — each of those only made the bar shrink and grow again
      // (Exh-zhq4). The geometry is read live rather than remembered, so content
      // arriving below the end and a page that stops scrolling both free it.
      var atEnd = new WeakSet();
      var lastEl = null;
      function pinnedAtEnd(el) {
        if (!el || !atEnd.has(el)) return false;
        var room = el.scrollHeight - el.clientHeight;
        return room >= 40 && room - el.scrollTop < BAND_PX;
      }
      window.addEventListener('scroll', function(e) {
        var el = e.target;
        if (!el || el === document || el === window) el = document.scrollingElement || document.documentElement;
        if (!el) return;
        var room = el.scrollHeight - el.clientHeight;
        if (room < 40 && !(trackScroll && lastTop.has(el))) return;
        var top = Math.max(0, Math.min(room, el.scrollTop));
        // Track inner panels separately. A first jump starts at the top.
        var prev = lastTop.get(el) || 0;
        var delta = top - prev;
        var dir = '';
        if (top <= 4) dir = 'top';
        else if (room - top <= 4) dir = 'end';
        else if (Math.abs(delta) >= (trackScroll ? 0 : 3)) dir = delta > 0 ? 'down' : 'up';
        if (!dir || (trackScroll && !delta)) return;
        lastTop.set(el, top);
        lastEl = el;
        // During a drag the band resizes every frame. Suppressing all
        // movement after a resize would swallow the next drag step.
        var resized = Math.abs(delta) <= BAND_PX && Date.now() - resizedAt < BAND_SETTLE_MS;
        // An upward step at a resizing end can be the browser re-anchoring
        // the page. A finger moving down with it is a real reversal.
        var draggingBack = delta < 0 && fingerY > fingerAtLastScroll;
        fingerAtLastScroll = fingerY;
        if (resized && trackScroll && pinnedAtEnd(el) && !draggingBack) return;
        if (dir === 'end') atEnd.add(el);
        else if (dir !== 'down') atEnd.delete(el);
        if (dir === 'down' && pinnedAtEnd(el)) return;
        if (resized && !(trackScroll && (touching || scrolling))) return;
        if (trackScroll) {
          scrolling = true;
          scrolledSincePress = true;
          barPost({ __avBar: 'scroll', dir: dir, delta: delta,
            top: Math.min(top, BAND_PX), remaining: Math.min(room - top, 2 * BAND_PX) });
          settleAfterScroll();
          return;
        }
        // Outside phone tracking, report only changes of direction.
        if (dir === lastDir) return;
        lastDir = dir;
        barPost({ __avBar: 'scroll', dir: dir });
      }, { capture: true, passive: true });

      // Using the artifact (a press or a key) also tucks the bar away, so a
      // tool that never scrolls is not left with full controls over it.
      // Forgetting the last direction means the next scroll up is reported
      // even if the last one sent was also 'up'.
      //
      // Not at the end of a scroller, though: there is nothing below to uncover,
      // and the bar would only come straight back when the scroll reaches the
      // end again — a press there shrank it and the drag that followed grew it
      // (Exh-zhq4).
      var lastUse = 0;
      var barUsed = function() {
        var now = Date.now();
        if (now - lastUse < 300) return;
        lastUse = now;
        if (pinnedAtEnd(lastEl) || pinnedAtEnd(document.scrollingElement || document.documentElement)) return;
        lastDir = '';
        barPost({ __avBar: 'use' });
      };
      // A new tap can land before the preceding scroll settles. Only
      // movement since this press can turn it into a drag.
      window.addEventListener('pointerdown', function(e) {
        if (trackScroll && e.pointerType === 'touch') scrolledSincePress = false;
        else barUsed();
      }, { capture: true, passive: true });
      window.addEventListener('pointerup', function(e) {
        if (trackScroll && e.pointerType === 'touch' && !scrolledSincePress) barUsed();
      }, { capture: true, passive: true });
      window.addEventListener('keydown', barUsed, { capture: true, passive: true });

      // Mode. <meta name="jigsmith-bar" content="overlay"> lets the bar float
      // over the page; anything else, including no meta at all, keeps the
      // default band, where the page ends above the bar. Only an exact match
      // opts in: a misspelling must leave the artifact uncovered.
      var announceMode = function() {
        var meta = document.querySelector('meta[name="jigsmith-bar"]') ||
          document.querySelector('meta[name="exhibit-bar"]');
        var content = meta ? String(meta.getAttribute('content') || '').trim() : '';
        var mode = content === 'overlay' ? 'overlay' : 'band';
        if (mode === 'overlay') {
          // A control focused by keyboard is scrolled clear of the bar
          // (WCAG 2.4.11), with no cooperation from the artifact.
          document.documentElement.style.setProperty('scroll-padding-bottom', 'var(--jigsmith-bar, 0px)');
        }
        barPost({ __avBar: 'mode', mode: mode });
      };
      if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', announceMode);
      else announceMode();

      // The bar's height, from the host. Only the embedding Jigsmith page may
      // set it, and only to a plain number in a sane range: a string, NaN or
      // an absurd height is ignored rather than coerced.
      window.addEventListener('message', function(e) {
        if (e.origin !== API_ORIGIN || e.source !== window.parent) return;
        var d = e.data;
        if (!d || typeof d !== 'object' || !('__avBarHeight' in d)) return;
        var n = d.__avBarHeight;
        if (typeof n !== 'number' || !isFinite(n) || n < 0 || n > 400) return;
        // A width or motion preference change starts a new reporting
        // mode. Its first direction must reach the host even if it
        // matches the last direction sent before phone tracking.
        var track = d.trackScroll === true;
        if (track !== trackScroll) {
          trackScroll = track;
          lastDir = '';
          scrolling = false;
          clearTimeout(settleTimer);
        }
        document.documentElement.style.setProperty('--jigsmith-bar', n + 'px');
        // Artifacts from before the rename lay themselves out with this one.
        document.documentElement.style.setProperty('--exhibit-bar', n + 'px');
        // The host asks once, when its controls connect, in case this
        // document announced its mode before anyone was listening. Answered
        // only once parsed; a document still loading announces on its own.
        if (d.ask === true && document.readyState !== 'loading') announceMode();
      });
    })();
  }
`

// frameLocalScript needs no host; attributed shares retain only these local shims.
const frameLocalScript = `
  if (window.parent !== window) {
    // ---- sessionStorage ----
    // Its own, purely in-memory Storage object: separate cache, no persist
    // callback, nothing server-side. sessionStorage means 'dies with the
    // session' and artifacts pick it precisely for what must not survive — a
    // dismissed banner, a wizard's in-progress step — so persisting it
    // cross-device would invert the lifetime the author chose.
    //
    // In-memory is not an approximation here, it is exactly the native
    // behavior: a sandboxed browsing context is assigned a FRESH opaque origin
    // on every navigation and storage is keyed by origin, so native
    // sessionStorage would likewise start empty after each (re)load and would
    // be shared with no other frame. Installing something is forced — an
    // opaque origin gets no storage key at all, so the native getter throws a
    // SecurityError on property *access*, killing any artifact that reads
    // storage at the top of its script.
    try {
      Object.defineProperty(window, 'sessionStorage', { value: makeStorage({}, null), writable: false });
    } catch(e) {}

    // ---- Local-scheme fetch shim (av-02xs) ----
    // WebKit refuses (or flakily handles) fetch() of large data: URLs from an
    // opaque-origin sandbox — pokeemerald-wasm loads its 12MB wasm as a data:
    // URI and never boots in Safari's iframe while loading fine top-level. The
    // bytes are already in the document, so route data: GETs to a locally
    // constructed Response instead of the network service (decoding shared with
    // dataURLToBlob below: base64, else byte-level percent-decode). Artifacts
    // that wrap fetch themselves capture this wrapper, so the translation
    // still applies when the artifact installs its own fetch shim.
    var nativeFetch = window.fetch;
    window.fetch = function(input, init) {
      var url = typeof input === 'string' ? input : (input && input.url);
      if (typeof url === 'string' && url.slice(0, 5) === 'data:') {
        try {
          var method = (init && init.method) || (input && input.method) || 'GET';
          if (String(method).toUpperCase() === 'GET') {
            var comma = url.indexOf(',');
            if (comma > 0) {
              var meta = url.slice(5, comma);
              var data = url.slice(comma + 1);
              var hash = data.indexOf('#');
              if (hash >= 0) data = data.slice(0, hash);
              var bytes;
              if (/;base64$/i.test(meta)) {
                var bin = atob(data);
                bytes = new Uint8Array(bin.length);
                for (var i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
              } else {
                bytes = percentDecodeBytes(data);
              }
              // Native fetch rejects an already-aborted request before it
              // does any work; a locally built Response must too, or an
              // artifact that reuses a controller for a timeout gets bytes
              // it cancelled — and gets them only for data: URLs, which is
              // the inconsistency this shim exists to remove.
              var signal = init && 'signal' in init
                ? init.signal
                : (input && typeof input === 'object' ? input.signal : null);
              if (signal && signal.aborted) {
                return Promise.reject(
                  signal.reason !== undefined
                    ? signal.reason
                    : new DOMException(__JIGSMITH_MESSAGE__("runtime.fetch.aborted"), 'AbortError'));
              }
              var mime = meta.replace(/;base64$/i, '') || 'text/plain';
              return Promise.resolve(new Response(bytes, {
                status: 200,
                headers: { 'Content-Type': mime }
              }));
            }
          }
        } catch (e) { /* fall through to the real fetch */ }
      }
      return nativeFetch.apply(this, arguments);
    };
    // Percent-decodes a data: URL body byte-by-byte. decodeURIComponent is the
    // wrong tool here: the body is bytes, not text — it throws on non-UTF-8
    // sequences (e.g. %FF) and re-encodes bytes 0x80+ as multi-byte UTF-8, so
    // a binary payload would be corrupted or abandoned to the very network
    // service this shim exists to avoid. The URL spec's percent-decoding is
    // byte-preserving, and raw non-ASCII characters (which the URL parser
    // would have UTF-8 percent-encoded) are encoded the same way here.
    function percentDecodeBytes(s) {
      var out = [];
      for (var i = 0; i < s.length; i++) {
        var ch = s.charCodeAt(i);
        if (ch === 37 /* % */ && i + 2 < s.length) {
          var hex = s.slice(i + 1, i + 3);
          if (/^[0-9a-f]{2}$/i.test(hex)) {
            out.push(parseInt(hex, 16));
            i += 2;
            continue;
          }
        }
        if (ch > 255) {
          var enc = new TextEncoder().encode(String.fromCharCode(ch));
          for (var j = 0; j < enc.length; j++) out.push(enc[j]);
        } else {
          out.push(ch);
        }
      }
      return new Uint8Array(out);
    }

`

var aiBridgeScript = messages.ExpandScript(messages.EnglishUS, aiBridgeSource)

const capabilityBridgeScript = `    // ---- Unsupported-capability diagnostic (av-yvtb) ----
    // Some browser capabilities cannot work inside this opaque-origin sandbox no
    // matter the CSP, and fail silently rather than throwing something the
    // artifact surfaces. We detect those cases and post a GENERIC
    // '__avCapabilityWarning' to the host frame, which shows a banner offering
    // the top-level render (a real origin, where the capability works). The
    // payload names the capability (so the host can describe it) and an optional
    // resource string; the channel is intentionally capability-agnostic so
    // future detections (SharedWorker, service-worker registration — both also
    // fail on an opaque origin) reuse it without a host-side rewrite.
    //
    // Phase 1 detects exactly one capability: a module Worker. Chrome refuses to
    // fetch a module worker's script for an opaque origin, so a Worker
    // constructed with { type: 'module' } here (origin 'null') fires onerror
    // with an empty message and never runs — no securitypolicyviolation, so it
    // is not a CSP fault and cannot be relaxed with CSP. Classic blob:/data:
    // workers run fine here (av-x01o). The result is a silent, indefinite hang
    // (ffmpeg.wasm 0.12 always spawns a module worker). We do NOT change runtime
    // behavior: the real Worker still constructs and returns; it just fails on
    // its own as before. Debounced to the first warning so a library spawning
    // many workers warns once.
    //
    // Gate on self.origin (the document's *effective*, security-relevant
    // origin), NOT location.origin: for an http-loaded opaque-sandbox document
    // location.origin still reports the URL's tuple origin (e.g.
    // 'http://render.example'), while self.origin / window.origin serialize the
    // opaque origin to the string 'null' — the same value the host sees as
    // e.origin. That is the condition the module-worker fetch actually fails on.
    if (self.origin === 'null') {
      // Buffer the diagnostic (also the first-occurrence debounce): the trigger
      // (e.g. a module worker) is typically constructed at load, which can race
      // the host page's listener attachment — a one-shot postMessage would be
      // lost if it fires first. So keep the payload and (a) post it immediately
      // for the case the host is already listening, and (b) replay it whenever
      // the host announces itself with an __avHostReady ping (the host sends one
      // on iframe load). Between the two, delivery is guaranteed regardless of
      // load ordering.
      var pendingCapabilityWarning = null;
      var postCapabilityWarning = function() {
        if (pendingCapabilityWarning) window.parent.postMessage(pendingCapabilityWarning, API_ORIGIN);
      };
      // warnCapability records the first unsupported capability seen (capability
      // is a stable slug the host maps to copy; resource is an optional detail,
      // e.g. the worker script URL) and posts it.
      var warnCapability = function(capability, resource) {
        if (pendingCapabilityWarning) return;
        pendingCapabilityWarning = { __avCapabilityWarning: true, artifactId: ARTIFACT_ID, capability: capability, resource: resource || null };
        postCapabilityWarning();
      };
      window.addEventListener('message', function(e) {
        // Only our own host (app origin) may trigger a replay, like every other
        // shim message; the frame's origin is opaque so identity is e.source.
        if (e.origin !== API_ORIGIN || e.source !== window.parent) return;
        if (e.data && e.data.__avHostReady === true) postCapabilityWarning();
      });
    }

    // Module-worker detection (phase 1) — wraps the Worker constructor to spot
    // the { type: 'module' } case above and warn via warnCapability.
    if (self.origin === 'null' && typeof Worker === 'function') {
      var NativeWorker = Worker;
      var WorkerShim = function(scriptURL, options) {
        if (options && options.type === 'module') {
          var url = null;
          try { url = scriptURL != null ? String(scriptURL) : null; } catch (e) { url = null; }
          warnCapability('module-worker', url);
        }
        // Construct the real Worker transparently: forward all args with 'new'
        // so 'this', the prototype chain, and the return value are unchanged.
        return new (Function.prototype.bind.apply(NativeWorker, [null].concat([].slice.call(arguments))))();
      };
      WorkerShim.prototype = NativeWorker.prototype;
      try {
        Object.defineProperty(window, 'Worker', { value: WorkerShim, writable: true, configurable: true });
      } catch (e) {}
    }

    // ---- Download bridge (av-ryby) ----
    // The sandbox deliberately omits allow-downloads, so nothing in this frame
    // can download directly. The bridge intercepts the common export vectors —
    // anchor activations with blob:/data: hrefs — and posts filename + bytes to
    // the host frame, which asks for first-use approval and performs the
    // download from the app origin. Vectors it does not catch simply stay
    // blocked by the sandbox; evading the bridge gains nothing.
    //
    // blob: URLs cannot be dereferenced here without a fetch (which
    // connect-src governs), so remember the Blob behind every URL this
    // document mints. The shim runs first, so the registry sees them all.
    var blobURLs = {};
    var createObjectURL = URL.createObjectURL.bind(URL);
    var revokeObjectURL = URL.revokeObjectURL.bind(URL);
    URL.createObjectURL = function(obj) {
      var url = createObjectURL(obj);
      if (obj instanceof Blob) blobURLs[url] = obj;
      return url;
    };
    URL.revokeObjectURL = function(url) {
      delete blobURLs[url];
      revokeObjectURL(url);
    };

    var dataURLToBlob = function(href) {
      var comma = href.indexOf(',');
      if (comma < 0) return null;
      var meta = href.slice(5, comma);
      var data = href.slice(comma + 1);
      var hash = data.indexOf('#');
      if (hash >= 0) data = data.slice(0, hash);
      var mime = meta.replace(/;base64$/i, '') || 'text/plain';
      try {
        if (/;base64$/i.test(meta)) {
          var bin = atob(data);
          var bytes = new Uint8Array(bin.length);
          for (var i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
          return new Blob([bytes], { type: mime });
        }
        return new Blob([percentDecodeBytes(data)], { type: mime });
      } catch (e) {
        return null;
      }
    };

    // Normalizes an anchor's href to a string. An SVG <a> (which closest('a')
    // also matches) exposes href as an SVGAnimatedString; reading its baseVal
    // keeps SVG links on the same path as HTML anchors instead of letting them
    // slip past the download and link checks.
    var anchorHref = function(anchor) {
      var href = anchor.href;
      if (href && typeof href.baseVal === 'string') return href.baseVal;
      return String(href || '');
    };

    var isDownloadHref = function(href) {
      href = String(href);
      return href.slice(0, 5) === 'blob:' || href.slice(0, 5) === 'data:';
    };

    // Posts the anchor's payload to the host frame. The bytes cross the
    // boundary as transferred data, not a capability grant, and targetOrigin
    // stays pinned to the app origin like every other shim message.
    var bridgeDownload = function(anchor) {
      var href = anchorHref(anchor);
      var blob = href.slice(0, 5) === 'data:' ? dataURLToBlob(href) : blobURLs[href];
      if (!blob) return;
      var filename = anchor.getAttribute('download') || 'download';
      var reader = new FileReader();
      reader.onload = function() {
        window.parent.postMessage(
          { __avDownload: true, artifactId: ARTIFACT_ID, filename: filename, mime: blob.type, bytes: reader.result },
          API_ORIGIN,
          [reader.result]
        );
      };
      reader.readAsArrayBuffer(blob);
    };

    // ---- Link navigation bridge (av-r0dk) ----
    // The sandbox omits allow-popups, so a target=_blank anchor is dropped on
    // click and a plain anchor would navigate this iframe itself, replacing
    // the artifact with an external page that usually refuses framing
    // (X-Frame-Options / frame-ancestors). The bridge intercepts anchor
    // activations whose resolved URL is an external http(s) destination and
    // hands the URL to the host frame, which owns first-use approval and opens
    // it in a new tab. Only the URL crosses the boundary — a pointer to
    // content the artifact already displays, not a capability grant. Vectors
    // it does not catch (a direct window.open) simply stay sandbox-blocked;
    // form submissions stay governed by the document's form-action policy,
    // not this bridge — evading it gains nothing.
    var isExternalLinkHref = function(href) {
      href = String(href);
      if (href.slice(0, 7) !== 'http://' && href.slice(0, 8) !== 'https://') return false;
      try {
        // location.origin still reports the document's tuple origin inside the
        // opaque-origin sandbox (unlike self.origin, which serializes to
        // 'null'), so it is the right comparator against the resolved link URL.
        return new URL(href).origin !== location.origin;
      } catch (e) {
        return false;
      }
    };

    // Capture phase sees the click before the artifact's own handlers — for
    // user clicks and programmatic click() on in-document anchors alike —
    // without suppressing them (preventDefault only, no stopPropagation).
    document.addEventListener('click', function(e) {
      var anchor = e.target && e.target.closest ? e.target.closest('a') : null;
      if (!anchor) return;
      var href = anchorHref(anchor);
      if (isDownloadHref(href)) {
        e.preventDefault();
        bridgeDownload(anchor);
        return;
      }
      if (isExternalLinkHref(href)) {
        e.preventDefault();
        window.parent.postMessage({ __avNavigate: true, artifactId: ARTIFACT_ID, url: href }, API_ORIGIN);
        return;
      }
    }, true);

    // Detached anchors (createElement -> click() without appendChild — the
    // canonical export-a-CSV pattern) never propagate to the document
    // listener, so route their programmatic clicks through the bridge here.
    var nativeClick = HTMLAnchorElement.prototype.click;
    HTMLAnchorElement.prototype.click = function() {
      if (!this.isConnected && isDownloadHref(this.href || '')) {
        bridgeDownload(this);
        return;
      }
      nativeClick.apply(this, arguments);
    };

    // ---- Clipboard bridge (av-hll6) ----
    // navigator.clipboard is denied in this opaque-origin frame by permissions
    // policy, so proxy readText/writeText through the host frame the same way
    // as downloads: post the request pinned to the app origin, the host prompts
    // for first-use approval, performs the op on the app origin, and posts the
    // result back. Each call carries an id so the returned Promise settles with
    // the host's answer; a denial rejects with a NotAllowedError DOMException,
    // exactly what a real blocked clipboard call throws, so artifacts handle it
    // unchanged. Native keyboard paste (Ctrl/Cmd+V into a field) is a browser
    // event, not an API call, and is unaffected.
    var clipSeq = 0;
    var clipPending = {};
    window.addEventListener('message', function(e) {
      // The host replies from the app origin. It must target '*' because this
      // frame's origin is opaque, so identity is established by e.origin (the
      // sender) and e.source, not the message's targetOrigin.
      if (e.origin !== API_ORIGIN || e.source !== window.parent) return;
      var d = e.data;
      if (!d || d.__avClipboardResult !== true) return;
      var p = clipPending[d.id];
      if (!p) return;
      delete clipPending[d.id];
      if (d.ok) p.resolve(d.text != null ? d.text : undefined);
      else p.reject(new DOMException(d.error || __JIGSMITH_MESSAGE__("runtime.clipboard.denied"), 'NotAllowedError'));
    });

    var requestClip = function(op, text) {
      return new Promise(function(resolve, reject) {
        var id = 'c' + (++clipSeq);
        clipPending[id] = { resolve: resolve, reject: reject };
        window.parent.postMessage(
          { __avClipboard: true, artifactId: ARTIFACT_ID, id: id, op: op, text: text },
          API_ORIGIN
        );
      });
    };

    var clipboardShim = {
      writeText: function(text) { return requestClip('write', String(text)); },
      readText: function() { return requestClip('read'); }
    };
    try {
      Object.defineProperty(navigator, 'clipboard', { value: clipboardShim, configurable: true });
    } catch (e) {
      // Some engines expose navigator.clipboard as a non-configurable getter;
      // fall back to replacing just the two methods we bridge.
      try {
        if (navigator.clipboard) {
          navigator.clipboard.writeText = clipboardShim.writeText;
          navigator.clipboard.readText = clipboardShim.readText;
        }
      } catch (e2) {}
    }

    // ---- Camera / microphone gate (av-mv3k) ----
    // This is the one capability in the preamble that is NOT re-granted, and
    // the reason is two measured facts rather than a policy choice:
    //
    //   1. The frame cannot reach a device. getUserMedia from this opaque
    //      origin throws SecurityError ("Invalid security origin") before any
    //      permission is consulted. An allow="camera; microphone" delegation on
    //      the iframe does not help — Chrome refuses it with the fake-UI flag
    //      set, so the refusal is structural, not a prompt outcome — which is
    //      the same no-op the clipboard delegation turned out to be (av-hll6).
    //   2. The host cannot hand one in. A camera MediaStreamTrack is not a
    //      transferable object in any shipping engine: postMessage with one in
    //      the transfer list throws DataCloneError, to a cross-origin frame, to
    //      a same-origin frame, and even to a Worker. So the download bridge's
    //      trick — acquire on the app origin, transfer the payload in — has
    //      nothing to transfer.
    //
    // What is left is the decision and the honest report of the limitation. The
    // frame captures the artifact's request, the host owns the per-device
    // first-use approval and offers the top-level render (a real origin, where
    // the artifact reaches the device natively under the very same approval —
    // it builds that document's Permissions-Policy header), and the call
    // rejects here with a DOMException instead of hanging on a stream that is
    // never coming. Piping synthesized frames in (canvas.captureStream over
    // ImageBitmaps, an AudioContext destination over PCM) would produce a
    // stream in the preview, but not a *device*: no real constraints, no
    // applyConstraints, no settings, no stop() reaching the hardware. That is a
    // rendering feature and belongs to its own ticket, not to this one.
    var mediaSeq = 0;
    var mediaPending = {};

    // The capability slug names the devices actually asked for, so the host's
    // banner describes the right one. Kept in step with mediaCapabilitySlug()
    // in web/gallery/detail.js.
    var mediaCapability = function(p) {
      if (p.video && p.audio) return 'camera-microphone';
      return p.video ? 'camera' : 'microphone';
    };

    window.addEventListener('message', function(e) {
      // Same identity check as the clipboard reply: the host answers from the
      // app origin, targeting '*' because this frame's origin is opaque.
      if (e.origin !== API_ORIGIN || e.source !== window.parent) return;
      var d = e.data;
      if (!d || d.__avMediaResult !== true) return;
      var p = mediaPending[d.id];
      if (!p) return;
      delete mediaPending[d.id];
      // The host asks for the banner in the case where it has nothing else to
      // offer: the devices are already approved, so there is no prompt to show,
      // and the top-level render is where the grant can actually be spent.
      if (d.banner && typeof warnCapability === 'function') {
        warnCapability(mediaCapability(p), null);
      }
      p.reject(new DOMException(d.error || __JIGSMITH_MESSAGE__("runtime.media.denied"), d.name || 'NotAllowedError'));
    });

    var requestMedia = function(constraints) {
      // Only which devices were asked for crosses the boundary — the host does
      // not acquire anything, so the constraints themselves would be data
      // travelling for no reader. Read through a JSON round-trip because the
      // artifact hands us an arbitrary object, and touching a hostile getter
      // directly is not worth the risk for two booleans.
      var plain;
      try {
        plain = JSON.parse(JSON.stringify(constraints || {}));
      } catch (err) {
        plain = {};
      }
      var wantsAudio = !!plain.audio;
      var wantsVideo = !!plain.video;
      if (!wantsAudio && !wantsVideo) {
        // What the native call throws for getUserMedia({}) — the artifact's
        // own bug, not a denial, so it must not read as one.
        return Promise.reject(new TypeError(__JIGSMITH_MESSAGE__("runtime.media.noTracksRequested")));
      }
      return new Promise(function(resolve, reject) {
        var id = 'm' + (++mediaSeq);
        mediaPending[id] = { resolve: resolve, reject: reject, audio: wantsAudio, video: wantsVideo };
        window.parent.postMessage(
          { __avMedia: true, artifactId: ARTIFACT_ID, id: id, audio: wantsAudio, video: wantsVideo },
          API_ORIGIN
        );
      });
    };

    // Replace only getUserMedia, leaving the rest of navigator.mediaDevices
    // alone — getDisplayMedia, ondevicechange and getSupportedConstraints are
    // not this gate's to answer for, and swapping the whole object would
    // quietly remove them.
    var md = navigator.mediaDevices;
    if (md) {
      try {
        md.getUserMedia = requestMedia;
      } catch (err) {}
      if (md.getUserMedia !== requestMedia) {
        try {
          Object.defineProperty(md, 'getUserMedia', { value: requestMedia, writable: true, configurable: true });
        } catch (err) {}
      }
    } else {
      // navigator.mediaDevices is absent entirely in some framed contexts, so an
      // artifact that so much as reads it dies before asking for a device.
      // Supply the minimum surface: the gated call plus the two members a
      // device-picking artifact reaches for beside it. enumerateDevices resolves
      // empty, which is what an unpermitted context reports anyway.
      try {
        Object.defineProperty(navigator, 'mediaDevices', {
          value: {
            getUserMedia: requestMedia,
            enumerateDevices: function() { return Promise.resolve([]); },
            getSupportedConstraints: function() { return {}; }
          },
          configurable: true
        });
      } catch (err) {}
    }

    // ---- Geolocation gate (av-f446) ----
    // The camera gate's sibling, with one difference worth knowing before
    // anyone edits it: here the gate is a choice, not a measured necessity.
    //
    // Measured (Chromium 149, WebKit 26.5, playwright, pre-granted location):
    // with no allow= on the iframe, which is how every Jigsmith frame ships,
    // this frame's getCurrentPosition fails on permissions policy in Chromium
    // and on the opaque origin in WebKit. WebKit refuses the opaque origin
    // even with allow="geolocation". Chromium does not: with that delegation
    // the frame gets a real position, but it spends the EMBEDDING page's
    // grant. The browser asks on behalf of the app origin, and the library
    // itself ends up holding the visitor's location for an artifact's sake.
    // A host bridge has the same shape, since coordinates are plain numbers
    // and would cross postMessage fine. security.md §4 (Location) records
    // why neither was built.
    //
    // So this does what the camera gate does. The artifact's request goes to
    // the host, which owns the per-artifact first-use approval and offers the
    // top-level render, where the artifact reads its location natively under
    // that same approval (it builds the document's Permissions-Policy
    // header). The artifact's error callback then runs with PERMISSION_DENIED.
    // Nothing here ever reports a position, and nothing is left pending: an
    // artifact waiting on a callback that never comes looks like a hang.
    var geoSeq = 0;
    var geoPending = {};

    // GeolocationPositionError has no public constructor, so the error is
    // built: own code and message over the real prototype where one exists,
    // which keeps instanceof and the PERMISSION_DENIED constant an artifact
    // compares code against both working.
    var geoError = function(message) {
      var err;
      try {
        err = Object.create(GeolocationPositionError.prototype);
      } catch (e) {
        err = { PERMISSION_DENIED: 1, POSITION_UNAVAILABLE: 2, TIMEOUT: 3 };
      }
      Object.defineProperty(err, 'code', { value: 1, enumerable: true });
      Object.defineProperty(err, 'message', { value: message, enumerable: true });
      return err;
    };

    window.addEventListener('message', function(e) {
      // Same identity check as the media reply: the host answers from the app
      // origin, targeting '*' because this frame's origin is opaque.
      if (e.origin !== API_ORIGIN || e.source !== window.parent) return;
      var d = e.data;
      if (!d || d.__avGeolocationResult !== true) return;
      var p = geoPending[d.id];
      if (!p) return;
      delete geoPending[d.id];
      // The host asks for the banner when it has nothing else to offer: the
      // artifact is already approved, so there is no prompt to show, and the
      // top-level render is where the approval can be spent.
      if (d.banner && typeof warnCapability === 'function') warnCapability('geolocation', null);
      if (typeof p.error === 'function') {
        try { p.error(geoError(d.error || __JIGSMITH_MESSAGE__("runtime.geolocation.denied"))); } catch (err) {}
      }
    });

    // Options (accuracy, timeout, maximumAge) stay in the frame: the host
    // reads no location, so they would be data with no reader.
    var requestGeolocation = function(method, success, error) {
      if (typeof success !== 'function') {
        // What the native call throws, so an artifact's own bug does not read
        // as a denial.
        throw new TypeError(__JIGSMITH_MESSAGE__("runtime.geolocation.invalidCallback").replace("{method}", () => method));
      }
      var id = ++geoSeq;
      geoPending[id] = { error: error };
      if (VERSION_VIEW) {
        // The version viewer takes no capability requests. Deny locally rather
        // than wait forever for a host reply, and keep the callback asynchronous
        // so clearWatch can cancel it before it runs, just as with a live watch.
        setTimeout(function() {
          var p = geoPending[id];
          if (!p) return;
          delete geoPending[id];
          if (typeof p.error === 'function') {
            try { p.error(geoError(__JIGSMITH_MESSAGE__("runtime.geolocation.versionUnavailable"))); } catch (err) {}
          }
        }, 0);
        return id;
      }
      window.parent.postMessage({ __avGeolocation: true, artifactId: ARTIFACT_ID, id: id }, API_ORIGIN);
      return id;
    };

    var geolocationGate = {
      getCurrentPosition: function(success, error) {
        requestGeolocation('getCurrentPosition', success, error);
      },
      // A watch here is one request and one error callback: there is no
      // position stream to keep alive. The id is still a real one, so the
      // artifact's own bookkeeping and its clearWatch call keep working.
      watchPosition: function(success, error) {
        return requestGeolocation('watchPosition', success, error);
      },
      // Nothing is running, so there is nothing to stop. Dropping the pending
      // callback is what the spec asks of a cleared watch: no callback after
      // clearWatch. The host's prompt is unaffected and settles the same id
      // into nothing.
      clearWatch: function(id) {
        delete geoPending[id];
      }
    };

    // Replace the three methods on the existing object, as the media gate does,
    // so anything else an engine hangs off navigator.geolocation stays put.
    // Absent entirely (navigator.geolocation is [SecureContext], so an
    // http:// render origin has none), supply the gate as the object, rather
    // than leave an artifact to die on property access.
    var geo = navigator.geolocation;
    if (geo) {
      ['getCurrentPosition', 'watchPosition', 'clearWatch'].forEach(function(name) {
        try { geo[name] = geolocationGate[name]; } catch (err) {}
        if (geo[name] !== geolocationGate[name]) {
          try {
            Object.defineProperty(geo, name, { value: geolocationGate[name], writable: true, configurable: true });
          } catch (err) {}
        }
      });
    } else {
      try {
        Object.defineProperty(navigator, 'geolocation', { value: geolocationGate, configurable: true });
      } catch (err) {}
    }

    // ---- File System Access picker polyfill (av-70t9) ----
    // The sandboxed iframe's opaque origin makes the File System Access API
    // unreachable: Blink's VerifyIsAllowedToShowFilePicker throws a
    // SecurityError, and no sandbox token re-enables it (even allow-same-origin
    // wouldn't help — the render origin is cross-origin to the app origin).
    // Polyfill showOpenFilePicker / showDirectoryPicker / showSaveFilePicker
    // on the classic <input type=file> picker, which Blink subjects to no
    // sandbox check at all (only a user-activation requirement, which the
    // artifact's own click already provides). Open/directory return FSA-shaped
    // handles backed by the picked File(s); save's createWritable materializes
    // a download through the download bridge above (host-mediated, first-use
    // approval) rather than adding allow-downloads to the sandbox — the bridge
    // is the single export path av-ryby established, and the sandbox token set
    // stays unchanged. No approval gates the input fallback: the user picks
    // each file explicitly (ordinary web behavior). Install framed-only;
    // top-level renders have native FSA and share pages get no bridge.

    // Flattens an FSA "types" array ([{ description, accept: { mime: [exts] }}])
    // into an <input accept> string, or undefined for no filter.
    var acceptFromTypes = function(types) {
      if (!types || !types.length) return undefined;
      var set = {};
      for (var i = 0; i < types.length; i++) {
        var accept = types[i] && types[i].accept;
        if (!accept) continue;
        Object.keys(accept).forEach(function(mime) {
          if (mime && mime !== '*/*') set[mime] = true;
          accept[mime].forEach(function(ext) { set[ext] = true; });
        });
      }
      var list = Object.keys(set);
      return list.length ? list.join(',') : undefined;
    };

    // A FileSystemWritableFileStream that buffers writes and, on close,
    // triggers the download bridge via a detached blob:-href anchor click —
    // the same path a[download] exports take. seek/truncate are no-ops
    // (sequential buffer); the polyfill is read/write-to-download only.
    var makeWritable = function(filename, mime) {
      var chunks = [];
      var closed = false;
      return {
        write: function(data) {
          if (closed) return Promise.reject(new DOMException(__JIGSMITH_MESSAGE__("runtime.filesystem.streamClosed"), 'InvalidStateError'));
          // Unwrap the WriteParams form { type: 'write'|'seek'|'truncate', data }.
          // Only those three exact type values are treated as WriteParams — a
          // Blob also has a .type property (its MIME), so a broad typeof check
          // would silently drop every Blob write. seek/truncate are no-ops
          // (sequential buffer); 'write' unwraps .data.
          if (data && typeof data === 'object' && (data.type === 'write' || data.type === 'seek' || data.type === 'truncate')) {
            if (data.type === 'write') data = data.data;
            else return Promise.resolve();
          }
          chunks.push(data);
          return Promise.resolve();
        },
        close: function() {
          if (closed) return Promise.resolve(undefined);
          closed = true;
          var blob = new Blob(chunks, { type: mime || 'application/octet-stream' });
          var url = URL.createObjectURL(blob); // registered in blobURLs above
          var a = document.createElement('a');
          a.href = url;
          a.download = filename;
          a.click(); // detached -> prototype.click override -> bridgeDownload -> host
          return Promise.resolve(undefined);
        },
        abort: function() { closed = true; chunks = []; return Promise.resolve(undefined); },
        seek: function() { return Promise.resolve(); },
        truncate: function() { return Promise.resolve(); }
      };
    };

    var makeFileHandle = function(file) {
      return {
        kind: 'file',
        name: file.name,
        getFile: function() { return Promise.resolve(file); },
        createWritable: function() { return Promise.resolve(makeWritable(file.name, file.type)); }
      };
    };

    // Reconstructs the directory tree from <input webkitdirectory>'s flat file
    // list (each File carries .webkitRelativePath = "root/sub/file"). Empty
    // subdirectories are invisible to webkitdirectory and are omitted — an
    // acceptable limitation for the read-a-folder tools this targets.
    var makeDirHandle = function(node) {
      return {
        kind: 'directory',
        name: node.name,
        values: function() { return dirIterator(node, 'values'); },
        keys: function() { return dirIterator(node, 'keys'); },
        entries: function() { return dirIterator(node, 'entries'); },
        // Read-only polyfill: the sandbox can't persist writes to disk handles.
        removeEntry: function() {
          return Promise.reject(new DOMException(__JIGSMITH_MESSAGE__("runtime.filesystem.directoryReadonly"), 'NotSupportedError'));
        },
        [Symbol.asyncIterator]: function() { return dirIterator(node, 'entries'); }
      };
    };

    // Yields [name, handle] pairs for the direct children of a node, in
    // insertion order (subdirectories first, then files).
    var childPairs = function(node) {
      var out = [];
      Object.keys(node.dirs).forEach(function(n) { out.push([n, makeDirHandle(node.dirs[n])]); });
      node.files.forEach(function(f) { out.push([f.name, makeFileHandle(f)]); });
      return out;
    };

    var dirIterator = function(node, mode) {
      var kids = childPairs(node);
      var i = 0;
      return {
        next: function() {
          return new Promise(function(resolve) {
            if (i < kids.length) {
              var pair = kids[i++];
              resolve({ value: mode === 'values' ? pair[1] : (mode === 'keys' ? pair[0] : pair), done: false });
            } else {
              resolve({ value: undefined, done: true });
            }
          });
        },
        return: function() { return Promise.resolve({ value: undefined, done: true }); },
        [Symbol.asyncIterator]: function() { return this; }
      };
    };

    // Opens an <input type=file> and resolves with its FileList. .click() must
    // run synchronously so the picker opens within the user-gesture window that
    // triggered the FSA call — deferring to a microtask loses activation. Some
    // browsers only open the picker for an in-DOM input, so append (hidden) and
    // remove on change. A canceled picker (no files) rejects with AbortError,
    // matching native FSA semantics.
    var runFileInput = function(attrs) {
      return new Promise(function(resolve, reject) {
        var input = document.createElement('input');
        input.type = 'file';
        input.style.position = 'fixed';
        input.style.top = '-9999px';
        input.style.opacity = '0';
        if (attrs.multiple) input.multiple = true;
        if (attrs.webkitdirectory) input.webkitdirectory = true;
        if (attrs.accept) input.accept = attrs.accept;
        input.onchange = function() {
          var files = input.files;
          if (input.parentNode) input.parentNode.removeChild(input);
          if (!files || !files.length) {
            reject(new DOMException(__JIGSMITH_MESSAGE__("runtime.filesystem.aborted"), 'AbortError'));
            return;
          }
          resolve(files);
        };
        (document.body || document.documentElement).appendChild(input);
        input.click();
      });
    };

    // Map a FileList from runFileInput into FSA file handles.
    var filesToHandles = function(files) {
      var handles = [];
      for (var i = 0; i < files.length; i++) handles.push(makeFileHandle(files[i]));
      return handles;
    };

    // Rebuild a directory tree from a webkitdirectory FileList and return the
    // root directory handle. Named (not inline) so the shim stays free of the
    // inline then-callback form the async-state-hydration guard watches for —
    // this runs only on a user picker gesture, never at startup.
    var filesToDirHandle = function(files) {
      var root = { name: '', dirs: {}, files: [] };
      for (var i = 0; i < files.length; i++) {
        var f = files[i];
        var parts = String(f.webkitRelativePath || f.name).split('/');
        if (root.name === '') root.name = parts[0];
        var node = root;
        for (var j = 1; j < parts.length; j++) {
          if (j === parts.length - 1) node.files.push(f);
          else { var s = parts[j]; if (!node.dirs[s]) node.dirs[s] = { name: s, dirs: {}, files: [] }; node = node.dirs[s]; }
        }
      }
      return makeDirHandle(root);
    };

    window.showOpenFilePicker = function(opts) {
      opts = opts || {};
      return runFileInput({ multiple: !!opts.multiple, accept: acceptFromTypes(opts.types) }).then(filesToHandles);
    };

    window.showDirectoryPicker = function() {
      return runFileInput({ webkitdirectory: true }).then(filesToDirHandle);
    };

    window.showSaveFilePicker = function(opts) {
      opts = opts || {};
      // No native save dialog exists in a sandboxed iframe; return a handle
      // whose createWritable() materializes a download via the bridge above.
      return Promise.resolve(makeFileHandle(new File([], opts.suggestedName || 'download')));
    };

    // ---- Network permission reporter (av-kmwj, spec §6.2 step 4) ----
    // The CSP has already blocked the request by the time this fires — the
    // browser is the wall, and nothing here can rescue a request in flight.
    // This only *reports* the refusal to the host frame so the user can decide,
    // in trusted app chrome, whether to widen the policy for the next load. The
    // prompt cannot live in this frame: the artifact owns this DOM and could
    // draw a convincing forgery of it.
    //
    // ANONYMOUS is the one case that stays silent. A public instance's
    // unauthenticated visitor cannot write a decision — the API would refuse
    // it — so asking them would be the same lie persistState refuses to tell.
    if (!ANONYMOUS) {
      // Directives whose sources the per-artifact allowlist actually builds
      // (buildCSP above). A violation outside this set is real but not
      // actionable: an <iframe> blocked by default-src 'none' would still be
      // blocked after the user approved its origin, because no allowlist entry
      // reaches frame-src. Prompting there would promise a fix that does not
      // arrive. The -elem/-attr variants are here because that is what browsers
      // report as the effective directive even when the policy only spells out
      // the parent (a blocked script element reports 'script-src-elem').
      var GOVERNED = {
        'script-src': 1, 'script-src-elem': 1, 'script-src-attr': 1,
        'worker-src': 1, 'style-src': 1, 'style-src-elem': 1,
        'style-src-attr': 1, 'img-src': 1, 'font-src': 1, 'media-src': 1,
        'connect-src': 1, 'form-action': 1
      };
      // Seeded with the refused origins, then joined by every origin as it is
      // handled. One membership test covers both jobs: an origin the user said
      // "don't ask again" to never surfaces, and an origin in a retry loop is
      // handled once per load rather than once per attempt.
      var silencedOrigins = {};
      (BLOCKED_ORIGINS || []).forEach(function(o) { silencedOrigins[o] = true; });

      // The origins the CSP was built from. A violation naming one of these is
      // the redirect case below — never a prompt, because the answer is
      // already yes.
      var allowedOrigins = {};
      (ALLOWED_ORIGINS || []).forEach(function(o) { allowedOrigins[o] = true; });

      // Reports are buffered until the host announces itself, the same problem
      // and the same handshake as the capability diagnostic above (av-yvtb).
      // The violation that matters most is the one an artifact triggers on its
      // first line — an <img src> in the initial markup — and that fires before
      // the host page has finished parsing, let alone attached its listener. A
      // one-shot postMessage there is simply lost, which is exactly the kind of
      // intermittent "sometimes there is no prompt" this feature cannot afford.
      //
      // Buffer-then-flush rather than the capability warning's post-and-replay:
      // that one is idempotent on the host (it reveals one banner however many
      // times it hears), where a duplicated report here would queue a second
      // prompt for an origin the user just answered.
      var hostReady = false;
      var queuedReports = [];
      var sendReport = function(msg) {
        if (hostReady) window.parent.postMessage(msg, API_ORIGIN);
        else queuedReports.push(msg);
      };
      window.addEventListener('message', function(e) {
        // Only our own host may release the queue; the frame's origin is opaque
        // so identity is e.source, as with every other message the shim trusts.
        if (e.origin !== API_ORIGIN || e.source !== window.parent) return;
        if (!e.data || e.data.__avHostReady !== true || hostReady) return;
        hostReady = true;
        var pending = queuedReports;
        queuedReports = [];
        pending.forEach(function(m) { window.parent.postMessage(m, API_ORIGIN); });
      });

      document.addEventListener('securitypolicyviolation', function(e) {
        // violatedDirective historically carried the whole source expression
        // ("script-src 'unsafe-inline'"); effectiveDirective is the modern,
        // narrower name. Take whichever names a governed directive.
        var effective = String(e.effectiveDirective || '').split(' ')[0];
        var violated = String(e.violatedDirective || '').split(' ')[0];
        var directive = GOVERNED[effective] ? effective : (GOVERNED[violated] ? violated : '');
        if (!directive) return;
        // Inline/eval violations report a keyword ('inline', 'eval'), not a
        // URL, and are policy we set deliberately. Only a real origin is
        // something the user can decide about.
        var uri = String(e.blockedURI || '');
        if (uri.indexOf('http://') !== 0 && uri.indexOf('https://') !== 0) return;
        var origin;
        try { origin = new URL(uri).origin; } catch (err) { return; }
        if (silencedOrigins[origin]) return;
        silencedOrigins[origin] = true;

        // The origin is already on the allowlist and the request was blocked
        // anyway, which means it did not end where it started: the fetch was
        // redirected to some other origin, and CSP re-checks every hop. The
        // report deliberately names the *pre-redirect* URL — the spec strips
        // the destination so a policy cannot be used to probe where a
        // cross-origin redirect leads — so neither this frame nor the host can
        // learn the origin that actually needs approving.
        //
        // Prompting here is therefore worse than useless: it offers to grant a
        // permission that is already granted, the request fails identically on
        // the next load, and the prompt returns for as long as the artifact
        // keeps asking. That is the loop this branch exists to break. It goes
        // to the capability banner instead, which is the channel for "this
        // failed in a way you cannot fix from here" (av-yvtb) — a slug and a
        // copy entry, no new message type.
        if (allowedOrigins[origin]) {
          if (typeof warnCapability === 'function') warnCapability('redirected-origin', uri);
          return;
        }
        sendReport({ __avNetwork: true, artifactId: ARTIFACT_ID, origin: origin, directive: directive });
      });
    }

  }`

// widgetBaseCSS is one of two things a widget render adds that an artifact
// render does not: a floor for the card tile a widget is drawn into. A widget
// has no page of its own to establish a viewport — it fills a fixed-size well —
// so the default 8px body margin and `height:auto` would leave every widget
// author writing the same four rules. Transparent by default so the card
// surface shows through; a widget that wants its own background paints one. It
// is emitted before the widget's own markup, so anything the widget declares
// wins.
//
// It deliberately declares no color-scheme (av-xie4). The gallery declares
// `light dark`, and a browser draws a frame whose used color-scheme differs
// from its embedder's on an opaque canvas instead of a transparent one. So a
// widget written for a light card, with dark text and no color-scheme of its
// own, keeps the white surface it was designed on when the gallery is dark,
// rather than going transparent and putting dark text on a dark card. A
// widget that declares `color-scheme: light dark` itself matches the
// gallery in both modes and stays transparent. CanvasText is the default ink
// of whichever scheme the widget ends up in, so it is black on the light
// canvas and light on a dark card.
const widgetBaseCSS = `<style>
html,body{margin:0;padding:0;height:100%;background:transparent;overflow:hidden}
body{font-family:system-ui,-apple-system,"Segoe UI",sans-serif;color:CanvasText;-webkit-font-smoothing:antialiased}
*{box-sizing:border-box}
</style>`

// widgetHealthScript is the other: a widget vouching for itself to the host.
//
// The host cannot see into this frame — it is cross-origin and opaque, so an
// iframe `load` event fires just the same for a 404 page, for a widget whose
// script threw on line one, and for one that rendered perfectly. From outside,
// all three look identical, and the failure mode a card shows is a blank
// rectangle where a number should be. For a surface whose whole job is to be
// trustworthy at a glance, blank-with-no-explanation is the worst answer
// available.
//
// So the report comes from inside, via the one script in the frame that is
// ours and runs first. On load (plus a frame, so a widget that paints in a
// rAF or a load handler still counts) it checks that something was actually
// rendered and posts __avWidgetReady; an uncaught error, a rejected promise,
// or an empty body posts __avWidgetError instead. The host falls back to the
// default monogram tile on an error — or on hearing nothing at all, which
// covers the cases no in-frame script can report: a document that never
// loaded, a parse failure, a script that hung the thread.
//
// This is diagnosis, not enforcement: a widget that suppresses the report just
// gets the monogram, which is the same outcome as failing. Nothing here can
// grant it anything.
const widgetHealthScript = `<script>
(function() {
  if (window.parent === window) return; // top-level: no host to report to
  var API_ORIGIN = %q;
  var sent = false;
  function post(type, detail) {
    if (sent) return;
    sent = true;
    window.top.postMessage({ __avWidget: true, status: type, detail: detail || null }, API_ORIGIN);
  }
  window.addEventListener('error', function(e) {
    post('error', e && e.message ? String(e.message) : 'script error');
  });
  window.addEventListener('unhandledrejection', function() { post('error', 'unhandled rejection'); });
  window.addEventListener('load', function() {
    requestAnimationFrame(function() {
      // "Rendered nothing" is a failure by contract: a widget must always draw
      // something, an empty state included. Element children or any
      // non-whitespace text is enough to count as drawn — this is a liveness
      // check, not a design review.
      var body = document.body;
      var drew = body && (body.children.length > 0 || (body.textContent || '').trim() !== '');
      if (drew) post('ready');
      else post('error', 'widget rendered nothing');
    });
  });
})();
</script>`

// injectPreambleWithHostMode inserts the render preamble as the first element
// inside <head> (prepended to the document if it has no <head>). The artifact's
// current state is inlined into the shim so the cache is populated before any
// script runs.
//
// widget selects the narrower preamble for a widget render (av-fafu): the same
// storage shim with writes stopping at the cache, no capability bridges, no
// element picker, plus the widget base stylesheet.
//
// anonymous marks a render for a viewer with no identity (av-wmp6). Callers
// pass a nil state with it — there is no principal to have any — and the shim
// stops writing through, so the frame's storage lives and dies with the frame.
//
// versionView marks a version view: the state passed with it is the snapshot that
// version left behind, and the shim does not write through (see shimTemplate).
// Unlike the two above it narrows the shim and nothing else — the bridges, the
// picker and the rest are the full preamble's, because a version is shown
// running, and what a person does in it works within its own frame.
//
// origins is the artifact's origin decisions (av-kmwj), inlined so the network
// permission reporter can tell an undecided origin from one it must not offer
// to fix. It sits beside state because it is the same kind of thing: per-render
// data the shim must hold before the artifact's first line runs, not a mode
// flag.
//
// ownerView says the viewer authorized this render and is the artifact's owner —
// the one principal who has Modify (Exh-64uv). A grant recipient is
// authenticated but is not, so their render carries the picker without the
// capture branch.
//
// publicShare marks a share document or widget. It inlines the owner's saved
// state but has no authenticated viewer or Jigsmith page to persist through, so
// it leaves out the AI, action, artifact bar and Modify capture scripts.
//
// noHost marks an attributed share, which has no host to answer capability
// requests at all. It also leaves out the bridges and the element picker, and
// native unsupported APIs reject under browser policy instead of awaiting a
// reply.
func injectPreambleWithHostMode(body, artifactID, appOrigin string, state map[string]string, origins originPolicy, widget, anonymous, versionView, ownerView bool, assetManifest map[string]string, noHost, publicShare bool, actionBridge string, preview previewDocument) string {
	bridges := bridgeScript
	if !noHost && !publicShare && !widget && !anonymous {
		channel, _ := json.Marshal(preview.channel)
		bridges += strings.Replace(aiBridgeScript, "%ARTIFACT_CHANNEL%", string(channel), 1)
		if !versionView {
			bridges += previewReadyScript
			bridges += actionBridge
		}
	}
	// The artifact bar's half of the protocol (Exh-i8q4): only where Jigsmith's
	// own page frames the render. A share document is framed, if at all, by
	// whoever embeds the link, and has no bar to report to.
	if !noHost && !publicShare && !widget {
		bridges += barScript
	}
	if noHost {
		bridges = localizedFrameLocalScript + "\n  }\n"
		anonymous = true
	}
	if state == nil {
		state = map[string]string{}
	}
	if widget {
		// A widget render omits the bridges entirely, and the reporter lives
		// among them: a tile has no prompt to raise, so it carries neither
		// list.
		origins = originPolicy{}
	}
	if origins.Allowed == nil {
		origins.Allowed = []string{}
	}
	if origins.Blocked == nil {
		origins.Blocked = []string{}
	}
	// json.Marshal escapes <, >, & as </>/&, so the literals are
	// safe to embed inside a <script> element (can't break out with </script>).
	stateJSON, err := json.Marshal(state)
	if err != nil {
		stateJSON = []byte("{}")
	}
	allowedJSON, err := json.Marshal(origins.Allowed)
	if err != nil {
		allowedJSON = []byte("[]")
	}
	blockedJSON, err := json.Marshal(origins.Blocked)
	if err != nil {
		blockedJSON = []byte("[]")
	}
	if widget {
		bridges = ""
	}
	version := preview.version
	capture := !noHost && !publicShare && !widget && !anonymous && !versionView && ownerView
	// The unavailable window.jigsmith.ai stand-in goes in every render, before
	// the bridges, which replace it where a host can serve calls (Exh-zue3).
	shim := fmt.Sprintf(shimTemplate, artifactID, version, appOrigin, widget, anonymous, versionView, allowedJSON, blockedJSON, stateJSON, standin.Script, bridges)
	if widget {
		// No snippet picker: it exists so the user can point at an element in
		// the *artifact* preview and hand it to the agent. A widget frame is
		// pointer-events:none, so there is nothing to point at.
		shim += "\n" + widgetBaseCSS
		shim += "\n" + fmt.Sprintf(widgetHealthScript, appOrigin)
	} else if !noHost {
		// The snippet element-picker (Exh-edjk) rides along with the shim: inert
		// until the app-origin host activates it, so it costs nothing for plain
		// renders and share views.
		//
		// Its modify-mark branch (Exh-64uv) goes only where Modify can exist:
		// the owner's own live preview of an artifact in this app. A public
		// share viewed in a frame, a grant recipient's render (authenticated,
		// but no Modify), an anonymous visitor, a widget and a version view all
		// have no Modify UI and no head sequence to mark against, so they carry
		// the picker without the capture branch.
		shim += "\n" + snippetScript(appOrigin, capture, version)
	}

	// The out-of-line asset manifest (av-20fk), last in the preamble so it
	// wraps the fetch the data: shim above already installed and is therefore
	// the outermost wrapper — and, like every wrapper here, it only shadows
	// fetch for callers that run after it, which is why the whole preamble
	// goes in before any artifact script.
	//
	// Widget renders get it too. The WIDGET narrowing exists to drop
	// *authority* — the capability bridges — and resolving an artifact's own
	// payload grants none.
	shim += "\n" + assetManifestScript(assetManifest)
	if capture {
		shim += preview.diagnosticsScript(appOrigin, artifactID, shim)
	}

	return prependToHead(body, shim)
}

// prependToHead inserts markup as the first thing in the document's head,
// even when the author omitted its opening tag.
func prependToHead(body, markup string) string {
	if at := headContentStart(body); at > 0 {
		return body[:at] + "\n" + markup + body[at:]
	}
	return markup + "\n" + body
}

// Only walk the document prefix. The first content after the doctype and
// optional html tag starts an implicit head if there is no explicit one.
// Searching any further risks injecting inside a template or the body.
func headContentStart(body string) int {
	input := strings.TrimPrefix(body, "\uFEFF")
	z := html.NewTokenizer(strings.NewReader(input))
	offset := len(body) - len(input)
	for {
		tt := z.Next()
		size := len(z.Raw())
		switch tt {
		case html.DoctypeToken, html.CommentToken:
		case html.TextToken:
			if len(bytes.Trim(z.Raw(), " \t\r\n\f")) != 0 {
				return offset
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			switch name, _ := z.TagName(); string(name) {
			case "html":
			case "head":
				return offset + size
			default:
				return offset
			}
		default:
			return offset
		}
		offset += size
	}
}
