package api

import (
	"strings"

	"github.com/momja/Exhibit/internal/store"
)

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
