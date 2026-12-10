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

	// DefaultLook is the built-in fallback when neither the artifact nor
	// its owner's library names a look.
	DefaultLook = store.LookFolio
)

//go:embed vocabulary.css
var vocabulary string

//go:embed folio.css
var folio string

//go:embed studio.css
var studio string

// Looks lists the canonical look names in preference order.
func Looks() []string { return []string{LookFolio, LookStudio} }

// NormalizeLook reduces a stored look to its canonical value. Empty and
// unknown values inherit (""), so callers never have to pre-validate what
// the settings surface persisted.
func NormalizeLook(look string) string {
	switch strings.ToLower(strings.TrimSpace(look)) {
	case LookFolio:
		return LookFolio
	case LookStudio:
		return LookStudio
	default:
		return ""
	}
}

// Styles returns the raw scoped CSS for the chosen look: the structural
// stylesheet plus that look's token values, after the same normalization
// stored settings go through. Empty or unknown resolves to DefaultLook,
// so the transform never has to pre-validate owner or artifact settings.
func Styles(look string) string {
	if NormalizeLook(look) == LookStudio {
		return vocabulary + studio
	}
	return vocabulary + folio
}
