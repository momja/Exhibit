package render

import (
	_ "embed"
	"encoding/json"
	"strings"
)

//go:embed diagnostics.js
var diagnosticsJS string

// previewDocument describes the live frame. The renderer also inserts
// material before the artifact's own scripts outside the storage preamble.
// Subtract those lines too so inline errors point into get_artifact's source.
type previewDocument struct {
	channel    string
	version    int
	extraLines int
}

func (p previewDocument) diagnosticsScript(appOrigin, artifactID, preamble string) string {
	config, _ := json.Marshal(map[string]any{
		"origin": appOrigin, "id": artifactID, "channel": p.channel, "version": p.version,
		// One newline from prependToHead and one between scripts.
		"offset": p.extraLines + strings.Count(preamble, "\n") + strings.Count(diagnosticsJS, "\n") + 2,
	})
	return "\n<script>" + strings.Replace(diagnosticsJS, "__EXHIBIT_DIAGNOSTICS__", string(config), 1) + "</script>"
}
