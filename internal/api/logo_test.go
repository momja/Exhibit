package api

import (
	"os"
	"regexp"
	"testing"

	"github.com/momja/Jigsmith/internal/color"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The compiled-in artwork is the brand's own, unedited.
func TestLogoArtworkMatchesTheBrandFiles(t *testing.T) {
	for artwork, brandFile := range map[string]string{
		"logo.svg":          "jigsmith-logo.svg",
		"logo-mark.svg":     "jigsmith-mark.svg",
		"logo-favicon.svg":  "jigsmith-favicon.svg",
		"logo-animated.svg": "jigsmith-mark-animated.svg",
	} {
		got, err := os.ReadFile(artwork)
		require.NoError(t, err)
		want, err := os.ReadFile("../../docs/brand/" + brandFile)
		require.NoError(t, err)
		assert.Equal(t, string(want), string(got), artwork)
	}
}

// The artwork and internal/color spell the same pigments (Exh-d5ku).
func TestLogoArtworkUsesBrandPigments(t *testing.T) {
	pigments := []string{color.BrandRed, color.BrandInk, color.BrandYellow, color.BrandBlue}
	hex := regexp.MustCompile(`#[0-9a-f]{6}`)
	assert.ElementsMatch(t, append(pigments, color.BrandInk), hex.FindAllString(logoSVG, -1), "four blocks and the name")
	assert.ElementsMatch(t, append(pigments, color.BrandWhite), hex.FindAllString(faviconSVG, -1), "four blocks and the dark ink")
}

// The header's copies share the page with everything else, so they may carry no
// styles or ids, and their ink must follow the page's --logo-ink.
func TestHeaderLogoIsSafeToInline(t *testing.T) {
	logo := string(headerLogo)
	assert.NotRegexp(t, `<style|\sid=|url\(#`, logo)
	assert.NotContains(t, logo, color.BrandInk)
	assert.Contains(t, logo, `fill="currentColor"`)
	classes := regexp.MustCompile(`class="[^"]*"`).FindAllString(logo, -1)
	assert.Equal(t, []string{`class="logo logo-lockup"`, `class="logo logo-small"`}, classes)
	assert.Len(t, regexp.MustCompile(`role="img" aria-label="Jigsmith"`).FindAllString(logo, -1), 2)
}
