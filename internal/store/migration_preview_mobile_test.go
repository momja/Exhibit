package store

import (
	"database/sql"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

// Run the original SQL at the preview numbers, without hosted actions.
// This exercises the actual startup path, including Goose's gap check.
func mobilePreview(t *testing.T, through int64) (string, *sql.DB) {
	t.Helper()
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 58)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	files := fstest.MapFS{}
	for i, name := range []string{"mobile_devices"} {
		data, err := migrationsFS.ReadFile(fmt.Sprintf("migrations/%03d_%s.sql", 66+i, name))
		require.NoError(t, err)
		files[fmt.Sprintf("migrations/%03d_%s.sql", 59+i, name)] = &fstest.MapFile{Data: data}
	}
	goose.SetBaseFS(files)
	defer goose.SetBaseFS(migrationsFS)
	require.NoError(t, goose.UpTo(db, "migrations", through))
	return path, db
}

func TestMobileUpgradePreservesPreviewEnrollment(t *testing.T) {
	path, db := mobilePreview(t, 59)
	_, err := db.Exec(`INSERT INTO mobile_devices(id,owner_id,issuer,legacy,label,created,last_used,expires)
	                 VALUES ('preview',1,'https://example.org',1,'Phone',1,1,9999999999)`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	for range 2 {
		s, err := OpenSQLite(path)
		require.NoError(t, err)
		var label string
		require.NoError(t, s.db.QueryRow("SELECT label FROM mobile_devices WHERE id='preview'").Scan(&label))
		require.Equal(t, "Phone", label)
		var count int
		require.NoError(t, s.db.QueryRow("SELECT count(*) FROM artifact_action_policy").Scan(&count))
		require.NoError(t, s.db.QueryRow("SELECT count(*) FROM goose_db_version WHERE version_id=66 AND is_applied").Scan(&count))
		require.Equal(t, 1, count)
		require.NoError(t, s.Close())
	}
}

func TestMobileUpgradeFromHostedActions(t *testing.T) {
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 62)
	s, err := OpenSQLite(path)
	require.NoError(t, err)
	defer s.Close()
	var count int
	require.NoError(t, s.db.QueryRow("SELECT count(*) FROM mobile_devices").Scan(&count))
	require.Zero(t, count)
}
