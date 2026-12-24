package store

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Migration 069 permits two named looks. Widen both CHECKs without
// rebuilding artifacts. Earlier rows, FK-backed children, triggers,
// indexes and views must all survive.
func TestPortableLookUpgradeWidensChecksAndKeepsOlderRows(t *testing.T) {
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 69)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	legacy := &SQLiteStore{db: db, reads: db}
	ctx := context.Background()

	require.NoError(t, legacy.PutArtifact(ctx, &Artifact{ID: "a-folio", OwnerID: alice, Title: "Folio tool", SourceText: "visible dashboard", SourceBlobID: "b1", Tier: Tier1, Look: LookFolio}))
	require.NoError(t, legacy.PutArtifact(ctx, &Artifact{ID: "a-studio", OwnerID: alice, Title: "Studio tool", SourceBlobID: "b2", Tier: Tier1, Look: LookStudio}))
	require.NoError(t, legacy.PutArtifact(ctx, &Artifact{ID: "a-inherit", OwnerID: alice, Title: "Inherited tool", SourceBlobID: "b3", Tier: Tier1}))
	require.NoError(t, legacy.SetLibraryLook(ctx, OwnerID(alice), LookStudio))
	require.NoError(t, legacy.SetLibraryLook(ctx, OwnerID(2), LookFolio))
	// FK-backed children on the folio artifact: state, a tag and a share.
	require.NoError(t, legacy.SetState(ctx, OwnerID(alice), "a-folio", ViewerID(alice), "result", "owner data"))
	require.NoError(t, legacy.CreateTag(ctx, &Tag{ID: "tag-look", OwnerID: alice, Name: "kept"}))
	require.NoError(t, legacy.AddArtifactTag(ctx, alice, "a-folio", "tag-look"))
	_, err = legacy.CreateAnonymousLink(ctx, alice, "a-folio")
	require.NoError(t, err)
	versions, err := legacy.ListVersions(ctx, alice, "a-folio")
	require.NoError(t, err)
	require.Len(t, versions, 1, "the initial-version trigger fires before the upgrade")
	var ftsBefore int
	require.NoError(t, db.QueryRowContext(ctx, `SELECT COUNT(*) FROM artifacts_fts WHERE artifacts_fts MATCH 'dashboard'`).Scan(&ftsBefore))
	require.Equal(t, 1, ftsBefore)
	// The old CHECK is really the old CHECK: a new look cannot land yet.
	_, err = db.ExecContext(ctx, `UPDATE artifacts SET look = 'grove' WHERE id = 'a-inherit'`)
	require.Error(t, err, "069 rejects Grove")
	require.NoError(t, db.Close())

	s, err := OpenSQLite(path)
	require.NoError(t, err, "a database at 069 must still open after widening the checks")
	t.Cleanup(func() { s.Close() })
	assert.Equal(t, headVersion(t), currentVersion(t, s))

	// Both CHECKs name all canonical looks.
	for _, table := range []string{"artifacts", "owner_library_look"} {
		var ddl string
		require.NoError(t, s.db.QueryRowContext(ctx,
			`SELECT sql FROM sqlite_master WHERE name = ?`, table).Scan(&ddl))
		for _, look := range Looks() {
			assert.Contains(t, ddl, `'`+look+`'`, "%s CHECK must admit %s", table, look)
		}
	}

	// Older rows read back unchanged.
	for id, want := range map[string]string{"a-folio": LookFolio, "a-studio": LookStudio, "a-inherit": ""} {
		got, err := s.GetArtifact(ctx, alice, id)
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, want, got.Look, "%s keeps its stored look", id)
	}
	for owner, want := range map[OwnerID]string{OwnerID(alice): LookStudio, OwnerID(2): LookFolio} {
		got, err := s.GetLibraryLook(ctx, owner)
		require.NoError(t, err)
		assert.Equal(t, want, got, "owner %d keeps its library look", owner)
	}

	// New looks land through both write paths, on both tables.
	for _, look := range Looks() {
		require.NoError(t, s.SetLibraryLook(ctx, OwnerID(alice), look))
		got, err := s.GetLibraryLook(ctx, OwnerID(alice))
		require.NoError(t, err)
		assert.Equal(t, look, got)
		require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "new-" + look, OwnerID: alice, Title: look, SourceBlobID: "b", Tier: Tier1, Look: look}))
		stored, err := s.GetArtifact(ctx, alice, "new-"+look)
		require.NoError(t, err)
		assert.Equal(t, look, stored.Look)
	}
	require.NoError(t, s.UpdateArtifact(ctx, alice, "a-inherit", map[string]any{"look": LookGrove}))
	inherited, err := s.GetArtifact(ctx, alice, "a-inherit")
	require.NoError(t, err)
	assert.Equal(t, LookGrove, inherited.Look)

	// The CHECKs still refuse what ValidLook refuses, at the SQL level.
	_, err = s.db.ExecContext(ctx, `UPDATE artifacts SET look = 'midnight' WHERE id = 'a-studio'`)
	assert.Error(t, err)
	_, err = s.db.ExecContext(ctx, `UPDATE owner_library_look SET look = 'midnight' WHERE owner_id = 1`)
	assert.Error(t, err)

	// The FK-backed children survive the column dance.
	versions, err = s.ListVersions(ctx, alice, "a-folio")
	require.NoError(t, err)
	assert.Len(t, versions, 1)
	state, err := s.GetState(ctx, OwnerID(alice), "a-folio", ViewerID(alice))
	require.NoError(t, err)
	assert.Equal(t, "owner data", state["result"])
	var tagLinks int
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM artifact_tags WHERE artifact_id = 'a-folio'`).Scan(&tagLinks))
	assert.Equal(t, 1, tagLinks)
	shares, err := s.ListArtifactShares(ctx, alice, "a-folio")
	require.NoError(t, err)
	assert.Len(t, shares, 1)
	var ftsAfter int
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM artifacts_fts WHERE artifacts_fts MATCH 'dashboard'`).Scan(&ftsAfter))
	assert.Equal(t, 1, ftsAfter, "the FTS index survives the column dance")

	// The artifacts triggers, index and views are intact and still fire.
	for _, obj := range []string{"artifacts_fts_insert", "artifacts_fts_delete", "artifacts_fts_update", "artifacts_initial_version", "artifacts_owner", "blob_references"} {
		var n int
		require.NoError(t, s.db.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE name = ?`, obj).Scan(&n))
		assert.Equal(t, 1, n, "%s survives the upgrade", obj)
	}
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "a-post", OwnerID: alice, Title: "Post-upgrade beacon", SourceBlobID: "b9", Tier: Tier1, Look: LookTide}))
	postVersions, err := s.ListVersions(ctx, alice, "a-post")
	require.NoError(t, err)
	assert.Len(t, postVersions, 1, "the initial-version trigger fires after the upgrade")
	require.NoError(t, s.UpdateArtifact(ctx, alice, "a-post", map[string]any{"title": "Post-upgrade lighthouse"}))
	var ftsNew int
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM artifacts_fts WHERE artifacts_fts MATCH 'lighthouse'`).Scan(&ftsNew))
	assert.Equal(t, 1, ftsNew, "the FTS update trigger fires after the upgrade")
}

// Databases at 058 predate hosted actions and themes. Migration 069 adds the
// inherited default. Pre-look artifacts render Folio and accept every
// canonical look after migration.
func TestPortableLookUpgradeFromMainBaseline(t *testing.T) {
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 58)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	legacy := &SQLiteStore{db: db, reads: db}
	ctx := context.Background()
	require.NoError(t, legacy.PutArtifact(ctx, &Artifact{ID: "pre-look", OwnerID: alice, Title: "Older tool", SourceBlobID: "b1", Tier: Tier1}))
	require.NoError(t, db.Close())

	s, err := OpenSQLite(path)
	require.NoError(t, err, "a main-line database must still start with look columns")
	t.Cleanup(func() { s.Close() })
	assert.Equal(t, headVersion(t), currentVersion(t, s))

	got, err := s.GetArtifact(ctx, alice, "pre-look")
	require.NoError(t, err)
	require.NotNil(t, got)
	assert.Equal(t, "", got.Look, "pre-look rows inherit")
	assert.Equal(t, LookFolio, ResolveLook(got.Look, ""))

	require.NoError(t, s.SetLibraryLook(ctx, OwnerID(alice), LookIris))
	lib, err := s.GetLibraryLook(ctx, OwnerID(alice))
	require.NoError(t, err)
	assert.Equal(t, LookIris, lib)
	require.NoError(t, s.UpdateArtifact(ctx, alice, "pre-look", map[string]any{"look": LookTide}))
	got, err = s.GetArtifact(ctx, alice, "pre-look")
	require.NoError(t, err)
	assert.Equal(t, LookTide, got.Look)
}

// Rolling back to 069 keeps supported choices and resets newer ones to inherit.
func TestPortableLookDowngradeKeepsOldSupportedValues(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	require.NoError(t, s.SetLibraryLook(ctx, OwnerID(alice), LookKiln))
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "d-old", OwnerID: alice, Title: "Old", SourceBlobID: "b", Tier: Tier1, Look: LookStudio}))
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "d-new", OwnerID: alice, Title: "New", SourceBlobID: "b", Tier: Tier1, Look: LookKiln}))

	require.NoError(t, goose.DownTo(s.db, "migrations", 69))
	assert.Equal(t, int64(69), currentVersion(t, s))

	lib, err := s.GetLibraryLook(ctx, OwnerID(alice))
	require.NoError(t, err)
	assert.Equal(t, "", lib, "a newer library look folds back to inherit")
	assert.Equal(t, LookStudio, storedLook(t, s, alice, "d-old"))
	assert.Equal(t, "", storedLook(t, s, alice, "d-new"))
	var ddl string
	require.NoError(t, s.db.QueryRowContext(ctx, `SELECT sql FROM sqlite_master WHERE name = 'artifacts'`).Scan(&ddl))
	assert.Contains(t, ddl, `'folio'`, "the narrowed CHECK still names folio:\n%s", ddl)
}

// storedLook reads an artifact's look straight from its row. A rolled-back
// schema lacks columns added since, which GetArtifact would ask for.
func storedLook(t *testing.T, s *SQLiteStore, owner int64, id string) string {
	t.Helper()
	var look string
	require.NoError(t, s.db.QueryRow(`SELECT look FROM artifacts WHERE owner_id = ? AND id = ?`, owner, id).Scan(&look))
	return look
}

func TestNightshadeUpgradeAndRollback(t *testing.T) {
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 70)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	legacy := &SQLiteStore{db: db, reads: db}
	ctx := context.Background()
	require.NoError(t, legacy.SetLibraryLook(ctx, OwnerID(alice), LookIris))
	require.NoError(t, legacy.PutArtifact(ctx, &Artifact{ID: "kept", OwnerID: alice, Title: "Existing", SourceBlobID: "b", Tier: Tier1, Look: LookTide}))
	require.Error(t, legacy.SetLibraryLook(ctx, OwnerID(alice), LookNightshade))
	require.Error(t, legacy.UpdateArtifact(ctx, alice, "kept", map[string]any{"look": LookNightshade}))
	require.NoError(t, db.Close())

	s, err := OpenSQLite(path)
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	checkLooks := func(owner OwnerID, id, library, override string) {
		t.Helper()
		look, err := s.GetLibraryLook(ctx, owner)
		require.NoError(t, err)
		assert.Equal(t, library, look)
		assert.Equal(t, override, storedLook(t, s, int64(owner), id))
	}
	checkLooks(OwnerID(alice), "kept", LookIris, LookTide)
	require.NoError(t, s.SetLibraryLook(ctx, OwnerID(2), LookNightshade))
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "added", OwnerID: 2, Title: "New", SourceBlobID: "b", Tier: Tier1, Look: LookNightshade}))
	checkLooks(OwnerID(2), "added", LookNightshade, LookNightshade)

	require.NoError(t, goose.DownTo(s.db, "migrations", 70))
	checkLooks(OwnerID(alice), "kept", LookIris, LookTide)
	checkLooks(OwnerID(2), "added", "", "")
}

// A hosted-actions installation has already passed the old preview numbers.
// Changing appearance must leave the saved approval, state and retry receipt intact.
func TestPortableLookUpgradeFromHostedActions(t *testing.T) {
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 62)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	db.SetMaxOpenConns(1)
	legacy := &SQLiteStore{db: db, reads: db}
	require.Equal(t, int64(62), currentVersion(t, legacy))
	ctx := t.Context()
	putVersioned(t, legacy, "a")
	target := ActionTarget{ArtifactID: "a", Viewer: 1, SourceRevision: ContentRevision("a-body-1"), Version: 1, Key: "items", Modify: true}
	require.NoError(t, legacy.SetActionPolicy(ctx, 1, "a", target.SourceRevision, ActionPolicy{SourceRevision: target.SourceRevision, Modify: true}))
	policy, err := legacy.GetActionPolicy(ctx, 1, "a")
	require.NoError(t, err)
	before, err := legacy.ReadAction(ctx, target, "op")
	require.NoError(t, err)
	change := ActionCommit{Version: before.Version, Revision: before.Revision, OperationID: "op", Fingerprint: "f1", RecordID: "record", Value: "saved"}
	receipt, err := legacy.CommitAction(ctx, target, change)
	require.NoError(t, err)
	require.NoError(t, legacy.Close())

	s, err := OpenSQLite(path)
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	require.Equal(t, headVersion(t), currentVersion(t, s))
	a, err := s.GetArtifact(ctx, 1, "a")
	require.NoError(t, err)
	require.Empty(t, a.Look)
	require.NoError(t, s.SetLibraryLook(ctx, 1, LookGrove))
	require.NoError(t, s.UpdateArtifact(ctx, 1, "a", map[string]any{"look": LookNightshade}))
	after, err := s.GetActionPolicy(ctx, 1, "a")
	require.NoError(t, err)
	require.Equal(t, policy, after)
	retry, err := s.CommitAction(ctx, target, change)
	require.NoError(t, err)
	require.Equal(t, receipt, retry)
	require.Equal(t, "saved", stateOf(t, s, "a")["items"])
	require.ErrorIs(t, s.SetState(ctx, 1, "a", 1, "items", "raw"), ErrActionRequired)
}

// Databases at 068 have mobile data but no theme columns. Changing a theme
// after the upgrade must leave the device, widget and relay schedule intact.
func TestPortableLookUpgradeFromMobile(t *testing.T) {
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 68)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO mobile_devices(id,owner_id,issuer,legacy,label,created,last_used,expires)
		VALUES ('device',1,'https://example.org',1,'Phone',1,1,9999999999);
		INSERT INTO artifacts(id,owner_id,source_blob_id) VALUES ('tool',1,'content');
		UPDATE artifact_versions SET home_blob_id='design', home_source_id='content' WHERE artifact_id='tool';
		INSERT INTO relay_schedules(id,artifact_id,viewer_id,url,state_key,interval_seconds,next_run_at,last_run_at,last_status,last_success_at)
		VALUES ('job','tool',1,'https://example.org/feed','data',3600,9000,200,503,100)`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s, err := OpenSQLite(path)
	require.NoError(t, err)
	defer s.Close()
	ctx := t.Context()
	require.Equal(t, headVersion(t), currentVersion(t, s))
	a, err := s.GetArtifact(ctx, 1, "tool")
	require.NoError(t, err)
	require.NotNil(t, a)
	require.Empty(t, a.Look)
	require.NoError(t, s.SetLibraryLook(ctx, 1, LookNightshade))
	require.NoError(t, s.UpdateArtifact(ctx, 1, "tool", map[string]any{"look": LookStudio}))
	version, err := s.GetVersion(ctx, 1, "tool", 1)
	require.NoError(t, err)
	require.Equal(t, "design", version.Home.BlobID)
	var label, integrity string
	var success, violations int
	require.NoError(t, s.db.QueryRow("SELECT label FROM mobile_devices WHERE id='device'").Scan(&label))
	require.Equal(t, "Phone", label)
	require.NoError(t, s.db.QueryRow("SELECT last_success_at FROM relay_schedules WHERE id='job'").Scan(&success))
	require.Equal(t, 100, success)
	require.NoError(t, s.db.QueryRow("PRAGMA integrity_check").Scan(&integrity))
	require.Equal(t, "ok", integrity)
	require.NoError(t, s.db.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&violations))
	require.Zero(t, violations)
}

// Recreate both preview sequences with their original numbering, including
// hosted actions at 061 and a restart after mobile has already landed.
func TestPortableLookUpgradeFromPreviews(t *testing.T) {
	registerOriginNormalizationMigration()
	const (
		two    = "069_portable_look.sql"
		six    = "070_portable_looks.sql"
		seven  = "071_nightshade.sql"
		hosted = "062_hosted_actions.sql"
	)
	for _, tc := range []struct {
		name  string
		base  int64
		files []string
		look  string
	}{
		{"early two looks", 58, []string{two}, LookStudio},
		{"early six looks", 58, []string{two, six}, LookIris},
		{"early nightshade", 58, []string{two, six, seven}, LookNightshade},
		{"nightshade with 062 already installed", 58, []string{two, six, seven, hosted}, LookNightshade},
		{"hosted actions at 061", 58, []string{two, six, hosted}, LookGrove},
		{"stacked two looks", 62, []string{two}, LookStudio},
		{"stacked six looks", 62, []string{two, six}, LookIris},
		{"stacked nightshade", 62, []string{two, six, seven}, LookNightshade},
		{"both previews then mobile", 62, []string{two, six, seven, "066_mobile_devices.sql", "067_home_widgets.sql", "068_relay_last_success.sql"}, LookNightshade},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := newMigratedTo(t, tc.base)
			db, err := sql.Open("sqlite", path)
			require.NoError(t, err)
			db.SetMaxOpenConns(1)
			preview := fstest.MapFS{}
			for i, name := range tc.files {
				body, err := migrationsFS.ReadFile("migrations/" + name)
				require.NoError(t, err)
				preview[fmt.Sprintf("migrations/%03d_preview.sql", tc.base+1+int64(i))] = &fstest.MapFile{Data: body}
			}
			goose.SetBaseFS(preview)
			defer goose.SetBaseFS(migrationsFS)
			require.NoError(t, goose.Up(db, "migrations"))
			if tc.base == 62 && len(tc.files) > 3 {
				// The stacked preview retained the original rows on adoption.
				_, err := db.Exec("INSERT INTO goose_db_version(version_id, is_applied) VALUES (59, 1), (60, 1), (61, 1)")
				require.NoError(t, err)
			}
			legacy := &SQLiteStore{db: db, reads: db}
			ctx := t.Context()
			require.NoError(t, legacy.SetLibraryLook(ctx, 1, tc.look))
			putVersioned(t, legacy, "a")
			require.NoError(t, legacy.UpdateArtifact(ctx, 1, "a", map[string]any{"look": tc.look}))
			require.NoError(t, legacy.Close())

			// Check the original selections, then save Nightshade on both
			// tables and verify that a second startup preserves the change.
			for _, want := range []string{tc.look, LookNightshade} {
				s, err := OpenSQLite(path)
				require.NoError(t, err)
				require.Equal(t, headVersion(t), currentVersion(t, s))
				var versions string
				require.NoError(t, s.db.QueryRow(`SELECT group_concat(version_id, ',' ORDER BY version_id)
					FROM goose_db_version WHERE is_applied AND (version_id=62 OR version_id BETWEEN 66 AND 71)`).Scan(&versions))
				require.Equal(t, "62,66,67,68,69,70,71", versions)
				_, err = s.GetActionPolicy(ctx, 1, "a")
				require.NoError(t, err)
				look, err := s.GetLibraryLook(ctx, 1)
				require.NoError(t, err)
				require.Equal(t, want, look)
				a, err := s.GetArtifact(ctx, 1, "a")
				require.NoError(t, err)
				require.Equal(t, want, a.Look)
				require.NoError(t, s.SetLibraryLook(ctx, 1, LookNightshade))
				require.NoError(t, s.UpdateArtifact(ctx, 1, "a", map[string]any{"look": LookNightshade}))
				require.NoError(t, s.Close())
			}
		})
	}
}
