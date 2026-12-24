package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/momja/Jigsmith/internal/origin"
)

// PermissionState contains permission metadata only. It is deliberately not a
// wire format. In particular the setup identity and review revision are private
// to the owner's card, and the agent never needs an account or device identity.
type PermissionState struct {
	Artifact                                   *Artifact
	RelayAllowed, ConnectionsLinked, Protected bool
	ActionPolicy                               string
	ModifyActions, ScheduledRefresh            bool
	SetupID, AIDecision, RelayDecision         string
	SetupConnections                           []SetupConnection
	AIDeclared, SiteDeclared                   bool
	Site, SiteDecision, SiteReview             string
	Revision                                   string
}

// Use indexed existence checks rather than loading saved data, linked accounts,
// action definitions, receipts or the (potentially large) document. Only an
// actual review needs to bind the exact set of sites, grants and recipients.
func (s *SQLiteStore) ArtifactPermissions(ctx context.Context, ownerID int64, id, site, reviewKind string) (*PermissionState, error) {
	return readPermissions(ctx, s.db, ownerID, id, site, reviewKind)
}

func readPermissions(ctx context.Context, q rowQueryer, ownerID int64, id, site, reviewKind string) (*PermissionState, error) {
	p := &PermissionState{Site: site}
	var access, actionSource, actionApproval, connections string
	var relay sql.NullBool
	var modify bool
	row := q.QueryRowContext(ctx, `SELECT `+artifactColsA+`,
		(SELECT allowed FROM artifact_relay_grants WHERE artifact_id=a.id AND viewer_id=a.owner_id),
		EXISTS(SELECT 1 FROM artifact_connection_grants WHERE artifact_id=a.id AND viewer_id=a.owner_id),
		EXISTS(SELECT 1 FROM artifact_connection_data_policies WHERE artifact_id=a.id AND (viewer_id=a.owner_id OR a.share_state_mode='shared')),
		EXISTS(SELECT 1 FROM relay_schedules WHERE artifact_id=a.id AND viewer_id=a.owner_id AND enabled=1),
		COALESCE(p.approval,''), COALESCE(p.source_revision,''), COALESCE(p.modify,0),
		COALESCE(s.id,''), COALESCE(json_extract(s.declaration,'$.connections'),''),
		json_type(s.declaration,'$.ai') IS 'object',
		EXISTS(SELECT 1 FROM artifact_setup_sites WHERE artifact_id=s.artifact_id AND origin=?3),
		COALESCE((SELECT decision FROM artifact_setup_decisions WHERE artifact_id=a.id AND item='ai'),''),
		COALESCE((SELECT decision FROM artifact_setup_decisions WHERE artifact_id=a.id AND item='relay'),''),
		COALESCE((SELECT decision FROM artifact_network_origins WHERE artifact_id=a.id AND origin=?3),''),
		COALESCE((SELECT decision FROM artifact_setup_decisions WHERE artifact_id=a.id AND item='site:'||?3),''),
		CASE WHEN ?4 THEN `+artifactAccessSQL+` ELSE '' END
		FROM artifacts a
		LEFT JOIN artifact_setups s INDEXED BY artifact_setup_metadata
			ON s.artifact_id=a.id AND s.source_blob_id=a.source_blob_id
		LEFT JOIN artifact_action_policy p ON p.artifact_id=a.id
		WHERE a.id=?1 AND a.owner_id=?2 AND NOT EXISTS
			(SELECT 1 FROM users WHERE id=a.owner_id AND disabled_at IS NOT NULL)`, id, ownerID, site, reviewKind != "")
	a, err := scanArtifact(row, &relay, &p.ConnectionsLinked, &p.Protected, &p.ScheduledRefresh,
		&actionApproval, &actionSource, &modify, &p.SetupID, &connections, &p.AIDeclared, &p.SiteDeclared,
		&p.AIDecision, &p.RelayDecision,
		&p.SiteDecision, &p.SiteReview, &access)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	// At most MaxConnectionRequests. Resolve these against the current
	// provider directory before exposing any service destinations.
	if connections != "" {
		if err := json.Unmarshal([]byte(connections), &p.SetupConnections); err != nil {
			return nil, err
		}
	}
	p.Artifact = a
	p.RelayAllowed = relay.Bool
	if relay.Valid && !relay.Bool {
		// Explicit revocation, even if there was never a setup declaration.
		p.RelayDecision = "denied"
	}
	switch {
	case actionApproval == "":
		p.ActionPolicy = "none"
	case actionSource == "":
		p.ActionPolicy = "paused"
	case actionSource != a.SourceRevision:
		p.ActionPolicy = "stale"
	default:
		p.ActionPolicy, p.ModifyActions = "approved", modify
	}
	if reviewKind != "" {
		// Include the head sequence too. Restoring an older version can
		// bring its source blob back, but cannot revive an old prompt.
		data, _ := json.Marshal([]any{reviewKind, p, access, actionApproval})
		p.Revision = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	return p, nil
}

const (
	PermissionPageSize       = 32
	MaxPermissionOriginBytes = 320
)

type PermissionSite struct {
	Origin, Decision string
}

// Bind the live service destinations to the same setup that requested them.
// A concurrent replacement must not carry old service sites into a new page.
type PermissionSiteQuery struct {
	After, SetupID string
	ServiceSites   []string
}

// Page only allowed origins and site requests declared for this exact source.
// Never enumerate runtime observations or a history of declined destinations.
// A block is visible only on a current request or an exact lookup. Exclude
// oversized entries before paging so every seek key is bounded.
func (s *SQLiteStore) PermissionSites(ctx context.Context, ownerID int64, id string, q PermissionSiteQuery) ([]PermissionSite, error) {
	services, err := json.Marshal(q.ServiceSites)
	if err != nil {
		return nil, err
	}
	// Merge both ordered indexes and the small set of service destinations
	// before looking up decisions, so overlapping sites count only once.
	rows, err := s.db.QueryContext(ctx, `WITH page AS (
			SELECT o.origin FROM artifact_network_origins o
			JOIN artifacts a ON a.id=o.artifact_id
			WHERE a.id=?1 AND a.owner_id=?2 AND o.decision='allow' AND o.origin>?5
				AND length(CAST(o.origin AS BLOB))<=?3
			UNION
			SELECT p.origin FROM artifact_setup_sites p
			JOIN artifact_setups s ON s.artifact_id=p.artifact_id
			JOIN artifacts a ON a.id=s.artifact_id AND a.source_blob_id=s.source_blob_id
			WHERE a.id=?1 AND a.owner_id=?2 AND p.origin>?5
				AND length(CAST(p.origin AS BLOB))<=?3
			UNION
			SELECT j.value FROM json_each(?6) j
			JOIN artifact_setups s ON s.id=?7 AND s.artifact_id=?1
			JOIN artifacts a ON a.id=s.artifact_id AND a.source_blob_id=s.source_blob_id
			WHERE a.owner_id=?2 AND j.value>?5 AND length(CAST(j.value AS BLOB))<=?3
			ORDER BY 1 LIMIT ?4
		)
		SELECT page.origin,COALESCE(o.decision,'')
		FROM page LEFT JOIN artifact_network_origins o ON o.artifact_id=?1 AND o.origin=page.origin
		ORDER BY page.origin`, id, ownerID, MaxPermissionOriginBytes, PermissionPageSize+1, q.After, string(services), q.SetupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []PermissionSite
	for rows.Next() {
		var site PermissionSite
		if err := rows.Scan(&site.Origin, &site.Decision); err != nil {
			return nil, err
		}
		out = append(out, site)
	}
	return out, rows.Err()
}

// ApprovePermission applies exactly one reviewed decision. Never replace the
// allowlist, override a block or accept a caller-supplied patch. It is called
// only by the owner interaction handler, never by the inspection route.
func (s *SQLiteStore) ApprovePermission(ctx context.Context, ownerID int64, id, kind, site, expected string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	p, err := readPermissions(ctx, tx, ownerID, id, site, kind)
	if err != nil {
		return err
	}
	if expected == "" || p.Revision != expected || (kind != "site" && site != "") {
		return ErrSetupConflict
	}
	switch kind {
	case "site":
		normalized, err := origin.NormalizeOrigin(site)
		if err != nil || normalized != site || p.SiteDecision != "" {
			return ErrSetupConflict
		}
		if _, err := tx.ExecContext(ctx, upsertOriginDecisionSQL, id, site, DecisionAllow, "user"); err != nil {
			return err
		}
	case "relay":
		if p.RelayDecision == "denied" || p.RelayDecision == "deferred" {
			return ErrSetupConflict
		}
		if _, err := tx.ExecContext(ctx, upsertRelayGrantSQL, id, ownerID, true); err != nil {
			return err
		}
	default:
		column := kind + "_approved"
		if kind == "ai" {
			column = "inference_approved"
		}
		if !approvalArtifactColumns[column] || kind == "inference" {
			return ErrSetupConflict
		}
		if err := updateArtifactTx(ctx, tx, ownerID, id, map[string]any{column: true}); err != nil {
			return err
		}
	}
	return tx.Commit()
}
