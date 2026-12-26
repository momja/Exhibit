package api

import (
	"io"
	"net/http"
	"strings"

	"github.com/momja/Jigsmith/internal/store"
)

// WebKit paints SVG images with a light color scheme even on a dark card.
// Keep its native frame canvas until the image can match the host. This is
// only a presentation choice. The render origin independently checks access.
func (ro *Router) galleryImageEligibility(r *http.Request) func(string) bool {
	ua := r.UserAgent()
	if strings.Contains(ua, "AppleWebKit/") && !strings.Contains(ua, "Chrome/") && !strings.Contains(ua, "Chromium/") {
		return nil
	}
	return ro.widgetImages.Eligible
}

// openGalleryWidget refreshes the short-lived render credential when an
// offscreen gallery widget is brought back. Its iframe remains sandboxed and
// the final document is still served exclusively by the render origin.
func (ro *Router) openGalleryWidget(w http.ResponseWriter, r *http.Request) {
	if !trustedFrameRefresh(w, r) {
		return
	}
	id := urlParamID(r, "artifactID")
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), id)
	if !ro.widgetAvailable(w, r, a, err) {
		return
	}
	ro.refreshWidget(w, r, a, ro.renderURLs(r))
}

func (ro *Router) widgetAvailable(w http.ResponseWriter, r *http.Request, a *store.Artifact, err error) bool {
	w.Header().Set("Cache-Control", "no-store")
	partial := r.Header.Get("HX-Request") == "true"
	switch {
	case err != nil && partial:
		fragmentServerError(w, r, "gallery widget lookup", err)
	case err != nil:
		serverError(w, r, "gallery widget lookup", err)
	case a == nil && partial:
		fragmentNotFound(w, r)
	case a == nil:
		ro.notFound(w, r)
	default:
		return true
	}
	return false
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
	// An image error may mean that a live or protected widget replaced it.
	// Return the server-selected frame and its sandbox together. The image
	// path is disabled for this retry, so decode errors cannot loop.
	if r.Header.Get("HX-Request") == "true" {
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if view.URL != "" {
			view.ReloadURL = r.URL.Path
		}
		fragment, err := renderPage(requestLocale(r), "cardWidget", view)
		if err != nil {
			fragmentServerError(w, r, "gallery widget fallback", err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, fragment)
		return
	}
	if view.Wrapped {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", widgetFramePolicy(view.URL)+"; frame-ancestors 'self'")
		_, _ = io.WriteString(w, view.FrameDocument(requestLocale(r)))
		return
	}
	if view.URL == "" {
		// A removed widget still follows the ordinary render-origin 404.
		view.URL = urls.widget(a.ID)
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
	if !ro.widgetAvailable(w, r, a, err) {
		return
	}
	ro.refreshWidget(w, r, a, urls.ownedBy(a.OwnerID))
}
