package api

import (
	"net/http"
	"strings"

	"github.com/momja/Exhibit/internal/portableui"
	"github.com/momja/Exhibit/internal/store"
)

type themeChoice struct {
	ID     string
	Name   string
	Chrome portableui.ChromeColors
}

// Template choices use the same canonical IDs accepted by storage and export.
func themeChoices() []themeChoice {
	var choices []themeChoice
	for _, id := range store.Looks() {
		choices = append(choices, themeChoice{ID: id, Name: themeName(id), Chrome: portableui.Chrome(id)})
	}
	return choices
}

func themeName(id string) string {
	if id == "" {
		return ""
	}
	return strings.ToUpper(id[:1]) + id[1:]
}

// libraryTheme returns the signed-in viewer's theme for account pages.
func (ro *Router) libraryTheme(r *http.Request) (string, error) {
	look, err := ro.stores.artifacts.GetLibraryLook(r.Context(), store.OwnerID(ownerIDFromCtx(r.Context())))
	return store.ResolveLook("", look), err
}
