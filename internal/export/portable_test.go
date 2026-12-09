package export

import (
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/store"
)

func sampleBody(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile("../../dev/samples/run-tracker/artifact.html")
	require.NoError(t, err)
	return string(body)
}

// A portable artifact's file is not just its assets folded in: the runtime that
// makes its buttons work has to be in the file too, or the download is a
// picture of the artifact. This is the exit path's half of that promise —
// internal/render inlines the same embedded bytes for the preview.
func TestMaterializeInlinesThePortableRuntime(t *testing.T) {
	out, err := Materialize(sampleBody(t), nil, nil, nil)
	require.NoError(t, err)

	assert.Contains(t, out, "var ExhibitPortable = (function ()", "the portable runtime is in the file")
	assert.Contains(t, out, `"mode":"local"`, "a file runs in local mode")
	assert.Contains(t, out, `"standalone":true`)
	assert.Contains(t, out, "exhibit.run-tracker.v1", "the artifact's own manifest survives")
	assert.Contains(t, out, `hx-post="/portable/action/log_run"`, "the form's binding survives")
	assert.NotContains(t, out, "http://", "a standalone artifact must not depend on an origin")
	assert.NotContains(t, out, "https://")
}

// The portable pass runs after the asset pass, on the same bytes, so an
// artifact that has both gets both — and the data: URI stays intact.
func TestMaterializeInlinesPortableAndAssetsTogether(t *testing.T) {
	out, err := Materialize(sampleBody(t), []store.ArtifactAsset{{
		BlobID: "b1", SourceURL: "https://cdn.test/app.wasm", ContentType: "application/wasm",
	}}, func(store.ArtifactAsset) string { return "https://render.test/a/x/assets/as-1" },
		func(string) ([]byte, error) { return []byte("\x00asm"), nil })
	require.NoError(t, err)

	assert.Contains(t, out, "data:application/wasm;base64,")
	assert.Contains(t, out, "var ExhibitPortable = (function ()")
	// The runtime payload manifest is injected at the top of <head>; the
	// portable scripts go early too, and the two must not fight for the slot.
	assert.Less(t,
		strings.Index(out, "var ExhibitPortable = (function ()"),
		strings.Index(out, "ExhibitPortable.define"),
		"define() has to find the runtime global already declared")
}

// Materialize is called on stored bytes, and an exported file that was imported
// back into Exhibit is exactly that: bytes that already carry the runtime, htmx
// and a local bootstrap. The export must replace that block, not stack a second
// one, or the same artifact would run its handlers twice after a round trip.
func TestMaterializeDoesNotStackOnAReimportedExport(t *testing.T) {
	first, err := Materialize(sampleBody(t), nil, nil, nil)
	require.NoError(t, err)
	second, err := Materialize(first, nil, nil, nil)
	require.NoError(t, err)

	assert.Equal(t, first, second, "exporting a reimported export must be a no-op")
	assert.Equal(t, 1, strings.Count(second, "var ExhibitPortable = (function ()"))
	assert.Equal(t, 1, strings.Count(second, "window.ExhibitPortableBootstrap="))
	assert.Equal(t, 1, strings.Count(second, "var htmx=(()=>{"))
	assert.Contains(t, second, `"mode":"local"`)
}

// A legacy artifact's bytes must not move because the export path grew a new
// concern.
func TestMaterializeLeavesLegacyArtifactsByteIdentical(t *testing.T) {
	body := "<!doctype html><html><head></head><body><p>plain</p></body></html>"
	out, err := Materialize(body, nil, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, body, out)
}
