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

func TestScheduledSourceMigrationAndReconfiguration(t *testing.T) {
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 60)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO artifacts(id,owner_id,source_blob_id) VALUES ('old',1,'content');
		INSERT INTO relay_schedules(id,artifact_id,viewer_id,url,state_key,interval_seconds,next_run_at,last_run_at,last_status,last_error) VALUES
		('good','old',1,'https://example.org/good','count',3600,9000,100,200,''),
		('denied','old',1,'https://example.org/bad','bad',3600,9000,200,200,'quota exceeded'),
		('error','old',1,'https://example.org/error','error',3600,9000,300,503,'failed')`)
	require.NoError(t, err)
	require.NoError(t, db.Close())
	s, err := OpenSQLite(path)
	require.NoError(t, err)
	defer s.Close()
	ctx := t.Context()
	read := func(id string) RelaySchedule {
		jobs, err := s.ListRelaySchedules(ctx, 1, "old")
		require.NoError(t, err)
		for _, job := range jobs {
			if job.ID == id {
				return job
			}
		}
		t.Fatalf("missing schedule %q", id)
		return RelaySchedule{}
	}
	require.Zero(t, read("denied").LastSuccessAt)
	require.Zero(t, read("error").LastSuccessAt)
	good := read("good")
	require.EqualValues(t, 100, good.LastSuccessAt)
	// Do not let an obsolete worker update a rescheduled job.
	good.NextRunAt++
	require.NoError(t, s.PutRelaySchedule(ctx, good, 3))
	late := good
	late.NextRunAt--
	require.NoError(t, s.FailRelaySchedule(ctx, late, 500, "obsolete"))
	require.Empty(t, read("good").LastError)
	require.NoError(t, s.FailRelaySchedule(ctx, good, 503, "failed"))
	require.EqualValues(t, 100, read("good").LastSuccessAt)
	tx, err := s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback()
	source, err := homeSource(ctx, tx, "old", 1, []string{"count", "bad"})
	require.NoError(t, err)
	require.True(t, source.Multiple && source.Failed)
	require.Zero(t, source.LastSuccess)
	require.NoError(t, tx.Rollback())
	good.URL += "/moved"
	require.NoError(t, s.PutRelaySchedule(ctx, good, 3))
	changed := read("good")
	require.Zero(t, changed.LastSuccessAt)
	require.Zero(t, changed.LastRunAt)
	require.Empty(t, changed.LastError)
	require.Zero(t, changed.LastStatus)
}
