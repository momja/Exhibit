package render

import (
	_ "embed"
	"encoding/json"
	"strings"
)

//go:embed diagnostics.js
var diagnosticsJS string

// previewDocument separates lines added before all scripts (the preamble
// and optional relay) from edits that can occur between two scripts.
type previewDocument struct {
	channel    string
	version    int
	extraLines int
	rewrites   [2]*lineChange
}

type lineChange struct {
	First int `json:"first"`
	Last  int `json:"last"`
	Delta int `json:"delta"`
}

func changedLines(page string, first, last, delta int) *lineChange {
	start := 1 + strings.Count(page[:first], "\n")
	return &lineChange{
		First: start,
		Last:  start + strings.Count(page[first:last], "\n"),
		Delta: delta,
	}
}

// Keep the unchanged prefix and suffix. Only lines after the last edit
// move by the total delta. Multiple edits can move the intervening scripts
// by different amounts, so omit coordinates there rather than guessing.
func themeLineChange(source, rendered string) *lineChange {
	if source == rendered {
		return nil
	}
	n := min(len(source), len(rendered))
	prefix, suffix := 0, 0
	for prefix < n && source[prefix] == rendered[prefix] {
		prefix++
	}
	for suffix < n-prefix && source[len(source)-1-suffix] == rendered[len(rendered)-1-suffix] {
		suffix++
	}
	end := len(rendered) - suffix
	delta := strings.Count(rendered[prefix:end], "\n") - strings.Count(source[prefix:len(source)-suffix], "\n")
	return changedLines(rendered, prefix, end, delta)
}

func (p previewDocument) diagnosticsScript(appOrigin, artifactID, preamble string) string {
	config, _ := json.Marshal(map[string]any{
		"origin": appOrigin, "id": artifactID, "channel": p.channel, "version": p.version, "rewrites": p.rewrites,
		// One newline from prependToHead and one between scripts.
		"offset": p.extraLines + strings.Count(preamble, "\n") + strings.Count(diagnosticsJS, "\n") + 2,
	})
	return "\n<script>" + strings.Replace(diagnosticsJS, "__JIGSMITH_DIAGNOSTICS__", string(config), 1) + "</script>"
}
