package api

import (
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// clerkClientUATCookie is Clerk's record that this browser has a signed-in
// client; "0" once it signs out. Only whether it says signed in is read here.
const clerkClientUATCookie = "__client_uat"

// serveShare resolves an artifact's public link on the app origin
// (mct-r8if). It is the one link the sharing panel hands out while Public view
// is on, so it has to do the right thing for every holder:
//
//   - The owner, or a signed-in person the artifact is shared with, goes to
//     the ordinary artifact page, with their own access and saved data.
//   - Someone whose sign-in has lapsed is asked whether to sign in first,
//     rather than being dropped silently into a read-only copy.
//   - Everyone else, crawlers included, goes to the render origin's public
//     view, which alone decides whether the link is live.
//
// The share ID is the credential, not the artifact ID. Replacing or turning
// off the link therefore cuts off everyone who holds only the old URL; the
// artifact page itself stays sign-in-and-grant only.
func (ro *Router) serveShare(w http.ResponseWriter, r *http.Request) {
	shareID := chi.URLParam(r, "shareID")
	// The answer depends on the visitor's cookies and on revocable access.
	w.Header().Set("Cache-Control", "no-store")
	if ro.loginEnabled() {
		if viewerID, ok := ro.sessionUser(r); ok {
			artifactID, err := ro.cfg.Store.ArtifactIDForShareLinkReadableBy(r.Context(), store.ViewerID(viewerID), shareID)
			if err != nil {
				serverError(w, r, "resolve share link", err)
				return
			}
			if artifactID != "" {
				http.Redirect(w, r, "/artifacts/"+url.PathEscape(artifactID), http.StatusFound)
				return
			}
		} else {
			// A hosted session whose short-lived token lapsed renews silently
			// and comes back here signed in (Exh-8409).
			if ro.cfg.Clerk != nil && ro.cfg.Clerk.HandshakeRedirect(w, r) {
				return
			}
			if ro.hasLapsedSignIn(r) {
				ro.renderShareSignIn(w, r, shareID)
				return
			}
		}
	}
	http.Redirect(w, r, ro.shareURL(shareID), http.StatusFound)
}

// hasLapsedSignIn reports whether this browser was signed in to Jigsmith and
// is not any more: the session cookie outlived its row, or Clerk's client
// cookie still says signed in. A visitor who never signed in, or who signed
// out, has neither, and gets the public view with no question asked.
func (ro *Router) hasLapsedSignIn(r *http.Request) bool {
	if ro.cfg.Clerk != nil {
		c, err := r.Cookie(clerkClientUATCookie)
		return err == nil && c.Value != "" && c.Value != "0"
	}
	c, err := r.Cookie(sessionCookieName)
	return err == nil && c.Value != ""
}

type shareSignInData struct {
	Header    appHeaderView
	Favicon   template.URL
	SignInURL string
	PublicURL string
}

// renderShareSignIn offers the two things a lapsed visitor may want: sign in
// and come back to this link (which then opens their own artifact page if
// they have access), or carry on to the public view. Either is one click,
// and neither happens without one.
func (ro *Router) renderShareSignIn(w http.ResponseWriter, r *http.Request, shareID string) {
	// A local session cookie that names no live session (revoked, expired, or
	// its account disabled) is dropped, so this question is asked once rather
	// than on every public link this browser opens until the cookie expires.
	// Only when the store says the session is gone: a failed lookup is not
	// proof, and must not sign out somebody whose session is fine. Clerk's
	// cookies are Clerk's to manage.
	if ro.cfg.Clerk == nil {
		if c, err := r.Cookie(sessionCookieName); err == nil && c.Value != "" {
			if _, err := ro.cfg.Store.GetSession(r.Context(), c.Value); errors.Is(err, store.ErrNotFound) {
				ro.clearCookie(w, sessionCookieName)
			}
		}
	}
	next := "/s/" + url.PathEscape(shareID)
	loc := requestLocale(r)
	page, err := renderPage(loc, "shareSignIn", shareSignInData{
		Header:    authPageHeader(messages.Text(loc, "server.api.sharelink.openSharedArtifact")),
		Favicon:   template.URL(jigsmithLogoDataURI),
		SignInURL: "/auth/login?next=" + url.QueryEscape(next),
		PublicURL: ro.shareURL(shareID),
	})
	if err != nil {
		serverError(w, r, "render share sign-in", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, page)
}

// serveShareWidget handles public shared-widget links on the app origin,
// redirecting to the render origin (av-ei5h).
func (ro *Router) serveShareWidget(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, ro.shareWidgetURL(chi.URLParam(r, "shareID")), http.StatusFound)
}

// shareLinkURL is the URL the sharing panel hands out while Public view is on.
// With a login, the app-origin resolver above, so people with access land on
// their own page. Without one there are no grants to route and the app origin
// may sit behind the operator's proxy login, so the render-origin view itself.
func (ro *Router) shareLinkURL(shareID string) string {
	if ro.loginEnabled() {
		return strings.TrimRight(ro.cfg.AppOrigin, "/") + "/s/" + url.PathEscape(shareID)
	}
	return ro.shareURL(shareID)
}
