package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Portable state (mct-ioe4): detection, the atomic revision-checked commit, and
// the writer coverage that makes the revision mean anything. The contract these
// pin is docs/designs/portable-store-contract.md.

// newPortableArtifact seeds an artifact at one protocol level, owned by owner.
func newPortableArtifact(t *testing.T, s *SQLiteStore, owner int64, id string, protocol int) {
	t.Helper()
	seedOwnerAccounts(t, s)
	require.NoError(t, s.PutArtifact(context.Background(), &Artifact{
		ID: id, OwnerID: owner, Title: id, SourceBlobID: "blob-" + id, Tier: Tier1,
		PortableProtocol: protocol,
	}))
}

// readPortable reads one viewer's state and fails on error, since almost every
// test below needs it as a step rather than as the assertion.
func readPortable(t *testing.T, s *SQLiteStore, viewer int64, artifactID string) *PortableState {
	t.Helper()
	state, err := s.ReadPortableState(context.Background(), ViewerID(viewer), artifactID)
	require.NoError(t, err)
	return state
}

func TestTrackerManifestEnablesRevisionedWrites(t *testing.T) {
	source, err := os.ReadFile("../../dev/samples/run-tracker/artifact.html")
	require.NoError(t, err)
	require.Equal(t, PortableProtocolV2, DetectPortableProtocol(string(source)))
}

// TestDetectPortableProtocol fixes the marker: a <script> element carrying
// data-exhibit-protocol. Everything else about the document is irrelevant,
// which is what lets an artifact be deted while it is being edited.
func TestDetectPortableProtocol(t *testing.T) {
	head := `<!doctype html><html><head><meta charset="utf-8"></head><body>`
	cases := []struct {
		name   string
		source string
		want   int
	}{
		{"no marker at all", head + `<p>a plain artifact</p></body></html>`, PortableProtocolLegacy},
		{"empty source", "", PortableProtocolLegacy},
		{
			"the v2 manifest script",
			head + `<script type="application/exhibit-actions+json" data-exhibit-protocol="2">{"protocol":2}</script></body></html>`,
			PortableProtocolV2,
		},
		{
			"single quotes and surrounding whitespace",
			head + `<script data-exhibit-protocol = ' 2 '></script></body></html>`,
			PortableProtocolV2,
		},
		{
			"an uppercase attribute name",
			head + `<script DATA-EXHIBIT-PROTOCOL="2"></script></body></html>`,
			PortableProtocolV2,
		},
		{
			"a future level activates too",
			head + `<script data-exhibit-protocol="3"></script></body></html>`,
			3,
		},
		{
			"level 1 is not a portable artifact",
			head + `<script data-exhibit-protocol="1"></script></body></html>`,
			1,
		},
		{
			"the marker inside a script body is text, not a declaration",
			head + `<script>const marker = '<script data-exhibit-protocol="2">';</script></body></html>`,
			PortableProtocolLegacy,
		},
		{
			"the marker in a comment declares nothing",
			head + `<!-- <script data-exhibit-protocol="2"></script> --></body></html>`,
			PortableProtocolLegacy,
		},
		{
			"only a script element counts",
			head + `<div data-exhibit-protocol="2"></div></body></html>`,
			PortableProtocolLegacy,
		},
		{
			"a value that is not an integer",
			head + `<script data-exhibit-protocol="v2"></script></body></html>`,
			PortableProtocolLegacy,
		},
		{
			"malformed markup around the marker still declares it",
			head + `<div><script data-exhibit-protocol="2"><p>unclosed`,
			PortableProtocolV2,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, DetectPortableProtocol(tc.source))
		})
	}
}

func TestPortableActionsEnabledIsAThreshold(t *testing.T) {
	assert.False(t, PortableActionsEnabled(PortableProtocolLegacy))
	assert.False(t, PortableActionsEnabled(1))
	assert.True(t, PortableActionsEnabled(PortableProtocolV2))
	assert.True(t, PortableActionsEnabled(3), "a higher level is activated, not unknown")
}

// Activation is a property of the code, so it is stored with the code — on the
// artifact and on the version the head points at.
func TestPutArtifactStoresTheDetectedProtocolOnTheHeadVersion(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	source := `<script type="application/exhibit-actions+json" data-exhibit-protocol="2">{}</script>`
	require.NoError(t, s.PutArtifact(ctx, &Artifact{
		ID: "runs", OwnerID: 1, Title: "Runs", SourceBlobID: "body", Tier: Tier1,
		PortableProtocol: DetectPortableProtocol(source),
	}))

	artifact, err := s.GetArtifact(ctx, 1, "runs")
	require.NoError(t, err)
	assert.Equal(t, PortableProtocolV2, artifact.PortableProtocol)

	head, err := s.GetVersion(ctx, 1, "runs", 1)
	require.NoError(t, err)
	assert.Equal(t, PortableProtocolV2, head.PortableProtocol,
		"the version the head points at records the level its body declared")
}

// A body change moves the level; a widget-only change does not, because the body
// did not move.
func TestCommitVersionMovesThePortableProtocolWithTheBody(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolLegacy)

	portable := PortableProtocolV2
	_, err := s.CommitVersion(ctx, 1, "runs", VersionChange{
		BodyBlobID: strPtr("portable-body"), SourceText: strPtr("portable"),
		PortableProtocol: &portable,
	})
	require.NoError(t, err)

	artifact, err := s.GetArtifact(ctx, 1, "runs")
	require.NoError(t, err)
	assert.Equal(t, PortableProtocolV2, artifact.PortableProtocol)

	// A widget save carries the level its caller happened to compute, but the
	// body did not change, so the head keeps the body's.
	legacy := PortableProtocolLegacy
	_, err = s.CommitVersion(ctx, 1, "runs", VersionChange{
		WidgetBlobID: strPtr("widget"), PortableProtocol: &legacy,
	})
	require.NoError(t, err)
	artifact, err = s.GetArtifact(ctx, 1, "runs")
	require.NoError(t, err)
	assert.Equal(t, PortableProtocolV2, artifact.PortableProtocol,
		"a widget change cannot deactivate the body's protocol")

	// A body edit that declares nothing is a legacy body: the level follows it.
	_, err = s.CommitVersion(ctx, 1, "runs", VersionChange{
		BodyBlobID: strPtr("plain-body"), SourceText: strPtr("plain"),
		PortableProtocol: &legacy,
	})
	require.NoError(t, err)
	artifact, err = s.GetArtifact(ctx, 1, "runs")
	require.NoError(t, err)
	assert.Equal(t, PortableProtocolLegacy, artifact.PortableProtocol)

	// And the previous version still records what its own code declared.
	portableVersion, err := s.GetVersion(ctx, 1, "runs", 2)
	require.NoError(t, err)
	assert.Equal(t, PortableProtocolV2, portableVersion.PortableProtocol)
}

func TestRestoreVersionRestoresThePortableProtocol(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	legacy := PortableProtocolLegacy
	_, err := s.CommitVersion(ctx, 1, "runs", VersionChange{
		BodyBlobID: strPtr("plain-body"), SourceText: strPtr("plain"),
		PortableProtocol: &legacy,
	})
	require.NoError(t, err)
	assert.Equal(t, PortableProtocolLegacy, readPortable(t, s, 1, "runs").Protocol)

	_, err = s.RestoreVersion(ctx, 1, "runs", 1, Provenance{Origin: VersionRestore}, "restored")
	require.NoError(t, err)

	artifact, err := s.GetArtifact(ctx, 1, "runs")
	require.NoError(t, err)
	assert.Equal(t, PortableProtocolV2, artifact.PortableProtocol,
		"restoring portable code makes the artifact portable again")
}

func TestDuplicateArtifactCopiesThePortableProtocol(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, alice, "runs", PortableProtocolV2)

	created, err := s.DuplicateArtifact(ctx, alice, "runs", ArtifactDuplicate{
		ID: "runs-copy", Title: "Runs copy", BodyBlobID: "blob-runs", SourceText: "runs",
		SourceVersion: 1,
	})
	require.NoError(t, err)
	require.True(t, created)

	copied, err := s.GetArtifact(ctx, alice, "runs-copy")
	require.NoError(t, err)
	assert.Equal(t, PortableProtocolV2, copied.PortableProtocol,
		"a clone of portable content is portable")
}

// Reads answer with the revision even before anything was written: "0" is the
// state nobody has touched, and a legal expectation to commit against.
func TestReadPortableStateBeforeAnyWrite(t *testing.T) {
	s := newTestStore(t)
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	state := readPortable(t, s, 1, "runs")
	assert.Equal(t, "runs", state.ArtifactID)
	assert.Equal(t, StateRevisionInitial, state.Revision)
	assert.NotNil(t, state.State)
	assert.Empty(t, state.State)
	assert.Equal(t, PortableProtocolV2, state.Protocol)
}

func TestCommitPortableStateAppliesEveryKeyAndAdvancesTheRevision(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)
	require.NoError(t, s.SetState(ctx, 1, "runs", 1, "note", "keep me"))
	before := readPortable(t, s, 1, "runs")

	result, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: before.Revision,
		OperationID:      "op-1",
		ActionHash:       "log_run@v1",
		Set:              map[string]string{"runs": `[{"km":5}]`, "total": "5"},
		Delete:           []string{"draft"},
	})
	require.NoError(t, err)
	assert.False(t, result.Replayed)
	assert.NotEqual(t, before.Revision, result.Revision)

	after := readPortable(t, s, 1, "runs")
	assert.Equal(t, result.Revision, after.Revision)
	assert.Equal(t, map[string]string{"note": "keep me", "runs": `[{"km":5}]`, "total": "5"}, after.State,
		"one commit, every key, and the keys it did not name are untouched")
}

// An action that changes no key still committed, and still has a revision to
// report — that is what a receipt names.
func TestCommitPortableStateWithoutKeysStillAdvancesTheRevision(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)
	before := readPortable(t, s, 1, "runs")

	result, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: before.Revision, OperationID: "op-empty", ActionHash: "noop@v1",
	})
	require.NoError(t, err)
	assert.NotEqual(t, before.Revision, result.Revision)
	assert.Equal(t, result.Revision, readPortable(t, s, 1, "runs").Revision)
}

// Agent writes stay off a legacy artifact: nothing there honours a revision, so
// a commit has nothing to be safe against.
func TestCommitPortableStateRefusesaLegacyArtifact(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolLegacy)

	_, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "op", ActionHash: "hash",
		Set: map[string]string{"runs": "[]"},
	})
	assert.ErrorIs(t, err, ErrPortableProtocolInactive)
	assert.Empty(t, readPortable(t, s, 1, "runs").State, "the refusal wrote nothing")
}

// An empty expected revision is not "overwrite whatever is there": an
// unconditional write has no portable spelling.
func TestCommitPortableStateRequiresAnExpectedRevision(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	_, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		OperationID: "op", ActionHash: "hash", Set: map[string]string{"runs": "[]"},
	})
	assert.ErrorIs(t, err, ErrInvalidStateCommit)
}

func TestCommitPortableStateRejectsMalformedCommits(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)
	revision := readPortable(t, s, 1, "runs").Revision

	long := strings.Repeat("k", MaxPortableStateKeyBytes+1)
	big := strings.Repeat("v", MaxPortableStateValueBytes+1)
	cases := []struct {
		name   string
		commit PortableStateCommit
	}{
		{"no operation id", PortableStateCommit{ExpectedRevision: revision, ActionHash: "hash"}},
		{"no action hash", PortableStateCommit{ExpectedRevision: revision, OperationID: "op"}},
		{"operation id too long", PortableStateCommit{ExpectedRevision: revision,
			OperationID: strings.Repeat("o", MaxPortableStateOperationIDBytes+1), ActionHash: "hash"}},
		{"key too long", PortableStateCommit{ExpectedRevision: revision, OperationID: "op", ActionHash: "hash",
			Set: map[string]string{long: "v"}}},
		{"value too large", PortableStateCommit{ExpectedRevision: revision, OperationID: "op", ActionHash: "hash",
			Set: map[string]string{"k": big}}},
		{"key written and deleted", PortableStateCommit{ExpectedRevision: revision, OperationID: "op",
			ActionHash: "hash", Set: map[string]string{"k": "v"}, Delete: []string{"k"}}},
		{"key deleted twice", PortableStateCommit{ExpectedRevision: revision, OperationID: "op",
			ActionHash: "hash", Delete: []string{"k", "k"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.CommitPortableState(ctx, 1, "runs", tc.commit)
			assert.ErrorIs(t, err, ErrInvalidStateCommit)
		})
	}
	assert.Equal(t, revision, readPortable(t, s, 1, "runs").Revision, "no refusal moved the revision")
}

// A lost acknowledgement is harmless: the same operation id replays instead of
// applying twice, even though the state has moved on since (it moved on because
// this operation landed).
func TestCommitPortableStateDeduplicatesARepeatedOperation(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	commit := PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "op-run-1", ActionHash: "log_run@v1",
		Set: map[string]string{"runs": `[{"id":"r1"}]`},
	}
	first, err := s.CommitPortableState(ctx, 1, "runs", commit)
	require.NoError(t, err)

	// Somebody else writes, so the state is no longer at the revision the
	// original commit produced.
	require.NoError(t, s.SetState(ctx, 1, "runs", 1, "note", "a later write"))

	replay, err := s.CommitPortableState(ctx, 1, "runs", commit)
	require.NoError(t, err)
	assert.True(t, replay.Replayed)
	assert.Equal(t, first.Revision, replay.Revision, "the receipt's revision, not the current one")
	assert.Equal(t, `[{"id":"r1"}]`, readPortable(t, s, 1, "runs").State["runs"],
		"one entry, because the retry did not append a second")

	// The same id for a different action is a conflict, not a replay: reporting
	// it as "already done" would drop a real command.
	_, err = s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "op-run-1", ActionHash: "log_run@v2",
		Set: map[string]string{"runs": `[{"id":"r2"}]`},
	})
	assert.ErrorIs(t, err, ErrStateOperationReused)
}

// A revision conflict is the stale tab's answer: the committed state stays, the
// stale commit writes nothing, and the caller is told both revisions.
func TestCommitPortableStateConflictLeavesCommittedStateIntact(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	stale := readPortable(t, s, 1, "runs").Revision

	// An agent's commit lands.
	_, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: stale, OperationID: "agent-op", ActionHash: "log_run@v1",
		Set: map[string]string{"runs": `[{"km":5}]`},
	})
	require.NoError(t, err)

	// A browser tab that loaded before it tries to write the same key.
	_, err = s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: stale, OperationID: "tab-op", ActionHash: "log_run@v1",
		Set: map[string]string{"runs": `[{"km":8}]`},
	})
	require.ErrorIs(t, err, ErrStateConflict)
	var conflict *StateConflictError
	require.True(t, errors.As(err, &conflict))
	assert.Equal(t, stale, conflict.Expected)
	assert.Equal(t, readPortable(t, s, 1, "runs").Revision, conflict.Current)

	state := readPortable(t, s, 1, "runs")
	assert.Equal(t, `[{"km":5}]`, state.State["runs"], "the refused write changed nothing")
}

// The coverage test: every path that can write participating state advances the
// revision, so an outstanding one is invalidated by whichever of them ran. This
// is what "agent writes are safe once every writer honours the contract" means
// at the store; the triggers in migration 059 are how it is true rather than
// promised.
func TestEveryStateWriterAdvancesTheRevision(t *testing.T) {
	ctx := context.Background()
	writers := []struct {
		name string
		// setup runs before the baseline is read, and may change the artifact.
		setup func(t *testing.T, s *SQLiteStore)
		// write is the mutation under test.
		write func(t *testing.T, s *SQLiteStore)
	}{
		{
			name: "SetState",
			write: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.SetState(ctx, 1, "runs", 1, "runs", `[{"km":5}]`))
			},
		},
		{
			name: "DeleteState",
			setup: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.SetState(ctx, 1, "runs", 1, "draft", "typed"))
			},
			write: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.DeleteState(ctx, 1, "runs", 1, "draft"))
			},
		},
		{
			name: "ClearState",
			setup: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.SetState(ctx, 1, "runs", 1, "runs", "[]"))
			},
			write: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.ClearState(ctx, 1, "runs", 1))
			},
		},
		{
			name: "SetStateAsViewer",
			write: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.SetStateAsViewer(ctx, 1, "runs", "runs", `[{"km":5}]`))
			},
		},
		{
			name: "DeleteStateAsViewer",
			setup: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.SetStateAsViewer(ctx, 1, "runs", "draft", "typed"))
			},
			write: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.DeleteStateAsViewer(ctx, 1, "runs", "draft"))
			},
		},
		{
			name: "ClearStateAsViewer",
			setup: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.SetStateAsViewer(ctx, 1, "runs", "runs", "[]"))
			},
			write: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.ClearStateAsViewer(ctx, 1, "runs"))
			},
		},
		{
			// The versioned frame write (the storage shim's X-Exhibit-Version path).
			name: "versioned frame write",
			write: func(t *testing.T, s *SQLiteStore) {
				head, err := s.HeadVersionSeq(ctx, 1, "runs")
				require.NoError(t, err)
				require.NoError(t, s.mutateVersionedState(ctx, 1, "runs", 1, strPtr("runs"), strPtr("[]"), head))
			},
		},
		{
			name: "ImportState",
			setup: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.SetState(ctx, 1, "runs", 1, "runs", "[]"))
			},
			write: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.ImportState(ctx, 1, "runs", map[string]string{"runs": `[{"km":5}]`}, true))
			},
		},
		{
			// Restores replace the owner's rows with a version's snapshot.
			name: "RestoreVersion",
			setup: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.SetState(ctx, 1, "runs", 1, "runs", "[]"))
				_, err := s.CommitVersion(ctx, 1, "runs", VersionChange{
					BodyBlobID: strPtr("second-body"), SourceText: strPtr("second"),
				})
				require.NoError(t, err)
			},
			write: func(t *testing.T, s *SQLiteStore) {
				_, err := s.RestoreVersion(ctx, 1, "runs", 1, Provenance{Origin: VersionRestore}, "first")
				require.NoError(t, err)
			},
		},
		{
			// Releasing provider data clears the viewer's effective state.
			name: "ClearConnectionData",
			setup: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.SetState(ctx, 1, "runs", 1, "balance", "12"))
			},
			write: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.ClearConnectionData(ctx, 1, "runs"))
			},
		},
	}

	for _, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			s := newTestStore(t)
			newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)
			if writer.setup != nil {
				writer.setup(t, s)
			}
			outstanding := readPortable(t, s, 1, "runs").Revision

			writer.write(t, s)

			moved := readPortable(t, s, 1, "runs")
			assert.NotEqual(t, outstanding, moved.Revision,
				"%s must advance the revision, or a stale commit would overwrite what it wrote", writer.name)

			_, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
				ExpectedRevision: outstanding, OperationID: "stale", ActionHash: "log_run@v1",
				Set: map[string]string{"runs": "STALE"},
			})
			assert.ErrorIs(t, err, ErrStateConflict,
				"an outstanding revision must be invalidated by %s", writer.name)
		})
	}
}

// Duplication copies state rows into the new artifact, so the copy starts with
// its own revision rather than at "0" — a client cannot commit over copied state
// as though it were empty.
func TestDuplicatedStateStartsWithItsOwnRevision(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, alice, "runs", PortableProtocolV2)
	require.NoError(t, s.SetState(ctx, OwnerID(alice), "runs", ViewerID(alice), "runs", `[{"km":5}]`))

	created, err := s.DuplicateArtifact(ctx, alice, "runs", ArtifactDuplicate{
		ID: "runs-copy", Title: "Copy", BodyBlobID: "blob-runs", SourceText: "runs",
		SourceVersion: 1, CopyData: true,
	})
	require.NoError(t, err)
	require.True(t, created)

	copied := readPortable(t, s, alice, "runs-copy")
	assert.Equal(t, map[string]string{"runs": `[{"km":5}]`}, copied.State)
	assert.NotEqual(t, StateRevisionInitial, copied.Revision)

	_, err = s.CommitPortableState(ctx, ViewerID(alice), "runs-copy", PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "op", ActionHash: "hash",
		Set: map[string]string{"runs": "[]"},
	})
	assert.ErrorIs(t, err, ErrStateConflict, "the copy's state is not empty state")
}

// The revision is per state principal: two viewers' private state do not
// invalidate each other, and a shared artifact is one board with one revision.
func TestStateRevisionIsPerStatePrincipal(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, alice, "tool", PortableProtocolV2)
	_, err := s.CreateGrant(ctx, alice, "tool", bob)
	require.NoError(t, err)

	owner := readPortable(t, s, alice, "tool")
	guest := readPortable(t, s, bob, "tool")
	require.Equal(t, StateRevisionInitial, owner.Revision)
	require.Equal(t, StateRevisionInitial, guest.Revision)

	_, err = s.CommitPortableState(ctx, ViewerID(alice), "tool", PortableStateCommit{
		ExpectedRevision: owner.Revision, OperationID: "owner-op", ActionHash: "hash",
		Set: map[string]string{"runs": "[]"},
	})
	require.NoError(t, err)
	assert.Equal(t, StateRevisionInitial, readPortable(t, s, bob, "tool").Revision,
		"a private artifact's two viewers are two stores, and neither invalidates the other")

	// Switch the artifact to one shared board: both viewers are now on the
	// owner's rows, so they see one revision and one state.
	require.NoError(t, s.UpdateArtifact(ctx, alice, "tool", map[string]any{"share_state_mode": ShareStateShared}))
	sharedByOwner := readPortable(t, s, alice, "tool")
	sharedByGuest := readPortable(t, s, bob, "tool")
	assert.Equal(t, sharedByOwner.Revision, sharedByGuest.Revision)
	assert.Equal(t, sharedByOwner.State, sharedByGuest.State)

	_, err = s.CommitPortableState(ctx, ViewerID(bob), "tool", PortableStateCommit{
		ExpectedRevision: sharedByGuest.Revision, OperationID: "guest-op", ActionHash: "hash",
		Set: map[string]string{"runs": `[{"km":5}]`},
	})
	require.NoError(t, err)
	assert.Equal(t, `[{"km":5}]`, readPortable(t, s, alice, "tool").State["runs"],
		"a shared board means the recipient's commit is the owner's state")
}

// Reading and committing are scoped to a viewer who may reach the artifact, and
// cannot address another viewer's rows.
func TestPortableStateIsDeniedToAViewerWhoCannotReachTheArtifact(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, alice, "private", PortableProtocolV2)
	require.NoError(t, s.SetState(ctx, OwnerID(alice), "private", ViewerID(alice), "runs", "ALICE-ONLY"))

	_, err := s.ReadPortableState(ctx, ViewerID(bob), "private")
	assert.ErrorIs(t, err, ErrNotFound, "a foreign artifact is indistinguishable from a missing one")
	_, err = s.CommitPortableState(ctx, ViewerID(bob), "private", PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "op", ActionHash: "hash",
		Set: map[string]string{"runs": "BOB"},
	})
	assert.ErrorIs(t, err, ErrNotFound)

	_, err = s.ReadPortableState(ctx, ViewerID(bob), "never-existed")
	assert.ErrorIs(t, err, ErrNotFound)

	// With a grant, bob reaches the artifact but only his own rows.
	_, err = s.CreateGrant(ctx, alice, "private", bob)
	require.NoError(t, err)
	theirs := readPortable(t, s, bob, "private")
	assert.Empty(t, theirs.State)
	_, err = s.CommitPortableState(ctx, ViewerID(bob), "private", PortableStateCommit{
		ExpectedRevision: theirs.Revision, OperationID: "bob-op", ActionHash: "hash",
		Set: map[string]string{"runs": "BOB"},
	})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"runs": "ALICE-ONLY"}, readPortable(t, s, alice, "private").State,
		"the recipient's commit never lands on the owner's private rows")
}

// The two totals are checked after applying, so a violation rolls the commit
// back rather than leaving half an action behind.
func TestCommitPortableStateEnforcesTheStateQuota(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	// A row written outside the portable path that already fills the quota: a
	// commit on top would exceed the total, and a small one is still refused.
	huge := strings.Repeat("x", MaxPortableStateBytes)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO artifact_state (artifact_id, user_id, key, value) VALUES ('runs', 1, 'history', ?)`, huge)
	require.NoError(t, err)

	before := readPortable(t, s, 1, "runs")
	_, err = s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: before.Revision, OperationID: "op", ActionHash: "hash",
		Set:    map[string]string{"runs": `[{"km":5}]`},
		Delete: []string{"draft"},
	})
	assert.ErrorIs(t, err, ErrInvalidStateCommit)

	after := readPortable(t, s, 1, "runs")
	assert.Equal(t, before.Revision, after.Revision, "the refused commit advanced nothing")
	assert.NotContains(t, after.State, "runs")
}

// An artifact's revisions and receipts die with it. This is the schema's
// trigger, so every deletion path gets it — DeleteArtifact here, and the
// cascade DeleteAccount relies on.
func TestStateBookkeepingDiesWithTheArtifact(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)
	_, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "op", ActionHash: "hash",
		Set: map[string]string{"runs": "[]"},
	})
	require.NoError(t, err)

	_, err = s.DeleteArtifact(ctx, 1, "runs")
	require.NoError(t, err)

	var revisions, operations int
	require.NoError(t, s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM artifact_state_revisions WHERE artifact_id = 'runs'`).Scan(&revisions))
	require.NoError(t, s.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM artifact_state_operations WHERE artifact_id = 'runs'`).Scan(&operations))
	assert.Zero(t, revisions)
	assert.Zero(t, operations)
}

// Account deletion takes the private bookkeeping this person left on somebody
// else's artifact. A *shared* board is different in kind: a guest's commit there
// writes the owner's rows and its receipt belongs to the board's principal, so
// it survives — the same answer the state rows themselves give.
func TestDeleteAccountTakesPortableBookkeepingOnAnotherOwnersArtifact(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, alice, "private-tool", PortableProtocolV2)
	newPortableArtifact(t, s, alice, "board", PortableProtocolV2)
	require.NoError(t, s.UpdateArtifact(ctx, alice, "board", map[string]any{"share_state_mode": ShareStateShared}))
	_, err := s.CreateGrant(ctx, alice, "private-tool", bob)
	require.NoError(t, err)
	_, err = s.CreateGrant(ctx, alice, "board", bob)
	require.NoError(t, err)

	// The owner's own private rows, which the guest's deletion must leave alone.
	require.NoError(t, s.SetState(ctx, OwnerID(alice), "private-tool", ViewerID(alice), "runs", "ALICE-ONLY"))
	ownerRevision := readPortable(t, s, alice, "private-tool").Revision

	// Bob's own private rows on alice's artifact: his revision, his receipt.
	_, err = s.CommitPortableState(ctx, ViewerID(bob), "private-tool", PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "bob-private", ActionHash: "hash",
		Set: map[string]string{"runs": `[{"km":5}]`},
	})
	require.NoError(t, err)
	// And a commit on the shared board, which is alice's rows.
	_, err = s.CommitPortableState(ctx, ViewerID(bob), "board", PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "bob-board", ActionHash: "hash",
		Set: map[string]string{"runs": `[{"km":8}]`},
	})
	require.NoError(t, err)

	_, err = s.DeleteAccount(ctx, bob)
	require.NoError(t, err)

	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		require.NoError(t, s.db.QueryRowContext(ctx, query, args...).Scan(&n))
		return n
	}
	assert.Zero(t, count(`SELECT COUNT(*) FROM artifact_state_revisions WHERE artifact_id = 'private-tool' AND user_id = ?`, bob))
	assert.Zero(t, count(`SELECT COUNT(*) FROM artifact_state_operations WHERE artifact_id = 'private-tool' AND user_id = ?`, bob))
	assert.Zero(t, count(`SELECT COUNT(*) FROM artifact_state WHERE artifact_id = 'private-tool' AND user_id = ?`, bob),
		"migration 014's trigger still takes his private state rows")

	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM artifact_state_revisions WHERE artifact_id = 'board' AND user_id = ?`, alice),
		"the board's own revision is the owner's")
	assert.Equal(t, 1, count(`SELECT COUNT(*) FROM artifact_state_operations WHERE artifact_id = 'board' AND user_id = ?`, alice),
		"and so is the receipt for a commit made on it")
	assert.Equal(t, `[{"km":8}]`, readPortable(t, s, alice, "board").State["runs"],
		"a shared board is one principal's data, whatever account wrote to it")
	ownerState := readPortable(t, s, alice, "private-tool")
	assert.Equal(t, map[string]string{"runs": "ALICE-ONLY"}, ownerState.State,
		"while the owner's own private rows were never the guest's")
	assert.Equal(t, ownerRevision, ownerState.Revision)
}

// Upgrading a shipped instance: existing state reads at revision "0" and the
// first portable commit lands from there. No backfill, no rewrite of anybody's
// rows.
func TestPortableStateUpgradeStartsExistingStateAtRevisionZero(t *testing.T) {
	registerOriginNormalizationMigration()
	path := newMigratedTo(t, 58)
	db, err := sql.Open("sqlite", path)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO artifacts (id, owner_id, title, source_blob_id, tier)
		VALUES ('existing', 1, 'Existing tracker', 'existing-body', 1)`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO artifact_state (artifact_id, user_id, key, value) VALUES
		('existing', 1, 'runs', '[{"km":5}]'), ('existing', 1, 'note', 'before the upgrade')`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	s, err := OpenSQLite(path)
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	ctx := context.Background()

	state := readPortable(t, s, 1, "existing")
	assert.Equal(t, StateRevisionInitial, state.Revision)
	assert.Equal(t, map[string]string{"runs": `[{"km":5}]`, "note": "before the upgrade"}, state.State)
	assert.Equal(t, PortableProtocolLegacy, state.Protocol,
		"an upgraded artifact declares nothing until its source says otherwise")

	// Legacy state starts revision 0, and the first write of any kind makes it 1:
	// a trigger, not a backfilled row.
	require.NoError(t, s.SetState(ctx, 1, "existing", 1, "note", "after the upgrade"))
	assert.Equal(t, "1", readPortable(t, s, 1, "existing").Revision)
}

// A refetch moves the level with the bytes it fetched, exactly as an edit does,
// and a refetch that collected no new body leaves it alone.
func TestReplaceArtifactSnapshotCarriesThePortableProtocol(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolLegacy)

	portable := PortableProtocolV2
	_, err := s.ReplaceArtifactSnapshot(ctx, 1, "runs", ArtifactSnapshot{
		Provenance: Provenance{Origin: VersionRefetch}, SourceBlobID: "refetched",
		SourceText: "refetched", PortableProtocol: &portable,
	})
	require.NoError(t, err)
	assert.Equal(t, PortableProtocolV2, readPortable(t, s, 1, "runs").Protocol)

	// An asset-only refetch: same body, so the same level even though the caller
	// carried none.
	_, err = s.ReplaceArtifactSnapshot(ctx, 1, "runs", ArtifactSnapshot{
		Provenance: Provenance{Origin: VersionRefetch}, GenerationID: "gen-2",
	})
	require.NoError(t, err)
	assert.Equal(t, PortableProtocolV2, readPortable(t, s, 1, "runs").Protocol)
}
