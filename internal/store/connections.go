package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/momja/Jigsmith/internal/origin"
)

var ErrConnectionLimit = errors.New("connection limit reached")
var ErrConnectionQuota = errors.New("connection daily request quota reached")
var ErrConnectionOverlap = errors.New("this artifact already has a connection for that origin; disconnect the existing grant before attaching another")
var ErrConnectionSharing = errors.New("connections are personal; recipients must connect their own accounts")

func jsonMarshalStrings(values []string) (string, error) {
	if values == nil {
		values = []string{}
	}
	raw, err := json.Marshal(values)
	return string(raw), err
}
func jsonUnmarshalStrings(raw string, values *[]string) error {
	return json.Unmarshal([]byte(raw), values)
}

// ConnectionRecord is a persistence record, never an API response. Even an
// accidental JSON encoding cannot disclose its recipe or sealed credential.
type ConnectionRecord struct {
	ID              string     `json:"id"`
	OwnerID         int64      `json:"-"`
	Name            string     `json:"name"`
	Provider        string     `json:"provider"`
	Kind            string     `json:"kind"`
	Engine          string     `json:"-"`
	ExternalRef     string     `json:"-"`
	RecipeJSON      string     `json:"-"`
	EncryptedSecret string     `json:"-"`
	Status          string     `json:"status"`
	CreatedAt       time.Time  `json:"created_at"`
	LastUsedAt      *time.Time `json:"last_used_at,omitempty"`
}

// A reconnect can keep the same ID, name and policy while replacing the
// underlying account. Derive its generation from the sealed record read for
// display. Only the digest bound to this artifact review enters the form.
type ConnectionGeneration [sha256.Size]byte

func (c *ConnectionRecord) ReviewGeneration() ConnectionGeneration {
	return sha256.Sum256([]byte(c.ID + "\x00" + c.EncryptedSecret))
}

func (g ConnectionGeneration) LinkRevision(revision string) string {
	return fmt.Sprintf("%x", sha256.Sum256(append(g[:], revision...)))
}

type ConnectionGrantRecord struct {
	ArtifactID          string
	ConnectionID        string
	ViewerID            int64
	PermittedEgress     []string
	ShareWithRecipients bool
	CreatedAt           time.Time
}

// ConnectionDataPolicy retains saved-data provenance for sharing and private
// render controls after a connection is removed. Origins is legacy destination
// metadata and supplies no network authority. It contains no credential,
// private recipe path, or provider response.
type ConnectionDataPolicy struct {
	ArtifactID          string   `json:"artifact_id"`
	ConnectionID        string   `json:"connection_id"`
	ViewerID            int64    `json:"viewer_id"`
	Origins             []string `json:"origins"`
	ShareWithRecipients bool     `json:"-"`
}

// ListConnectionDataPolicies selects a viewer's retained policies and policies
// for saved results exposed by shared state. Artifact access is authorized
// separately by the caller, as for ListConnectionGrants; public renders may
// need an owner's shared policy without an authenticated viewer account.
func (s *SQLiteStore) ListConnectionDataPolicies(ctx context.Context, viewerID int64, artifactID string) ([]ConnectionDataPolicy, error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT p.artifact_id,p.connection_id,p.viewer_id,p.origins_json,0
 FROM artifact_connection_data_policies p JOIN artifacts a ON a.id=p.artifact_id
 WHERE p.artifact_id=? AND (p.viewer_id=? OR a.share_state_mode='shared')
 ORDER BY p.viewer_id,p.connection_id`, artifactID, viewerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConnectionDataPolicy{}
	for rows.Next() {
		var p ConnectionDataPolicy
		var raw string
		if err := rows.Scan(&p.ArtifactID, &p.ConnectionID, &p.ViewerID, &raw, &p.ShareWithRecipients); err != nil {
			return nil, err
		}
		if err := jsonUnmarshalStrings(raw, &p.Origins); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// RetainSharedConnectionDataPolicies preserves provenance for the owner of
// shared state and for the authenticated viewer receiving it. Copies outlive
// sharing modes and account grants; they confer no credential access.
//
// Pages ask for policies on every render and refresh, and most artifacts have nothing to
// retain, so it asks the read pool first. Only shared state with an existing
// policy needs the writer.
func (s *SQLiteStore) RetainSharedConnectionDataPolicies(ctx context.Context, viewerID int64, artifactID string) error {
	retain, err := hasSharedConnectionDataPolicies(ctx, s.reads, artifactID)
	if err != nil || !retain {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := retainSharedConnectionDataPoliciesTx(ctx, tx, viewerID, artifactID); err != nil {
		return err
	}
	return tx.Commit()
}

func hasSharedConnectionDataPolicies(ctx context.Context, q rowQueryer, artifactID string) (bool, error) {
	var found bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1
 FROM artifact_connection_data_policies p JOIN artifacts a ON a.id=p.artifact_id
 WHERE p.artifact_id=? AND a.share_state_mode='shared')`, artifactID).Scan(&found)
	return found, err
}

func retainSharedConnectionDataPoliciesTx(ctx context.Context, tx *sql.Tx, viewerID int64, artifactID string) error {
	// Any participant can save connected results in the owner's shared state.
	// Preserve the owner's custody before account/grant removal or a mode change.
	_, err := tx.ExecContext(ctx, `INSERT INTO artifact_connection_data_policies(artifact_id,viewer_id,connection_id,origins_json,share_with_recipients)
 SELECT p.artifact_id,a.owner_id,p.connection_id,p.origins_json,0
 FROM artifact_connection_data_policies p JOIN artifacts a ON a.id=p.artifact_id
 WHERE p.artifact_id=? AND a.share_state_mode='shared' AND p.viewer_id!=a.owner_id
 AND (a.owner_id=? OR EXISTS(SELECT 1 FROM share_grants WHERE share_grants.artifact_id=a.id AND share_grants.recipient_id=?))
 ON CONFLICT(artifact_id,viewer_id,connection_id) DO UPDATE SET origins_json=(
  SELECT json_group_array(value) FROM (
   SELECT value FROM json_each(artifact_connection_data_policies.origins_json)
   INTERSECT SELECT value FROM json_each(excluded.origins_json) ORDER BY value))`, artifactID, viewerID, viewerID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO artifact_connection_data_policies(artifact_id,viewer_id,connection_id,origins_json,share_with_recipients)
 SELECT p.artifact_id,?,p.connection_id,p.origins_json,0
 FROM artifact_connection_data_policies p JOIN artifacts a ON a.id=p.artifact_id
 WHERE p.artifact_id=? AND a.share_state_mode='shared' AND p.viewer_id!=?
 AND EXISTS(SELECT 1 FROM share_grants WHERE share_grants.artifact_id=a.id AND share_grants.recipient_id=?)
 ON CONFLICT(artifact_id,viewer_id,connection_id) DO UPDATE SET origins_json=(
  SELECT json_group_array(value) FROM (
   SELECT value FROM json_each(artifact_connection_data_policies.origins_json)
   INTERSECT SELECT value FROM json_each(excluded.origins_json) ORDER BY value))`, viewerID, artifactID, viewerID, viewerID)
	return err
}

// Keep unreadable accounts in the grant set with NULL destinations. They
// cannot receive new grants or site approvals, and json_each sees no rows.
// Older recipes without an origins field have an empty destination list.
const connectionGrantAccounts = `(SELECT id,owner_id,status,
 CASE
  WHEN NOT json_valid(recipe_json) THEN NULL
  WHEN json_type(recipe_json)!='object' THEN NULL
  WHEN json_type(recipe_json,'$.origins') IS NULL THEN '[]'
  WHEN json_type(recipe_json,'$.origins')!='array' THEN NULL
  WHEN EXISTS (SELECT 1 FROM json_each(recipe_json,'$.origins') WHERE type!='text') THEN NULL
  ELSE json_extract(recipe_json,'$.origins')
 END AS origins_json FROM connections)`

// Grant creation and reset commit consent and provenance together. If an
// unreadable grant is missing its policy, retain it without any destinations.
const connectionDataPolicySelect = `SELECT g.artifact_id,g.viewer_id,g.connection_id,
 CASE WHEN c.origins_json IS NULL THEN '[]' ELSE (SELECT json_group_array(value) FROM (
   SELECT value FROM json_each(c.origins_json)
   UNION SELECT value FROM json_each(g.permitted_egress_json) ORDER BY value
 )) END,0
 FROM artifact_connection_grants g JOIN ` + connectionGrantAccounts + ` c ON c.id=g.connection_id`

// ClearConnectionData clears a viewer's effective saved state and releases
// only their obsolete data policies in one transaction. Bound grants retain
// their policies, and recipients cannot clear shared state for everybody or
// release the owner's shared policies. No standalone policy-delete operation
// is exposed: removing restrictions while retaining old data is unsafe.
func (s *SQLiteStore) ClearConnectionData(ctx context.Context, viewerID int64, artifactID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var artifact Artifact
	err = tx.QueryRowContext(ctx, `SELECT artifacts.owner_id,artifacts.share_state_mode FROM artifacts WHERE artifacts.id=? AND `+readableByViewer, artifactID, viewerID, viewerID).Scan(&artifact.OwnerID, &artifact.ShareStateMode)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if artifact.ShareStateMode == ShareStateShared && artifact.OwnerID != viewerID {
		return ErrNotFound
	}
	principal := artifact.StatePrincipal(ViewerID(viewerID))
	if _, err = tx.ExecContext(ctx, `DELETE FROM artifact_state WHERE artifact_id=? AND user_id=?`, artifactID, int64(principal)); err != nil {
		return err
	}
	if int64(principal) == artifact.OwnerID {
		// Version restore must not resurrect cleared provider data after its
		// data restrictions have been released. Snapshots contain owner state.
		if _, err = tx.ExecContext(ctx, `UPDATE artifact_versions SET state_json='{}' WHERE artifact_id=? AND state_json IS NOT NULL`, artifactID); err != nil {
			return err
		}
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM artifact_connection_data_policies
 WHERE artifact_id=? AND viewer_id=? AND NOT EXISTS (
  SELECT 1 FROM artifact_connection_grants g JOIN connections c ON c.id=g.connection_id
  WHERE g.artifact_id=artifact_connection_data_policies.artifact_id
   AND g.connection_id=artifact_connection_data_policies.connection_id AND c.status IN ('active','reconnect')
   AND g.viewer_id=artifact_connection_data_policies.viewer_id)`, artifactID, viewerID); err != nil {
		return err
	}
	// Preserve the existing policy if present; the UI may have narrowed it
	// since the grant was first made. Rebuild only missing grant policies.
	if _, err = tx.ExecContext(ctx, `INSERT INTO artifact_connection_data_policies(artifact_id,viewer_id,connection_id,origins_json,share_with_recipients) `+connectionDataPolicySelect+`
 WHERE g.artifact_id=? AND g.viewer_id=? AND c.status IN ('active','reconnect')
 ON CONFLICT(artifact_id,viewer_id,connection_id) DO NOTHING`, artifactID, viewerID); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.noteStateChanged(artifactID, int64(principal))
	return nil
}

type ConnectionUsageArtifact struct {
	ArtifactID          string   `json:"artifact_id"`
	Title               string   `json:"title"`
	ViewerID            int64    `json:"viewer_id"`
	PermittedEgress     []string `json:"permitted_egress"`
	ShareWithRecipients bool     `json:"-"`
}

func (s *SQLiteStore) ConnectionArtifacts(ctx context.Context, ownerID int64, id string) ([]ConnectionUsageArtifact, error) {
	if _, err := s.GetConnection(ctx, ownerID, id); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT g.artifact_id,a.title,g.viewer_id,g.permitted_egress_json,g.share_with_recipients FROM artifact_connection_grants g JOIN artifacts a ON a.id=g.artifact_id JOIN connections c ON c.id=g.connection_id WHERE c.id=? AND c.owner_id=? ORDER BY a.title,g.viewer_id`, id, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConnectionUsageArtifact{}
	for rows.Next() {
		var a ConnectionUsageArtifact
		var raw string
		if err := rows.Scan(&a.ArtifactID, &a.Title, &a.ViewerID, &raw, &a.ShareWithRecipients); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &a.PermittedEgress); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

const connectionColumns = `id,owner_id,name,provider,kind,engine,external_ref,recipe_json,encrypted_secret,status,created_at,last_used_at`

func scanConnection(row interface{ Scan(...any) error }) (*ConnectionRecord, error) {
	var c ConnectionRecord
	var created, last any
	err := row.Scan(&c.ID, &c.OwnerID, &c.Name, &c.Provider, &c.Kind, &c.Engine, &c.ExternalRef, &c.RecipeJSON, &c.EncryptedSecret, &c.Status, &created, &last)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	c.CreatedAt = anyToTime(created)
	if last != nil {
		t := anyToTime(last)
		c.LastUsedAt = &t
	}
	return &c, nil
}

// CreateConnection enforces the kind's resolved entitlement in the insertion
// transaction. A zero limit refuses all; only -1 means unlimited.
func (s *SQLiteStore) CreateConnection(ctx context.Context, c *ConnectionRecord, limit int) error {
	return s.CreateConnectionForSetup(ctx, c, limit, nil)
}

func (s *SQLiteStore) CreateConnectionForSetup(ctx context.Context, c *ConnectionRecord, limit int, setup *ConnectionSetup) error {
	if c.Kind == "vendor" && c.Engine == "" {
		// Compatibility for callers creating the pre-engine vendor shape.
		c.Engine = "nango"
	}
	if limit < -1 {
		return ErrConnectionLimit
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Acquire the writer lock before reading quotas or destinations. This also
	// serializes normal creates with atomic proposal approvals.
	if _, err := tx.ExecContext(ctx, `UPDATE connections SET id=id WHERE 0`); err != nil {
		return err
	}
	if err := setup.check(ctx, tx, c, false); err != nil {
		return err
	}
	if err := createConnectionTx(ctx, tx, c, limit); err != nil {
		return err
	}
	return tx.Commit()
}

func createConnectionTx(ctx context.Context, tx *sql.Tx, c *ConnectionRecord, limit int) error {
	if limit < -1 {
		return ErrConnectionLimit
	}
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM connections WHERE owner_id=? AND kind=? AND (status='active' OR (kind='vendor' AND status='reconnect'))`, c.OwnerID, c.Kind).Scan(&count); err != nil {
		return err
	}
	if limit >= 0 && count >= limit {
		return ErrConnectionLimit
	}
	origins, header, err := nativeCredentialDestination(c)
	if err != nil {
		return err
	}
	matches, err := nativeCredentialMatches(ctx, tx, c.OwnerID, origins, header)
	if err != nil {
		return err
	}
	if len(matches) != 0 {
		return ErrConnectionDuplicate
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO connections(id,owner_id,name,provider,kind,engine,external_ref,recipe_json,encrypted_secret,status) VALUES(?,?,?,?,?,?,?,?,?,'active')`, c.ID, c.OwnerID, c.Name, c.Provider, c.Kind, c.Engine, c.ExternalRef, c.RecipeJSON, c.EncryptedSecret)
	if err != nil {
		return err
	}
	return nil
}

func (s *SQLiteStore) ListConnections(ctx context.Context, ownerID int64) ([]*ConnectionRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE owner_id=? ORDER BY created_at DESC,id`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*ConnectionRecord{}
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *SQLiteStore) GetConnection(ctx context.Context, ownerID int64, id string) (*ConnectionRecord, error) {
	return scanConnection(s.db.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE id=? AND owner_id=?`, id, ownerID))
}

// GetGrantedConnection reads only this viewer's grant to their own account.
// Callers must separately authorize artifact viewing; a grant never confers access to the artifact itself. Reconnect rows
// stay visible so an expired credential cannot become an unauthenticated relay.
func (s *SQLiteStore) GetGrantedConnection(ctx context.Context, viewerID int64, artifactID, id string) (*ConnectionRecord, error) {
	return scanConnection(s.reads.QueryRowContext(ctx, `SELECT `+prefixedConnectionColumns()+` FROM connections c WHERE c.id=? AND c.owner_id=? AND c.status IN ('active','reconnect') AND EXISTS (
 SELECT 1 FROM artifact_connection_grants g JOIN artifacts a ON a.id=g.artifact_id
 WHERE g.connection_id=c.id AND g.artifact_id=? AND g.viewer_id=c.owner_id)`, id, viewerID, artifactID))
}

func prefixedConnectionColumns() string {
	return `c.id,c.owner_id,c.name,c.provider,c.kind,c.engine,c.external_ref,c.recipe_json,c.encrypted_secret,c.status,c.created_at,c.last_used_at`
}

func (s *SQLiteStore) MarkVendorConnectionReconnect(ctx context.Context, ownerID int64, id string) error {
	return s.exactlyOneRow(ctx, `UPDATE connections SET status='reconnect' WHERE id=? AND owner_id=? AND kind='vendor' AND status IN ('active','reconnect')`, id, ownerID)
}

func (s *SQLiteStore) UpdateConnectionSecret(ctx context.Context, ownerID int64, id, encrypted string) error {
	return s.exactlyOneRow(ctx, `UPDATE connections SET encrypted_secret=? WHERE id=? AND owner_id=? AND status='active'`, encrypted, id, ownerID)
}

func (s *SQLiteStore) TouchConnection(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE connections SET last_used_at=datetime('now') WHERE id=? AND status='active'`, id)
	return err
}
func (s *SQLiteStore) DeleteConnection(ctx context.Context, ownerID int64, id string) error {
	return s.exactlyOneRow(ctx, `DELETE FROM connections WHERE id=? AND owner_id=?`, id, ownerID)
}

func (s *SQLiteStore) PutConnectionGrant(ctx context.Context, g ConnectionGrantRecord) error {
	return s.SaveConnectionConsent(ctx, g, ConnectionConsent{})
}

// ConnectionConsent records what the viewer reviewed. Only a compatible
// service selected by the server may resolve a suggestion.
type ConnectionConsent struct {
	RequestID       string
	ResolveProvider string
	ApproveOrigins  []string
	LinkedOnly      bool
	Setup           *ConnectionSetup
}

// ConnectionSetup binds a sign-in or link to the owner's current declaration.
// The service supplies the catalog fingerprint and authenticates the account's
// pinned settings without any database or provider calls.
type ConnectionSetup struct {
	ArtifactID, ID, Revision, Provider, Fingerprint string
	VerifyAccount                                   func(*ConnectionRecord) bool
}

func (s *ConnectionSetup) check(ctx context.Context, tx *sql.Tx, c *ConnectionRecord, linking bool) error {
	if s == nil {
		return nil
	}
	setup, err := getArtifactSetupTx(ctx, tx, c.OwnerID, s.ArtifactID)
	if err != nil {
		return err
	}
	if setup.RequestedConnection(s.ID, s.Provider, s.Fingerprint) == nil || c.Provider != s.Provider ||
		c.Kind == "native" || s.VerifyAccount == nil || !s.VerifyAccount(c) {
		return ErrSetupConflict
	}
	revision := setup.ReviewRevision()
	if linking {
		revision = c.ReviewGeneration().LinkRevision(revision)
	}
	if revision != s.Revision {
		return ErrSetupConflict
	}
	return nil
}

// SaveConnectionConsent commits the grant, suggestion and any site approvals
// together. A later site-only decision must never recreate a removed grant.
func (s *SQLiteStore) SaveConnectionConsent(ctx context.Context, g ConnectionGrantRecord, consent ConnectionConsent) error {
	if g.ShareWithRecipients {
		return ErrConnectionSharing
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if setup := consent.Setup; setup != nil {
		// Artifact setup only links the chosen account. The owner makes
		// individual site decisions back in the artifact's access review.
		if setup.ArtifactID != g.ArtifactID || setup.Provider != consent.ResolveProvider || consent.RequestID != "" ||
			consent.LinkedOnly || len(consent.ApproveOrigins) != 0 || len(g.PermittedEgress) != 0 {
			return ErrSetupConflict
		}
		c, err := scanConnection(tx.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE id=? AND owner_id=? AND status='active'`, g.ConnectionID, g.ViewerID))
		if err != nil {
			return err
		}
		if err := setup.check(ctx, tx, c, true); err != nil {
			return err
		}
		if err := putSetupDecisionTx(ctx, tx, g.ArtifactID, "connection:"+setup.Provider+":"+setup.Fingerprint, "approved"); err != nil {
			return err
		}
	}
	if !consent.LinkedOnly {
		if err := putConnectionGrantTx(ctx, tx, g, consent); err != nil {
			return err
		}
	}
	if consent.LinkedOnly || len(consent.ApproveOrigins) > 0 {
		if err := approveConnectionOriginsTx(ctx, tx, g, consent.ApproveOrigins); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func approveConnectionOriginsTx(ctx context.Context, tx *sql.Tx, g ConnectionGrantRecord, sites []string) error {
	// A recipient may grant a personal account, but only the artifact owner
	// can allow sites. Check the active grant and its pinned destinations
	// inside this transaction, including when a stale page asks to finish setup.
	var raw string
	err := tx.QueryRowContext(ctx, `SELECT c.origins_json
 FROM artifact_connection_grants g
 JOIN artifacts a ON a.id=g.artifact_id AND a.owner_id=g.viewer_id
 JOIN `+connectionGrantAccounts+` c ON c.id=g.connection_id AND c.owner_id=g.viewer_id AND c.status='active'
 WHERE g.artifact_id=? AND g.connection_id=? AND g.viewer_id=? AND c.origins_json IS NOT NULL`, g.ArtifactID, g.ConnectionID, g.ViewerID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var destinations []string
	if err := jsonUnmarshalStrings(raw, &destinations); err != nil {
		return err
	}
	for _, site := range sites {
		o, err := origin.NormalizeOrigin(site)
		if err != nil || !strings.HasPrefix(o, "https://") || !slices.Contains(destinations, o) {
			return ErrNotFound
		}
		// Preserve the provenance of an origin already approved elsewhere.
		if _, err := tx.ExecContext(ctx, upsertOriginDecisionSQL+` WHERE decision != excluded.decision`, g.ArtifactID, o, DecisionAllow, "connection-consent"); err != nil {
			return err
		}
	}
	return nil
}

func putConnectionGrantTx(ctx context.Context, tx *sql.Tx, g ConnectionGrantRecord, consent ConnectionConsent) error {
	raw, err := jsonMarshalStrings(g.PermittedEgress)
	if err != nil {
		return err
	}
	// Each viewer chooses their own account for an origin. A disconnected
	// account keeps its binding reserved until repaired or explicitly removed.
	var overlap bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifacts a
	 JOIN `+connectionGrantAccounts+` nc ON nc.id=? AND nc.owner_id=?
	 JOIN json_each(nc.origins_json) no
	 JOIN artifact_connection_grants og ON og.artifact_id=a.id AND og.connection_id!=nc.id
	 JOIN `+connectionGrantAccounts+` oc ON oc.id=og.connection_id AND oc.status IN ('active','reconnect')
	 JOIN json_each(oc.origins_json) oo ON oo.value=no.value
	 WHERE a.id=? AND og.viewer_id=? AND oc.owner_id=og.viewer_id)`, g.ConnectionID, g.ViewerID, g.ArtifactID, g.ViewerID).Scan(&overlap)
	if err != nil {
		return err
	}
	if overlap {
		return ErrConnectionOverlap
	}
	// An account is usable only by its owner, including on shared tools.
	err = execOwnedTx(ctx, tx, `INSERT INTO artifact_connection_grants(artifact_id,connection_id,viewer_id,permitted_egress_json,share_with_recipients)
 SELECT ?,c.id,?,?,0 FROM `+connectionGrantAccounts+` c JOIN artifacts a ON a.id=?
 WHERE c.id=? AND c.owner_id=? AND c.status='active' AND c.origins_json IS NOT NULL
 ON CONFLICT(artifact_id,connection_id,viewer_id) DO UPDATE SET permitted_egress_json=excluded.permitted_egress_json,share_with_recipients=0`, g.ArtifactID, g.ViewerID, raw, g.ArtifactID, g.ConnectionID, g.ViewerID)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO artifact_connection_data_policies(artifact_id,viewer_id,connection_id,origins_json,share_with_recipients) `+connectionDataPolicySelect+`
 WHERE g.artifact_id=? AND g.connection_id=? AND g.viewer_id=?
 ON CONFLICT(artifact_id,viewer_id,connection_id) DO UPDATE SET origins_json=excluded.origins_json,share_with_recipients=excluded.share_with_recipients`, g.ArtifactID, g.ConnectionID, g.ViewerID)
	if err != nil {
		return err
	}
	if err := retainSharedConnectionDataPoliciesTx(ctx, tx, g.ViewerID, g.ArtifactID); err != nil {
		return err
	}
	// A named service identifies the requested app. Custom accounts for
	// unrelated sites can use the same recipe, so only resolve a custom
	// suggestion when the person followed its own Review link.
	if _, err = tx.ExecContext(ctx, `DELETE FROM artifact_connection_requests
 WHERE artifact_id=? AND owner_id=? AND provider=? AND EXISTS (
   SELECT 1 FROM connections c WHERE c.id=? AND c.owner_id=?
     AND c.provider=artifact_connection_requests.provider
     AND (c.kind!='native' OR artifact_connection_requests.id=?)
 )`, g.ArtifactID, g.ViewerID, consent.ResolveProvider, g.ConnectionID, g.ViewerID, consent.RequestID); err != nil {
		return err
	}
	return nil
}

func (s *SQLiteStore) ListConnectionGrants(ctx context.Context, viewerID int64, artifactID string) ([]ConnectionGrantRecord, error) {
	rows, err := s.reads.QueryContext(ctx, `SELECT g.artifact_id,g.connection_id,g.viewer_id,g.permitted_egress_json,0,g.created_at
 FROM artifact_connection_grants g JOIN artifacts a ON a.id=g.artifact_id JOIN connections c ON c.id=g.connection_id
 WHERE g.artifact_id=? AND c.status IN ('active','reconnect') AND g.viewer_id=? AND c.owner_id=g.viewer_id ORDER BY g.connection_id`, artifactID, viewerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ConnectionGrantRecord{}
	for rows.Next() {
		var g ConnectionGrantRecord
		var raw string
		var created any
		if err := rows.Scan(&g.ArtifactID, &g.ConnectionID, &g.ViewerID, &raw, &g.ShareWithRecipients, &created); err != nil {
			return nil, err
		}
		if err := jsonUnmarshalStrings(raw, &g.PermittedEgress); err != nil {
			return nil, err
		}
		g.CreatedAt = anyToTime(created)
		out = append(out, g)
	}
	return out, rows.Err()
}
func (s *SQLiteStore) DeleteConnectionGrant(ctx context.Context, viewerID int64, artifactID, id string) error {
	return s.exactlyOneRow(ctx, `DELETE FROM artifact_connection_grants WHERE artifact_id=? AND connection_id=? AND viewer_id=?`, artifactID, id, viewerID)
}

func (s *SQLiteStore) ConnectionRequestsToday(ctx context.Context, id string, now time.Time) (int, error) {
	var n int
	err := s.reads.QueryRowContext(ctx, `SELECT requests FROM connection_usage WHERE connection_id=? AND day=?`, id, now.UTC().Format("2006-01-02")).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return n, err
}

// ReserveConnectionRequest charges before any network I/O, atomically even
// across process restarts. Failed provider calls consume quota too.
func (s *SQLiteStore) ReserveConnectionRequest(ctx context.Context, id string, limit int, now time.Time) error {
	if limit <= 0 {
		return nil
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO connection_usage(connection_id,day,requests) VALUES(?,?,1)
 ON CONFLICT(connection_id,day) DO UPDATE SET requests=requests+1 WHERE requests<?`, id, now.UTC().Format("2006-01-02"), limit)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrConnectionQuota
	}
	return err
}
func (s *SQLiteStore) ListIdleVendorConnections(ctx context.Context, before time.Time) ([]*ConnectionRecord, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE kind='vendor' AND COALESCE(last_used_at,created_at)<?`, before.UTC().Format("2006-01-02 15:04:05"))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*ConnectionRecord{}
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
