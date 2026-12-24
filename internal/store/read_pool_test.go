package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func openReadPoolStore(t *testing.T) (*SQLiteStore, *User, *User) {
	t.Helper()
	s, err := OpenSQLite(filepath.Join(t.TempDir(), "app.db"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Close()) })
	owner, err := s.UpsertUser(t.Context(), "owner", "owner@example.com")
	require.NoError(t, err)
	recipient, err := s.UpsertUser(t.Context(), "recipient", "recipient@example.com")
	require.NoError(t, err)
	require.NoError(t, s.PutArtifact(t.Context(), &Artifact{
		ID: "tool", OwnerID: owner.ID, Title: "Before", SourceBlobID: "body", SourceText: "needle",
	}))
	require.NoError(t, s.SetState(t.Context(), OwnerID(owner.ID), "tool", ViewerID(owner.ID), "k", "before"))
	require.NoError(t, s.CreateSession(t.Context(), &Session{ID: "cookie", UserID: owner.ID, ExpiresAt: time.Now().Add(time.Hour)}))
	return s, owner, recipient
}

// Reads used to queue behind the one connection, so any of these would wait
// for the transaction and the open rows below until the context expired.
func TestHotReadsDoNotWaitForWriterOrEachOther(t *testing.T) {
	s, owner, _ := openReadPoolStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	tx, err := s.db.BeginTx(ctx, nil)
	require.NoError(t, err)
	defer tx.Rollback() //nolint:errcheck // no-op after Commit
	_, err = tx.ExecContext(ctx, "UPDATE artifacts SET title='After' WHERE id='tool'")
	require.NoError(t, err)
	_, err = tx.ExecContext(ctx, "UPDATE artifact_state SET value='after' WHERE artifact_id='tool'")
	require.NoError(t, err)
	slow, err := s.reads.QueryContext(ctx, "SELECT id FROM artifacts")
	require.NoError(t, err)
	defer slow.Close()
	require.True(t, slow.Next())

	viewer := ViewerID(owner.ID)
	reads := map[string]func() error{
		"session": func() error { _, err := s.GetSession(ctx, "cookie"); return err },
		"user":    func() error { _, err := s.GetUser(ctx, owner.ID); return err },
		"search": func() error {
			_, err := s.ListArtifacts(ctx, ListOptions{OwnerID: owner.ID, Query: "needle"})
			return err
		},
		"shared listing":   func() error { _, err := s.ListArtifactsSharedWith(ctx, viewer, SharedListOptions{}); return err },
		"viewer gallery":   func() error { _, err := s.ListViewerGallery(ctx, viewer, ViewerGalleryOptions{}); return err },
		"space counts":     func() error { _, _, err := s.SpaceCounts(ctx, viewer); return err },
		"activity":         func() error { _, err := s.ListArtifactActivity(ctx, owner.ID, 10, 0); return err },
		"tags":             func() error { _, err := s.ListTags(ctx, owner.ID); return err },
		"collections":      func() error { _, err := s.ListCollections(ctx, owner.ID); return err },
		"library look":     func() error { _, err := s.GetLibraryLook(ctx, OwnerID(owner.ID)); return err },
		"origin decisions": func() error { _, err := s.ListOriginDecisions(ctx, owner.ID, "tool"); return err },
		"render assets":    func() error { _, err := s.ArtifactAssetsUnscoped(ctx, "tool"); return err },
		"data policies":    func() error { return s.RetainSharedConnectionDataPolicies(ctx, owner.ID, "tool") },
		"state principal":  func() error { _, _, err := s.StatePrincipalAsViewer(ctx, viewer, "tool"); return err },
	}
	for name, read := range reads {
		require.NoError(t, read(), name)
	}

	// Uncommitted changes stay invisible until the commit, then show at once.
	requireContent := func(title, value string) {
		t.Helper()
		a, err := s.GetArtifact(ctx, owner.ID, "tool")
		require.NoError(t, err)
		require.Equal(t, title, a.Title)
		state, err := s.GetStateAsViewer(ctx, viewer, "tool")
		require.NoError(t, err)
		require.Equal(t, map[string]string{"k": value}, state)
	}
	requireContent("Before", "before")
	require.NoError(t, tx.Commit())
	requireContent("After", "after")
}

// Every pooled connection has served a read before the revocation, so a
// connection that kept an old snapshot would still let the viewer in.
func TestRevocationIsVisibleOnEveryReadConnection(t *testing.T) {
	s, owner, recipient := openReadPoolStore(t)
	ctx := t.Context()
	_, err := s.CreateGrant(ctx, owner.ID, "tool", recipient.ID)
	require.NoError(t, err)

	conns := allReadConnections(t, s)
	requireRows := func(want int) {
		t.Helper()
		for i, conn := range conns {
			var rows int
			require.NoError(t, conn.QueryRowContext(ctx,
				"SELECT (SELECT COUNT(*) FROM share_grants) + (SELECT COUNT(*) FROM sessions)").Scan(&rows))
			require.Equal(t, want, rows, "connection %d", i)
		}
	}
	requireRows(2)
	require.NoError(t, s.DeleteGrant(ctx, owner.ID, "tool", recipient.ID))
	require.NoError(t, s.DeleteSession(ctx, "cookie"))
	requireRows(0)
}

func TestReadPoolRejectsWrites(t *testing.T) {
	s, _, _ := openReadPoolStore(t)
	for i, conn := range allReadConnections(t, s) {
		_, err := conn.ExecContext(t.Context(), "DELETE FROM sessions")
		require.ErrorContains(t, err, "readonly", "connection %d", i)
	}
}

// allReadConnections holds every connection in the pool at once. The deadline
// makes a smaller pool fail here instead of hanging the suite.
func allReadConnections(t *testing.T, s *SQLiteStore) []*sql.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conns := make([]*sql.Conn, readConnections)
	for i := range conns {
		conn, err := s.reads.Conn(ctx)
		require.NoError(t, err, "connection %d", i)
		t.Cleanup(func() { conn.Close() })
		conns[i] = conn
	}
	return conns
}

// A second pool cannot reach these databases, or would open a different one.
func TestOpenSQLiteRefusesPathsThatAreNotFiles(t *testing.T) {
	for _, path := range []string{"", ":memory:", "file:app.db", "app.db?mode=ro"} {
		_, err := OpenSQLite(path)
		require.ErrorContains(t, err, "not a plain file path", path)
	}
}
