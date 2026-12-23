package portableui

import "github.com/momja/Jigsmith/internal/store"

// ChromeColors are the light and dark ground colors used in theme-color metadata.
type ChromeColors struct{ Light, Dark string }

// Chrome returns the browser toolbar colors for the two system appearances.
func Chrome(look string) ChromeColors {
	switch NormalizeLook(look) {
	case store.LookStudio:
		return ChromeColors{"#e9edf4", "#0e131b"}
	case store.LookGrove:
		return ChromeColors{"#e7ecda", "#101812"}
	case store.LookTide:
		return ChromeColors{"#e6eef0", "#0d181c"}
	case store.LookKiln:
		return ChromeColors{"#f5e8d4", "#190f0a"}
	case store.LookIris:
		return ChromeColors{"#e7e4f1", "#131022"}
	case store.LookNightshade:
		return ChromeColors{"#efe9f3", "#282a36"}
	default:
		return ChromeColors{"#f1e9d6", "#14182e"}
	}
}
