package api

import (
	"io/fs"
	"testing"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/stretchr/testify/require"
)

func TestConnectionIcon(t *testing.T) {
	for provider, file := range map[string]string{
		"github":            "github-icon",
		"vendor:linear":     "linear-icon",
		"notion":            "notion-icon",
		"slack":             "slack-icon",
		"gmail":             "google-gmail-2020",
		"googlecalendar":    "google-calendar-2020",
		"google-calendar":   "google-calendar-2020",
		"googledrive":       "google-drive-2020",
		"google_sheets":     "googlesheets",
		"vendor:GOOGLEDOCS": "googledocs",
		"microsoft_teams":   "microsoft-teams",
		"one_drive":         "microsoft-onedrive",
		"outlook":           "microsoftoutlook",
	} {
		t.Run(provider, func(t *testing.T) {
			markup, err := renderPage(messages.EnglishUS, "connectionIcon", provider)
			require.NoError(t, err)
			require.Contains(t, markup, `class="connection-icon" aria-hidden="true"`)
			require.Contains(t, markup, `src="`+assetURL("connections/"+file+".svg")+`"`)
			require.Contains(t, markup, `alt=""`)
		})
	}
}

func TestConnectionIconFallback(t *testing.T) {
	fallback, err := renderPage(messages.EnglishUS, "connectionIcon", "")
	require.NoError(t, err)
	require.Contains(t, fallback, `aria-hidden="true"`)
	require.Contains(t, fallback, `class="ph ph-plugs"`)
	require.NotContains(t, fallback, "src=")
	for _, id := range []string{"api-key", "vendor:private", "vendor:vendor:linear",
		"../github", "github.svg", "https://example.org", `"><img onerror="alert(1)">`} {
		markup, err := renderPage(messages.EnglishUS, "connectionIcon", id)
		require.NoError(t, err)
		require.Equal(t, fallback, markup, id)
	}
}

func TestConnectionIconAssets(t *testing.T) {
	for id := range connectionMarks {
		data, err := fs.ReadFile(assetsFS(), connectionIconAsset(id))
		require.NoError(t, err, id)
		require.Contains(t, string(data), "<svg", id)
	}
}
