package artifacticon

import (
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/color"
	"github.com/momja/Jigsmith/internal/store"
)

type iconPath struct {
	D    string `xml:"d,attr"`
	Fill string `xml:"fill,attr"`
}

// iconPaths returns the ground, then the top-left, bottom-right, bottom-left
// and top-right blocks.
func iconPaths(t *testing.T, tags []*store.Tag) []iconPath {
	t.Helper()
	svg, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(DataURI(tags), "data:image/svg+xml;base64,"))
	require.NoError(t, err)
	var image struct {
		Paths []iconPath `xml:"path"`
	}
	require.NoError(t, xml.Unmarshal(svg, &image))
	require.Len(t, image.Paths, 5)
	return image.Paths
}

func TestBlockColorsFollowTagOrder(t *testing.T) {
	const cream = color.BrandWhite
	tags := []*store.Tag{{Color: "#f00"}, {Color: "#00ff00"}, {Color: `"/><script/>`}, {Color: "#123456"}, {Color: "#654321"}}
	first, second, third := color.Normalize("#f00"), "#00ff00", color.Normalize(`"/><script/>`)
	for count, want := range [][3]string{
		{color.BrandRed, color.BrandBlue, color.BrandYellow},
		{first, cream, cream},
		{first, second, cream},
		{first, second, third},
		{first, second, third},
		{first, second, third},
	} {
		t.Run(fmt.Sprintf("%d tags", count), func(t *testing.T) {
			paths := iconPaths(t, tags[:count])
			require.Equal(t, color.BrandInk, paths[0].Fill, "ink frame and seams")
			require.Equal(t, want, [3]string{paths[1].Fill, paths[2].Fill, paths[3].Fill})
			require.Equal(t, cream, paths[4].Fill, "the top-right block is always cream")
		})
	}
}

// Painting the paths onto a 16-pixel grid pins the shape: whole-pixel edges, a
// one-pixel frame, one-pixel seams (diagonals included) and a tail that widens
// downwards.
func TestIconShapeOnThePixelGrid(t *testing.T) {
	grid := make([][]byte, 16)
	for y := range grid {
		grid[y] = []byte(strings.Repeat("?", 16))
	}
	for i, path := range iconPaths(t, nil) {
		fillPixels(t, grid, path.D, ".RBYC"[i])
	}
	want := []string{
		"................",
		".RRRRRRRR.CCCCC.",
		".RRRRRRRR.CCCCC.",
		".RRRRRRRR.CCCCC.",
		".RRRRRRRR.......",
		".RRRRRRRR.BBBBB.",
		".RRRRRRRR.BBBBB.",
		"....RR....BBBBB.",
		".YY.RR.YY.BBBBB.",
		".Y.RRRR.Y.BBBBB.",
		".Y.RRRR.Y.BBBBB.",
		".Y......Y.BBBBB.",
		".YYYYYYYY.BBBBB.",
		".YYYYYYYY.BBBBB.",
		".YYYYYYYY.BBBBB.",
		"................",
	}
	got := make([]string, len(grid))
	for y := range grid {
		got[y] = string(grid[y])
	}
	require.Equal(t, want, got)
}

// fillPixels paints a closed path made of one M and relative h and v steps.
func fillPixels(t *testing.T, grid [][]byte, d string, ink byte) {
	t.Helper()
	var x, y int
	_, err := fmt.Sscanf(d, "M%d %d", &x, &y)
	require.NoError(t, err)
	type edge struct{ x, top, bottom int }
	var edges []edge
	startY := y
	steps := strings.TrimSuffix(d[strings.IndexAny(d, "hv"):], "z")
	for steps != "" {
		var axis rune
		var length int
		_, err := fmt.Sscanf(steps, "%c%d", &axis, &length)
		require.NoError(t, err, steps)
		if axis == 'h' {
			x += length
		} else {
			edges = append(edges, edge{x, min(y, y+length), max(y, y+length)})
			y += length
		}
		next := strings.IndexAny(steps[1:], "hv")
		if next < 0 {
			break
		}
		steps = steps[1+next:]
	}
	edges = append(edges, edge{x, min(y, startY), max(y, startY)}) // the closing side
	for row := range grid {
		for column := range grid[row] {
			inside := false
			for _, e := range edges {
				if e.x <= column && e.top <= row && row < e.bottom {
					inside = !inside
				}
			}
			if inside {
				grid[row][column] = ink
			}
		}
	}
}
