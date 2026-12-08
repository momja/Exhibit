package export

import "github.com/momja/Exhibit/internal/artifactactions"

// InstallActions puts the window.exhibit.actions runtime (Exh-vgx4) first in
// the document's <head>, so an exported artifact's own buttons keep calling
// the actions it defines. Unlike AI, actions need no service: they are the
// artifact's own functions over its own storage. Call it before DisableAI,
// which must still end up the first script, as it is in a render.
func InstallActions(doc string) string {
	at := headContentStart(doc)
	return doc[:at] + artifactactions.Tag + doc[at:]
}
