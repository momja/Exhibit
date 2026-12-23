package bundle

import (
	"archive/zip"
	"bytes"
	"io"
	"os"
	"path"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// A bundle exported before the rename has exhibit.json and the old format name
// (Exh-i55c).
func TestReadAcceptsABundleExportedAsExhibit(t *testing.T) {
	app := New("Tool", "<h1>Tool</h1>", map[string]string{"k": "v"}, nil, nil)
	data, err := app.Bytes("example")
	require.NoError(t, err)
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	require.NoError(t, err)
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	for _, entry := range zr.File {
		r, err := entry.Open()
		require.NoError(t, err)
		body, err := io.ReadAll(r)
		require.NoError(t, err)
		name := entry.Name
		if path.Base(name) == "jigsmith.json" {
			name = path.Join(path.Dir(name), "exhibit.json")
			require.Contains(t, string(body), "jigsmith-relay")
			body = bytes.ReplaceAll(body, []byte("jigsmith-relay"), []byte("exhibit-relay"))
		}
		w, err := zw.Create(name)
		require.NoError(t, err)
		_, err = w.Write(body)
		require.NoError(t, err)
	}
	require.NoError(t, zw.Close())
	file := filepath.Join(t.TempDir(), "old.zip")
	require.NoError(t, os.WriteFile(file, out.Bytes(), 0o600))
	got, err := Read(file)
	require.NoError(t, err)
	require.Equal(t, "Tool", got.Manifest.Title)
}
