package messages

import (
	"encoding/json"
	"regexp"
)

var scriptMessage = regexp.MustCompile(`__EXHIBIT_MESSAGE__\("([a-z0-9._-]+)"\)`)

// ExpandScript replaces message references in embedded JavaScript with JSON
// string literals. JSON escaping also makes them safe in inline script tags.
func ExpandScript(source string) string {
	return scriptMessage.ReplaceAllStringFunc(source, func(reference string) string {
		return ScriptLiteral(scriptMessage.FindStringSubmatch(reference)[1])
	})
}

// ScriptLiteral returns a message as a JSON-encoded JavaScript string literal.
func ScriptLiteral(key string) string {
	value, _ := json.Marshal(Text(key))
	return string(value)
}
