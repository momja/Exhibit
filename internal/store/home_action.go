package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/momja/Jigsmith/internal/homewidget"
)

// interact runs after device, grant, version and scope checks, in the same
// transaction. A receipt retains no state. Even on replay the projection is
// built from the currently visible data, including other people's later edits.
func (v *homeView) interact(ctx context.Context, tx *sql.Tx, r HomeRequest, o homewidget.Options, state map[string]string) (HomeResult, bool, error) {
	var out HomeResult
	// Keep projections and prior receipts readable, but never sign or
	// apply a raw widget edit after the owner protects the artifact.
	if err := checkStateWrite(ctx, tx, OwnerID(v.owner), v.binding.ArtifactID, o.HeadSeq); err != nil {
		if !errors.Is(err, ErrActionRequired) {
			return out, false, err
		}
		r.StopWrites = true
	}
	if !r.StopWrites {
		o.Signer = homewidget.Signer{Key: r.Key, Subject: v.binding.ID}
	}
	changed := false
	if r.Reconcile != "" || r.Command != nil {
		receipt, apply, err := v.receipt(ctx, tx, r)
		if err != nil {
			return out, false, err
		}
		out.Receipt = &receipt
		if apply {
			if r.StopWrites {
				return out, false, ErrHomeWritesPaused
			}
			if err := v.commitAction(ctx, tx, r, &o, state, out.Receipt); err != nil {
				return HomeResult{}, false, err
			}
			changed = true
		}
	}
	p, err := r.Definition.Project(state, o)
	if err != nil && changed {
		return HomeResult{}, false, err
	}
	if r.StopWrites && p.Status == "ready" {
		p.Status = "paused"
	}
	out.Projection = &p
	return out, changed, nil
}

func (c HomeCommand) fingerprint() []byte {
	data, _ := json.Marshal(c)
	sum := sha256.Sum256(data)
	return sum[:]
}

func (v *homeView) receipt(ctx context.Context, tx *sql.Tx, r HomeRequest) (HomeReceipt, bool, error) {
	op := r.Reconcile
	if r.Command != nil {
		op = r.Command.OperationID
	}
	receipt := HomeReceipt{OperationID: op, Status: "unknown"}
	parsed, err := uuid.Parse(op)
	if err != nil || op != parsed.String() || parsed.Version() != 4 || parsed.Variant() != uuid.RFC4122 {
		return receipt, false, ErrHomeOperation
	}
	var fingerprint []byte
	err = tx.QueryRowContext(ctx, `SELECT fingerprint,committed_generation FROM home_receipts
         WHERE binding_id=? AND generation=? AND operation_id=? AND expires>unixepoch()`, v.binding.ID, v.binding.AccessGeneration, op).
		Scan(&fingerprint, &receipt.CommittedGeneration)
	if errors.Is(err, sql.ErrNoRows) {
		return receipt, r.Command != nil, nil
	}
	if err != nil {
		return receipt, false, err
	}
	if r.Command != nil && !bytes.Equal(fingerprint, r.Command.fingerprint()) {
		return receipt, false, ErrHomeOperation
	}
	receipt.Status = "applied"
	return receipt, false, nil
}

func (v *homeView) commitAction(ctx context.Context, tx *sql.Tx, r HomeRequest, o *homewidget.Options, state map[string]string, receipt *HomeReceipt) error {
	cmd := r.Command
	if cmd.AccessGeneration != o.AccessGeneration || cmd.HeadSeq != o.HeadSeq {
		return homewidget.ErrStale
	}
	key, saved, err := r.Definition.Apply(state, *o, cmd.ActionRef, cmd.OperationID)
	if err != nil {
		return err
	}
	// The one-hour reference will have expired long before the receipt.
	// Apply a hard outstanding receipt cap even if clients keep rotating grants.
	if _, err := tx.ExecContext(ctx, `DELETE FROM home_receipts WHERE expires<=unixepoch()`); err != nil {
		return err
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM home_receipts WHERE binding_id=?`, v.binding.ID).Scan(&count); err != nil {
		return err
	}
	if count >= 4096 {
		return ErrHomeWritesPaused
	}
	artifactID := v.binding.ArtifactID
	err = upsertState(ctx, tx, artifactID, v.principal, key, saved)
	if err != nil {
		return err
	}
	updated, err := homeState(ctx, tx, artifactID, r.Identity.OwnerID, v.principal, r.Definition, o)
	if err != nil {
		return err
	}
	state[key] = updated[key]
	receipt.CommittedGeneration = o.DataGeneration
	receipt.Status = "applied"
	_, err = tx.ExecContext(ctx, `INSERT INTO home_receipts(binding_id,generation,operation_id,fingerprint,committed_generation,expires)
         VALUES(?,?,?,?,?,?)`, v.binding.ID, o.AccessGeneration, cmd.OperationID, cmd.fingerprint(), o.DataGeneration, o.Now.Add(24*time.Hour).Unix())
	return err
}
