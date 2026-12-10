package store

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mct-r8if: a live link resolves to its artifact only for a viewer who could
// already open that artifact. Everyone else, and every dead link, reads ""
// exactly like a link that never existed, so the lookup is no oracle.
func TestArtifactIDForShareLinkReadableBy(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	seedOwnerAccounts(t, s)
	carol := seedThirdAccount(t, s)
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: "tool", OwnerID: alice, Title: "Tool", SourceBlobID: "fixture", Tier: Tier1}))
	link, err := s.CreateAnonymousLink(ctx, alice, "tool")
	require.NoError(t, err)
	_, err = s.CreateGrant(ctx, alice, "tool", bob)
	require.NoError(t, err)

	resolve := func(viewer int64, shareID string) string {
		t.Helper()
		id, err := s.ArtifactIDForShareLinkReadableBy(ctx, ViewerID(viewer), shareID)
		require.NoError(t, err)
		return id
	}
	assert.Equal(t, "tool", resolve(alice, link.ID), "owner")
	assert.Equal(t, "tool", resolve(bob, link.ID), "grantee")
	assert.Empty(t, resolve(carol, link.ID), "a signed-in stranger learns nothing")
	assert.Empty(t, resolve(0, link.ID), "an unresolved principal fails closed")
	assert.Empty(t, resolve(alice, "no-such-link"), "unknown link")

	require.NoError(t, s.DeleteGrant(ctx, alice, "tool", bob))
	assert.Empty(t, resolve(bob, link.ID), "a revoked grantee")

	replaced, err := s.ReplaceAnonymousLink(ctx, alice, "tool", "replacement")
	require.NoError(t, err)
	assert.Empty(t, resolve(alice, link.ID), "a replaced link resolves for nobody, the owner included")
	assert.Equal(t, "tool", resolve(alice, replaced.ID))
}
