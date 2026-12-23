package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/momja/Jigsmith/internal/homewidget"
)

var ErrHomeReview = errors.New("review this widget again before using it")
var ErrHomeOperation = errors.New("this operation identifier already belongs to another request")
var ErrHomeCapacity = errors.New("remove an unused widget before approving another")
var ErrHomeWritesPaused = errors.New("widget actions are temporarily paused")

type HomeStore interface {
	ResolveHomeLink(context.Context, int64, string, string, bool) (string, error)
	PreviewHome(context.Context, int64, string, *homewidget.Definition, *time.Location, *homewidget.Simulation) (homewidget.Projection, error)
	HomePointer(context.Context, HomeTarget) (HomePointer, error)
	UseHome(context.Context, HomeRequest) (HomeResult, error)
	HomeBindings(context.Context, MobileIdentity) ([]HomeBinding, error)
	StopHome(context.Context, MobileIdentity, string, bool) error
}

// A foreground review names an artifact. Extension calls can name only a
// previously approved binding. Never accept a target viewer or state owner.
type HomeTarget struct {
	Identity              MobileIdentity
	ArtifactID, BindingID string
}

type HomePointer struct {
	BlobID string
	Seq    int
}

type HomeRequest struct {
	HomeTarget
	Pointer    HomePointer
	Definition *homewidget.Definition
	Key        []byte
	Zone       *time.Location
	StopWrites bool
	// Only the app can review or supply a review token. Only the widget
	// audience can request a projection, act or reconcile a lost reply.
	Simulation  *homewidget.Simulation
	ReviewToken string
	Command     *HomeCommand
	Reconcile   string
}

type HomeCommand struct {
	OperationID      string `json:"operation_id"`
	ActionRef        string `json:"action_ref"`
	HeadSeq          int    `json:"head_seq"`
	AccessGeneration int64  `json:"access_generation"`
}

type HomeBinding struct {
	ID               string `json:"id"`
	Title            string `json:"title"`
	AccessGeneration int64  `json:"access_generation"`
	Active           bool   `json:"active"`
	ArtifactID       string `json:"artifact_id,omitempty"`
	Mode             string `json:"mode,omitempty"`
}
type HomeReview struct {
	ArtifactID     string            `json:"artifact_id"`
	Mode           string            `json:"mode"`
	HomeRevision   string            `json:"home_widget_revision"`
	SourceRevision string            `json:"source_revision"`
	Compatible     bool              `json:"compatible"`
	Access         homewidget.Access `json:"access"`
	Token          string            `json:"review_token,omitempty"`
}
type HomeReceipt struct {
	OperationID         string `json:"operation_id"`
	Status              string `json:"status"`
	CommittedGeneration int64  `json:"committed_generation"`
}

type HomeResult struct {
	Review     *HomeReview            `json:"review,omitempty"`
	Binding    *HomeBinding           `json:"binding,omitempty"`
	Receipt    *HomeReceipt           `json:"receipt,omitempty"`
	Projection *homewidget.Projection `json:"projection,omitempty"`
}

func (id MobileIdentity) recheck(ctx context.Context, tx *sql.Tx) error {
	fresh, err := lookupMobile(ctx, tx, id.Issuer, id.AccessHash, id.Legacy)
	if err != nil {
		return err
	}
	if fresh.OwnerID != id.OwnerID || fresh.DeviceID != id.DeviceID || fresh.Audience != id.Audience {
		return ErrMobileDenied
	}
	return nil
}

type homeView struct {
	HomePointer
	binding                     HomeBinding
	owner                       int64
	principal                   ViewerID
	scope                       string
	approved                    string
	source, validated           string
	epoch, deviceEpoch, expires int64
}

func lookupHome(ctx context.Context, q rowQueryer, target HomeTarget) (homeView, error) {
	var view homeView
	id := target.Identity
	if id.Audience == MobileApp && (target.ArtifactID == "" || target.BindingID != "") ||
		id.Audience == MobileWidget && (target.BindingID == "" || target.ArtifactID != "") ||
		(id.Audience != MobileApp && id.Audience != MobileWidget) {
		return view, ErrNotFound
	}
	b := &view.binding
	err := q.QueryRowContext(ctx, `SELECT artifacts.id,artifacts.owner_id,artifacts.share_state_mode,artifacts.home_epoch,
        v.seq,v.body_blob_id,v.home_blob_id,v.home_source_id,v.home_scope,v.home_title,
        d.review_epoch,min(d.expires,t.refresh_until),coalesce(b.id,''),coalesce(b.generation,0),
        coalesce(b.active,0),coalesce(b.approved_scope,'')
     FROM artifacts JOIN artifact_versions v ON v.artifact_id=artifacts.id
       AND v.seq=(SELECT max(seq) FROM artifact_versions WHERE artifact_id=artifacts.id)
     JOIN mobile_devices d ON d.id=? AND d.owner_id=?
     JOIN mobile_tokens t ON t.device_id=d.id AND t.access_hash=?
     LEFT JOIN home_bindings b ON b.device_id=d.id AND b.artifact_id=artifacts.id
     WHERE `+readableByViewer+` AND v.home_blob_id!=''
       AND artifacts.id=coalesce(nullif(?,''),(SELECT artifact_id FROM home_bindings WHERE id=? AND device_id=d.id))`,
		id.DeviceID, id.OwnerID, id.AccessHash, id.OwnerID, id.OwnerID, target.ArtifactID, target.BindingID).
		Scan(&b.ArtifactID, &view.owner, &b.Mode, &view.epoch, &view.Seq, &view.source, &view.BlobID, &view.validated,
			&view.scope, &b.Title, &view.deviceEpoch, &view.expires, &b.ID, &b.AccessGeneration, &b.Active, &view.approved)
	if errors.Is(err, sql.ErrNoRows) {
		return view, ErrNotFound
	}
	if err != nil {
		return view, err
	}
	a := Artifact{OwnerID: view.owner, ShareStateMode: b.Mode}
	view.principal = a.StatePrincipal(ViewerID(id.OwnerID))
	if id.Audience == MobileWidget && (!b.Active || view.approved != view.scope || view.source != view.validated) {
		return view, ErrHomeReview
	}
	return view, nil
}

// Read the immutable blob outside the writer transaction. UseHome repeats the
// lookup and pins both pointer and sequence, including after an identical restore.
func (s *SQLiteStore) HomePointer(ctx context.Context, t HomeTarget) (HomePointer, error) {
	view, err := lookupHome(ctx, s.db, t)
	return view.HomePointer, err
}

func (s *SQLiteStore) HomeBindings(ctx context.Context, id MobileIdentity) ([]HomeBinding, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = id.recheck(ctx, tx); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT b.id,v.home_title,b.generation,
     (b.active AND v.home_scope=b.approved_scope AND v.home_source_id=v.body_blob_id),artifacts.id,artifacts.share_state_mode
     FROM home_bindings b JOIN artifacts ON b.artifact_id=artifacts.id
     JOIN artifact_versions v ON v.artifact_id=artifacts.id AND v.seq=(SELECT max(seq) FROM artifact_versions WHERE artifact_id=artifacts.id)
     WHERE b.device_id=? AND v.home_blob_id!='' AND `+readableByViewer+` ORDER BY v.home_title,b.id LIMIT 64`, id.DeviceID, id.OwnerID, id.OwnerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []HomeBinding{}
	for rows.Next() {
		var b HomeBinding
		if err := rows.Scan(&b.ID, &b.Title, &b.AccessGeneration, &b.Active, &b.ArtifactID, &b.Mode); err != nil {
			return nil, err
		}
		if id.Audience == MobileWidget {
			if !b.Active {
				continue
			}
			b.ArtifactID, b.Mode = "", ""
		}
		out = append(out, b)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, tx.Commit()
}

// ResolveHomeLink uses browser authority. Require the current widget grant
// as well, even for an artifact readable by more than one browser viewer.
func (s *SQLiteStore) ResolveHomeLink(ctx context.Context, viewer int64, binding, issuer string, legacy bool) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT artifacts.id FROM home_bindings b
      JOIN mobile_devices d ON b.device_id=d.id
      JOIN mobile_tokens t ON t.device_id=d.id AND t.audience='widget' AND t.access_hash IS NOT NULL
      JOIN artifacts ON b.artifact_id=artifacts.id
      JOIN artifact_versions v ON v.artifact_id=artifacts.id AND v.seq=(SELECT max(seq) FROM artifact_versions WHERE artifact_id=artifacts.id)
      WHERE b.id=? AND d.owner_id=? AND d.issuer=? AND d.legacy=? AND b.active=1
        AND v.home_scope=b.approved_scope AND v.home_source_id=v.body_blob_id AND v.home_blob_id!=''
        AND t.refresh_until>unixepoch() AND `+liveMobileDevice+` AND `+readableByViewer,
		binding, viewer, issuer, legacy, viewer, viewer).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}

func (s *SQLiteStore) StopHome(ctx context.Context, id MobileIdentity, bindingID string, pause bool) error {
	if id.Audience != MobileApp {
		return ErrMobileDenied
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = id.recheck(ctx, tx); err != nil {
		return err
	}
	statement := `DELETE FROM home_bindings WHERE device_id=? AND id=?`
	if pause {
		statement = `UPDATE home_bindings SET active=0,generation=generation+1 WHERE device_id=? AND id=?`
	}
	result, err := tx.ExecContext(ctx, statement, id.DeviceID, bindingID)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		return ErrNotFound
	}
	return tx.Commit()
}

func (v *homeView) review(ctx context.Context, tx *sql.Tx, r HomeRequest, o homewidget.Options, state map[string]string) (HomeResult, error) {
	b := &v.binding
	review := HomeReview{ArtifactID: b.ArtifactID, Mode: b.Mode, HomeRevision: ContentRevision(v.BlobID),
		SourceRevision: ContentRevision(v.source), Compatible: v.source == v.validated, Access: r.Definition.Access()}
	sign := homewidget.Signer{Key: r.Key, Subject: r.Identity.DeviceID}
	facts := []any{v.owner, r.Identity.OwnerID, b.ArtifactID, b.Mode, v.epoch, v.deviceEpoch, v.Seq, v.BlobID, v.scope, b.ID, b.AccessGeneration, o.Now.Location().String()}
	p, err := r.Definition.Preview(state, o, r.Simulation)
	if r.Simulation != nil {
		if r.ReviewToken != "" {
			return HomeResult{}, ErrHomeReview
		}
		return HomeResult{Review: &review, Projection: &p}, err
	}
	canApprove := review.Compatible && err == nil
	if r.ReviewToken == "" {
		if canApprove {
			review.Token = sign.Seal("review", o.Now.Add(5*time.Minute).Unix(), facts)
		}
		return HomeResult{Review: &review, Projection: &p}, nil
	}
	if !canApprove || !sign.Verify("review", r.ReviewToken, o.Now, facts) {
		return HomeResult{}, ErrHomeReview
	}
	if b.ID == "" {
		b.ID = uuid.NewString()
		result, err := tx.ExecContext(ctx, `INSERT INTO home_bindings(id,device_id,artifact_id,approved_scope)
             SELECT ?1,?2,?3,?4 WHERE (SELECT COUNT(*) FROM home_bindings WHERE device_id=?2)<64`,
			b.ID, r.Identity.DeviceID, b.ArtifactID, v.scope)
		if err != nil {
			return HomeResult{}, err
		}
		if n, _ := result.RowsAffected(); n != 1 {
			return HomeResult{}, ErrHomeCapacity
		}
	} else {
		_, err := tx.ExecContext(ctx, `UPDATE home_bindings SET generation=generation+1,approved_scope=?,active=1 WHERE id=?`, v.scope, b.ID)
		if err != nil {
			return HomeResult{}, err
		}
	}
	b.Active = true
	b.AccessGeneration++
	return HomeResult{Binding: b}, nil
}

func (s *SQLiteStore) PreviewHome(ctx context.Context, owner int64, artifactID string, d *homewidget.Definition, zone *time.Location, tap *homewidget.Simulation) (homewidget.Projection, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return homewidget.Projection{}, err
	}
	defer func() { _ = tx.Rollback() }()
	o := homewidget.Options{Now: time.Now().In(zone)}
	err = tx.QueryRowContext(ctx, `SELECT seq FROM artifact_versions v WHERE artifact_id=? AND `+ownedArtifact("v")+` ORDER BY seq DESC LIMIT 1`, artifactID, owner).Scan(&o.HeadSeq)
	if errors.Is(err, sql.ErrNoRows) {
		return homewidget.Projection{}, ErrNotFound
	}
	if err != nil {
		return homewidget.Projection{}, err
	}
	state, err := homeState(ctx, tx, artifactID, owner, ViewerID(owner), d, &o)
	if err != nil {
		return homewidget.Projection{}, err
	}
	return d.Preview(state, o, tap)
}

// A shared data principal must not reveal another viewer's schedules. A
// combined display reports the oldest successful source, or zero if any
// have never saved. A failed refresh changes freshness even without a write.
func homeSource(ctx context.Context, tx *sql.Tx, artifactID string, viewer int64, keys []string) (*homewidget.SourceStatus, error) {
	raw, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	var count int
	var status homewidget.SourceStatus
	err = tx.QueryRowContext(ctx, `SELECT count(*), coalesce(min(last_success_at),0), coalesce(max(last_error != ''),0)
		FROM relay_schedules WHERE artifact_id=? AND viewer_id=? AND enabled=1
		AND state_key IN (SELECT value FROM json_each(?))`, artifactID, viewer, string(raw)).
		Scan(&count, &status.LastSuccess, &status.Failed)
	if err != nil || count == 0 {
		return nil, err
	}
	status.Multiple = count > 1
	return &status, nil
}

func homeState(ctx context.Context, tx *sql.Tx, artifactID string, viewer int64, principal ViewerID, d *homewidget.Definition, o *homewidget.Options) (map[string]string, error) {
	state := map[string]string{}
	budget := homewidget.MaxInput
	o.StateUpdated = 0
	err := tx.QueryRowContext(ctx, `SELECT coalesce((SELECT generation FROM state_generations WHERE artifact_id=? AND user_id=?),0)`, artifactID, principal).Scan(&o.DataGeneration)
	if err != nil {
		return nil, err
	}
	keys := d.Keys()
	o.Source, err = homeSource(ctx, tx, artifactID, viewer, keys)
	if err != nil {
		return nil, err
	}
	for _, key := range keys {
		var saved string
		var updated int64
		err := tx.QueryRowContext(ctx, `SELECT substr(cast(value AS BLOB),1,?),coalesce(unixepoch(updated_at),0)
              FROM artifact_state WHERE artifact_id=? AND user_id=? AND key=?`, budget+1, artifactID, principal, key).Scan(&saved, &updated)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		budget -= len(saved)
		if budget < 0 {
			return nil, homewidget.ErrLimit
		}
		state[key] = saved
		if o.StateUpdated == 0 || updated < o.StateUpdated {
			o.StateUpdated = updated
		}
	}
	return state, nil
}

func (s *SQLiteStore) UseHome(ctx context.Context, r HomeRequest) (HomeResult, error) {
	var out HomeResult
	if r.Zone == nil || r.Definition == nil || len(r.Key) < 32 {
		return out, fmt.Errorf("invalid server widget configuration")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	if err = r.Identity.recheck(ctx, tx); err != nil {
		return out, err
	}
	view, err := lookupHome(ctx, tx, r.HomeTarget)
	if err != nil {
		return out, err
	}
	if view.HomePointer != r.Pointer || view.scope != r.Definition.Scope() {
		return out, ErrHomeChanged
	}
	id := view.binding.ArtifactID
	if err = retainSharedConnectionDataPoliciesTx(ctx, tx, r.Identity.OwnerID, id); err != nil {
		return out, err
	}
	o := homewidget.Options{Now: time.Now().In(r.Zone), HeadSeq: view.Seq, AccessGeneration: view.binding.AccessGeneration, Expires: view.expires}
	state, err := homeState(ctx, tx, id, r.Identity.OwnerID, view.principal, r.Definition, &o)
	if err != nil {
		return out, err
	}
	changed := false
	if r.Identity.Audience == MobileApp {
		if r.Command != nil || r.Reconcile != "" {
			return out, ErrNotFound
		}
		out, err = view.review(ctx, tx, r, o, state)
	} else {
		if r.ReviewToken != "" {
			return out, ErrNotFound
		}
		out, changed, err = view.interact(ctx, tx, r, o, state)
	}
	if err != nil {
		return HomeResult{}, err
	}
	if err = tx.Commit(); err != nil {
		return HomeResult{}, err
	}
	if changed {
		s.noteStateChanged(id, int64(view.principal))
	}
	return out, nil
}
