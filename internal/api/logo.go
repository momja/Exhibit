package api

import (
	_ "embed"
	"encoding/base64"
	"html/template"
	"regexp"
	"strings"

	"github.com/momja/Jigsmith/internal/color"
)

// The Jigsmith artwork, byte for byte as docs/brand supplies it; BRANDING.md
// there says which version suits which place and size. web/pwa-icons rasterizes
// logo.svg and logo-mark.svg into the home-screen icons and the link-preview card.

// logoSVG is the lockup: the mark and the name.
//
//go:embed logo.svg
var logoSVG string

// faviconSVG is the mark redrawn on a 16-unit grid, for anything under 48 px.
//
//go:embed logo-favicon.svg
var faviconSVG string

// animatedMarkSVG lifts the dovetail apart and taps it back together. It holds
// still under reduced motion.
//
//go:embed logo-animated.svg
var animatedMarkSVG string

// The artwork as image sources, for a <link rel="icon"> or an <img>. An image
// document follows the light or dark setting by itself and keeps its styles
// and ids out of the page.
var (
	faviconDataURI      = svgDataURI(faviconSVG)
	animatedMarkDataURI = svgDataURI(animatedMarkSVG)
)

// headerLogo is the app header's logo: the lockup, and the small mark that
// components.css shows instead where the lockup would not fit.
var headerLogo = inlineLogo(logoSVG, "logo logo-lockup") + inlineLogo(faviconSVG, "logo logo-small")

// svgPageStyling matches what an inline copy must not bring into a page: a
// <style> applies to the whole document, and the class names only serve it.
var svgPageStyling = regexp.MustCompile(`<style>.*?</style>| class="[^"]*"`)

// inlineLogo prepares artwork for the page markup. Its ink becomes the current
// text color, which components.css sets from --logo-ink.
func inlineLogo(svg, class string) template.HTML {
	svg = svgPageStyling.ReplaceAllString(svg, "")
	svg = strings.ReplaceAll(svg, color.BrandInk, "currentColor")
	return template.HTML(strings.Replace(svg, "<svg ", `<svg class="`+class+`" focusable="false" `, 1))
}

// svgDataURI uses base64 to avoid the URL escaping that the '#' of every color
// would otherwise need.
func svgDataURI(svg string) string {
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg))
}
