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
	for i, name := range []string{"mobile_devices", "home_widgets", "relay_last_success"} {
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

func TestMobileUpgradePreservesPreviewWidget(t *testing.T) {
	path, db := mobilePreview(t, 60)
	_, err := db.Exec(`INSERT INTO artifacts(id,owner_id,source_blob_id) VALUES ('old',1,'content');
		UPDATE artifact_versions SET home_blob_id='design', home_source_id='content' WHERE artifact_id='old';
		INSERT INTO artifact_state(artifact_id,user_id,key,value) VALUES ('old',1,'water','5')`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	s, err := OpenSQLite(path)
	require.NoError(t, err)
	defer s.Close()
	version, err := s.GetVersion(t.Context(), 1, "old", 1)
	require.NoError(t, err)
	require.Equal(t, "design", version.Home.BlobID)
	require.NoError(t, s.SetStateAsViewer(t.Context(), 1, "old", "water", "6"))
	var generation int
	require.NoError(t, s.db.QueryRow("SELECT generation FROM state_generations WHERE artifact_id='old' AND user_id=1").Scan(&generation))
	require.Equal(t, 2, generation)
}

func TestMobileUpgradePreservesPreviewSchedule(t *testing.T) {
	path, db := mobilePreview(t, 61)
	_, err := db.Exec(`INSERT INTO artifacts(id,owner_id,source_blob_id) VALUES ('old',1,'content');
		INSERT INTO relay_schedules(id,artifact_id,viewer_id,url,state_key,interval_seconds,next_run_at,last_run_at,last_status,last_success_at)
		VALUES ('job','old',1,'https://example.org/feed','data',3600,9000,200,503,100)`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	s, err := OpenSQLite(path)
	require.NoError(t, err)
	defer s.Close()
	var saved int
	require.NoError(t, s.db.QueryRow("SELECT last_success_at FROM relay_schedules WHERE id='job'").Scan(&saved))
	require.Equal(t, 100, saved)
}

func TestMobileUpgradeDoesNotAdoptUnrelatedPreviewNumbers(t *testing.T) {
	path, db := mobilePreview(t, 59)
	_, err := db.Exec("INSERT INTO goose_db_version(version_id, is_applied) VALUES (60, 1), (61, 1)")
	require.NoError(t, err)
	require.NoError(t, db.Close())
	s, err := OpenSQLite(path)
	require.NoError(t, err)
	defer s.Close()
	var count int
	require.NoError(t, s.db.QueryRow("SELECT count(*) FROM home_bindings").Scan(&count))
	require.NoError(t, s.db.QueryRow("SELECT count(last_success_at) FROM relay_schedules").Scan(&count))
}
