package store

import (
	"context"
	"database/sql"
)

// StateChangeFunc is told, after commit, that the artifact_state rows of one
// principal on one artifact changed (Exh-1axc). The principal is whose rows
// they are — Artifact.StatePrincipal's answer for the writer — so a listener
// can tell an owner's shared board apart from a recipient's own rows.
//
// It must not block: it runs on the writer's goroutine, after the write has
// already been acknowledged to the database.
type StateChangeFunc func(artifactID string, principal int64)

// OnStateChange registers the one listener every artifact_state write in this
// store reports to. Call it once, before serving requests.
//
// The hook sits in the store rather than in the handlers because the store is
// the only place that sees every writer: the state routes, Pi's set_state, a
// relay schedule, an import, a version restore and a connection-data erase all
// end in one of the methods that call noteStateChanged. A handler-level hook
// would have to be remembered at each of them, and a missed one is an open
// page that silently stops updating.
func (s *SQLiteStore) OnStateChange(fn StateChangeFunc) {
	s.stateChanged.Store(&fn)
}

// noteStateChanged reports a committed change. Call it only after the write
// that made the change has committed, so a listener that reads straight back
// sees the new rows.
func (s *SQLiteStore) noteStateChanged(artifactID string, principal int64) {
	if fn := s.stateChanged.Load(); fn != nil && *fn != nil {
		(*fn)(artifactID, principal)
	}
}

// StatePrincipalAsViewer answers whose rows viewerID reads and writes on
// artifactID — the same resolution the four …AsViewer methods make — and
// ErrNotFound when the viewer cannot reach the artifact at all. An open
// page's change stream uses it to decide which notifications are its own, and
// re-asks it periodically so a revoked grant or a switched data mode takes
// effect on a stream that is already open.
func (s *SQLiteStore) StatePrincipalAsViewer(ctx context.Context, viewerID ViewerID, artifactID string) (ViewerID, error) {
	_, principal, err := s.stateTarget(ctx, viewerID, artifactID)
	return principal, err
}

// noteRowsChanged reports a delete only when it removed something. Deleting a
// key that was never stored is a successful no-op (the routes are idempotent),
// and waking every open page to re-read unchanged data would be noise.
func (s *SQLiteStore) noteRowsChanged(res sql.Result, artifactID string, principal int64) {
	if n, err := res.RowsAffected(); err == nil && n == 0 {
		return
	}
	s.noteStateChanged(artifactID, principal)
}
