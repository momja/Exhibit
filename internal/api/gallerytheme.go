package api

import (
	"net/http"
	"strings"
)

const galleryThemeCookieName = "exhibit_gallery_theme"

type galleryTheme string

const (
	galleryThemeFolio  galleryTheme = "folio"
	galleryThemeStudio galleryTheme = "studio"
)

// Gallery appearance is local to the browser. The server sets the HTML
// attribute before first paint, independently of the artifact owner's look.
func parseGalleryTheme(r *http.Request) galleryTheme {
	cookie, err := r.Cookie(galleryThemeCookieName)
	if err == nil && strings.EqualFold(strings.TrimSpace(cookie.Value), string(galleryThemeStudio)) {
		return galleryThemeStudio
	}
	return galleryThemeFolio
}

func (ro *Router) setGalleryTheme(w http.ResponseWriter, r *http.Request) {
	var choice struct {
		Theme galleryTheme `json:"theme"`
	}
	form := strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded")
	if form {
		if err := r.ParseForm(); err != nil {
			writeError(w, bodyReadStatus(err), "invalid form")
			return
		}
		choice.Theme = galleryTheme(r.PostForm.Get("theme"))
	} else if !decodeJSON(w, r, &choice) {
		return
	}
	if choice.Theme != galleryThemeStudio && choice.Theme != galleryThemeFolio {
		writeError(w, http.StatusBadRequest, "choose Folio or Studio")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: galleryThemeCookieName, Value: string(choice.Theme), Path: "/", MaxAge: 365 * 24 * 60 * 60,
		HttpOnly: true, Secure: ro.cookieSecure(), SameSite: http.SameSiteLaxMode,
	})
	if form {
		http.Redirect(w, r, "/settings", http.StatusSeeOther)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
