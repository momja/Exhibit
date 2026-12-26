package api

import (
	"io"
	"net/http"

	"github.com/momja/Jigsmith/internal/store"
)

// openGalleryWidget refreshes the short-lived render credential when an
// offscreen gallery widget is brought back. Its iframe remains sandboxed and
// the final document is still served exclusively by the render origin.
func (ro *Router) openGalleryWidget(w http.ResponseWriter, r *http.Request) {
	if !trustedFrameRefresh(w, r) {
		return
	}
	id := urlParamID(r, "artifactID")
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), id)
	if err != nil {
		serverError(w, r, "gallery widget reload lookup", err)
		return
	}
	if a == nil {
		ro.notFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ro.refreshWidget(w, r, a, ro.renderURLs(r))
}

func (ro *Router) refreshWidget(w http.ResponseWriter, r *http.Request, a *store.Artifact, urls renderURLs) {
	image := r.Header.Get("Sec-Fetch-Dest") == "image"
	view := widgetPreview(a, urls, image)
	if image {
		if r.Header.Get("Sec-Fetch-Site") != "same-origin" || !view.Image {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		http.Redirect(w, r, view.URL, http.StatusFound)
		return
	}
	if view.Wrapped {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", widgetFramePolicy(view.URL)+"; frame-ancestors 'self'")
		_, _ = io.WriteString(w, view.FrameDocument(requestLocale(r)))
		return
	}
	if view.URL == "" {
		ro.notFound(w, r)
		return
	}
	http.Redirect(w, r, view.URL, http.StatusFound)
}

// Recipients refresh widget credentials through viewer access, leaving the
// owner accessor and its callers unchanged.
func (ro *Router) openReadableGalleryWidget(w http.ResponseWriter, r *http.Request) {
	if !trustedFrameRefresh(w, r) {
		return
	}
	urls := ro.renderURLs(r)
	a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), store.ViewerID(urls.viewerID), urlParamID(r, "artifactID"))
	if err != nil {
		serverError(w, r, "readable gallery widget lookup", err)
		return
	}
	if a == nil {
		ro.notFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	ro.refreshWidget(w, r, a, urls.ownedBy(a.OwnerID))
}
