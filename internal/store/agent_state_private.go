package store

import (
	"context"
	"database/sql"
	"errors"
)

// AgentStatePrivate is the one column the agent route gate needs, read on
// every agent request for saved data, so it does not load the whole artifact.
func (s *SQLiteStore) AgentStatePrivate(ctx context.Context, ownerID int64, artifactID string) (bool, error) {
	var private bool
	err := s.db.QueryRowContext(ctx,
		`SELECT agent_state_private FROM artifacts WHERE id = ? AND owner_id = ?`, artifactID, ownerID).Scan(&private)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return private, err
}
