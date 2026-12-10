// Browser gallery appearance pilot (mct-4egj): Folio vs Studio.
//
// The viewer's choice is a per-browser preference, independent of owner
// storage (an artifact owner's look settings live beside the artifact and a
// different agent owns them). It persists in a host-only cookie the server
// reads on every gallery and Settings render, so the first paint already
// carries the theme and there is no flash of the default. The Settings page
// owns the only control; gallery pages only render the result.
package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

// galleryThemeCookieName persists the viewer's gallery appearance. Host-only
// (no Domain, so it is never sent to the render origin where artifact code
// runs), Lax, and readable by page script so the Settings control can echo a
// choice instantly; it identifies nobody and authorizes nothing.
const galleryThemeCookieName = "exhibit_gallery_theme"

// galleryThemeCookieTTL is a year: "this browser looks like this" has no
// natural end, and re-choosing after an expiry would be a mystery default.
const galleryThemeCookieTTL = 365 * 24 * time.Hour

// galleryTheme is the viewer's gallery appearance. The zero value is
// meaningless — every read goes through parseGalleryTheme, which folds
// unknown and absent to Folio — so templates take the string and compare it
// to the two canonical values.
type galleryTheme string

const (
	galleryThemeFolio  galleryTheme = "folio"
	galleryThemeStudio galleryTheme = "studio"
)

// parseGalleryTheme reads the viewer's appearance from the request. Absent,
// empty, or anything but the two canonical values is Folio: the pilot's
// default must be what a browser without the cookie already renders, and an
// attacker-influenced Cookie header must never select a stylesheet that does
// not exist.
func parseGalleryTheme(r *http.Request) galleryTheme {
	c, err := r.Cookie(galleryThemeCookieName)
	if err != nil || c == nil {
		return galleryThemeFolio
	}
	switch galleryTheme(strings.ToLower(strings.TrimSpace(c.Value))) {
	case galleryThemeStudio:
		return galleryThemeStudio
	default:
		return galleryThemeFolio
	}
}

// setGalleryThemeCookie writes the viewer's appearance. It is deliberately
// not setCookie: that helper marks cookies HttpOnly for credentials, and
// this one must stay readable to the Settings control and the head prepaint
// script. Same host-only shape otherwise (no Domain, Path=/, Lax, Secure on
// https), because the value travels on every app-origin request.
func (ro *Router) setGalleryThemeCookie(w http.ResponseWriter, theme galleryTheme) {
	http.SetCookie(w, &http.Cookie{
		Name:     galleryThemeCookieName,
		Value:    string(theme),
		Path:     "/",
		MaxAge:   int(galleryThemeCookieTTL.Seconds()),
		Secure:   ro.cookieSecure(),
		SameSite: http.SameSiteLaxMode,
	})
}

// galleryThemeRequest is the Settings control's payload. Only the two
// canonical values; anything else is a 400 rather than a fallback, so a
// client typo surfaces instead of silently storing Folio.
type galleryThemeRequest struct {
	Theme string `json:"theme"`
}

// setGalleryTheme stores the viewer's appearance choice. It writes no store
// row and confers no authority — the cookie is a preference, not a
// credential — but it lives behind auth like every other Settings mutation,
// because only a viewer the page group resolved may reach the control that
// spends it. A themed gallery page without a session still renders: it reads
// the cookie parseGalleryTheme already found.
func (ro *Router) setGalleryTheme(w http.ResponseWriter, r *http.Request) {
	var theme galleryTheme
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "invalid form", http.StatusBadRequest)
			return
		}
		theme = galleryTheme(strings.ToLower(strings.TrimSpace(r.FormValue("theme"))))
	} else {
		var body galleryThemeRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "theme must be \"folio\" or \"studio\"", http.StatusBadRequest)
			return
		}
		theme = galleryTheme(strings.ToLower(strings.TrimSpace(body.Theme)))
	}
	if theme != galleryThemeFolio && theme != galleryThemeStudio {
		http.Error(w, "theme must be \"folio\" or \"studio\"", http.StatusBadRequest)
		return
	}
	ro.setGalleryThemeCookie(w, theme)
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
