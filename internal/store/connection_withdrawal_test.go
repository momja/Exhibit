package store

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConnectionWithdrawalAfterRestore(t *testing.T) {
	s, ctx := newTestStore(t), t.Context()
	const id = "calendar"
	account := &ConnectionRecord{ID: "work", OwnerID: alice, Name: "Work", Provider: "calendar", Kind: "vendor",
		RecipeJSON: `{"origins":["https://example.test"]}`, EncryptedSecret: "sealed", ExternalRef: "work"}
	require.NoError(t, s.CreateConnection(ctx, account, -1))
	account, err := s.GetConnection(ctx, alice, account.ID)
	require.NoError(t, err)
	for _, artifact := range []string{id, "ordinary"} {
		require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: artifact, OwnerID: alice, Title: "Calendar", SourceBlobID: "v1", Tier: Tier1}))
		require.NoError(t, s.PutConnectionGrant(ctx, ConnectionGrantRecord{ArtifactID: artifact, ConnectionID: account.ID, ViewerID: alice}))
	}
	history := func(artifact string, want int) {
		t.Helper()
		var count int
		require.NoError(t, s.db.QueryRowContext(ctx, "SELECT count(*) FROM artifact_setup_decisions WHERE artifact_id=?", artifact).Scan(&count))
		require.Equal(t, want, count)
	}
	// A failure after staging the declaration must leave no history.
	_, err = s.CommitVersion(ctx, alice, "ordinary", VersionChange{
		CheckOnly: true, Setup: setupFixture(), Updates: map[string]any{"invalid": true},
	})
	require.ErrorIs(t, err, ErrNotUpdatable)
	history("ordinary", 0)
	declare := func() *ArtifactSetup {
		t.Helper()
		_, err := s.CommitVersion(ctx, alice, id, VersionChange{Setup: setupFixture(), CheckOnly: true})
		require.NoError(t, err)
		return savedSetup(t, s, id)
	}
	_, err = s.CommitVersion(ctx, alice, id, VersionChange{BodyBlobID: strPtr("v2"), Setup: setupFixture()})
	require.NoError(t, err)
	current := savedSetup(t, s, id)
	require.Empty(t, current.Decisions, "an unanswered request is invisible to owner decisions")
	require.Equal(t, current, declare())
	history(id, 4) // service, site, relay and AI

	// Restoring the older HTML retires the entire declaration. The owner
	// then disconnects this saved account across the library.
	_, err = s.RestoreVersion(ctx, alice, id, 1, 2, Provenance{Origin: VersionRestore}, "")
	require.NoError(t, err)
	restored, err := s.GetArtifactSetup(ctx, alice, id)
	require.NoError(t, err)
	require.Nil(t, restored)
	require.NoError(t, s.RevokeConnection(ctx, account, current.Connections[0].Fingerprint))
	history("ordinary", 0)
	renewed := declare()
	require.Equal(t, map[string]string{"connection:calendar:calendar-v1": "denied"}, renewed.Decisions)
	require.Equal(t, renewed, declare())
	history(id, 4)
	_, err = s.DeleteArtifact(ctx, alice, id)
	require.NoError(t, err)
	history(id, 0)
}
