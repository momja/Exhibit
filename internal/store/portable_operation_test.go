package store

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Reading one operation's receipt on its own (mct-ioe4). CommitPortableState
// checks the receipt inside the commit; this is the same record, readable
// *before* a caller runs anything, because a re-run cannot answer a retry: it
// would execute a handler against whatever the artifact has become since, and
// could refuse or decide something else. These pin the store's half of that: the
// receipt is the caller's own, it names the command that landed rather than the
// state it produced, and it survives the artifact moving on.

// commitCommand is one agent-style commit: a command fingerprint is its
// identity, and the keys are its effect. Every test below writes through the
// ordinary commit, so what the read answers is what a real caller recorded.
func commitCommand(t *testing.T, s *SQLiteStore, viewer int64, artifactID, operationID, command, value, result string) *PortableCommitResult {
	t.Helper()
	before := readPortable(t, s, viewer, artifactID)
	committed, err := s.CommitPortableState(context.Background(), ViewerID(viewer), artifactID, PortableStateCommit{
		ExpectedRevision:   before.Revision,
		OperationID:        operationID,
		ActionHash:         "log_run@v1",
		CommandFingerprint: command,
		Set:                map[string]string{"runs": value},
		Result:             result,
	})
	require.NoError(t, err)
	return committed
}

func TestReadPortableOperationAnswersTheCommittedCommand(t *testing.T) {
	s := newTestStore(t)
	newPortableArtifact(t, s, alice, "runs", PortableProtocolV2)
	committed := commitCommand(t, s, alice, "runs", "op-a", "sha256:command-a", `[{"id":"a"}]`, `{"run":"a"}`)

	receipt, err := s.ReadPortableOperation(context.Background(), ViewerID(alice), "runs", "op-a")
	require.NoError(t, err)
	require.NotNil(t, receipt)
	assert.Equal(t, "sha256:command-a", receipt.CommandFingerprint,
		"the answer carries the identity the commit bound, not the action hash of the code that ran")
	assert.Equal(t, committed.Revision, receipt.Revision)
	assert.Equal(t, `{"run":"a"}`, receipt.Result)
	assert.False(t, receipt.Retired)

	missing, err := s.ReadPortableOperation(context.Background(), ViewerID(alice), "runs", "op-never-sent")
	require.NoError(t, err)
	assert.Nil(t, missing, "an operation that never committed is nil, not an error")
}

// The receipt answers after the artifact has moved on — a later command, a
// replaced source, a withdrawn protocol. None of those unmake a command that
// landed, and a retry has to hear about the command rather than about what a
// fresh run would produce against the current document.
func TestReadPortableOperationOutlivesTheStateAndTheSource(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, alice, "runs", PortableProtocolV2)
	first := commitCommand(t, s, alice, "runs", "op-a", "sha256:command-a", `[{"id":"a"}]`, `{"run":"a"}`)
	commitCommand(t, s, alice, "runs", "op-b", "sha256:command-b", `[]`, `{"run":"b"}`)

	receipt, err := s.ReadPortableOperation(ctx, ViewerID(alice), "runs", "op-a")
	require.NoError(t, err)
	require.NotNil(t, receipt)
	assert.Equal(t, first.Revision, receipt.Revision,
		"the revision is the one this command produced, not the one the state is at now")
	assert.Equal(t, `{"run":"a"}`, receipt.Result)

	// The edit that removes the manifest: the artifact's source moves and its
	// protocol goes with it, which is the rows such an edit leaves behind.
	_, err = s.db.ExecContext(ctx,
		`UPDATE artifacts SET source_blob_id = 'blob-replaced', portable_protocol = 0 WHERE id = 'runs'`)
	require.NoError(t, err)

	receipt, err = s.ReadPortableOperation(ctx, ViewerID(alice), "runs", "op-a")
	require.NoError(t, err)
	require.NotNil(t, receipt, "a command that landed is still answerable after its code is gone")
	assert.Equal(t, `{"run":"a"}`, receipt.Result)
}

// A receipt belongs to the principal whose rows the command wrote: one viewer's
// operation id can never answer another's, and an artifact the viewer cannot read
// is the ErrNotFound every read here gives.
func TestReadPortableOperationIsScopedToTheCaller(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, alice, "runs", PortableProtocolV2)
	commitCommand(t, s, alice, "runs", "op-a", "sha256:command-a", `[{"id":"a"}]`, `{"run":"a"}`)
	_, err := s.CreateGrant(ctx, alice, "runs", bob)
	require.NoError(t, err)

	// Bob reaches the artifact and gets nothing: 'own' state means the receipt is
	// his, and he never sent this command.
	recipient, err := s.ReadPortableOperation(ctx, ViewerID(bob), "runs", "op-a")
	require.NoError(t, err)
	assert.Nil(t, recipient, "a grantee cannot read the owner's operation receipt")

	owner, err := s.ReadPortableOperation(ctx, ViewerID(alice), "runs", "op-a")
	require.NoError(t, err)
	assert.NotNil(t, owner, "and the owner still can")

	_, err = s.ReadPortableOperation(ctx, ViewerID(999), "runs", "op-a")
	assert.ErrorIs(t, err, ErrNotFound, "an unreachable artifact answers as if it were missing")
	_, err = s.ReadPortableOperation(ctx, ViewerID(alice), "no-such-artifact", "op-a")
	assert.ErrorIs(t, err, ErrNotFound)
}

// A retired receipt keeps its identity and loses its payload, and the read says
// so rather than pretending the operation never happened — which is what stops a
// very old retry being applied against state a later command changed.
func TestReadPortableOperationReportsARetiredReceipt(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, alice, "runs", PortableProtocolV2)
	commitCommand(t, s, alice, "runs", "op-old", "sha256:command-old", `[{"id":"old"}]`, `{"run":"old"}`)

	// Retire it: a live window of zero receipts, which is the same ladder a busy
	// principal walks past MaxPortableOperationReceipts.
	tx, err := s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	require.NoError(t, retireOperationReceiptsTx(ctx, tx, "runs", ViewerID(alice), 0))
	require.NoError(t, tx.Commit())

	receipt, err := s.ReadPortableOperation(ctx, ViewerID(alice), "runs", "op-old")
	require.NoError(t, err)
	require.NotNil(t, receipt)
	assert.True(t, receipt.Retired, "the operation landed and its identity is still known")
	assert.Empty(t, receipt.Result, "a retired receipt keeps no payload")
}
