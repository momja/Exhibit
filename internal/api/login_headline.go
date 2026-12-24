package api

import (
	"html/template"
	"strings"

	"github.com/momja/Jigsmith/internal/messages"
)

// loginHeadlineView is the sign-in headline as its carousel draws it. Each
// variant is one whole message ("A space for your tools", "… your apps"), so
// a translation can make every word agree with the noun. The words all
// variants share stay still and the rest turns in the carousel: in English
// that is the noun alone, and a language whose possessive changes with the
// noun turns the possessive too.
type loginHeadlineView struct {
	// Lead is the still start of the headline, and Bridge its last word,
	// which is kept on one line with the carousel.
	Lead, Bridge template.HTML
	// Endings are what the carousel turns through, the resting one first.
	Endings []template.HTML
	// SizingText is the resting ending as plain text, which sizes the slot.
	SizingText string
}

func newLoginHeadline(loc messages.Locale) loginHeadlineView {
	variants := []string{
		string(messages.HTML(loc, "server.api.login.headlineTools")),
		string(messages.HTML(loc, "server.api.login.headlineApps")),
		string(messages.HTML(loc, "server.api.login.headlineArt")),
		string(messages.HTML(loc, "server.api.login.headlineGames")),
	}
	shared := sharedWords(variants)
	lead := variants[0][:shared]
	bridge := lastWordStart(lead)
	view := loginHeadlineView{Lead: template.HTML(lead[:bridge]), Bridge: template.HTML(lead[bridge:])}
	for _, variant := range variants {
		view.Endings = append(view.Endings, template.HTML(variant[shared:]))
	}
	view.SizingText = headlineText(variants[0][shared:])
	return view
}

// wordBoundaries are the offsets in a headline where a whole word starts
// outside any element: after whitespace, at markup depth zero. Messages may
// hold only <em>, <strong> and <br>, none with attributes.
func wordBoundaries(headline string) []int {
	var starts []int
	depth := 0
	for i := 0; i < len(headline); i++ {
		if depth == 0 && i > 0 && isSpace(headline[i-1]) && !isSpace(headline[i]) {
			starts = append(starts, i)
		}
		switch {
		case strings.HasPrefix(headline[i:], "<br>"):
			i += len("<br>") - 1
		case strings.HasPrefix(headline[i:], "</"):
			depth--
			i += strings.IndexByte(headline[i:], '>')
		case headline[i] == '<':
			depth++
			i += strings.IndexByte(headline[i:], '>')
		}
	}
	return starts
}

// sharedWords is the length of the longest run of whole words that starts
// every variant.
func sharedWords(variants []string) int {
	shared := 0
	for _, start := range wordBoundaries(variants[0]) {
		for _, variant := range variants[1:] {
			if !strings.HasPrefix(variant, variants[0][:start]) {
				return shared
			}
		}
		shared = start
	}
	return shared
}

// lastWordStart is where the last whole word of lead starts, or 0.
func lastWordStart(lead string) int {
	starts := wordBoundaries(lead)
	if len(starts) == 0 {
		return 0
	}
	return starts[len(starts)-1]
}

func headlineText(markup string) string {
	return strings.NewReplacer("<em>", "", "</em>", "", "<strong>", "", "</strong>", "", "<br>", " ").Replace(markup)
}

func isSpace(b byte) bool { return b == ' ' || b == '\n' || b == '\t' }
