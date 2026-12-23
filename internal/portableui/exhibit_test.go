package portableui

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Artifacts from before the rename opt in with the old class, and may carry a
// stylesheet generated under the old attribute (Exh-i55c).
func TestTheOldClassIsStyledAndItsGeneratedStyleReplaced(t *testing.T) {
	body := `<!doctype html><html class="exhibit-ui-v1"><head><style data-exhibit-ui="v1">stale</style></head><body><p>Hi</p></body></html>`
	got := Apply(body, "", "folio")
	assert.True(t, HasUI(body))
	assert.NotContains(t, got, "stale")
	assert.Equal(t, 1, strings.Count(got, "<style"))
	assert.Contains(t, got, ":is(.jigsmith-ui-v1,.exhibit-ui-v1)")
	assert.Contains(t, got, `<html class="exhibit-ui-v1">`, "the author's markup is untouched")

	assert.NotContains(t, Apply(`<main class="jigsmith-ui-v1"></main>`, "", "folio"), "exhibit", "new artifacts carry only the new name")
}
