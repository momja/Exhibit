// Package messages serves first-party product copy from the embedded English catalogs.
package messages

import (
	"embed"
	"encoding/json"
	"fmt"
)

//go:embed en.*.json
var files embed.FS

var english = loadEnglish()

func loadEnglish() map[string]string {
	entries, err := files.ReadDir(".")
	if err != nil {
		panic(err)
	}
	english := make(map[string]string)
	for _, entry := range entries {
		data, err := files.ReadFile(entry.Name())
		if err != nil {
			panic(err)
		}
		var messages map[string]string
		if err := json.Unmarshal(data, &messages); err != nil {
			panic(fmt.Errorf("read message catalog %s: %w", entry.Name(), err))
		}
		for key, message := range messages {
			if _, exists := english[key]; exists {
				panic(fmt.Errorf("duplicate message key %q in %s", key, entry.Name()))
			}
			english[key] = message
		}
	}
	return english
}

// Text returns an English message. Pass values separately from the message so
// a translation can reorder them with indexed fmt verbs such as %[2]s.
func Text(key string, args ...any) string {
	message, ok := english[key]
	if !ok {
		panic(fmt.Errorf("unknown message key %q", key))
	}
	if len(args) == 0 {
		return message
	}
	return fmt.Sprintf(message, args...)
}
