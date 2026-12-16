package store

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Exh-1axc: every committed artifact_state write reports whose rows changed,
// so an open page can redraw. A writer that forgets to report is a page that
// silently stops updating, which is why each path is named here.

type stateChange struct {
	artifactID string
	principal  int64
}

type changeRecorder struct {
	mu   sync.Mutex
	seen []stateChange
}

func (r *changeRecorder) record(artifactID string, principal int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, stateChange{artifactID, principal})
}

// take returns what was recorded since the last call.
func (r *changeRecorder) take() []stateChange {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.seen
	r.seen = nil
	return out
}

func recordStateChanges(t *testing.T, s *SQLiteStore) *changeRecorder {
	t.Helper()
	r := &changeRecorder{}
	s.OnStateChange(r.record)
	return r
}

func TestEveryStateWriterReportsWhoseRowsChanged(t *testing.T) {
	ctx := context.Background()
	f := newSharedFixture(t, ShareStateOwn)
	s, id := f.s, f.artifactID
	r := recordStateChanges(t, s)
	aliceRows := []stateChange{{id, alice}}
	bobRows := []stateChange{{id, bob}}

	require.NoError(t, s.SetStateAsViewer(ctx, ViewerID(alice), id, "k", "v"))
	assert.Equal(t, aliceRows, r.take(), "owner set")

	require.NoError(t, s.SetStateAsViewer(ctx, ViewerID(bob), id, "k", "v"))
	assert.Equal(t, bobRows, r.take(), "a recipient in own-data mode writes their own rows")

	require.NoError(t, s.SetStateAsViewer(ctx, ViewerID(alice), id, "k2", "v", 1))
	assert.Equal(t, aliceRows, r.take(), "a version-checked set from a frame")

	require.NoError(t, s.DeleteStateAsViewer(ctx, ViewerID(alice), id, "k2", 1))
	assert.Equal(t, aliceRows, r.take(), "a version-checked delete from a frame")

	require.NoError(t, s.DeleteStateAsViewer(ctx, ViewerID(alice), id, "k"))
	assert.Equal(t, aliceRows, r.take(), "delete")

	require.NoError(t, s.ClearStateAsViewer(ctx, ViewerID(bob), id))
	assert.Equal(t, bobRows, r.take(), "clear")

	require.NoError(t, s.ImportState(ctx, alice, id, map[string]string{"a": "1"}, true))
	assert.Equal(t, aliceRows, r.take(), "import")

	_, err := s.CommitVersion(ctx, alice, id, VersionChange{BodyBlobID: strPtr("body-2")})
	require.NoError(t, err)
	r.take() // a body change snapshots state but does not change the rows
	_, err = s.RestoreVersion(ctx, alice, id, 1, 0, Provenance{}, "")
	require.NoError(t, err)
	assert.Equal(t, aliceRows, r.take(), "restore replaces the owner's rows with the snapshot")

	require.NoError(t, s.ClearConnectionData(ctx, alice, id))
	assert.Equal(t, aliceRows, r.take(), "erasing connected data")
}

func TestSharedModeReportsTheOwnersBoard(t *testing.T) {
	ctx := context.Background()
	f := newSharedFixture(t, ShareStateShared)
	r := recordStateChanges(t, f.s)

	require.NoError(t, f.s.SetStateAsViewer(ctx, ViewerID(bob), f.artifactID, "move", "e4"))
	assert.Equal(t, []stateChange{{f.artifactID, alice}}, r.take(),
		"Bob played on Alice's board, so Alice's open page is the one to wake")
}

func TestNothingIsReportedWhenNothingChanged(t *testing.T) {
	ctx := context.Background()
	f := newSharedFixture(t, ShareStateOwn)
	r := recordStateChanges(t, f.s)

	require.NoError(t, f.s.DeleteStateAsViewer(ctx, ViewerID(alice), f.artifactID, "never-stored"))
	require.NoError(t, f.s.ClearStateAsViewer(ctx, ViewerID(bob), f.artifactID))
	assert.Empty(t, r.take(), "an idempotent no-op delete should not wake open pages")

	assert.ErrorIs(t, f.s.SetStateAsViewer(ctx, ViewerID(alice), f.artifactID, "k", "v", 99), ErrVersionChanged)
	assert.ErrorIs(t, f.s.SetStateAsViewer(ctx, ViewerID(stranger), f.artifactID, "k", "v"), ErrNotFound)
	assert.Empty(t, r.take(), "a refused write changed nothing")
}

func TestStatePrincipalAsViewerFollowsModeAndAccess(t *testing.T) {
	ctx := context.Background()
	f := newSharedFixture(t, ShareStateOwn)

	p, isOwner, err := f.s.StatePrincipalAsViewer(ctx, ViewerID(alice), f.artifactID)
	require.NoError(t, err)
	assert.Equal(t, ViewerID(alice), p)
	assert.True(t, isOwner)

	p, isOwner, err = f.s.StatePrincipalAsViewer(ctx, ViewerID(bob), f.artifactID)
	require.NoError(t, err)
	assert.Equal(t, ViewerID(bob), p)
	assert.False(t, isOwner)

	_, err = f.s.db.ExecContext(ctx, "UPDATE artifacts SET share_state_mode = ? WHERE id = ?", ShareStateShared, f.artifactID)
	require.NoError(t, err)
	p, isOwner, err = f.s.StatePrincipalAsViewer(ctx, ViewerID(bob), f.artifactID)
	require.NoError(t, err)
	assert.Equal(t, ViewerID(alice), p)
	assert.False(t, isOwner)

	_, _, err = f.s.StatePrincipalAsViewer(ctx, ViewerID(stranger), f.artifactID)
	assert.ErrorIs(t, err, ErrNotFound, "a stranger gets the same answer as a missing artifact")
}

// stranger holds no account row, no artifact and no grant here.
const stranger int64 = 9999
