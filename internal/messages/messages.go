// Package messages serves first-party product copy from the embedded catalogs.
//
// Every lookup names the locale it is for. Jigsmith ships one catalog, US
// English, so today every caller passes EnglishUS (request handlers through
// one seam that will later read a preference). A message is a whole sentence
// with named placeholders, {title}; callers pass values as name/value pairs and
// never assemble a sentence from pieces, so a translation can reorder them.
// Every entry is an object carrying a "description" for its translator: who
// reads the message, where, and what each value is. A single message is
// {"message": …, "description": …}. A message whose wording depends on a
// number is a plural entry, CLDR forms ({"one": …, "other": …, "description":
// …}) chosen from the "count" value by the locale's plural rules. An exact
// value, "=0", takes precedence over the forms, as in ICU MessageFormat.
package messages

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"strconv"
	"strings"

	"golang.org/x/text/feature/plural"
	"golang.org/x/text/language"
)

// Locale is a BCP 47 language tag naming the catalog and the formatting rules
// a message is rendered with.
type Locale string

// EnglishUS is the only locale Jigsmith ships today.
const EnglishUS Locale = "en-US"

// CountArg is the value name a plural entry selects its form from.
const CountArg = "count"

//go:embed en.*.json
var files embed.FS

// entry is one catalog value: a single message, or the plural forms of one,
// with the description a translator reads beside it.
type entry struct {
	text        string
	forms       map[plural.Form]string
	exact       map[int64]string
	description string
}

var pluralForms = map[string]plural.Form{
	"zero": plural.Zero, "one": plural.One, "two": plural.Two,
	"few": plural.Few, "many": plural.Many, "other": plural.Other,
}

func (e *entry) UnmarshalJSON(data []byte) error {
	var fields map[string]string
	if err := json.Unmarshal(data, &fields); err != nil {
		return fmt.Errorf(`an entry is {"message", "description"} or an object of plural forms with a "description": %w`, err)
	}
	e.description = fields["description"]
	delete(fields, "description")
	if message, ok := fields["message"]; ok {
		if len(fields) != 1 {
			return fmt.Errorf("an entry with a \"message\" has no plural forms")
		}
		e.text = message
		return nil
	}
	if _, ok := fields["other"]; !ok {
		return fmt.Errorf("an entry has a \"message\" or a plural \"other\" form")
	}
	e.forms = make(map[plural.Form]string, len(fields))
	for name, message := range fields {
		if strings.HasPrefix(name, "=") {
			n, err := strconv.ParseInt(name[1:], 10, 64)
			if err != nil {
				return fmt.Errorf("plural exact match %q is not an integer", name)
			}
			if e.exact == nil {
				e.exact = map[int64]string{}
			}
			e.exact[n] = message
			continue
		}
		form, ok := pluralForms[name]
		if !ok {
			return fmt.Errorf("unknown plural form %q", name)
		}
		e.forms[form] = message
	}
	return nil
}

var english = loadCatalog("en.")

func loadCatalog(prefix string) map[string]entry {
	entries, err := files.ReadDir(".")
	if err != nil {
		panic(err)
	}
	catalog := make(map[string]entry)
	for _, file := range entries {
		if !strings.HasPrefix(file.Name(), prefix) {
			continue
		}
		data, err := files.ReadFile(file.Name())
		if err != nil {
			panic(err)
		}
		var messages map[string]entry
		if err := json.Unmarshal(data, &messages); err != nil {
			panic(fmt.Errorf("read message catalog %s: %w", file.Name(), err))
		}
		for key, message := range messages {
			if _, exists := catalog[key]; exists {
				panic(fmt.Errorf("duplicate message key %q in %s", key, file.Name()))
			}
			catalog[key] = message
		}
	}
	return catalog
}

// catalog returns the messages for a locale. Every locale reads English until
// a translation exists, so an untranslated tag still renders.
func (l Locale) catalog() map[string]entry { return english }

func (l Locale) tag() language.Tag {
	tag, err := language.Parse(string(l))
	if err != nil {
		return language.AmericanEnglish
	}
	return tag
}

// Text returns a message as plain text. args are name/value pairs filling the
// message's {name} placeholders. An unknown key renders as the key itself, so
// a missing entry is visible on the page instead of failing the request; the
// catalog tests keep every key a caller names present.
func Text(loc Locale, key string, args ...any) string {
	return render(loc, key, args, func(s string) string { return s }, displayValue)
}

// HTML returns a message as markup for a template. The message text and
// string values are escaped; a template.HTML value, such as the result of a
// template's tag helper, is inserted as it is. It lets a sentence wrap one of
// its values in markup without splitting the sentence around it.
//
// The message text itself may emphasize words or break a line with the bare
// tags in emphasisTags, so a translator decides which of their words carry the
// emphasis. Every other character of the text is escaped.
func HTML(loc Locale, key string, args ...any) template.HTML {
	return template.HTML(render(loc, key, args, escapeRichText, func(loc Locale, value any) string {
		if markup, ok := value.(template.HTML); ok {
			return string(markup)
		}
		return template.HTMLEscapeString(displayValue(loc, value))
	}))
}

func render(loc Locale, key string, args []any, text func(string) string, value func(Locale, any) string) string {
	values := pairs(key, args)
	message, ok := lookup(loc, key, values)
	if !ok {
		return text(key)
	}
	var out strings.Builder
	for _, part := range parse(message) {
		if part.name == "" {
			out.WriteString(text(part.text))
			continue
		}
		v, ok := values[part.name]
		if !ok {
			out.WriteString(text("{" + part.name + "}"))
			continue
		}
		if part.name == CountArg {
			if n, isNumber := integer(v); isNumber {
				out.WriteString(text(Number(loc, n)))
				continue
			}
		}
		out.WriteString(value(loc, v))
	}
	return out.String()
}

func pairs(key string, args []any) map[string]any {
	if len(args)%2 != 0 {
		panic(fmt.Errorf("message %q: values must be name/value pairs", key))
	}
	values := make(map[string]any, len(args)/2)
	for i := 0; i < len(args); i += 2 {
		name, ok := args[i].(string)
		if !ok {
			panic(fmt.Errorf("message %q: value name %v is not a string", key, args[i]))
		}
		values[name] = args[i+1]
	}
	return values
}

func lookup(loc Locale, key string, values map[string]any) (string, bool) {
	e, ok := loc.catalog()[key]
	if !ok {
		return "", false
	}
	if e.forms == nil {
		return e.text, true
	}
	n, isNumber := integer(values[CountArg])
	if !isNumber {
		panic(fmt.Errorf("plural message %q needs an integer %q value", key, CountArg))
	}
	if message, ok := e.exact[n]; ok {
		return message, true
	}
	if message, ok := e.forms[pluralForm(loc, n)]; ok {
		return message, true
	}
	return e.forms[plural.Other], true
}

func pluralForm(loc Locale, n int64) plural.Form {
	if n < 0 {
		n = -n
	}
	// i is the integer digits, and v=w=f=t=0 for a whole number.
	return plural.Cardinal.MatchPlural(loc.tag(), int(n), 0, 0, 0, 0)
}

func integer(v any) (int64, bool) {
	switch n := v.(type) {
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint:
		return int64(n), true
	case uint32:
		return int64(n), true
	case uint64:
		return int64(n), true
	}
	return 0, false
}

func displayValue(loc Locale, value any) string {
	switch v := value.(type) {
	case string:
		return v
	case template.HTML:
		return string(v)
	case fmt.Stringer:
		return v.String()
	case error:
		return v.Error()
	}
	return fmt.Sprint(value)
}

// part is a run of literal text, or one {name} placeholder.
type part struct{ text, name string }

// parse splits a message into literal text and placeholders. A placeholder is
// {name} with name made of letters, digits and underscores; any other brace is
// literal text.
func parse(message string) []part {
	var parts []part
	for len(message) > 0 {
		open := strings.IndexByte(message, '{')
		if open < 0 {
			break
		}
		end := strings.IndexByte(message[open:], '}')
		if end < 0 {
			break
		}
		name := message[open+1 : open+end]
		if !validName(name) {
			parts = append(parts, part{text: message[:open+1]})
			message = message[open+1:]
			continue
		}
		if open > 0 {
			parts = append(parts, part{text: message[:open]})
		}
		parts = append(parts, part{name: name})
		message = message[open+end+1:]
	}
	if message != "" {
		parts = append(parts, part{text: message})
	}
	return parts
}

func validName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// Placeholders returns the placeholder names each form of a message uses, for
// the catalog tests. ok is false when the key does not exist.
func Placeholders(key string) (names map[string]bool, isPlural, ok bool) {
	e, ok := english[key]
	if !ok {
		return nil, false, false
	}
	names = map[string]bool{}
	for _, message := range e.messages() {
		for _, p := range parse(message) {
			if p.name != "" {
				names[p.name] = true
			}
		}
	}
	return names, e.forms != nil, true
}

// Keys returns every key in the shipped catalog, for the catalog tests.
func Keys() []string {
	keys := make([]string, 0, len(english))
	for key := range english {
		keys = append(keys, key)
	}
	return keys
}

// messages returns every wording of an entry.
func (e entry) messages() []string {
	if e.forms == nil {
		return []string{e.text}
	}
	var all []string
	for _, message := range e.forms {
		all = append(all, message)
	}
	for _, message := range e.exact {
		all = append(all, message)
	}
	return all
}

// emphasisTags are the only markup a message's own text may contain. They take
// no attributes, so a message can shape its words and do nothing else.
var emphasisTags = []string{"<em>", "</em>", "<strong>", "</strong>", "<br>"}

// HasMarkup reports whether a message's text uses emphasisTags, so the catalog
// tests can require it be rendered with HTML.
func HasMarkup(key string) bool {
	e, ok := english[key]
	if !ok {
		return false
	}
	for _, message := range e.messages() {
		for _, tag := range emphasisTags {
			if strings.Contains(message, tag) {
				return true
			}
		}
	}
	return false
}

func escapeRichText(text string) string {
	escaped := template.HTMLEscapeString(text)
	for _, tag := range emphasisTags {
		escaped = strings.ReplaceAll(escaped, template.HTMLEscapeString(tag), tag)
	}
	return escaped
}
