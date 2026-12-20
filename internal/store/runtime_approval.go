package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
)

// A first-use prompt can stay open across a source edit, a setup-only save
// or a decision in another tab. Pin the state it saw, even if there was no
// setup at the time. A recipient's relay choice is independent of the owner.
func (s *SQLiteStore) RuntimePromptRevision(ctx context.Context, viewer int64, artifactID, kind string) (string, error) {
	return runtimePromptRevision(ctx, s.db, viewer, artifactID, kind)
}

func runtimePromptRevision(ctx context.Context, q rowQueryer, viewer int64, artifactID, kind string) (string, error) {
	var snapshot string
	err := q.QueryRowContext(ctx, `SELECT json_array(id, source_blob_id, owner_id, share_state_mode, ?1, ?2,
		(SELECT id FROM artifact_setups WHERE artifact_id=artifacts.id AND artifacts.owner_id=?1),
		(SELECT decision FROM artifact_setup_decisions WHERE artifact_id=artifacts.id AND item=?2 AND artifacts.owner_id=?1),
		CASE ?2 WHEN 'ai' THEN inference_approved ELSE
			(SELECT allowed FROM artifact_relay_grants WHERE artifact_id=artifacts.id AND viewer_id=?1) END,
		CASE WHEN ?2='relay' THEN (SELECT json_group_array(origin ORDER BY origin)
			FROM artifact_network_origins WHERE artifact_id=artifacts.id AND decision='allow') END,
		CASE WHEN ?2='relay' THEN (SELECT json_group_array(connection_id ORDER BY connection_id)
			FROM artifact_connection_grants WHERE artifact_id=artifacts.id AND viewer_id=?1) END)
		FROM artifacts WHERE id=?3 AND `+readableByViewer, viewer, kind, artifactID, viewer, viewer).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(snapshot))), nil
}

// ApproveRuntimePrompt checks the prompt in the transaction that grants
// access. Independent settings and the declared setup review use their own
// write paths. Neither needs to manufacture a first-use prompt.
func (s *SQLiteStore) ApproveRuntimePrompt(ctx context.Context, viewer int64, artifactID, kind, expected string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	revision, err := runtimePromptRevision(ctx, tx, viewer, artifactID, kind)
	if err != nil {
		return err
	}
	if revision != expected {
		return ErrSetupConflict
	}
	// Declared access belongs to the trusted review. A tab that predates
	// the declaration must not raise a second prompt, even with fresh state.
	setup, err := getArtifactSetupTx(ctx, tx, viewer, artifactID)
	if err != nil {
		return err
	}
	switch kind {
	case "ai":
		if setup != nil && setup.AI != nil {
			return ErrSetupConflict
		}
		if err := updateArtifactTx(ctx, tx, viewer, artifactID, map[string]any{"inference_approved": true}); err != nil {
			return err
		}
	case "relay":
		if setup != nil && len(setup.Connections) > 0 {
			return ErrSetupConflict
		}
		if _, err := tx.ExecContext(ctx, upsertRelayGrantSQL, artifactID, viewer, true); err != nil {
			return err
		}
	default:
		return ErrSetupConflict
	}
	return tx.Commit()
}
