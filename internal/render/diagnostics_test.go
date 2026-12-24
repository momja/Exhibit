package render

import (
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/portableui"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestPreviewLineChange(t *testing.T) {
	const source = `<html class="jigsmith-ui-v1"><head>
<script>early()</script>
<meta charset="utf-8">
<script>middle()</script>
<style data-jigsmith-ui="v1">
/* old theme */
</style>
</head><body>
<script>late()</script>
</body></html>`
	withIcon, iconChange := injectFavicon(source, "data:,")
	require.Nil(t, iconChange, "adding an icon doesn't change lines")
	require.Nil(t, themeLineChange(withIcon, withIcon))

	page := portableui.Materialize(t.Context(), nil, &store.Artifact{Look: store.LookFolio}, withIcon)
	change := themeLineChange(withIcon, page)
	require.NotNil(t, change)
	line := func(body, script string) int {
		before, _, found := strings.Cut(body, script)
		require.True(t, found)
		return 1 + strings.Count(before, "\n")
	}
	// A style is inserted after the charset and a stale one removed later.
	// The middle script has moved by neither zero nor the final delta.
	require.Less(t, line(page, "early()"), change.First)
	require.GreaterOrEqual(t, line(page, "middle()"), change.First)
	require.LessOrEqual(t, line(page, "middle()"), change.Last)
	require.Greater(t, line(page, "late()"), change.Last)
	require.Equal(t, line(source, "late()"), line(page, "late()")-change.Delta)
}
