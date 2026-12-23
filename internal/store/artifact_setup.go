package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"

	"github.com/google/uuid"
	"github.com/momja/Jigsmith/internal/origin"
)

var ErrSetupConflict = errors.New("artifact setup or access changed")

// ArtifactSetup is private to the core. IDs, fingerprints, and the owner's
// review history are never part of the manifest returned to an agent.
type ArtifactSetup struct {
	ID, ArtifactID, SourceRevision string
	Agent                          string
	Updated                        bool
	Connections                    []SetupConnection
	AI                             *SetupAI
	Sites                          []string
	Decisions                      map[string]string
	AccessRevision                 string
	// Supplied at save time only. Connection destinations are resolved
	// again from the current provider directory when displaying a review.
	ConnectionSites []string
}

type SetupConnection struct {
	Provider    string `json:"provider"`
	Reason      string `json:"reason"`
	Optional    bool   `json:"optional,omitempty"`
	Fingerprint string `json:"fingerprint"`
}

type SetupAI struct {
	Reason   string `json:"reason"`
	Optional bool   `json:"optional,omitempty"`
}

// DeclarationRevision protects requests independently from the source.
// Owner choices change ReviewRevision, but do not invalidate the agent's
// source snapshot. Keep the actual ID private to the account-return flow.
func (s *ArtifactSetup) DeclarationRevision() string {
	if s == nil {
		return "none"
	}
	return ContentRevision(s.ID)
}

// Ownership and source preconditions are checked by commitVersionTx first.
// An explicit empty declaration is distinct from no declaration at all.
func checkSetupRevisionTx(ctx context.Context, tx *sql.Tx, artifactID, expected string) error {
	var setup ArtifactSetup
	err := tx.QueryRowContext(ctx, "SELECT id FROM artifact_setups WHERE artifact_id=?", artifactID).Scan(&setup.ID)
	current := &setup
	if errors.Is(err, sql.ErrNoRows) {
		current = nil
	} else if err != nil {
		return err
	}
	if current.DeclarationRevision() != expected {
		return ErrSourceChanged
	}
	return nil
}

// RequestedConnection finds the exact declaration and service the owner
// reviewed, even after returning from OAuth.
func (s *ArtifactSetup) RequestedConnection(setupID, provider, fingerprint string) *SetupConnection {
	if s == nil || setupID == "" || s.ID != setupID || fingerprint == "" {
		return nil
	}
	for i := range s.Connections {
		c := &s.Connections[i]
		if c.Provider == provider && c.Fingerprint == fingerprint {
			return c
		}
	}
	return nil
}

// The declaration is replaced as a unit. Only these fields can be staged by
// an ingest. The store supplies the identity and binds it to the saved blob.
type setupDeclaration struct {
	Connections []SetupConnection `json:"connections,omitempty"`
	AI          *SetupAI          `json:"ai,omitempty"`
	Sites       []string          `json:"sites,omitempty"`
}

func replaceArtifactSetupTx(ctx context.Context, tx *sql.Tx, id, source string, setup *ArtifactSetup) error {
	if setup == nil {
		_, err := tx.ExecContext(ctx, `DELETE FROM artifact_setups WHERE artifact_id=?`, id)
		return err
	}
	data, err := json.Marshal(setupDeclaration{setup.Connections, setup.AI, setup.Sites})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO artifact_setups(artifact_id,id,source_blob_id,agent,updated,declaration)
		VALUES (?,?,?,?,?,?) ON CONFLICT(artifact_id) DO UPDATE SET
		id=excluded.id, source_blob_id=excluded.source_blob_id, agent=excluded.agent,
		updated=excluded.updated, declaration=excluded.declaration
		WHERE source_blob_id <> excluded.source_blob_id OR agent <> excluded.agent OR declaration <> excluded.declaration`,
		id, uuid.NewString(), source, setup.Agent, setup.Updated, string(data))
	if err != nil {
		return err
	}
	return rememberRequestedItems(ctx, tx, id, setup)
}

// A request satisfied by an existing grant may never need a review.
// Remember its key so a later revocation counts even after a source edit
// retires the declaration. Never reset an owner's actual choice.
func rememberRequestedItems(ctx context.Context, tx *sql.Tx, id string, setup *ArtifactSetup) error {
	var keys []string
	if setup.AI != nil {
		keys = append(keys, "ai")
	}
	if len(setup.Connections) > 0 {
		keys = append(keys, "relay")
	}
	for _, c := range setup.Connections {
		keys = append(keys, "connection:"+c.Provider+":"+c.Fingerprint)
	}
	for _, sites := range [][]string{setup.Sites, setup.ConnectionSites} {
		for _, site := range sites {
			keys = append(keys, "site:"+site)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	items, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO artifact_setup_decisions(artifact_id,item,decision)
		SELECT ?,value,'requested' FROM json_each(?) WHERE true
		ON CONFLICT(artifact_id,item) DO NOTHING`, id, string(items))
	return err
}

func (s *SQLiteStore) GetArtifactSetup(ctx context.Context, ownerID int64, artifactID string) (*ArtifactSetup, error) {
	return getArtifactSetupTx(ctx, s.db, ownerID, artifactID)
}

// Review access and Modify bind owner decisions to the same destinations,
// accounts, audience and AI/relay consent. Keep this data inside the store.
const artifactAccessSQL = `json_array(a.inference_approved,a.network_unrestricted,a.share_state_mode,
			EXISTS (SELECT 1 FROM share_links WHERE artifact_id=a.id),
			(SELECT json_group_array(recipient_id ORDER BY recipient_id) FROM share_grants WHERE artifact_id=a.id),
			(SELECT allowed FROM artifact_relay_grants WHERE artifact_id=a.id AND viewer_id=a.owner_id),
			(SELECT json_group_array(json_array(origin,decision) ORDER BY origin)
			 FROM artifact_network_origins WHERE artifact_id=a.id),
			(SELECT json_group_array(json_array(g.connection_id,c.status,g.permitted_egress_json) ORDER BY g.connection_id)
			 FROM artifact_connection_grants g JOIN connections c ON c.id=g.connection_id AND c.owner_id=g.viewer_id
			 WHERE g.artifact_id=a.id AND g.viewer_id=a.owner_id))`

// One read snapshot includes the owner's independent permission controls.
// Changing any of them in another tab must invalidate a pending approval,
// including when the source and the review's own decisions haven't changed.
func getArtifactSetupTx(ctx context.Context, q rowQueryer, ownerID int64, artifactID string) (*ArtifactSetup, error) {
	var setup ArtifactSetup
	var source, declaration, decisions, access string
	err := q.QueryRowContext(ctx, `SELECT s.id, s.artifact_id, s.source_blob_id, s.agent, s.updated, s.declaration,
		(SELECT json_group_object(item,decision) FROM artifact_setup_decisions
			WHERE artifact_id=a.id AND decision<>'requested'),
		`+artifactAccessSQL+`
		FROM artifact_setups s JOIN artifacts a ON a.id=s.artifact_id AND a.source_blob_id=s.source_blob_id
		WHERE a.id=? AND a.owner_id=?`, artifactID, ownerID).Scan(&setup.ID, &setup.ArtifactID,
		&source, &setup.Agent, &setup.Updated, &declaration, &decisions, &access)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var d setupDeclaration
	if err := json.Unmarshal([]byte(declaration), &d); err != nil {
		return nil, err
	}
	if err := json.Unmarshal([]byte(decisions), &setup.Decisions); err != nil {
		return nil, err
	}
	setup.Connections, setup.AI, setup.Sites = d.Connections, d.AI, d.Sites
	setup.SourceRevision = ContentRevision(source)
	setup.AccessRevision = fmt.Sprintf("%x", sha256.Sum256([]byte(access)))
	return &setup, nil
}

// SetupChoice contains only changes resolved by the owner's review handler
// against the current declaration and the configured provider directory.
type SetupChoice struct {
	ExpectedDecisions       map[string]string
	ExpectedAccessRevision  string
	Decisions               map[string]string
	AllowSites, BlockSites  []string
	ApproveAI, ApproveRelay bool
}

func putSetupDecisionTx(ctx context.Context, tx *sql.Tx, artifactID, key, decision string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO artifact_setup_decisions(artifact_id,item,decision)
		VALUES (?,?,?) ON CONFLICT(artifact_id,item) DO UPDATE SET decision=excluded.decision`,
		artifactID, key, decision)
	return err
}

func (s *SQLiteStore) ApplyArtifactSetup(ctx context.Context, ownerID int64, artifactID, setupID string, choice SetupChoice) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	setup, err := getArtifactSetupTx(ctx, tx, ownerID, artifactID)
	if err != nil {
		return err
	}
	if setup == nil {
		var owned bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM artifacts WHERE id=? AND owner_id=?)", artifactID, ownerID).Scan(&owned); err != nil {
			return err
		}
		if !owned {
			return ErrNotFound
		}
		return ErrSetupConflict
	}
	if setup.ID != setupID || setup.AccessRevision != choice.ExpectedAccessRevision || !maps.Equal(setup.Decisions, choice.ExpectedDecisions) {
		return ErrSetupConflict
	}
	if choice.ApproveAI {
		if setup.AI == nil {
			return ErrSetupConflict
		}
		if err := updateArtifactTx(ctx, tx, ownerID, artifactID, map[string]any{"inference_approved": true}); err != nil {
			return err
		}
	}
	if choice.ApproveRelay {
		if len(setup.Connections) == 0 {
			return ErrSetupConflict
		}
		if _, err := tx.ExecContext(ctx, upsertRelayGrantSQL, artifactID, ownerID, true); err != nil {
			return err
		}
	}
	for decision, sites := range map[string][]string{DecisionAllow: choice.AllowSites, DecisionBlock: choice.BlockSites} {
		for _, site := range sites {
			normalized, err := origin.NormalizeOrigin(site)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, upsertOriginDecisionSQL, artifactID, normalized, decision, "user"); err != nil {
				return err
			}
		}
	}
	for key, decision := range choice.Decisions {
		if err := putSetupDecisionTx(ctx, tx, artifactID, key, decision); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReviewRevision lets a browser carry the state it reviewed through sign-in
// without putting the owner's individual choices in a form or redirect URL.
func (s *ArtifactSetup) ReviewRevision() string {
	// JSON sorts string map keys, so identical decisions hash identically.
	data, _ := json.Marshal([]any{s.ID, s.SourceRevision, s.AccessRevision, s.Decisions})
	return fmt.Sprintf("%x", sha256.Sum256(data))
}
