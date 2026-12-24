package messages

import (
	"encoding/json"
	"regexp"
	"strings"
)

var scriptMessage = regexp.MustCompile(`__JIGSMITH_MESSAGE__\("([a-zA-Z0-9._-]+)"\)`)

// scriptLocale is replaced with the locale's tag, for a script that writes a
// page of its own and must say which language it is in (`<html lang>`).
const scriptLocale = "__JIGSMITH_LANG__"

// ExpandScript replaces message references in embedded JavaScript with JSON
// string literals in the given locale. JSON escaping also makes them safe in
// inline script tags. Placeholders stay in the literal for the script to fill.
// A script receives one literal per key, so its messages are never plural
// entries; the catalog test holds them to that.
func ExpandScript(loc Locale, source string) string {
	source = strings.ReplaceAll(source, scriptLocale, string(loc))
	return scriptMessage.ReplaceAllStringFunc(source, func(reference string) string {
		return ScriptLiteral(loc, scriptMessage.FindStringSubmatch(reference)[1])
	})
}

// ScriptLiteral returns a message as a JSON-encoded JavaScript string literal,
// placeholders unfilled.
func ScriptLiteral(loc Locale, key string) string {
	message, ok := lookup(loc, key, nil)
	if !ok {
		message = key
	}
	value, _ := json.Marshal(message)
	return string(value)
}

// ScriptReferences returns the message keys a script names, for the catalog
// tests.
func ScriptReferences(source string) []string {
	var keys []string
	for _, match := range scriptMessage.FindAllStringSubmatch(source, -1) {
		keys = append(keys, match[1])
	}
	return keys
}
