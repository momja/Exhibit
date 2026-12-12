package agenteval

import (
	"regexp"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// document is an artifact's source taken apart into the pieces the checks
// read: its stylesheets as rules, its scripts, and its markup facts.
type document struct {
	Source       string
	HasDoctype   bool
	Title        string
	Meta         map[string]string // name (lowercased) → content
	Rules        []cssRule         // from every <style> element
	InlineStyles []string          // style="" attribute values
	Scripts      string            // every inline script, concatenated
	// ExternalRefs are URLs the document loads code or styles from:
	// <script src>, <link rel=stylesheet|modulepreload href>, and ES module
	// import specifiers in inline scripts.
	ExternalRefs []string
	ElementCount int
}

// cssRule is one block of declarations with its selector and the at-rules
// enclosing it (outermost first), e.g. ["@media (prefers-color-scheme: dark)"].
type cssRule struct {
	Selector string
	AtRules  []string
	Decls    []cssDecl
}

type cssDecl struct{ Prop, Value string }

var importSpecifier = regexp.MustCompile(`(?:\bfrom\s*|\bimport\s*\(?\s*)["'](https?://[^"']+)["']`)

func parseDocument(source string) *document {
	d := &document{Source: source, Meta: map[string]string{}}
	head := strings.ToLower(strings.TrimSpace(source))
	d.HasDoctype = strings.HasPrefix(head, "<!doctype html")
	root, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return d
	}
	var styles, scripts strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode {
			d.ElementCount++
			if v, ok := attr(n, "style"); ok && strings.TrimSpace(v) != "" {
				d.InlineStyles = append(d.InlineStyles, v)
			}
			switch n.DataAtom {
			case atom.Title:
				if d.Title == "" {
					d.Title = strings.TrimSpace(textOf(n))
				}
			case atom.Meta:
				name, _ := attr(n, "name")
				content, _ := attr(n, "content")
				if name != "" {
					d.Meta[strings.ToLower(name)] = content
				}
			case atom.Style:
				styles.WriteString(textOf(n))
				styles.WriteString("\n")
			case atom.Script:
				if src, ok := attr(n, "src"); ok {
					d.ExternalRefs = append(d.ExternalRefs, src)
				} else {
					scripts.WriteString(textOf(n))
					scripts.WriteString("\n")
				}
			case atom.Link:
				rel, _ := attr(n, "rel")
				href, _ := attr(n, "href")
				rel = strings.ToLower(rel)
				if href != "" && (strings.Contains(rel, "stylesheet") || strings.Contains(rel, "modulepreload")) {
					d.ExternalRefs = append(d.ExternalRefs, href)
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(root)
	d.Rules = parseCSS(styles.String())
	d.Scripts = scripts.String()
	for _, m := range importSpecifier.FindAllStringSubmatch(d.Scripts, -1) {
		d.ExternalRefs = append(d.ExternalRefs, m[1])
	}
	return d
}

func attr(n *html.Node, key string) (string, bool) {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val, true
		}
	}
	return "", false
}

func textOf(n *html.Node) string {
	var b strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == html.TextNode {
			b.WriteString(c.Data)
		} else {
			b.WriteString(textOf(c))
		}
	}
	return b.String()
}

var cssComment = regexp.MustCompile(`(?s)/\*.*?\*/`)

// parseCSS is a small block parser, enough for metrics: it tracks brace
// nesting so a selector is never mistaken for a declaration, and records the
// at-rules a block sits inside. It is not a conforming CSS parser and does not
// need to be — a misparse costs a metric, never a crash.
func parseCSS(css string) []cssRule {
	css = cssComment.ReplaceAllString(css, "")
	var rules []cssRule
	var stack []string // preludes of the open blocks
	start := 0
	for i := 0; i < len(css); i++ {
		switch css[i] {
		case '{':
			stack = append(stack, strings.TrimSpace(css[start:i]))
			start = i + 1
		case '}':
			body := css[start:i]
			start = i + 1
			if len(stack) == 0 {
				continue
			}
			prelude := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if strings.HasPrefix(prelude, "@") && !strings.HasPrefix(prelude, "@font-face") && !strings.HasPrefix(prelude, "@page") {
				continue // an at-rule's own body holds rules, already recorded
			}
			rule := cssRule{Selector: prelude}
			for _, p := range stack {
				if strings.HasPrefix(p, "@") {
					rule.AtRules = append(rule.AtRules, p)
				}
			}
			rule.Decls = parseDecls(body)
			rules = append(rules, rule)
		case ';':
			// At the top level a semicolon ends a statement at-rule such as
			// @import, which has no block and must not prefix the next selector.
			if len(stack) == 0 {
				start = i + 1
			}
		}
	}
	return rules
}

// parseDecls splits a block body into declarations. Nested blocks (CSS
// nesting) have already been cut out by the caller's brace tracking, so what
// remains between semicolons is a declaration or leftover selector text.
func parseDecls(body string) []cssDecl {
	var out []cssDecl
	for _, part := range strings.Split(body, ";") {
		prop, value, ok := strings.Cut(part, ":")
		if !ok {
			continue
		}
		prop = strings.ToLower(strings.TrimSpace(prop))
		value = strings.TrimSpace(value)
		if prop == "" || value == "" || strings.ContainsAny(prop, " \n\t>+~.#[") {
			continue
		}
		out = append(out, cssDecl{Prop: prop, Value: value})
	}
	return out
}

// allDecls is every declaration in the document: stylesheet rules, then
// inline style attributes, the latter tagged with an empty selector.
func (d *document) allDecls() []cssDecl {
	var out []cssDecl
	for _, r := range d.Rules {
		out = append(out, r.Decls...)
	}
	for _, s := range d.InlineStyles {
		out = append(out, parseDecls(s)...)
	}
	return out
}
