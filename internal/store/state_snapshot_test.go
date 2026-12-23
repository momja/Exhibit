package store

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// The owner switches to private state and then saves, both while a recipient's
// read waits for the writer. The recipient must never see that private save.
func TestRecipientReadDoesNotStraddleSwitchToPrivateState(t *testing.T) {
	f := newSharedFixture(t, ShareStateShared)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	// A data policy is what makes the recipient's read need the writer.
	putPolicyConnection(t, f.s, alice, "policy", "https://api.example.test")
	require.NoError(t, f.s.PutConnectionGrant(ctx, ConnectionGrantRecord{ArtifactID: f.artifactID, ViewerID: alice, ConnectionID: "policy"}))

	waits := f.s.db.Stats().WaitCount
	tx, err := f.s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	require.NoError(t, updateArtifactTx(ctx, tx, alice, f.artifactID, map[string]any{"share_state_mode": ShareStateOwn}))
	_, err = tx.ExecContext(ctx, "UPDATE artifact_state SET value='private' WHERE artifact_id=? AND user_id=?", f.artifactID, alice)
	require.NoError(t, err)

	type result struct {
		state map[string]string
		err   error
	}
	read := make(chan result, 1)
	go func() {
		state, err := f.s.GetStateAsViewer(ctx, ViewerID(bob), f.artifactID)
		read <- result{state, err}
	}()
	require.Eventually(t, func() bool { return f.s.db.Stats().WaitCount > waits }, 5*time.Second, time.Millisecond,
		"the read did not reach the writer")
	require.NoError(t, tx.Commit())

	got := <-read
	require.NoError(t, got.err)
	require.Empty(t, got.state, "the recipient has no private rows of their own")
}
