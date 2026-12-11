package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

// writeStateDirect inserts one state row the way a database written before
// migration 059 (or a migration repair) holds one: outside every viewer path,
// with the trigger advancing the revision. It is setup for a test that needs
// state without the legacy write it is about to exercise, never the behaviour
// under test.
func writeStateDirect(t *testing.T, s *SQLiteStore, artifactID string, viewer int64, key, value string) {
	t.Helper()
	_, err := s.db.ExecContext(context.Background(),
		`INSERT INTO artifact_state (artifact_id, user_id, key, value, updated_at)
		 VALUES (?, ?, ?, ?, datetime('now'))
		 ON CONFLICT(artifact_id, user_id, key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
		artifactID, viewer, key, value)
	require.NoError(t, err)
}

func TestCommitPortableStateAppliesEveryKeyAndAdvancesTheRevision(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)
	writeStateDirect(t, s, "runs", 1, "note", "keep me")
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
	writeStateDirect(t, s, "runs", 1, "note", "a later write")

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

// legacyWriter is one unconditional viewer mutation of saved state: the paths
// that existed before portable actions and that a stale frame, an inspector or
// a raw agent PUT still reaches. Each is named once and used by the two tests
// below — the portable answer (refused) and the legacy one (unchanged).
type legacyWriter struct {
	name string
	// setup runs before the revision under test is read and may write state
	// directly, the way pre-existing data does.
	setup func(t *testing.T, s *SQLiteStore)
	// write is the mutation under test.
	write func(t *testing.T, s *SQLiteStore) error
}

func legacyStateWriters() []legacyWriter {
	ctx := context.Background()
	return []legacyWriter{
		{
			name: "SetState",
			write: func(t *testing.T, s *SQLiteStore) error {
				return s.SetState(ctx, 1, "runs", 1, "runs", `[{"km":5}]`)
			},
		},
		{
			name: "DeleteState",
			setup: func(t *testing.T, s *SQLiteStore) {
				writeStateDirect(t, s, "runs", 1, "draft", "typed")
			},
			write: func(t *testing.T, s *SQLiteStore) error {
				return s.DeleteState(ctx, 1, "runs", 1, "draft")
			},
		},
		{
			name: "ClearState",
			setup: func(t *testing.T, s *SQLiteStore) {
				writeStateDirect(t, s, "runs", 1, "runs", "[]")
			},
			write: func(t *testing.T, s *SQLiteStore) error {
				return s.ClearState(ctx, 1, "runs", 1)
			},
		},
		{
			name: "SetStateAsViewer",
			write: func(t *testing.T, s *SQLiteStore) error {
				return s.SetStateAsViewer(ctx, 1, "runs", "runs", `[{"km":5}]`)
			},
		},
		{
			name: "DeleteStateAsViewer",
			setup: func(t *testing.T, s *SQLiteStore) {
				writeStateDirect(t, s, "runs", 1, "draft", "typed")
			},
			write: func(t *testing.T, s *SQLiteStore) error {
				return s.DeleteStateAsViewer(ctx, 1, "runs", "draft")
			},
		},
		{
			name: "ClearStateAsViewer",
			setup: func(t *testing.T, s *SQLiteStore) {
				writeStateDirect(t, s, "runs", 1, "runs", "[]")
			},
			write: func(t *testing.T, s *SQLiteStore) error {
				return s.ClearStateAsViewer(ctx, 1, "runs")
			},
		},
		{
			// The storage shim's X-Exhibit-Version path: a frame that pins the
			// source it was rendered with, which says nothing about the state
			// revision a committed action moved.
			name: "versioned frame write",
			write: func(t *testing.T, s *SQLiteStore) error {
				head, err := s.HeadVersionSeq(ctx, 1, "runs")
				require.NoError(t, err)
				return s.mutateVersionedState(ctx, 1, "runs", 1, strPtr("runs"), strPtr("[]"), head)
			},
		},
		{
			// The same write carrying a stale generation, which is what a tab
			// loaded before an edit sends. It is still the portable refusal that
			// answers: the generation is not what is wrong with the write.
			name: "versioned frame write at a stale generation",
			write: func(t *testing.T, s *SQLiteStore) error {
				return s.mutateVersionedState(ctx, 1, "runs", 1, strPtr("runs"), strPtr("[]"), 1)
			},
		},
	}
}

// The original race, at the store: an agent's action commits, then a client that
// read the state before it writes what it last saw. Every unconditional path is
// refused, and — the part a revision trigger cannot give you — the committed
// state is still there afterwards. A trigger that bumps the revision *after* the
// overwrite would leave the action already lost.
func TestAStaleLegacyWriteCannotClobberAPortableCommit(t *testing.T) {
	ctx := context.Background()
	for _, writer := range legacyStateWriters() {
		t.Run(writer.name, func(t *testing.T) {
			s := newTestStore(t)
			newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)
			if writer.setup != nil {
				writer.setup(t, s)
			}
			// The stale client's read is what the commit then invalidates.
			stale := readPortable(t, s, 1, "runs")

			committed, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
				ExpectedRevision: stale.Revision, OperationID: "agent-op", ActionHash: "log_run@v1",
				Set: map[string]string{"runs": `[{"id":"r1","km":5}]`}, Result: "logged r1",
			})
			require.NoError(t, err)

			require.ErrorIs(t, writer.write(t, s), ErrPortableCommitRequired,
				"%s must be refused on a portable artifact, not applied and then revised", writer.name)

			after := readPortable(t, s, 1, "runs")
			assert.Equal(t, committed.Revision, after.Revision,
				"the refusal wrote nothing — not even a revision")
			assert.Equal(t, `[{"id":"r1","km":5}]`, after.State["runs"],
				"the committed action survived the stale write")
		})
	}
}

// Legacy behavior is unchanged: an artifact that declares no protocol has no
// revision to honour, so its client keeps writing unconditionally and the
// triggers keep advancing the revision nobody there reads.
func TestLegacyArtifactsKeepUnconditionalStateWrites(t *testing.T) {
	for _, writer := range legacyStateWriters() {
		t.Run(writer.name, func(t *testing.T) {
			s := newTestStore(t)
			newPortableArtifact(t, s, 1, "runs", PortableProtocolLegacy)
			if writer.setup != nil {
				writer.setup(t, s)
			}
			outstanding := readPortable(t, s, 1, "runs").Revision

			require.NoError(t, writer.write(t, s),
				"%s is what a legacy artifact's client has always done", writer.name)

			assert.NotEqual(t, outstanding, readPortable(t, s, 1, "runs").Revision,
				"the legacy write still advances the revision, which is all an upgraded database needs")
		})
	}
}

// Maintenance writes stay allowed on a portable artifact, and their whole job
// towards the revision contract is to invalidate it: an import, a restore or a
// released connection replaces state on purpose, so every outstanding commit
// must conflict afterwards rather than land on top of it.
func TestMaintenanceWritersInvalidateOutstandingCommits(t *testing.T) {
	ctx := context.Background()
	writers := []struct {
		name  string
		setup func(t *testing.T, s *SQLiteStore)
		write func(t *testing.T, s *SQLiteStore)
	}{
		{
			name: "ImportState",
			setup: func(t *testing.T, s *SQLiteStore) {
				writeStateDirect(t, s, "runs", 1, "runs", "[]")
			},
			write: func(t *testing.T, s *SQLiteStore) {
				require.NoError(t, s.ImportState(ctx, 1, "runs", map[string]string{"runs": `[{"km":5}]`}, true))
			},
		},
		{
			// Restores replace the owner's rows with a version's snapshot.
			name: "RestoreVersion",
			setup: func(t *testing.T, s *SQLiteStore) {
				writeStateDirect(t, s, "runs", 1, "runs", "[]")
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
				writeStateDirect(t, s, "runs", 1, "balance", "12")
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
			writer.setup(t, s)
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

// The other half of the same race, and the reason the legacy refusal lives in
// the write's transaction: the artifact was legacy when the client read it and
// portable when it wrote. A handler that checked the protocol before the write
// would let this through; re-reading it inside the transaction cannot.
func TestALegacyWriteIsRefusedAfterTheArtifactBecomesPortable(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolLegacy)
	stale := readPortable(t, s, 1, "runs")
	require.Equal(t, PortableProtocolLegacy, stale.Protocol)
	writeStateDirect(t, s, "runs", 1, "note", "typed in the stale frame")

	// The owner saves a body that declares the portable protocol.
	portable := PortableProtocolV2
	_, err := s.CommitVersion(ctx, 1, "runs", VersionChange{
		BodyBlobID: strPtr("portable-body"), SourceText: strPtr("portable"),
		PortableProtocol: &portable,
	})
	require.NoError(t, err)

	require.ErrorIs(t, s.SetStateAsViewer(ctx, 1, "runs", "note", "the stale frame's write"),
		ErrPortableCommitRequired,
		"the protocol the write sees is the one in the row it is writing to")
	assert.Equal(t, "typed in the stale frame", readPortable(t, s, 1, "runs").State["note"])

	// And the commit computed from the legacy read is refused too: it was
	// resolved out of a source whose protocol has changed, which the state
	// revision alone cannot notice.
	_, err = s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision:       stale.Revision,
		ExpectedSourceRevision: stale.SourceRevision,
		OperationID:            "agent-op", ActionHash: "log_run@v1",
		Set: map[string]string{"runs": `[{"km":5}]`},
	})
	assert.ErrorIs(t, err, ErrSourceChanged)

	// A commit that pins the source it actually read lands.
	fresh := readPortable(t, s, 1, "runs")
	_, err = s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision:       fresh.Revision,
		ExpectedSourceRevision: fresh.SourceRevision,
		OperationID:            "agent-op-2", ActionHash: "log_run@v1",
		Set: map[string]string{"runs": `[{"km":5}]`},
	})
	require.NoError(t, err)
}

// A portable artifact whose body moves back to a legacy source refuses the
// commit: the action was resolved against a protocol that is no longer there,
// and nothing it would write is safe to interpret.
func TestAPortableCommitIsRefusedAfterTheSourceStopsDeclaringIt(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)
	read := readPortable(t, s, 1, "runs")
	require.Equal(t, PortableProtocolV2, read.Protocol)

	legacy := PortableProtocolLegacy
	_, err := s.CommitVersion(ctx, 1, "runs", VersionChange{
		BodyBlobID: strPtr("plain-body"), SourceText: strPtr("plain"), PortableProtocol: &legacy,
	})
	require.NoError(t, err)

	_, err = s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision:       read.Revision,
		ExpectedSourceRevision: read.SourceRevision,
		OperationID:            "agent-op", ActionHash: "log_run@v1",
		Set: map[string]string{"runs": `[{"km":5}]`},
	})
	assert.ErrorIs(t, err, ErrPortableProtocolInactive)
	assert.Empty(t, readPortable(t, s, 1, "runs").State)
}

// The source pin is checked in the commit's transaction, so a body edit that
// lands between a read and a commit refuses the commit rather than running old
// action code against new rules.
func TestPortableCommitPinsTheSourceItWasResolvedFrom(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)
	read := readPortable(t, s, 1, "runs")
	require.NotEmpty(t, read.SourceRevision)

	// A widget-only edit leaves the source alone, so the pin still matches.
	_, err := s.CommitVersion(ctx, 1, "runs", VersionChange{WidgetBlobID: strPtr("widget")})
	require.NoError(t, err)
	assert.Equal(t, read.SourceRevision, readPortable(t, s, 1, "runs").SourceRevision,
		"a widget change is not a source change")

	_, err = s.CommitVersion(ctx, 1, "runs", VersionChange{
		BodyBlobID: strPtr("second-body"), SourceText: strPtr("second"),
	})
	require.NoError(t, err)

	_, err = s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision:       read.Revision,
		ExpectedSourceRevision: read.SourceRevision,
		OperationID:            "agent-op", ActionHash: "log_run@v1",
		Set: map[string]string{"runs": `[{"km":5}]`},
	})
	assert.ErrorIs(t, err, ErrSourceChanged)
	assert.Empty(t, readPortable(t, s, 1, "runs").State, "a refused commit applies nothing")

	// Re-reading gives the source that is current now.
	fresh := readPortable(t, s, 1, "runs")
	require.NotEqual(t, read.SourceRevision, fresh.SourceRevision)
	_, err = s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision:       fresh.Revision,
		ExpectedSourceRevision: fresh.SourceRevision,
		OperationID:            "agent-op", ActionHash: "log_run@v1",
		Set: map[string]string{"runs": `[{"km":5}]`},
	})
	require.NoError(t, err)
}

// A caller that does not pin is still accepted: a browser frame carries its own
// code, and the revision is the only thing it can name. The pin is a capability,
// not a new required field for every client.
func TestPortableCommitWithoutASourcePinIsAllowed(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	_, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "frame-op", ActionHash: "toggle@v1",
		Set: map[string]string{"done": "1"},
	})
	require.NoError(t, err)
}

// Duplication copies state rows into the new artifact, so the copy starts with
// its own revision rather than at "0" — a client cannot commit over copied state
// as though it were empty.
func TestDuplicatedStateStartsWithItsOwnRevision(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, alice, "runs", PortableProtocolV2)
	writeStateDirect(t, s, "runs", alice, "runs", `[{"km":5}]`)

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
	writeStateDirect(t, s, "private", alice, "runs", "ALICE-ONLY")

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
	writeStateDirect(t, s, "private-tool", alice, "runs", "ALICE-ONLY")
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

// A committed operation's result is persisted, not recomputed: the retry that
// answers the caller has to report the decision the first attempt made (the id it
// generated, the date it resolved), or two attempts at one command disagree.
func TestCommitPortableStateReplaysTheOriginalResult(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	commit := PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "op-run-1", ActionHash: "log_run@v1",
		Set:    map[string]string{"runs": `[{"id":"r1","km":5}]`},
		Result: `{"run_id":"r1","miles":5}`,
	}
	first, err := s.CommitPortableState(ctx, 1, "runs", commit)
	require.NoError(t, err)
	assert.Equal(t, `{"run_id":"r1","miles":5}`, first.Result)
	assert.False(t, first.Replayed)

	// The state moves on, the caller refetches and rebases its retry: the same
	// operation with the same arguments is still a replay, because the request
	// fingerprint covers what the command does and not the revision it guessed.
	writeStateDirect(t, s, "runs", 1, "note", "a later write")
	rebased := commit
	rebased.ExpectedRevision = readPortable(t, s, 1, "runs").Revision

	replay, err := s.CommitPortableState(ctx, 1, "runs", rebased)
	require.NoError(t, err)
	assert.True(t, replay.Replayed)
	assert.False(t, replay.Retired)
	assert.Equal(t, `{"run_id":"r1","miles":5}`, replay.Result,
		"the retry reports the first attempt's decision, not a fresh one")
	assert.Equal(t, `[{"id":"r1","km":5}]`, readPortable(t, s, 1, "runs").State["runs"])
}

// An operation id names one request. The same id carrying different arguments is
// not a retry: answering "already done" would drop a real command, so it is
// refused as a used id rather than replayed.
func TestCommitPortableStateRefusesAReusedOperationForOtherArguments(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	_, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "op-run-1", ActionHash: "log_run@v1",
		Set: map[string]string{"runs": `[{"id":"r1","km":5}]`},
	})
	require.NoError(t, err)
	revision := readPortable(t, s, 1, "runs").Revision

	_, err = s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: revision, OperationID: "op-run-1", ActionHash: "log_run@v1",
		Set: map[string]string{"runs": `[{"id":"r1","km":8}]`},
	})
	assert.ErrorIs(t, err, ErrStateOperationReused,
		"same action, same id, different arguments: a different command")
	assert.Equal(t, `[{"id":"r1","km":5}]`, readPortable(t, s, 1, "runs").State["runs"])

	_, err = s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: revision, OperationID: "op-run-1", ActionHash: "log_run@v1",
		Set:    map[string]string{"note": "x"},
		Delete: []string{"draft"},
	})
	assert.ErrorIs(t, err, ErrStateOperationReused, "different keys are different arguments too")
}

// Delete order is not part of a request's identity: two callers that built the
// same delete list differently sent the same command.
func TestRequestFingerprintIgnoresArgumentOrdering(t *testing.T) {
	a := PortableStateCommit{ActionHash: "h", Set: map[string]string{"a": "1", "b": "2"}, Delete: []string{"x", "y"}}
	b := PortableStateCommit{ActionHash: "h", Set: map[string]string{"b": "2", "a": "1"}, Delete: []string{"y", "x"}}
	assert.Equal(t, portableRequestFingerprint(a), portableRequestFingerprint(b))

	c := PortableStateCommit{ActionHash: "h", Set: map[string]string{"a": "2", "b": "2"}, Delete: []string{"x", "y"}}
	assert.NotEqual(t, portableRequestFingerprint(a), portableRequestFingerprint(c))
	assert.NotEqual(t, portableRequestFingerprint(a),
		portableRequestFingerprint(PortableStateCommit{ActionHash: "other", Set: a.Set, Delete: a.Delete}),
		"the action is part of the identity")
}

// The expiration hazard, end to end: an operation logs a run, a later operation
// removes it, the log's receipt falls out of the live window, and the log is
// retried. A bounded window that *deleted* receipts would read the retry as a
// fresh command and put the deleted run back. Retirement keeps the identity, so
// the retry replays as landed and applies nothing.
func TestRetiredReceiptDoesNotResurrectDeletedState(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	logRun := PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "log-run", ActionHash: "log_run@v1",
		Set:    map[string]string{"runs": `[{"id":"r1","km":5}]`},
		Result: `{"run_id":"r1"}`,
	}
	first, err := s.CommitPortableState(ctx, 1, "runs", logRun)
	require.NoError(t, err)

	_, err = s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: first.Revision, OperationID: "delete-run", ActionHash: "delete_run@v1",
		Set: map[string]string{"runs": `[]`},
	})
	require.NoError(t, err)

	// Push the log receipt out of the live window with ordinary actions.
	for i := 0; i < MaxPortableOperationReceipts+4; i++ {
		_, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
			ExpectedRevision: readPortable(t, s, 1, "runs").Revision,
			OperationID:      fmt.Sprintf("noop-%d", i), ActionHash: "noop@v1",
		})
		require.NoError(t, err)
	}

	retry, err := s.CommitPortableState(ctx, 1, "runs", logRun)
	require.NoError(t, err, "a retired receipt still answers the retry")
	assert.True(t, retry.Replayed)
	assert.True(t, retry.Retired, "and says the result is no longer retained")
	assert.Empty(t, retry.Result)
	assert.Equal(t, `[]`, readPortable(t, s, 1, "runs").State["runs"],
		"the deleted run stays deleted: a retired receipt never re-applies what it recorded")
}

// The retirement ladder at three rows instead of five thousand: live receipts
// keep their result, retired ones keep their identity, and the oldest are
// forgotten only past the tombstone bound — where the revision check is the
// remaining guard.
func TestReceiptRetirementKeepsIdentityAndDropsTheResult(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	commits := make([]PortableStateCommit, 4)
	for i := range commits {
		commits[i] = PortableStateCommit{
			ExpectedRevision: readPortable(t, s, 1, "runs").Revision,
			OperationID:      fmt.Sprintf("op-%d", i), ActionHash: "log_run@v1",
			Set:    map[string]string{"runs": fmt.Sprintf(`[{"id":"r%d"}]`, i)},
			Result: fmt.Sprintf(`{"run_id":"r%d"}`, i),
		}
		_, err := s.CommitPortableState(ctx, 1, "runs", commits[i])
		require.NoError(t, err)
	}
	revision := readPortable(t, s, 1, "runs").Revision

	prune := func() {
		tx, err := s.db.BeginTx(ctx, nil)
		require.NoError(t, err)
		require.NoError(t, pruneOperationReceiptsTx(ctx, tx, "runs", 1, 1, 2))
		require.NoError(t, tx.Commit())
	}
	prune()

	// op-3 is inside the live window.
	live, err := s.CommitPortableState(ctx, 1, "runs", commits[3])
	require.NoError(t, err)
	assert.True(t, live.Replayed)
	assert.False(t, live.Retired)
	assert.Equal(t, `{"run_id":"r3"}`, live.Result)

	// op-2 and op-1 are retired: recognised, and their results are gone.
	for _, i := range []int{2, 1} {
		retired, err := s.CommitPortableState(ctx, 1, "runs", commits[i])
		require.NoError(t, err)
		assert.True(t, retired.Replayed, "op-%d is still the operation that landed", i)
		assert.True(t, retired.Retired)
		assert.Empty(t, retired.Result)
	}

	// A retired receipt still refuses different arguments under the same id.
	different := commits[2]
	different.Set = map[string]string{"runs": `[{"id":"other"}]`}
	_, err = s.CommitPortableState(ctx, 1, "runs", different)
	assert.ErrorIs(t, err, ErrStateOperationReused)

	// op-0 is past the tombstone bound and is forgotten. Its retry is a new
	// commit, so the revision check is what stops it overwriting newer state.
	_, err = s.CommitPortableState(ctx, 1, "runs", commits[0])
	assert.ErrorIs(t, err, ErrStateConflict)
	assert.Equal(t, revision, readPortable(t, s, 1, "runs").Revision, "nothing was applied")
}

func TestCommitPortableStateRejectsAnOversizedResult(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	newPortableArtifact(t, s, 1, "runs", PortableProtocolV2)

	_, err := s.CommitPortableState(ctx, 1, "runs", PortableStateCommit{
		ExpectedRevision: StateRevisionInitial, OperationID: "op", ActionHash: "hash",
		Result: strings.Repeat("r", MaxPortableOperationResultBytes+1),
	})
	assert.ErrorIs(t, err, ErrInvalidStateCommit)
}
