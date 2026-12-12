package agenteval

import (
	"math"
	"regexp"
	"sort"
	"strings"
)

// Consistency measures how disciplined an artifact's styling is: a
// consistent UI draws its colors, type sizes, radii and spacing from a small
// set of values, defined once. These are heuristics over the source, not a
// verdict — two artifacts with the same score can look very different — but
// they are cheap, deterministic and comparable across variants. The judge
// looks at the rendered result for the part a metric cannot see.
type Consistency struct {
	// StrayColors are color literals written outside a custom property
	// declaration (in a rule or a style attribute).
	StrayColors int `json:"stray_colors"`
	// Palette is the number of distinct color literals anywhere.
	Palette           int `json:"palette"`
	FontSizes         int `json:"font_sizes"`
	FontFamilies      int `json:"font_families"`
	Radii             int `json:"radii"`
	Shadows           int `json:"shadows"`
	SpacingValues     int `json:"spacing_values"`
	InlineStyles      int `json:"inline_styles"`
	ScriptStyleWrites int `json:"script_style_writes"`
	CustomProperties  int `json:"custom_properties"`
	VarUses           int `json:"var_uses"`
	// Score folds the counts into 0..1, higher being more consistent. See
	// consistencyBands for the thresholds.
	Score float64 `json:"score"`
	// StrayExamples shows a few of the stray colors, for the report.
	StrayExamples []string `json:"stray_examples,omitempty"`
}

var (
	colorLiteral = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\b(?:rgba?|hsla?|oklch|oklab|lab|lch|hwb)\([^)]*\)`)
	namedColor   = regexp.MustCompile(`(?i)\b(white|black|red|green|blue|gray|grey|orange|yellow|purple|pink|silver|navy|teal|maroon|olive|lime|aqua|fuchsia|gold|crimson|indigo|violet|tomato|coral|salmon|beige|ivory|khaki|lavender|tan|brown|cyan|magenta|whitesmoke|gainsboro|lightgray|lightgrey|darkgray|darkgrey|dimgray|dimgrey|slategray|steelblue|royalblue|dodgerblue|skyblue|seagreen|forestgreen|darkgreen|firebrick|darkred|orangered|goldenrod|chocolate|sienna|plum|orchid|turquoise)\b`)
	scriptStyle  = regexp.MustCompile(`\.style\.[a-zA-Z]+\s*=|\.style\[|\.cssText\s*=`)
	lengthToken  = regexp.MustCompile(`-?\d*\.?\d+(?:px|rem|em|%|vh|vw|ch)`)
)

// colorProps are the properties whose values name colors.
func colorProp(prop string) bool {
	if strings.HasPrefix(prop, "--") {
		return true
	}
	for _, p := range []string{"color", "background", "border", "outline", "fill", "stroke", "shadow", "caret", "accent", "column-rule", "text-decoration"} {
		if strings.Contains(prop, p) {
			return true
		}
	}
	return false
}

func colorsIn(prop, value string) []string {
	if !colorProp(prop) {
		return nil
	}
	out := colorLiteral.FindAllString(value, -1)
	if prop != "font-family" && !strings.Contains(value, "url(") {
		out = append(out, namedColor.FindAllString(value, -1)...)
	}
	for i := range out {
		out[i] = strings.ToLower(strings.Join(strings.Fields(out[i]), ""))
	}
	return out
}

func measureConsistency(d *document) *Consistency {
	c := &Consistency{InlineStyles: len(d.InlineStyles)}
	palette, sizes, families, radii, shadows, spacing := set{}, set{}, set{}, set{}, set{}, set{}
	examples := set{}
	for _, decl := range d.allDecls() {
		v := strings.ToLower(strings.Join(strings.Fields(decl.Value), " "))
		literal := !strings.Contains(v, "var(")
		for _, col := range colorsIn(decl.Prop, v) {
			palette.add(col)
			if !strings.HasPrefix(decl.Prop, "--") {
				c.StrayColors++
				examples.add(decl.Prop + ": " + col)
			}
		}
		if strings.HasPrefix(decl.Prop, "--") {
			c.CustomProperties++
			continue
		}
		switch {
		case decl.Prop == "font-size" && literal:
			sizes.add(v)
		case decl.Prop == "font-family" && literal:
			families.add(v)
		case strings.HasSuffix(decl.Prop, "radius") && literal:
			radii.add(v)
		case decl.Prop == "box-shadow" && literal && v != "none":
			shadows.add(v)
		case isSpacingProp(decl.Prop):
			for _, tok := range lengthToken.FindAllString(v, -1) {
				if tok != "0px" && tok != "0" {
					spacing.add(tok)
				}
			}
		}
	}
	c.Palette, c.FontSizes, c.FontFamilies = len(palette), len(sizes), len(families)
	c.Radii, c.Shadows, c.SpacingValues = len(radii), len(shadows), len(spacing)
	c.VarUses = strings.Count(d.Source, "var(--")
	c.ScriptStyleWrites = len(scriptStyle.FindAllString(d.Scripts, -1))
	c.StrayExamples = examples.sorted(5)
	c.Score = consistencyScore(c)
	return c
}

func isSpacingProp(p string) bool {
	return strings.HasPrefix(p, "padding") || strings.HasPrefix(p, "margin") || p == "gap" || p == "row-gap" || p == "column-gap"
}

// consistencyBands is, per metric, the count at or below which it scores 1
// and the count at or above which it scores 0. They were set by looking at
// hand-made artifacts that read as tidy and as messy; change them and old
// reports stop being comparable, so note it in the report if you do.
var consistencyBands = []struct {
	name      string
	value     func(*Consistency) int
	good, bad float64
}{
	{"stray colors", func(c *Consistency) int { return c.StrayColors }, 2, 20},
	{"font sizes", func(c *Consistency) int { return c.FontSizes }, 6, 16},
	{"font families", func(c *Consistency) int { return c.FontFamilies }, 2, 5},
	{"radii", func(c *Consistency) int { return c.Radii }, 3, 9},
	{"shadows", func(c *Consistency) int { return c.Shadows }, 2, 7},
	{"spacing values", func(c *Consistency) int { return c.SpacingValues }, 10, 30},
	{"inline styles", func(c *Consistency) int { return c.InlineStyles }, 3, 30},
	{"script style writes", func(c *Consistency) int { return c.ScriptStyleWrites }, 4, 30},
}

func consistencyScore(c *Consistency) float64 {
	total := 0.0
	for _, b := range consistencyBands {
		v := float64(b.value(c))
		s := 1 - (v-b.good)/(b.bad-b.good)
		total += math.Max(0, math.Min(1, s))
	}
	return math.Round(total/float64(len(consistencyBands))*1000) / 1000
}

type set map[string]struct{}

func (s set) add(v string) { s[v] = struct{}{} }

func (s set) sorted(limit int) []string {
	out := make([]string, 0, len(s))
	for v := range s {
		out = append(out, v)
	}
	sort.Strings(out)
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}
