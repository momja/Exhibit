// Package artifacticon builds the tab icon shared by artifact viewers and renders.
package artifacticon

import (
	"encoding/base64"
	"fmt"

	"github.com/momja/Jigsmith/internal/color"
	"github.com/momja/Jigsmith/internal/store"
)

// iconSVG is the Jigsmith mark on an ink frame, redrawn on a 16-unit grid so
// every edge is sharp at 16 and 32 px. The one-unit frame leaves 14 units: a
// left column of 8, a right column of 5 and one-unit seams. The tail is two
// units deep, one more than the brand favicon's, so that it still reads as a
// dovetail beside the frame. The ground shows through the seams.
//
// The verbs are the ground, top-left (with the tail), bottom-right,
// bottom-left (with the socket) and top-right colors.
const iconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" shape-rendering="crispEdges">` +
	`<path d="M0 0h16v16h-16z" fill="%s"/>` +
	`<path d="M1 1h8v6h-3v2h1v2h-4v-2h1v-2h-3z" fill="%s"/>` +
	`<path d="M10 5h5v10h-5z" fill="%s"/>` +
	`<path d="M1 8h2v1h-1v3h6v-3h-1v-1h2v7h-8z" fill="%s"/>` +
	`<path d="M10 1h5v3h-5z" fill="%s"/></svg>`

// DataURI colors the icon with up to three tags in gallery order: the first
// takes the top-left block, the second the bottom-right and the third the
// bottom-left. A block without a tag stays cream, as the top-right block always
// is. An artifact with no tags uses the logo pigments.
func DataURI(tags []*store.Tag) string {
	blocks := [3]string{color.BrandWhite, color.BrandWhite, color.BrandWhite}
	if len(tags) == 0 {
		blocks = [3]string{color.BrandRed, color.BrandBlue, color.BrandYellow}
	}
	for i, tag := range tags[:min(len(tags), len(blocks))] {
		blocks[i] = color.Normalize(tag.Color)
	}
	svg := fmt.Sprintf(iconSVG, color.BrandInk, blocks[0], blocks[1], blocks[2], color.BrandWhite)
	return "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(svg))
}
