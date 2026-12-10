package api

import (
	"net/http"
	"strings"

	"github.com/momja/Exhibit/internal/store"
)

const galleryThemeCookieName = "exhibit_gallery_theme"

type galleryTheme string

type themeChoice struct {
	ID   string
	Name string
}

// Template choices use the same canonical IDs accepted by storage and export.
func themeChoices() []themeChoice {
	var choices []themeChoice
	for _, id := range store.Looks() {
		choices = append(choices, themeChoice{ID: id, Name: themeName(id)})
	}
	return choices
}

func themeName(id string) string {
	if id == "" {
		return ""
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

// Gallery appearance is local to the browser. The server sets the HTML
// attribute before first paint, independently of the artifact owner's look.
func parseGalleryTheme(r *http.Request) galleryTheme {
	cookie, err := r.Cookie(galleryThemeCookieName)
	if err != nil {
		return galleryTheme(store.LookFolio)
	}
	return galleryTheme(store.ResolveLook("", strings.ToLower(strings.TrimSpace(cookie.Value))))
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
	if choice.Theme == "" || !store.ValidLook(string(choice.Theme)) {
		writeError(w, http.StatusBadRequest, "unknown gallery theme")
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
