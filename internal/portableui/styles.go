// Package portableui styles opt-in artifact markup for live and offline use.
package portableui

import (
	_ "embed"
	"strings"

	"github.com/momja/Exhibit/internal/store"
)

const (
	// Class is the exact opt-in HTML class. It may sit on any element —
	// the artifact root, a section, the widget's figure — and marks the
	// subtree the design system may style. Unknown version classes pass
	// through untouched, so only this string activates the vocabulary.
	Class = "exhibit-ui-v1"

	// LookFolio and LookStudio are the canonical stored look values: warm
	// paper and editorial type, cool neutrals and compact sans. They alias
	// the store constants so the vocabulary, the settings validation and
	// the render resolution cannot drift apart; compare with ==, not with
	// a second copy of the literal.
	LookFolio  = store.LookFolio
	LookStudio = store.LookStudio

	// LookGrove, LookTide, LookKiln and LookIris are the further canonical
	// stored look values: botanical forest green with a humanist serif
	// display, coastal blue-green in a clean sans, fired terracotta with an
	// editorial serif display, and violet with a monospaced display. They alias
	// the store constants so the vocabulary, the settings validation and the
	// render resolution cannot drift apart; compare with ==, not with a second
	// copy of the literal.
	LookGrove = store.LookGrove
	LookTide  = store.LookTide
	LookKiln  = store.LookKiln
	LookIris  = store.LookIris

	// DefaultLook is the built-in fallback when neither the artifact nor
	// its owner's library names a look.
	DefaultLook = store.LookFolio

	// previewClass is the Settings thumbnail scope. PreviewStyles scopes
	// each look's tokens under
	// .theme-preview-document[data-gallery-theme="<look>"], so a thumbnail
	// paints the artifact palette without the opt-in class and without the
	// vocabulary's layout.
	previewClass = "theme-preview-document"
)

//go:embed vocabulary.css
var vocabulary string

//go:embed folio.css
var folio string

//go:embed studio.css
var studio string

//go:embed grove.css
var grove string

//go:embed tide.css
var tide string

//go:embed kiln.css
var kiln string

//go:embed iris.css
var iris string

// Looks lists the canonical look names in preference order. It delegates to
// the store so the vocabulary, the settings validation and the render
// resolution share one list and cannot drift apart.
func Looks() []string { return store.Looks() }

// NormalizeLook reduces a stored look to its canonical value: trim and
// lowercase, then accept what the store accepts. Empty and unknown values
// inherit (""), so callers never have to pre-validate what the settings
// surface persisted, and new looks need no change here.
func NormalizeLook(look string) string {
	if v := strings.ToLower(strings.TrimSpace(look)); store.ValidLook(v) {
		return v
	}
	return ""
}

// lookTokens returns the raw scoped token palette for the chosen look: that
// look's values after the same normalization stored settings go through.
// Empty or unknown resolves to DefaultLook.
func lookTokens(look string) string {
	switch NormalizeLook(look) {
	case LookStudio:
		return studio
	case LookGrove:
		return grove
	case LookTide:
		return tide
	case LookKiln:
		return kiln
	case LookIris:
		return iris
	default:
		return folio
	}
}

// Styles returns the raw scoped CSS for the chosen look: the structural
// stylesheet plus that look's token values, after the same normalization
// stored settings go through. Empty or unknown resolves to DefaultLook, so
// the transform never has to pre-validate owner or artifact settings.
func Styles(look string) string {
	return vocabulary + lookTokens(look)
}

// PreviewStyles emits the per-look token palettes for the Settings library
// thumbnails: each look's actual palette with the opt-in selector replaced by
// .theme-preview-document[data-gallery-theme="<look>"], light scheme first
// and the OS dark preference retained. The vocabulary (layout, rhythm) is
// excluded, so the sheet carries color and type only and never restyles the
// page around a thumbnail. The result is trusted CSS the caller embeds with
// template.CSS: no inline per-card styles and no extra fetch per thumbnail.
func PreviewStyles() string {
	var out strings.Builder
	for _, look := range Looks() {
		selector := "." + previewClass + `[data-gallery-theme="` + look + `"]`
		out.WriteString(strings.ReplaceAll(lookTokens(look), ":where(.exhibit-ui-v1)", selector))
		out.WriteByte('\n')
	}
	return out.String()
}
