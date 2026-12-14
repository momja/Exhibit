package store

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHostedActionCommitAndRetry(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	putVersioned(t, s, "a")
	target := ActionTarget{ArtifactID: "a", Viewer: 1, SourceRevision: ContentRevision("a-body-1"), Version: 1, Key: "items", Modify: true}
	_, err := s.ReadAction(ctx, target, "op")
	require.ErrorIs(t, err, ErrActionApproval)
	require.NoError(t, s.SetActionPolicy(ctx, 1, "a", target.SourceRevision, ActionPolicy{SourceRevision: target.SourceRevision, Modify: true}))
	require.ErrorIs(t, s.SetState(ctx, 1, "a", 1, "items", "raw"), ErrActionRequired)
	require.ErrorIs(t, s.SetStateAsViewer(ctx, 1, "a", "items", "raw", 1), ErrActionRequired)
	require.ErrorIs(t, s.ClearStateAsViewer(ctx, 1, "a"), ErrActionRequired)
	require.ErrorIs(t, s.DeleteStateAsViewer(ctx, 1, "a", "items", 1), ErrActionRequired)
	before, err := s.ReadAction(ctx, target, "op")
	require.NoError(t, err)
	require.Nil(t, before.Value)
	events := 0
	s.OnStateChange(func(id string, p int64) { events++ })
	c := ActionCommit{Version: before.Version, Revision: before.Revision, OperationID: "op", Fingerprint: "f1", RecordID: "one", Value: "one"}
	saved, err := s.CommitAction(ctx, target, c)
	require.NoError(t, err)
	require.EqualValues(t, 1, saved.Revision)
	c.Value = "different proposal after simultaneous retry"
	retry, err := s.CommitAction(ctx, target, c)
	require.NoError(t, err)
	require.Equal(t, saved, retry)
	c.Fingerprint = "different request"
	_, err = s.CommitAction(ctx, target, c)
	require.ErrorIs(t, err, ErrOperationReused)
	c.OperationID = "op2"
	_, err = s.CommitAction(ctx, target, c)
	require.EqualError(t, err, (&ActionConflict{Expected: 0, Current: 1}).Error())
	require.Equal(t, 1, events)
	require.Equal(t, "one", stateOf(t, s, "a")["items"])
	c.Revision = 1
	c.Value = "two"
	_, err = s.CommitAction(ctx, target, c)
	require.NoError(t, err)
	require.NoError(t, s.ImportState(ctx, 1, "a", map[string]string{"items": "owner import"}, true))
	c.Revision = 2
	c.OperationID = "op3"
	_, err = s.CommitAction(ctx, target, c)
	var conflict *ActionConflict
	require.ErrorAs(t, err, &conflict)
	require.Greater(t, conflict.Current, int64(2))
	require.Equal(t, "owner import", stateOf(t, s, "a")["items"])
	current, err := s.GetActionPolicy(ctx, 1, "a")
	require.NoError(t, err)
	require.NoError(t, s.SetActionPolicy(ctx, 1, "a", target.SourceRevision, ActionPolicy{Approval: current.Approval}))
	_, err = s.CommitAction(ctx, target, c)
	require.ErrorIs(t, err, ErrActionApproval)
	require.ErrorIs(t, s.SetStateAsViewer(ctx, 1, "a", "items", "raw"), ErrActionRequired)
}

func TestHostedActionAuthorizationAtCommit(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	seedOwnerAccounts(t, s)
	putVersioned(t, s, "a")
	_, err := s.CreateGrant(ctx, 1, "a", 2)
	require.NoError(t, err)
	target := ActionTarget{ArtifactID: "a", Viewer: 2, SourceRevision: ContentRevision("a-body-1"), Version: 1, Key: "items"}
	g, err := s.CreateAgentGrant(ctx, 1, "one", "", "hash")
	require.NoError(t, err)
	require.NoError(t, s.SetActionPolicy(ctx, 1, "a", target.SourceRevision, ActionPolicy{SourceRevision: target.SourceRevision, Grants: []string{g.ID}}))
	snapshot, err := s.ReadAction(ctx, target, "op")
	require.NoError(t, err)
	c := ActionCommit{Version: snapshot.Version, OperationID: "op", Fingerprint: "fp", RecordID: "1", Value: "owned by recipient"}
	target.GrantID = g.ID
	_, err = s.ReadAction(ctx, target, "op")
	require.ErrorIs(t, err, ErrNotFound)
	target.GrantID = ""
	require.NoError(t, s.UpdateArtifact(ctx, 1, "a", map[string]any{"share_state_mode": "shared"}))
	// The owner can switch modes between checking the host policy and
	// reading the snapshot, even before the form has a version to send.
	frame := target
	frame.FramePrincipal = 2
	_, err = s.ReadAction(ctx, frame, "")
	require.ErrorIs(t, err, ErrVersionChanged)
	frame.FramePrincipal = 1
	_, err = s.ReadAction(ctx, frame, "")
	require.NoError(t, err)
	_, err = s.CommitAction(ctx, target, c)
	require.ErrorIs(t, err, ErrVersionChanged)
	target.Viewer = 1
	target.GrantID = g.ID
	snapshot, err = s.ReadAction(ctx, target, "op")
	require.NoError(t, err)
	c.Version = snapshot.Version
	require.NoError(t, s.DeleteAgentGrant(ctx, 1, g.ID))
	_, err = s.CommitAction(ctx, target, c)
	require.ErrorIs(t, err, ErrActionApproval)
	require.Empty(t, stateOf(t, s, "a"))
	target.GrantID = ""
	_, err = s.CommitVersion(ctx, 1, "a", VersionChange{Provenance: Provenance{Origin: VersionEdit}, BodyBlobID: strPtr("replacement"), SourceText: strPtr("new code")})
	require.NoError(t, err)
	_, err = s.CommitAction(ctx, target, c)
	require.ErrorIs(t, err, ErrVersionChanged)
	target.SourceRevision = ContentRevision("replacement")
	target.Version++
	_, err = s.ReadAction(ctx, target, "op")
	require.ErrorIs(t, err, ErrActionApproval)
	require.ErrorIs(t, s.SetStateAsViewer(ctx, 1, "a", "items", "raw", 2), ErrActionRequired)
}

func TestHostedActionRechecksDisabledOwner(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	seedOwnerAccounts(t, s)
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "app", OwnerID: 2, Title: "App", SourceBlobID: "body", Tier: Tier1}))
	g, err := s.CreateAgentGrant(ctx, 2, "test", "", "digest")
	require.NoError(t, err)
	source := ContentRevision("body")
	require.NoError(t, s.SetActionPolicy(ctx, 2, "app", source, ActionPolicy{SourceRevision: source, Grants: []string{g.ID}, Modify: true}))
	for _, target := range []ActionTarget{
		{ArtifactID: "app", Viewer: 2, SourceRevision: source, Version: 1, Key: "log", GrantID: g.ID},
		{ArtifactID: "app", Viewer: 2, SourceRevision: source, Version: 1, Key: "log", Modify: true},
	} {
		before, err := s.ReadAction(ctx, target, "op")
		require.NoError(t, err)
		require.NoError(t, s.SetUserDisabled(ctx, 2, true))
		// Suspension leaves the credential in place. A check of the grant ID alone would let this commit.
		grants, err := s.ListAgentGrants(ctx, 2)
		require.NoError(t, err)
		require.Len(t, grants, 1)
		_, err = s.CommitAction(ctx, target, ActionCommit{Version: before.Version, Revision: before.Revision, OperationID: "op", Fingerprint: "fp", RecordID: "id", Value: "changed"})
		require.ErrorIs(t, err, ErrActionApproval)
		_, err = s.ReadAction(ctx, target, "op")
		require.ErrorIs(t, err, ErrActionApproval)
		require.NoError(t, s.SetUserDisabled(ctx, 2, false))
		after, err := s.ReadAction(ctx, target, "op")
		require.NoError(t, err)
		require.Equal(t, before, after, "no data, revision or receipt changed")
	}
}

func TestHostedActionRechecksSuspendedViewer(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	seedOwnerAccounts(t, s)
	putVersioned(t, s, "a")
	_, err := s.CreateGrant(ctx, 1, "a", 2)
	require.NoError(t, err)
	target := ActionTarget{ArtifactID: "a", Viewer: 2, Version: 1, SourceRevision: ContentRevision("a-body-1"), Key: "items"}
	require.NoError(t, s.SetActionPolicy(ctx, 1, "a", target.SourceRevision, ActionPolicy{SourceRevision: target.SourceRevision}))
	for _, mode := range []string{ShareStateOwn, ShareStateShared} {
		require.NoError(t, s.UpdateArtifact(ctx, 1, "a", map[string]any{"share_state_mode": mode}))
		target.FramePrincipal = 2
		if mode == ShareStateShared {
			target.FramePrincipal = 1
		}
		before, err := s.ReadAction(ctx, target, "op")
		require.NoError(t, err)
		// Disabling a recipient leaves the grant and the owner's account intact.
		require.NoError(t, s.SetUserDisabled(ctx, 2, true))
		_, err = s.CommitAction(ctx, target, ActionCommit{Version: before.Version, Revision: before.Revision, OperationID: "op", Fingerprint: "f", RecordID: "one", Value: "from suspended recipient"})
		require.ErrorIs(t, err, ErrNotFound)
		_, err = s.ReadAction(ctx, target, "")
		require.ErrorIs(t, err, ErrNotFound)
		require.NoError(t, s.SetUserDisabled(ctx, 2, false))
		after, err := s.ReadAction(ctx, target, "op")
		require.NoError(t, err)
		require.Equal(t, before, after, "no state, head or receipt changed")
	}
}
