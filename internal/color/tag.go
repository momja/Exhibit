package color

import (
	"strings"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// tagPalette pairs each preset with its name, which is a message so it reads
// in the page's language.
var tagPalette = []struct {
	hex  string
	name func(messages.Locale) string
}{
	{"#6B7280", func(loc messages.Locale) string { return messages.Text(loc, "server.color.gray") }}, // store.DefaultTagColor
	{"#B86562", func(loc messages.Locale) string { return messages.Text(loc, "server.color.red") }},
	{"#AB7B3E", func(loc messages.Locale) string { return messages.Text(loc, "server.color.amber") }},
	{"#377A64", func(loc messages.Locale) string { return messages.Text(loc, "server.color.green") }},
	{"#42838C", func(loc messages.Locale) string { return messages.Text(loc, "server.color.teal") }},
	{"#527CB0", func(loc messages.Locale) string { return messages.Text(loc, "server.color.blue") }},
	{"#8470AC", func(loc messages.Locale) string { return messages.Text(loc, "server.color.violet") }},
	{"#AC6F92", func(loc messages.Locale) string { return messages.Text(loc, "server.color.pink") }},
}

// Presets is the ordered swatch palette offered alongside a custom hex input.
var Presets = func() []string {
	hexes := make([]string, len(tagPalette))
	for i, preset := range tagPalette {
		hexes[i] = preset.hex
	}
	return hexes
}()

// PresetName names the palette for people choosing a color, while the hex value
// remains available for precise custom colors.
func PresetName(loc messages.Locale, hex string) string {
	for _, preset := range tagPalette {
		if strings.EqualFold(hex, preset.hex) {
			return preset.name(loc)
		}
	}
	return messages.Text(loc, "server.color.custom")
}

// Normalize validates a tag color for safe use inside an HTML style
// attribute, expanding the 3-digit CSS shorthand hex form (e.g. "#f00",
// same shorthand CSS itself accepts) to the full 6-digit form ("#ff0000").
// Tag colors are user-authored free text (see store.DefaultTagColor and the
// tag create/update handlers), so anything that isn't a well-formed hex
// color falls back to the default rather than being interpolated as-is.
func Normalize(hex string) string {
	if !isValidHex(hex) {
		return strings.ToLower(store.DefaultTagColor)
	}
	if len(hex) == 4 {
		hex = "#" + string(hex[1]) + string(hex[1]) + string(hex[2]) + string(hex[2]) + string(hex[3]) + string(hex[3])
	}
	return strings.ToLower(hex)
}

func isValidHex(hex string) bool {
	if len(hex) != 4 && len(hex) != 7 {
		return false
	}
	if hex[0] != '#' {
		return false
	}
	for i := 1; i < len(hex); i++ {
		ch := hex[i]
		isHexDigit := (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')
		if !isHexDigit {
			return false
		}
	}
	return true
}
