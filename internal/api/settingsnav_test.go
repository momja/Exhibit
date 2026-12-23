package api

import (
	"testing"

	"github.com/momja/Exhibit/internal/messages"
	"github.com/stretchr/testify/assert"
)

// The permissions row value, most important first: open access, then
// awaiting sites, then whatever is actually allowed, and "Asks first" only
// when nothing at all is allowed.
func TestPermissionsValueComposesAllowedEverything(t *testing.T) {
	loc := messages.EnglishUS
	cases := []struct {
		name                    string
		unrestricted            bool
		sites, awaiting, others int
		ai                      bool
		private                 bool
		value                   string
		attention               bool
	}{
		{"nothing allowed asks first", false, 0, 0, 0, false, false, "Asks first", false},
		{"only AI", false, 0, 0, 0, true, false, "AI", false},
		{"only downloads", false, 0, 0, 1, false, false, "1 feature", false},
		{"two other features", false, 0, 0, 2, false, false, "2 features", false},
		{"sites only", false, 2, 0, 0, false, false, "2 sites", false},
		{"sites and AI", false, 1, 0, 0, true, false, "1 site · AI", false},
		{"sites AI and a feature", false, 2, 0, 1, true, false, "2 sites · AI · 1 feature", false},
		{"no sites but AI and features", false, 0, 0, 3, true, false, "AI · 3 features", false},
		{"awaiting wins over everything", false, 1, 2, 1, true, false, "2 sites to review", true},
		{"any site wins over allowed", true, 1, 0, 1, true, false, "Any site", true},
		{"any site wins over awaiting sites", true, 1, 2, 1, true, false, "Any site", true},
		{"private data names itself alone", false, 0, 0, 0, false, true, "Private", false},
		{"private data joins allowed things", false, 1, 0, 0, true, true, "Private · 1 site · AI", false},
		{"private data stays truthful under attention", true, 1, 2, 1, true, true, "Private · Any site", true},
		{"private data leads sites to review", false, 1, 1, 0, false, true, "Private · 1 site to review", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			value, attention := permissionsValue(loc, tc.unrestricted, tc.sites, tc.awaiting, tc.others, tc.ai, tc.private)
			assert.Equal(t, tc.value, value)
			assert.Equal(t, tc.attention, attention)
		})
	}
}
