package api

import (
	"embed"
	"fmt"
	"html/template"
	"net/http"
	"strings"
	"sync"

	"github.com/momja/Jigsmith/internal/color"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/portableui"
)

// templatesFS carries the gallery page templates in the binary. Unlike the
// build-time assets tree (assets.go), these are committed source: they are
// authored HTML, not generated output.
//
//go:embed templates
var templatesFS embed.FS

// basePageTemplates is the parsed set of app-shell page templates (gallery
// index, artifact detail, artifact edit) plus their shared partials.
// html/template's contextual auto-escaping covers every interpolation — titles
// and tag names in markup, per-request values (token, artifact id, allowlist)
// in the inline JS bootstrap — so no hand escaping is needed in the templates.
//
// Templates name embedded files with {{asset "gallery/index.js"}}, which
// yields the cacheable, build-versioned URL (assets.go). Copy comes from the
// message catalogs through {{msg}} and {{msgHTML}}, which pageTemplatesFor
// binds to one locale; the base set is only cloned, never executed.
var basePageTemplates = template.Must(template.New("").Funcs(template.FuncMap{
	"asset":               assetURL,
	"connectionIconAsset": connectionIconAsset,
	"themeChrome":         portableui.Chrome,
	"inlineSVG":           inlineSVG,
	"agentMarkdown":       agentMarkdown,
	"tagColors":           newTagColorPickerView,
	"tag":                 htmlTag,
	"helpTip":             newHelpTipView,
	"helpTipPoint":        newHelpTipPoint,
	"helpTipButton":       newHelpTipButtonView,
}).Funcs(template.FuncMap{
	// Parsing needs only the names; pageTemplatesFor binds them to a locale.
	"lang":          func() messages.Locale { return "" },
	"tagColorName":  func(string) string { return "" },
	"themeChoices":  func() []themeChoice { return nil },
	"themeName":     func(string) string { return "" },
	"number":        func(any) (string, error) { return "", nil },
	"loginHeadline": func() loginHeadlineView { return loginHeadlineView{} },
	"msg":           func(string, ...any) string { return "" },
	"msgHTML":       func(string, ...any) template.HTML { return "" },
	"render":        func(string, any) (template.HTML, error) { return "", nil },
}).ParseFS(templatesFS, "templates/*.tmpl"))

// localeFuncs are the template functions that depend on the page's locale.
func localeFuncs(loc messages.Locale) template.FuncMap {
	return template.FuncMap{
		"lang": func() messages.Locale { return loc },
		"tagColorName": func(hex string) string {
			return color.PresetName(loc, hex)
		},
		"themeChoices": func() []themeChoice { return themeChoices(loc) },
		"themeName":    func(id string) string { return themeName(loc, id) },
		// number formats a displayed quantity, such as a byte or call count.
		"number": func(n any) (string, error) { return numberText(loc, n) },
		// loginHeadline is the sign-in headline and its word carousel.
		"loginHeadline": func() loginHeadlineView { return newLoginHeadline(loc) },
		"msg": func(key string, args ...any) string {
			return messages.Text(loc, key, args...)
		},
		"msgHTML": func(key string, args ...any) template.HTML {
			return messages.HTML(loc, key, args...)
		},
		// render executes a named partial into a value for msgHTML, for a
		// placeholder whose markup is more than one tag (the sign-in
		// headline's word carousel).
		"render": func(name string, data any) (template.HTML, error) {
			markup, err := renderPage(loc, name, data)
			return template.HTML(markup), err
		},
	}
}

// numberText formats an integer quantity in a locale, whatever its integer
// type, so templates need not convert counts before showing them.
func numberText(loc messages.Locale, n any) (string, error) {
	switch v := n.(type) {
	case int:
		return messages.Number(loc, int64(v)), nil
	case int64:
		return messages.Number(loc, v), nil
	}
	return "", fmt.Errorf("number: %T is not an int or int64", n)
}

var localizedPageTemplates sync.Map // messages.Locale → *template.Template

// pageTemplatesFor returns the page templates bound to one locale.
func pageTemplatesFor(loc messages.Locale) *template.Template {
	if t, ok := localizedPageTemplates.Load(loc); ok {
		return t.(*template.Template)
	}
	t := template.Must(basePageTemplates.Clone()).Funcs(localeFuncs(loc))
	actual, _ := localizedPageTemplates.LoadOrStore(loc, t)
	return actual.(*template.Template)
}

// renderPage executes one of the named page templates to a string in a locale.
func renderPage(loc messages.Locale, name string, data any) (string, error) {
	var b strings.Builder
	if err := pageTemplatesFor(loc).ExecuteTemplate(&b, name, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

// requestLocale is the locale a request's copy is rendered in. Jigsmith ships
// US English only, so it is always EnglishUS; this is the one place a language
// preference will be read from when a translation exists.
func requestLocale(*http.Request) messages.Locale { return messages.EnglishUS }

// inlineTags are the elements a message may wrap one of its values in.
var inlineTags = map[string]bool{"strong": true, "em": true, "b": true, "code": true, "span": true, "a": true, "time": true, "kbd": true, "small": true, "i": true, "bdi": true}

// htmlTag wraps content in one inline element for msgHTML, so a sentence can
// put markup around a value without being split around it:
//
//	{{msgHTML "key" "title" (tag "strong" .Title)}}
//	{{msgHTML "key" "name" (tag "strong" "" "id" "tag-delete-name")}}
//
// content is escaped unless it is already template.HTML. attrs are name/value
// pairs; values are escaped, and an href must be a same-origin path or a
// fragment, since it does not pass through html/template's URL filtering.
func htmlTag(name string, content any, attrs ...string) (template.HTML, error) {
	if !inlineTags[name] {
		return "", fmt.Errorf("tag: %q is not an inline element messages may use", name)
	}
	if len(attrs)%2 != 0 {
		return "", fmt.Errorf("tag %s: attributes must be name/value pairs", name)
	}
	var b strings.Builder
	b.WriteString("<" + name)
	for i := 0; i < len(attrs); i += 2 {
		attr, value := attrs[i], attrs[i+1]
		if !safeAttribute(attr) {
			return "", fmt.Errorf("tag %s: attribute %q is not allowed", name, attr)
		}
		if attr == "href" && !(strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "//") || strings.HasPrefix(value, "#")) {
			return "", fmt.Errorf("tag %s: href %q must be a same-origin path", name, value)
		}
		b.WriteString(" " + attr + `="` + template.HTMLEscapeString(value) + `"`)
	}
	b.WriteString(">")
	switch c := content.(type) {
	case template.HTML:
		b.WriteString(string(c))
	case string:
		b.WriteString(template.HTMLEscapeString(c))
	default:
		b.WriteString(template.HTMLEscapeString(fmt.Sprint(c)))
	}
	b.WriteString("</" + name + ">")
	return template.HTML(b.String()), nil
}

func safeAttribute(name string) bool {
	switch name {
	case "id", "class", "href", "datetime", "title", "hidden":
		return true
	}
	if strings.HasPrefix(name, "data-") || strings.HasPrefix(name, "aria-") {
		rest := name[5:]
		for _, r := range rest {
			if !(r == '-' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9') {
				return false
			}
		}
		return rest != ""
	}
	return false
}
