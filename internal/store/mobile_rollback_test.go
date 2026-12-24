package store

import (
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/blob"
	"github.com/stretchr/testify/require"
)

// Rehearse an offline restore. Never introduce an old writer to a database
// on which a new client has created a Home Screen version.
func TestMobileUpgradeAndColdRestore(t *testing.T) {
	ctx := t.Context()
	registerOriginNormalizationMigration()
	live, snapshot, recovered := t.TempDir(), t.TempDir(), t.TempDir()
	path := func(dir string) string { return filepath.Join(dir, "jigsmith.db") }
	prior := newMigratedTo(t, 58)
	db, err := sql.Open("sqlite", prior)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO artifacts(id,owner_id,source_blob_id,widget_blob_id) VALUES ('tool',1,'body','tile');
		INSERT INTO artifact_state(artifact_id,user_id,key,value) VALUES ('tool',1,'water.v1','{"glasses":3}')`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	require.NoError(t, os.Rename(prior, path(live)))
	files, err := blob.NewFSStore(filepath.Join(live, "blobs"))
	require.NoError(t, err)
	preexisting := map[string]string{"body": "<h1>Water</h1>", "tile": "<p>Old gallery tile</p>"}
	for id, body := range preexisting {
		require.NoError(t, files.Put(ctx, id, strings.NewReader(body)))
	}
	// All writers have stopped. Snapshot SQLite and exactly its own blobs.
	require.NoError(t, os.CopyFS(snapshot, os.DirFS(live)))
	s, err := OpenSQLite(path(live))
	require.NoError(t, err)
	defer s.Close()
	require.GreaterOrEqual(t, currentVersion(t, s), int64(61))
	priorVersion, err := s.GetVersion(ctx, 1, "tool", 1)
	require.NoError(t, err)
	require.Empty(t, priorVersion.Home.BlobID)
	home, err := os.ReadFile("../homewidget/examples/water.json")
	require.NoError(t, err)
	require.NoError(t, files.Put(ctx, "new-home", strings.NewReader(string(home))))
	v, err := s.CommitVersion(ctx, 1, "tool", VersionChange{Home: &HomeContent{
		BlobID: "new-home", SourceID: priorVersion.BodyBlobID, Scope: "sample-scope", Title: "Water",
	}})
	require.NoError(t, err)
	require.Equal(t, "tile", v.WidgetBlobID)
	require.Equal(t, 2, v.Seq)
	require.NoError(t, s.SetStateAsViewer(ctx, 1, "tool", "water.v1", `{"glasses":4}`))
	require.NoError(t, s.Close())

	// Restore into an empty destination. Demonstrate that changes made
	// after the backup, including new references, are not silently mixed in.
	require.NoError(t, os.CopyFS(recovered, os.DirFS(snapshot)))
	db, err = sql.Open("sqlite", path(recovered))
	require.NoError(t, err)
	var result string
	require.NoError(t, db.QueryRow("PRAGMA integrity_check").Scan(&result))
	require.Equal(t, "ok", result)
	var version, rows int
	require.NoError(t, db.QueryRow("SELECT MAX(version_id) FROM goose_db_version").Scan(&version))
	require.Equal(t, 58, version)
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM artifact_versions").Scan(&rows))
	require.Equal(t, 1, rows)
	require.NoError(t, db.QueryRow("SELECT value FROM artifact_state WHERE key='water.v1'").Scan(&result))
	require.JSONEq(t, `{"glasses":3}`, result)
	require.NoError(t, db.Close())
	restored, err := blob.NewFSStore(filepath.Join(recovered, "blobs"))
	require.NoError(t, err)
	for id, want := range preexisting {
		r, err := restored.Get(ctx, id)
		require.NoError(t, err)
		body, err := io.ReadAll(r)
		require.NoError(t, r.Close())
		require.NoError(t, err)
		require.Equal(t, want, string(body))
	}
	_, err = restored.Get(ctx, "new-home")
	require.ErrorIs(t, err, os.ErrNotExist)
	again, err := OpenSQLite(path(recovered))
	require.NoError(t, err)
	defer again.Close()
	current, err := again.GetVersion(ctx, 1, "tool", 1)
	require.NoError(t, err)
	require.Equal(t, priorVersion.BodyBlobID, current.BodyBlobID)
	require.Equal(t, priorVersion.WidgetBlobID, current.WidgetBlobID)
	require.Empty(t, current.Home.BlobID)
}
