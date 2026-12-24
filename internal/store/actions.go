package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
)

var (
	ErrActionRequired  = errors.New("this app protects saved data; use an approved action")
	ErrActionApproval  = errors.New("the owner must approve this version and caller in the app's action settings")
	ErrOperationReused = errors.New("this operation ID has already been used for a different request")
	ErrApprovalChanged = errors.New("action settings changed; reload before saving")
)

// ActionPolicy is set exclusively by the owner. Approval is a generation,
// never a credential. A suspended policy has an empty SourceRevision and
// continues to block raw writes, even if the source drops its declaration.
type ActionPolicy struct {
	Approval       string   `json:"approval"`
	SourceRevision string   `json:"source_revision"`
	Modify         bool     `json:"modify"`
	Grants         []string `json:"grants"`
}

type ActionTarget struct {
	ArtifactID     string
	Viewer         ViewerID
	FramePrincipal ViewerID
	SourceRevision string
	Version        int
	Key            string
	Modify         bool
	GrantID        string
}

type ActionReceipt struct {
	Fingerprint string
	RecordID    string
	Revision    int64
}

type ActionSnapshot struct {
	Version  string
	Revision int64
	Value    *string
	Receipt  *ActionReceipt
}

type ActionConflict struct{ Expected, Current int64 }

func (e *ActionConflict) Error() string {
	return "saved data changed; read the current data before retrying"
}

type ActionCommit struct {
	Version     string
	Revision    int64
	OperationID string
	Fingerprint string
	RecordID    string
	Value       string
}

type ActionStore interface {
	GetActionPolicy(context.Context, int64, string) (ActionPolicy, error)
	SetActionPolicy(context.Context, int64, string, string, ActionPolicy) error
	ReadAction(context.Context, ActionTarget, string) (ActionSnapshot, error)
	CommitAction(context.Context, ActionTarget, ActionCommit) (ActionReceipt, error)
}

type actionReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readActionPolicy(ctx context.Context, q actionReader, owner int64, id string) (ActionPolicy, string, error) {
	var p ActionPolicy
	var grants, blob string
	err := q.QueryRowContext(ctx, `SELECT a.source_blob_id,COALESCE(p.approval,''),COALESCE(p.source_revision,''),COALESCE(p.modify,0),COALESCE(p.grants,'[]')
 FROM artifacts a LEFT JOIN artifact_action_policy p ON p.artifact_id=a.id WHERE a.id=? AND a.owner_id=?`, id, owner).Scan(&blob, &p.Approval, &p.SourceRevision, &p.Modify, &grants)
	if errors.Is(err, sql.ErrNoRows) {
		return p, "", ErrNotFound
	}
	if err != nil {
		return p, "", err
	}
	err = json.Unmarshal([]byte(grants), &p.Grants)
	return p, ContentRevision(blob), err
}

func (s *SQLiteStore) GetActionPolicy(ctx context.Context, owner int64, id string) (ActionPolicy, error) {
	p, _, err := readActionPolicy(ctx, s.reads, owner, id)
	return p, err
}

// expectedSource is the exact immutable source that was reviewed. Clear the
// approved source to suspend actions, keeping the protection in place.
func (s *SQLiteStore) SetActionPolicy(ctx context.Context, owner int64, id, expectedSource string, p ActionPolicy) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	current, source, err := readActionPolicy(ctx, tx, owner, id)
	if err != nil {
		return err
	}
	if source != expectedSource || (p.SourceRevision != "" && p.SourceRevision != source) {
		return ErrSourceChanged
	}
	if p.SourceRevision == "" && current.Approval == "" {
		return ErrActionApproval
	}
	if p.Approval != current.Approval {
		return ErrApprovalChanged
	}
	for _, grant := range p.Grants {
		if err := checkActionGrant(ctx, tx, owner, grant); err != nil {
			return err
		}
	}
	grants, err := json.Marshal(p.Grants)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO artifact_action_policy(artifact_id,approval,source_revision,modify,grants)
 VALUES(?,?,?,?,?) ON CONFLICT(artifact_id) DO UPDATE SET approval=excluded.approval,
 source_revision=excluded.source_revision,modify=excluded.modify,grants=excluded.grants`, id, uuid.NewString(), p.SourceRevision, p.Modify, string(grants))
	if err != nil {
		return err
	}
	return tx.Commit()
}

func checkActionGrant(ctx context.Context, q actionReader, owner int64, grant string) error {
	var exists bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM agent_grants WHERE id=? AND owner_id=? AND "+agentOwnerEligible+")", grant, owner).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrActionApproval
	}
	return nil
}

// Run the same checks at admission and at commit. No transaction spans
// JavaScript execution. A mode change cannot redirect a queued edit to a
// different person's rows, even when the two revisions happen to match.
func actionSnapshot(ctx context.Context, tx *sql.Tx, t ActionTarget, operationID string) (ActionSnapshot, ViewerID, error) {
	var state ActionSnapshot
	var a Artifact
	var blob string
	var version int
	// Suspension removes sessions but retains share grants. Check the
	// acting viewer even when a shared app writes to the owner's rows.
	var disabled bool
	err := tx.QueryRowContext(ctx, `SELECT owner_id,share_state_mode,source_blob_id,
 EXISTS (SELECT 1 FROM users WHERE id=? AND disabled_at IS NOT NULL),
 (SELECT MAX(seq) FROM artifact_versions WHERE artifact_id=artifacts.id)
 FROM artifacts WHERE id=? AND `+readableByViewer, t.Viewer, t.ArtifactID, t.Viewer, t.Viewer).Scan(&a.OwnerID, &a.ShareStateMode, &blob, &disabled, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return state, 0, ErrNotFound
	}
	if err != nil {
		return state, 0, err
	}
	if disabled {
		if t.Modify || t.GrantID != "" {
			return state, 0, ErrActionApproval
		}
		return state, 0, ErrNotFound
	}
	principal := a.StatePrincipal(t.Viewer)
	if version != t.Version || ContentRevision(blob) != t.SourceRevision ||
		(t.FramePrincipal != 0 && t.FramePrincipal != principal) {
		return state, 0, ErrVersionChanged
	}
	p, _, err := readActionPolicy(ctx, tx, a.OwnerID, t.ArtifactID)
	if err != nil {
		return state, 0, err
	}
	if p.SourceRevision != t.SourceRevision || p.Approval == "" {
		return state, 0, ErrActionApproval
	}
	if (t.Modify || t.GrantID != "") && int64(t.Viewer) != a.OwnerID {
		return state, 0, ErrNotFound
	}
	if t.Modify && !p.Modify {
		return state, 0, ErrActionApproval
	}
	if t.GrantID != "" {
		if !slices.Contains(p.Grants, t.GrantID) {
			return state, 0, ErrActionApproval
		}
		if err := checkActionGrant(ctx, tx, a.OwnerID, t.GrantID); err != nil {
			return state, 0, err
		}
	}
	state.Version = ContentRevision(fmt.Sprintf("%s:%d:%s:%d", p.Approval, version, a.ShareStateMode, principal))
	err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision FROM artifact_action_heads WHERE artifact_id=? AND user_id=?),0)`, t.ArtifactID, principal).Scan(&state.Revision)
	if err != nil || operationID == "" {
		return state, principal, err
	}
	var receipt ActionReceipt
	err = tx.QueryRowContext(ctx, `SELECT fingerprint,record_id,revision FROM artifact_action_receipts
 WHERE artifact_id=? AND user_id=? AND operation_id=?`, t.ArtifactID, principal, operationID).Scan(&receipt.Fingerprint, &receipt.RecordID, &receipt.Revision)
	if err == nil {
		state.Receipt = &receipt
	} else if !errors.Is(err, sql.ErrNoRows) {
		return state, 0, err
	}
	return state, principal, nil
}

func (s *SQLiteStore) ReadAction(ctx context.Context, t ActionTarget, operationID string) (ActionSnapshot, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return ActionSnapshot{}, err
	}
	defer tx.Rollback()
	state, principal, err := actionSnapshot(ctx, tx, t, operationID)
	if err != nil || operationID == "" || state.Receipt != nil {
		return state, err
	}
	err = tx.QueryRowContext(ctx, "SELECT value FROM artifact_state WHERE artifact_id=? AND user_id=? AND key=?", t.ArtifactID, principal, t.Key).Scan(&state.Value)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return state, err
}

// Check receipts before checking revisions. A duplicate may arrive after
// another command has already advanced the head.
func (s ActionSnapshot) Check(c ActionCommit) error {
	if s.Version != c.Version {
		return ErrVersionChanged
	}
	if s.Receipt != nil {
		if c.Fingerprint != s.Receipt.Fingerprint {
			return ErrOperationReused
		}
		return nil
	}
	if s.Revision != c.Revision {
		return &ActionConflict{c.Revision, s.Revision}
	}
	return nil
}

func (s *SQLiteStore) CommitAction(ctx context.Context, t ActionTarget, c ActionCommit) (ActionReceipt, error) {
	var result ActionReceipt
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	state, principal, err := actionSnapshot(ctx, tx, t, c.OperationID)
	if err != nil {
		return result, err
	}
	if err := state.Check(c); err != nil {
		return result, err
	}
	if state.Receipt != nil {
		return *state.Receipt, nil
	}
	if err := upsertState(ctx, tx, t.ArtifactID, principal, t.Key, c.Value); err != nil {
		return result, err
	}
	result = ActionReceipt{Fingerprint: c.Fingerprint, RecordID: c.RecordID, Revision: state.Revision + 1}
	_, err = tx.ExecContext(ctx, `INSERT INTO artifact_action_receipts(artifact_id,user_id,operation_id,fingerprint,record_id,revision)
 VALUES(?,?,?,?,?,?)`, t.ArtifactID, principal, c.OperationID, c.Fingerprint, c.RecordID, result.Revision)
	if err != nil {
		return ActionReceipt{}, err
	}
	// A retry beyond this window still carries its original, stale revision.
	_, err = tx.ExecContext(ctx, `DELETE FROM artifact_action_receipts WHERE artifact_id=? AND user_id=? AND revision<=?`, t.ArtifactID, principal, result.Revision-4096)
	if err != nil {
		return ActionReceipt{}, err
	}
	if err = tx.Commit(); err != nil {
		return ActionReceipt{}, err
	}
	s.noteStateChanged(t.ArtifactID, int64(principal))
	return result, nil
}
