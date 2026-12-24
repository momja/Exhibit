package api

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/momja/Jigsmith/internal/messages"
)

// English shares everything but the noun, so the carousel turns the noun
// alone and "your" stays still beside it.
func TestLoginHeadlineTurnsOnlyWhatVariantsDoNotShare(t *testing.T) {
	view := newLoginHeadline(messages.EnglishUS)
	assert.Equal(t, `A space for<br> `, string(view.Lead))
	assert.Equal(t, `<em>your</em> `, string(view.Bridge))
	assert.Equal(t, []string{"tools", "apps", "art", "games"}, htmlStrings(view.Endings))
	assert.Equal(t, "tools", view.SizingText)
}

// A language whose possessive agrees with the noun cannot share it, so the
// possessive turns with the noun; the split never falls inside an element.
func TestLoginHeadlineSplitsOnWholeWords(t *testing.T) {
	variants := []string{
		"Un espace pour<br> <em>vos</em> outils",
		"Un espace pour<br> <em>vos</em> apps",
		"Un espace pour<br> <em>votre</em> art",
	}
	shared := sharedWords(variants)
	assert.Equal(t, "Un espace pour<br> ", variants[0][:shared])
	assert.Equal(t, "<em>votre</em> art", variants[2][shared:])
	assert.Equal(t, len("Un espace "), lastWordStart(variants[0][:shared]))
	assert.Equal(t, "vos outils", headlineText(variants[0][shared:]))
}

func htmlStrings[T ~string](values []T) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = string(v)
	}
	return out
}
