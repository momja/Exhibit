package store

import (
	"database/sql"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHomeMigrationPreservesPopulatedHistoryAndClocks(t *testing.T) {
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 66)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO artifacts(id,owner_id,source_blob_id,widget_blob_id) VALUES ('old',1,'body','tile');
    INSERT INTO artifact_state(artifact_id,user_id,key,value) VALUES ('old',1,'key','previous'),('old',2,'key','other');
    INSERT INTO mobile_devices(id,owner_id,issuer,legacy,label,created,last_used,expires) VALUES ('d',1,'https://example.org',1,'Test',1,1,9999999999)`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	s, err := OpenSQLite(path)
	require.NoError(t, err)
	defer s.Close()
	ctx := t.Context()
	v, err := s.GetVersion(ctx, 1, "old", 1)
	require.NoError(t, err)
	require.Equal(t, "body", v.BodyBlobID)
	require.Equal(t, "tile", v.WidgetBlobID)
	require.Empty(t, v.Home.BlobID)
	require.Equal(t, ContentRevision(""), v.HomeRevision)
	gen := func(principal int) int {
		var n int
		require.NoError(t, s.db.QueryRow(`SELECT generation FROM state_generations WHERE artifact_id='old' AND user_id=?`, principal).Scan(&n))
		return n
	}
	require.Equal(t, 1, gen(1))
	require.NoError(t, s.SetStateAsViewer(ctx, 1, "old", "key", "next"))
	require.Equal(t, 2, gen(1))
	require.NoError(t, s.ClearStateAsViewer(ctx, 1, "old"))
	require.Equal(t, 3, gen(1))
	require.NoError(t, s.ImportState(ctx, 1, "old", map[string]string{"key": "replaced"}, true))
	require.Greater(t, gen(1), 3)
	require.Equal(t, 1, gen(2))
	_, err = s.DeleteArtifact(ctx, 1, "old")
	require.NoError(t, err)
	var n int
	require.NoError(t, s.db.QueryRow(`SELECT count(*) FROM state_generations`).Scan(&n))
	require.Zero(t, n)
}
