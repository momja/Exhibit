package store

import (
	"database/sql"
	"testing"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/require"
)

func setupFixture() *ArtifactSetup {
	return &ArtifactSetup{
		Agent: "Library builder",
		Connections: []SetupConnection{{
			Provider: "calendar", Fingerprint: "calendar-v1", Reason: "Show meetings.", Optional: true,
		}},
		AI:    &SetupAI{Reason: "Summarize meetings."},
		Sites: []string{"https://example.test"},
	}
}

func savedSetup(t *testing.T, s *SQLiteStore, id string) *ArtifactSetup {
	t.Helper()
	setup, err := s.GetArtifactSetup(t.Context(), alice, id)
	require.NoError(t, err)
	require.NotNil(t, setup)
	return setup
}

func reviewedSetup(s *ArtifactSetup) SetupChoice {
	return SetupChoice{ExpectedDecisions: s.Decisions, ExpectedAccessRevision: s.AccessRevision}
}

func TestArtifactSetupUpgradeAndRestart(t *testing.T) {
	ctx := t.Context()
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 72)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	old := &SQLiteStore{db: db, reads: db}
	require.NoError(t, old.PutArtifact(ctx, &Artifact{ID: "old", OwnerID: alice, Title: "Calendar", SourceBlobID: "source", Tier: Tier1}))
	// Insert using the pre-upgrade schema, which has no presentation bit.
	_, err = db.ExecContext(ctx, `INSERT INTO artifact_connection_requests(id,owner_id,artifact_id,provider,reason)
		VALUES ('pending',?,'old','calendar',?)`, alice, "Keep the built-in chat's explanation.")
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s, err := OpenSQLite(path)
	require.NoError(t, err)
	require.Equal(t, headVersion(t), currentVersion(t, s))
	missing, err := s.GetArtifactSetup(ctx, alice, "old")
	require.NoError(t, err)
	require.Nil(t, missing, "upgrading must not create a review")
	setup := setupFixture()
	setup.Updated = true
	rev := ContentRevision("source")
	_, err = s.CommitVersion(ctx, alice, "old", VersionChange{CheckOnly: true, ExpectedSourceRevision: &rev, Setup: setup})
	require.NoError(t, err)
	first := savedSetup(t, s, "old")
	require.NoError(t, uuid.Validate(first.ID))
	require.Equal(t, rev, first.SourceRevision)
	require.Equal(t, &first.Connections[0], first.RequestedConnection(first.ID, "calendar", "calendar-v1"))
	require.Nil(t, first.RequestedConnection(first.ID, "calendar", "other-service"))
	require.Nil(t, first.RequestedConnection("stale", "calendar", "calendar-v1"))
	require.True(t, first.Updated)
	require.Equal(t, setup.Agent, first.Agent)
	require.Equal(t, setup.AI, first.AI)
	require.Equal(t, setup.Connections, first.Connections)
	require.Equal(t, setup.Sites, first.Sites)
	choice := reviewedSetup(first)
	choice.Decisions = map[string]string{"ai": "deferred", "connection:calendar:calendar-v1": "denied"}
	require.NoError(t, s.ApplyArtifactSetup(ctx, alice, "old", first.ID, choice))
	require.NoError(t, s.Close())

	reopened, err := OpenSQLite(path)
	require.NoError(t, err)
	t.Cleanup(func() { reopened.Close() })
	current := savedSetup(t, reopened, "old")
	require.Equal(t, first.ID, current.ID)
	require.Equal(t, choice.Decisions, current.Decisions)
	requests, err := reopened.ListArtifactConnectionRequests(ctx, alice, "old")
	require.NoError(t, err)
	require.Len(t, requests, 1)
	require.Equal(t, "pending", requests[0].ID, "MCP setup must not consume a built-in chat request")
	require.False(t, requests[0].Seen)
	require.NoError(t, reopened.MarkConnectionRequestsSeen(ctx, alice, "old", []string{"pending"}))

	// Rolling back the setup tables must leave the source, independent
	// permissions and built-in suggestions usable by the previous release.
	require.NoError(t, reopened.UpdateArtifact(ctx, alice, "old", map[string]any{"inference_approved": true}))
	require.NoError(t, goose.DownTo(reopened.db, "migrations", 72))
	// Read the row directly: the rolled-back schema also lacks columns added
	// after 073, which GetArtifact would ask for.
	var inferenceApproved bool
	var sourceBlobID string
	require.NoError(t, reopened.db.QueryRowContext(ctx,
		`SELECT inference_approved, source_blob_id FROM artifacts WHERE owner_id = ? AND id = ?`, alice, "old").
		Scan(&inferenceApproved, &sourceBlobID))
	require.True(t, inferenceApproved)
	require.Equal(t, "source", sourceBlobID)
	require.NoError(t, reopened.UpdateArtifact(ctx, alice, "old", map[string]any{"inference_approved": false}))
	var explanation string
	require.NoError(t, reopened.db.QueryRowContext(ctx, `SELECT reason FROM artifact_connection_requests
		WHERE artifact_id='old' AND owner_id=? AND id='pending'`, alice).Scan(&explanation))
	require.Equal(t, "Keep the built-in chat's explanation.", explanation)
}

func TestArtifactSetupWritesAreAtomic(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	a := &Artifact{ID: "calendar", OwnerID: alice, Title: "Calendar", SourceBlobID: "initial", Tier: Tier1, InitialSetup: setupFixture()}
	_, err := s.db.ExecContext(ctx, `CREATE TRIGGER fail_setup BEFORE INSERT ON artifact_setups
		BEGIN SELECT RAISE(ABORT, 'setup unavailable'); END`)
	require.NoError(t, err)
	require.ErrorContains(t, s.PutArtifact(ctx, a), "setup unavailable")
	missing, err := s.GetArtifact(ctx, alice, a.ID)
	require.NoError(t, err)
	require.Nil(t, missing)
	_, err = s.db.ExecContext(ctx, "DROP TRIGGER fail_setup")
	require.NoError(t, err)
	require.NoError(t, s.PutArtifact(ctx, a))
	initial := savedSetup(t, s, a.ID)
	rev := ContentRevision(a.SourceBlobID)
	change := VersionChange{
		BodyBlobID: strPtr("new"), ExpectedSourceRevision: &rev,
		Setup: &ArtifactSetup{Agent: "Changed"}, Updates: map[string]any{"title": "Replaced", "invalid": true},
	}
	_, err = s.CommitVersion(ctx, alice, a.ID, change)
	require.ErrorIs(t, err, ErrNotUpdatable, "late failure after staging setup and recording version")
	change.Updates = nil
	change.ExpectedSourceRevision = strPtr("stale")
	_, err = s.CommitVersion(ctx, alice, a.ID, change)
	require.ErrorIs(t, err, ErrSourceChanged)
	_, err = s.CommitVersion(ctx, bob, a.ID, change)
	require.ErrorIs(t, err, ErrNotFound)
	got, err := s.GetArtifact(ctx, alice, a.ID)
	require.NoError(t, err)
	require.Equal(t, 1, got.VersionSeq)
	require.Equal(t, a.Title, got.Title)
	require.Equal(t, a.SourceBlobID, got.SourceBlobID)
	require.Equal(t, initial, savedSetup(t, s, a.ID))
}

func TestArtifactSetupSurvivesWidgetOnlyRestore(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	require.NoError(t, s.PutArtifact(ctx, &Artifact{
		ID: "calendar", OwnerID: alice, Title: "Calendar", SourceBlobID: "page", Tier: Tier1, InitialSetup: setupFixture(),
	}))
	_, err := s.CommitVersion(ctx, alice, "calendar", VersionChange{WidgetBlobID: strPtr("new-widget")})
	require.NoError(t, err)
	// The current requests can differ from those in effect when the
	// source first appeared. Restoring the widget must keep the latest.
	latest := setupFixture()
	latest.AI.Reason = "Suggest a meeting time."
	_, err = s.CommitVersion(ctx, alice, "calendar", VersionChange{CheckOnly: true, Setup: latest})
	require.NoError(t, err)
	before := savedSetup(t, s, "calendar")
	restored, err := s.RestoreVersion(ctx, alice, "calendar", 1, 2, Provenance{Origin: VersionRestore}, "")
	require.NoError(t, err)
	require.Empty(t, restored.WidgetBlobID)
	require.Equal(t, before, savedSetup(t, s, "calendar"))
}

func TestArtifactSetupLifecycle(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	seedOwnerAccounts(t, s)
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "source", OwnerID: alice, Title: "Calendar", SourceBlobID: "v1", Tier: Tier1, InitialSetup: setupFixture()}))
	original := savedSetup(t, s, "source")
	decision := reviewedSetup(original)
	decision.Decisions = map[string]string{"ai": "denied"}
	_, err := s.CreateGrant(ctx, alice, "source", bob)
	require.NoError(t, err)
	require.ErrorIs(t, s.ApplyArtifactSetup(ctx, alice, "source", original.ID, decision), ErrSetupConflict, "sharing changed after review")
	decision.ExpectedAccessRevision = savedSetup(t, s, "source").AccessRevision
	foreign, err := s.GetArtifactSetup(ctx, bob, "source")
	require.NoError(t, err)
	require.Nil(t, foreign)
	require.ErrorIs(t, s.ApplyArtifactSetup(ctx, bob, "source", original.ID, decision), ErrNotFound)
	require.NoError(t, s.ApplyArtifactSetup(ctx, alice, "source", original.ID, decision))
	require.NoError(t, s.UpdateArtifact(ctx, alice, "source", map[string]any{"title": "Renamed"}))
	_, err = s.CommitVersion(ctx, alice, "source", VersionChange{WidgetBlobID: strPtr("new-widget")})
	require.NoError(t, err)
	require.Equal(t, original.ID, savedSetup(t, s, "source").ID)
	_, err = s.CommitVersion(ctx, alice, "source", VersionChange{CheckOnly: true, Setup: setupFixture()})
	require.NoError(t, err)
	require.Equal(t, original.ID, savedSetup(t, s, "source").ID, "identical retry cannot interrupt a sign-in")

	created, err := s.DuplicateArtifact(ctx, alice, "source", ArtifactDuplicate{
		ID: "copy", Title: "Copy", BodyBlobID: "copy-body", WidgetBlobID: "copy-widget", SourceVersion: 2, CopyData: true, CopyShareSettings: true,
	})
	require.NoError(t, err)
	require.True(t, created)
	assertAbsent := func(id string) {
		t.Helper()
		got, err := s.GetArtifactSetup(ctx, alice, id)
		require.NoError(t, err)
		require.Nil(t, got)
	}
	assertAbsent("copy")
	_, err = s.CommitVersion(ctx, alice, "copy", VersionChange{BodyBlobID: strPtr("new-copy"), Setup: setupFixture()})
	require.NoError(t, err)
	require.Empty(t, savedSetup(t, s, "copy").Decisions)

	// A source edit outside MCP and a restore to the original blob must
	// both leave the old request retired. The owner's choice survives both.
	_, err = s.CommitVersion(ctx, alice, "source", VersionChange{BodyBlobID: strPtr("v3")})
	require.NoError(t, err)
	assertAbsent("source")
	_, err = s.RestoreVersion(ctx, alice, "source", 1, 3, Provenance{Origin: VersionRestore}, "")
	require.NoError(t, err)
	assertAbsent("source")
	_, err = s.CommitVersion(ctx, alice, "source", VersionChange{CheckOnly: true, Setup: setupFixture()})
	require.NoError(t, err)
	resubmitted := savedSetup(t, s, "source")
	require.Equal(t, decision.Decisions, resubmitted.Decisions)
	require.Equal(t, original.SourceRevision, resubmitted.SourceRevision)
	require.NotEqual(t, original.ID, resubmitted.ID)
	require.ErrorIs(t, s.ApplyArtifactSetup(ctx, alice, "source", original.ID, reviewedSetup(resubmitted)), ErrSetupConflict)
	_, err = s.ReplaceArtifactSnapshot(ctx, alice, "source", ArtifactSnapshot{SourceBlobID: "fetched"})
	require.NoError(t, err)
	assertAbsent("source")
	_, err = s.DeleteArtifact(ctx, alice, "source")
	require.NoError(t, err)
	var decisions int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT count(*) FROM artifact_setup_decisions WHERE artifact_id='source'").Scan(&decisions))
	require.Zero(t, decisions)
}

func TestArtifactSetupChoicesAreAtomicAndRespectLaterOwnerDecisions(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "review", OwnerID: alice, Title: "Review", SourceBlobID: "body", Tier: Tier1, InitialSetup: setupFixture()}))
	setup := savedSetup(t, s, "review")
	const site = "https://example.test"
	apply := func(c SetupChoice) error { return s.ApplyArtifactSetup(ctx, alice, "review", setup.ID, c) }
	approve := reviewedSetup(setup)
	approve.ApproveAI, approve.ApproveRelay, approve.AllowSites = true, true, []string{site}
	approve.Decisions = map[string]string{"ai": "invalid"}
	require.Error(t, apply(approve), "invalid final decision must roll back every grant")
	require.Equal(t, setup, savedSetup(t, s, "review"))
	approve.Decisions = map[string]string{"ai": "approved"}
	seen := reviewedSetup(setup)
	seen.Decisions = map[string]string{"ai": "seen"}
	require.NoError(t, apply(seen))
	require.ErrorIs(t, apply(approve), ErrSetupConflict, "second tab has an older decision map")
	approve.ExpectedDecisions = seen.Decisions
	require.NoError(t, apply(approve))
	granted := savedSetup(t, s, "review")
	require.NotEqual(t, setup.AccessRevision, granted.AccessRevision)
	got, err := s.GetArtifact(ctx, alice, "review")
	require.NoError(t, err)
	require.True(t, got.InferenceApproved)
	require.Equal(t, []string{site}, got.NetworkAllowlist)
	relay, err := s.GetRelayGrant(ctx, alice, "review")
	require.NoError(t, err)
	require.True(t, relay.Allowed)

	for _, revoke := range []func() error{
		func() error { return s.SetOriginDecision(ctx, alice, "review", site, DecisionBlock, "user") },
		func() error { return s.SetRelayGrant(ctx, alice, "review", RelayGrant{}) },
		func() error {
			return s.UpdateArtifact(ctx, alice, "review", map[string]any{"inference_approved": false})
		},
	} {
		snapshot := savedSetup(t, s, "review")
		approve.ExpectedAccessRevision, approve.ExpectedDecisions = snapshot.AccessRevision, snapshot.Decisions
		require.NoError(t, revoke())
		require.ErrorIs(t, apply(approve), ErrSetupConflict)
	}
	got, err = s.GetArtifact(ctx, alice, "review")
	require.NoError(t, err)
	require.False(t, got.InferenceApproved)
	require.Empty(t, got.NetworkAllowlist)
	relay, err = s.GetRelayGrant(ctx, alice, "review")
	require.NoError(t, err)
	require.False(t, relay.Allowed)
}

func TestArtifactSetupTracksOnlyOwnerRevocations(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	seedOwnerAccounts(t, s)
	const site = "https://example.test"
	for _, id := range []string{"review", "ordinary"} {
		a := &Artifact{ID: id, OwnerID: alice, Title: id, SourceBlobID: id + "-body", Tier: Tier1}
		if id == "review" {
			a.InitialSetup = setupFixture()
		}
		require.NoError(t, s.PutArtifact(ctx, a))
		_, err := s.CreateGrant(ctx, alice, id, bob)
		require.NoError(t, err)
		// A recipient does not answer the owner's requests. Nor does a
		// settings form that resubmits an unrelated unchecked permission.
		require.NoError(t, s.SetRelayGrant(ctx, bob, id, RelayGrant{Allowed: true}))
		require.NoError(t, s.SetRelayGrant(ctx, bob, id, RelayGrant{}))
		require.NoError(t, s.SetRelayGrant(ctx, alice, id, RelayGrant{}))
		require.NoError(t, s.UpdateArtifact(ctx, alice, id, map[string]any{"inference_approved": false}))
		require.NoError(t, s.UpdateArtifact(ctx, alice, id, map[string]any{"network_allowlist": []string{site}, "inference_approved": true}))
		require.NoError(t, s.ReplaceAllowedOrigins(ctx, alice, id, []string{"https://EXAMPLE.test:443/"}, "user"))
		require.NoError(t, s.SetRelayGrant(ctx, alice, id, RelayGrant{Allowed: true}))
		if id == "review" {
			require.Empty(t, savedSetup(t, s, id).Decisions)
		}
		require.NoError(t, s.UpdateArtifact(ctx, alice, id, map[string]any{"network_allowlist": []string{}, "inference_approved": false}))
		require.NoError(t, s.SetRelayGrant(ctx, alice, id, RelayGrant{}))
	}
	require.Equal(t, map[string]string{"site:" + site: "denied", "ai": "denied", "relay": "denied"}, savedSetup(t, s, "review").Decisions)
	var count int
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT count(*) FROM artifact_setup_decisions WHERE artifact_id='ordinary'").Scan(&count))
	require.Zero(t, count, "non-MCP artifacts have no setup history")
	// Deleting an artifact cascades to origins and must not recreate a
	// decision after the artifact itself has been removed.
	require.NoError(t, s.SetOriginDecision(ctx, alice, "review", site, DecisionAllow, "user"))
	_, err := s.DeleteArtifact(ctx, alice, "review")
	require.NoError(t, err)
	require.NoError(t, s.db.QueryRowContext(ctx, "SELECT count(*) FROM artifact_setup_decisions").Scan(&count))
	require.Zero(t, count)
}

func TestArtifactSetupRejectsChangesToSharingDuringReview(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	seedOwnerAccounts(t, s)
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "board", OwnerID: alice, Title: "Board", SourceBlobID: "body", Tier: Tier1, InitialSetup: setupFixture()}))
	review := savedSetup(t, s, "board")
	approve := reviewedSetup(review)
	approve.ApproveAI = true
	_, err := s.CreateAnonymousLink(ctx, alice, "board")
	require.NoError(t, err)
	require.ErrorIs(t, s.ApplyArtifactSetup(ctx, alice, "board", review.ID, approve), ErrSetupConflict)
	approve.ExpectedAccessRevision = savedSetup(t, s, "board").AccessRevision
	require.NoError(t, s.UpdateArtifact(ctx, alice, "board", map[string]any{"share_state_mode": ShareStateShared}))
	require.ErrorIs(t, s.ApplyArtifactSetup(ctx, alice, "board", review.ID, approve), ErrSetupConflict)
}

func TestArtifactSetupRevisionChecksWithinCommit(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	a := &Artifact{ID: "calendar", OwnerID: alice, Title: "Calendar", SourceBlobID: "source", Tier: Tier1, InitialSetup: setupFixture()}
	require.NoError(t, s.PutArtifact(ctx, a))
	previous := savedSetup(t, s, a.ID).DeclarationRevision()
	rev := ContentRevision(a.SourceBlobID)
	replacement := setupFixture()
	replacement.AI.Reason = "Prepare notes."
	change := VersionChange{CheckOnly: true, ExpectedSourceRevision: &rev, ExpectedSetupRevision: &previous, Setup: replacement}
	_, err := s.CommitVersion(ctx, alice, a.ID, change)
	require.NoError(t, err)
	current := savedSetup(t, s, a.ID)
	require.Equal(t, rev, current.SourceRevision)
	require.NotEqual(t, previous, current.DeclarationRevision())
	require.Equal(t, replacement.AI, current.AI)

	// Both clients read the same HTML. Stale requests must fail in the
	// transaction even if an earlier check would have succeeded.
	for _, stale := range []VersionChange{
		{CheckOnly: true},
		{CheckOnly: true, Setup: setupFixture()},
		{BodyBlobID: strPtr("changed"), Setup: &ArtifactSetup{Agent: "Builder"}},
	} {
		stale.ExpectedSourceRevision = &rev
		stale.ExpectedSetupRevision = &previous
		stale.Updates = map[string]any{"title": "Replaced"}
		_, err = s.CommitVersion(ctx, bob, a.ID, stale)
		require.ErrorIs(t, err, ErrNotFound)
		_, err = s.CommitVersion(ctx, alice, a.ID, stale)
		require.ErrorIs(t, err, ErrSourceChanged)
	}
	change.ExpectedSetupRevision = strPtr(current.DeclarationRevision())
	_, err = s.CommitVersion(ctx, alice, a.ID, change)
	require.NoError(t, err)
	require.Equal(t, current, savedSetup(t, s, a.ID))
	got, err := s.GetArtifact(ctx, alice, a.ID)
	require.NoError(t, err)
	require.Equal(t, 1, got.VersionSeq)
	require.Equal(t, a.Title, got.Title)
	require.Equal(t, a.SourceBlobID, got.SourceBlobID)
}
