package api

import (
	_ "embed"
	"encoding/base64"
)

// jigsmithLogoSVG is the flat Jigsmith mark: the frame alone, in a tight
// viewBox, with no wire, nail or shadow (Exh-bv8l). It is the brand mark
// everywhere except the 404 hero: the header, sign-in and Clerk pages, admin,
// the app and render-origin favicons, and the PWA icons and logo OG card
// rasterized from it (web/pwa-icons).
//
// The artwork descends from design_files/jigsmith_logo.svg with editor-only
// cruft stripped and the color.Brand* placeholders resolved to literal hex
// values. The root carries only viewBox (no width/height) so CSS can size it,
// plus role + aria-label for an accessible name. It is inlined in page
// headers and base64-encoded into the favicon data URI below. It declares no
// ids, so any number of inline copies can share a page.
//
//go:embed logo.svg
var jigsmithLogoSVG string

// jigsmithHangingLogoSVG is the same frame hung on a nail by a wire, for the
// places where the picture-on-a-wall metaphor helps: today only the 404 hero.
// Nail, wire apex and frame centre share one vertical axis, the wire's legs
// land symmetrically on the frame's outer top edge, and the wire matches the
// frame's stroke width. One shadow direction (down and right) falls under the
// frame and the nail; the wire casts none.
//
// The wire and the nail are drawn in plain black on the page itself rather
// than on the white frame, so they are what a dark ground would swallow
// (av-xie4). They carry their color as presentation attributes, never inline style, which would outrank the
// stylesheet; the
// SVG's own <style> lightens them under prefers-color-scheme: dark. As an
// image that follows the browser's scheme. The artwork declares no ids (no
// gradients or filters), so it cannot clash with another copy on the page.
//
//go:embed logo-hanging.svg
var jigsmithHangingLogoSVG string

// jigsmithLogoDataURI is the flat mark encoded as an image source, for a
// <link rel="icon"> or an <img>. base64 sidesteps the URL-escaping the SVG's
// many '#' color values would otherwise need in a data URI.
var jigsmithLogoDataURI = svgDataURI(jigsmithLogoSVG)

// jigsmithHangingLogoDataURI is the hanging variant as an image source. The
// 404 hero uses it as an <img>, so the artwork lives in its own image document.
var jigsmithHangingLogoDataURI = svgDataURI(jigsmithHangingLogoSVG)

func svgDataURI(svg string) string {
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg))
}
