package render

import (
	"io"
	"regexp"
	"strings"

	"github.com/tdewolff/parse/v2"
	"github.com/tdewolff/parse/v2/css"
	"golang.org/x/net/html"
)

// A frame propagates the html or body background to the entire viewport.
// An SVG only paints the element box. Accept styles that keep both boxes
// at the dimensions set by widgetBaseCSS. A different layout, an ambiguous
// cascade or document-relative sizing needs the real document instead.
func widgetImageScheme(doc *html.Node) (string, bool) {
	var styles imageStyles
	for n := range doc.Descendants() {
		for _, attr := range n.Attr {
			if rootLength.MatchString(attr.Val) {
				return "", false
			}
			// This lets the selector check rule out class and ID selectors
			// on the document elements, including siblings of body.
			if (n.Data == "html" || n.Data == "head" || n.Data == "body") && (attr.Key == "class" || attr.Key == "id") {
				return "", false
			}
			if attr.Key == "style" && !styles.accepts(attr.Val, n.Data, false) {
				return "", false
			}
		}
		if n.Type == html.TextNode && n.Parent.Data == "style" && !styles.accepts(n.Data, "", len(n.Parent.Attr) == 0) {
			return "", false
		}
	}
	if styles.scheme == "" {
		return "light", true
	}
	return styles.scheme, true
}

type imageStyles struct {
	scheme string
}

var rootLength = regexp.MustCompile(`(?i)[0-9.]r(em|ex|cap|ch|ic|lh)\b`)

// CSS parsing is a compatibility check. The response CSP and browser image
// mode enforce isolation even if the browser interprets CSS differently.
func (s *imageStyles) accepts(source, inlineElement string, unconditional bool) bool {
	if !localStyle(source) || rootLength.MatchString(source) || strings.Contains(strings.ToLower(source), ":scope") {
		return false
	}
	selector := inlineElement
	canvas := selector == "html" || selector == "body"
	depth := 0
	p := css.NewParser(parse.NewInputString(source), inlineElement != "")
	for {
		grammar, _, data := p.Next()
		switch grammar {
		case css.ErrorGrammar:
			return p.Err() == io.EOF
		case css.CommentGrammar, css.CustomPropertyGrammar, css.EndRulesetGrammar:
		case css.BeginAtRuleGrammar:
			if string(data) != "@media" && string(data) != "@supports" {
				return false
			}
			depth++
		case css.EndAtRuleGrammar:
			depth--
		case css.BeginRulesetGrammar:
			selector = cssText(p.Values())
			canvas = mayStyleCanvas(p.Values())
		case css.DeclarationGrammar:
			property := string(data)
			if property == "color-scheme" {
				// The backing rect needs one unconditional root scheme.
				if !unconditional || depth != 0 || s.scheme != "" || (selector != "html" && selector != ":root") {
					return false
				}
				s.scheme = strings.ToLower(cssText(p.Values()))
				if s.scheme != "light" && s.scheme != "dark" && s.scheme != "light dark" {
					return false
				}
			} else if canvas && !canvasDeclaration(selector, property, cssText(p.Values())) {
				return false
			}
		default:
			return false
		}
	}
}

func cssText(tokens []css.Token) string {
	var text strings.Builder
	for _, token := range tokens {
		text.Write(token.Data)
	}
	return text.String()
}

// Rules rooted in a class, ID or ordinary content element cannot select
// html or body. Treat other selectors conservatively, including universal
// selectors and pseudo-classes.
func mayStyleCanvas(tokens []css.Token) bool {
	first := true
	for _, token := range tokens {
		if first {
			switch token.TokenType {
			case css.IdentToken:
				switch strings.ToLower(string(token.Data)) {
				case "html", "head", "body":
					return true
				}
			case css.HashToken:
			default:
				if string(token.Data) != "." {
					return true
				}
			}
		}
		first = token.TokenType == css.CommaToken
	}
	return false
}

func canvasDeclaration(selector, property, value string) bool {
	switch property {
	case "background", "background-color", "color", "content", "z-index",
		"font", "font-size", "font-family", "font-weight", "font-style", "line-height",
		"letter-spacing", "white-space", "text-align", "text-transform", "-webkit-font-smoothing":
		return true
	case "padding", "padding-inline", "padding-block", "padding-left", "padding-right", "padding-top", "padding-bottom":
		return selector == "body" || value == "0"
	case "height", "width":
		return value == "100%"
	case "margin":
		return value == "0"
	case "box-sizing":
		return value == "border-box"
	case "position":
		return value == "relative" || value == "static"
	case "overflow":
		return value == "hidden"
	case "display":
		return value == "block" || value == "flex" || value == "grid"
	}
	return false
}

// localStyle has already excluded escapes. Leave quoted text and comments
// alone when mapping the document root to the only child of foreignObject.
// :where(html) adds no specificity, so this still weighs one pseudo-class.
var widgetStyleToken = regexp.MustCompile(`(?is)/\*.*?\*/|"[^"]*"|'[^']*'|:root\b`)

func widgetImageSelectors(css string) string {
	return widgetStyleToken.ReplaceAllStringFunc(css, func(token string) string {
		if strings.EqualFold(token, ":root") {
			return ":where(html):first-child"
		}
		return token
	})
}

// A compatibility check, not the network boundary. Let the frame handle
// resource references (including escaped CSS) under the artifact's policy.
func localStyle(css string) bool {
	css = strings.ToLower(css)
	return !strings.ContainsAny(css, `\`) && !strings.Contains(css, "url(") &&
		!strings.Contains(css, "@import") && !strings.Contains(css, "image-set(")
}
