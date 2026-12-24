package api

import (
	"net/http"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/portableui"
	"github.com/momja/Jigsmith/internal/store"
)

type themeChoice struct {
	ID     string
	Name   string
	Chrome portableui.ChromeColors
}

// Template choices use the same canonical IDs accepted by storage and export.
func themeChoices(loc messages.Locale) []themeChoice {
	var choices []themeChoice
	for _, id := range store.Looks() {
		choices = append(choices, themeChoice{ID: id, Name: themeName(loc, id), Chrome: portableui.Chrome(id)})
	}
	return choices
}

// themeName names a theme for people. An empty ID, which follows the library,
// has no name of its own.
func themeName(loc messages.Locale, id string) string {
	switch id {
	case store.LookFolio:
		return messages.Text(loc, "server.api.themes.folio")
	case store.LookStudio:
		return messages.Text(loc, "server.api.themes.studio")
	case store.LookGrove:
		return messages.Text(loc, "server.api.themes.grove")
	case store.LookTide:
		return messages.Text(loc, "server.api.themes.tide")
	case store.LookKiln:
		return messages.Text(loc, "server.api.themes.kiln")
	case store.LookIris:
		return messages.Text(loc, "server.api.themes.iris")
	case store.LookNightshade:
		return messages.Text(loc, "server.api.themes.nightshade")
	}
	return id
}

// libraryTheme returns the signed-in viewer's theme for account pages.
func (ro *Router) libraryTheme(r *http.Request) (string, error) {
	look, err := ro.cfg.Store.GetLibraryLook(r.Context(), store.OwnerID(ownerIDFromCtx(r.Context())))
	return store.ResolveLook("", look), err
}
