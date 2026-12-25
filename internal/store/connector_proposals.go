package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/momja/Jigsmith/internal/origin"
)

var ErrConnectionDuplicate = errors.New("a connection already exists for this credential destination")

// ErrProposalNeedsKey reports an approval with no key and no saved account.
var ErrProposalNeedsKey = errors.New("this connection needs a key")

// ErrProposalChanged reports an approval of a card that no longer describes
// what approving it would do.
var ErrProposalChanged = errors.New("this connection changed since it was reviewed")
var ErrConnectorProposalLimit = errors.New("this artifact already has 8 pending connector proposals")

// ErrProposalBlocked reports an approval for a site the owner has blocked. A
// proposal cannot lift that block; only the owner's site controls can.
var ErrProposalBlocked = errors.New("this site is blocked for this artifact")

// ConnectorProposalRecord contains public metadata and a durable decision,
// never credentials, artifact authority, or permission to make network calls.
type ConnectorProposalRecord struct {
	ID, ArtifactID, Name, Origin, Header, Auth, Reason, State, ConnectionID string
	OwnerID                                                                 int64
}

const connectorProposalColumns = `id,owner_id,artifact_id,name,origin,header,auth,reason,state,connection_id`

func scanConnectorProposal(row interface{ Scan(...any) error }) (*ConnectorProposalRecord, error) {
	var p ConnectorProposalRecord
	var connectionID sql.NullString
	err := row.Scan(&p.ID, &p.OwnerID, &p.ArtifactID, &p.Name, &p.Origin, &p.Header, &p.Auth, &p.Reason, &p.State, &connectionID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	p.ConnectionID = connectionID.String
	return &p, err
}

// lockProposalArtifact checks current ownership while acquiring SQLite's
// writer lock before any decision reads. Competing approvals, denials, normal
// creates and account/artifact deletion cannot interleave with the decision.
func lockProposalArtifact(ctx context.Context, tx *sql.Tx, ownerID int64, artifactID string) error {
	result, err := tx.ExecContext(ctx, `UPDATE artifacts SET id=id WHERE id=? AND owner_id=?`, artifactID, ownerID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return ErrNotFound
	}
	return err
}

// ProposalCredentialVerifier checks a matching sealed account in the approval
// transaction. Only the credential service can verify it, without database I/O.
type ProposalCredentialVerifier func(*ConnectionRecord) error

// CreateConnectorProposal returns the artifact's one proposal for a
// destination. It is approved only while the artifact can use a saved account;
// otherwise the owner is asked again, unless they already declined.
func (s *SQLiteStore) CreateConnectorProposal(ctx context.Context, p *ConnectorProposalRecord, verify ProposalCredentialVerifier) (*ConnectorProposalRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := lockProposalArtifact(ctx, tx, p.OwnerID, p.ArtifactID); err != nil {
		return nil, err
	}
	existing, err := scanConnectorProposal(tx.QueryRowContext(ctx, `SELECT `+connectorProposalColumns+` FROM connector_proposals WHERE owner_id=? AND artifact_id=? AND origin=? AND auth=? AND header=?`, p.OwnerID, p.ArtifactID, p.Origin, p.Auth, p.Header))
	found := err == nil
	if found {
		p = existing
	} else if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	account, err := verify.reusableAccount(ctx, tx, p)
	if err != nil {
		// A denial stands whatever has since happened to the account.
		if found && p.State == "denied" {
			return p, tx.Commit()
		}
		return nil, err
	}
	linked, err := connectorProposalLinked(ctx, tx, p.OwnerID, p.ArtifactID, account, p.Origin)
	if err != nil {
		return nil, err
	}
	// A removed account is reported as disconnected, never set up again.
	removed := found && p.State == "approved" && p.ConnectionID == "" && account == ""
	switch {
	case linked:
		p.State, p.ConnectionID = "approved", account
	case found && (p.State == "denied" || removed):
		return p, tx.Commit()
	default:
		if !found || p.State != "pending" {
			var count int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM connector_proposals WHERE owner_id=? AND artifact_id=? AND state='pending'`, p.OwnerID, p.ArtifactID).Scan(&count); err != nil {
				return nil, err
			}
			if count >= 8 {
				return nil, ErrConnectorProposalLimit
			}
		}
		p.State, p.ConnectionID = "pending", account
	}
	if found {
		_, err = tx.ExecContext(ctx, `UPDATE connector_proposals SET state=?,connection_id=? WHERE id=?`, p.State, nullString(p.ConnectionID), p.ID)
	} else {
		_, err = tx.ExecContext(ctx, `INSERT INTO connector_proposals(id,owner_id,artifact_id,name,origin,header,auth,reason,state,connection_id) VALUES(?,?,?,?,?,?,?,?,?,?)`, p.ID, p.OwnerID, p.ArtifactID, p.Name, p.Origin, p.Header, p.Auth, p.Reason, p.State, nullString(p.ConnectionID))
	}
	if err != nil {
		return nil, err
	}
	return p, tx.Commit()
}

// ReviewConnectorProposal returns what approving p would do now: the saved
// account it would link, or "" when the owner must enter a key, and a revision
// of that account's credential, the artifact's network mode and its sharing. Approval must
// still match the revision the owner was shown.
func (s *SQLiteStore) ReviewConnectorProposal(ctx context.Context, p *ConnectorProposalRecord, verify ProposalCredentialVerifier) (connectionID, review string, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", "", err
	}
	defer tx.Rollback()
	return reviewProposalTx(ctx, tx, p, verify)
}

func reviewProposalTx(ctx context.Context, tx *sql.Tx, p *ConnectorProposalRecord, verify ProposalCredentialVerifier) (string, string, error) {
	id, err := verify.reusableAccount(ctx, tx, p)
	if err != nil {
		return "", "", err
	}
	var generation ConnectionGeneration
	if id != "" {
		c, err := scanConnection(tx.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE id=? AND owner_id=?`, id, p.OwnerID))
		if err != nil {
			return "", "", err
		}
		generation = c.ReviewGeneration()
	}
	var anySite, shared bool
	if err := tx.QueryRowContext(ctx, `SELECT a.network_unrestricted,`+artifactHasShares+` FROM artifacts a WHERE a.id=? AND a.owner_id=?`, p.ArtifactID, p.OwnerID).Scan(&anySite, &shared); err != nil {
		return "", "", err
	}
	return id, generation.LinkRevision(strconv.FormatBool(anySite) + strconv.FormatBool(shared)), nil
}

// SettleConnectorProposal records that a pending proposal needs no decision:
// the artifact can already use the account. It no longer counts as pending.
func (s *SQLiteStore) SettleConnectorProposal(ctx context.Context, ownerID int64, id, connectionID string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE connector_proposals SET state='approved',connection_id=? WHERE id=? AND owner_id=? AND state='pending'`, connectionID, id, ownerID)
	return err
}

// ConnectorProposalLinked reports whether the artifact can use the account at
// the proposed site. The relay requires the site to be allowed by name, even
// when the artifact may otherwise reach any site.
func (s *SQLiteStore) ConnectorProposalLinked(ctx context.Context, ownerID int64, artifactID, connectionID, site string) (bool, error) {
	return connectorProposalLinked(ctx, s.db, ownerID, artifactID, connectionID, site)
}

func connectorProposalLinked(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, ownerID int64, artifactID, connectionID, site string) (bool, error) {
	var linked bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifact_connection_grants g JOIN artifacts a ON a.id=g.artifact_id AND a.owner_id=g.viewer_id
 WHERE g.artifact_id=? AND g.connection_id=? AND g.viewer_id=? AND EXISTS(
   SELECT 1 FROM artifact_network_origins o WHERE o.artifact_id=a.id AND o.origin=? AND o.decision=?))`, artifactID, connectionID, ownerID, site, DecisionAllow).Scan(&linked)
	return linked, err
}

func (s *SQLiteStore) GetConnectorProposal(ctx context.Context, ownerID int64, artifactID, id string) (*ConnectorProposalRecord, error) {
	return scanConnectorProposal(s.db.QueryRowContext(ctx, `SELECT `+connectorProposalColumns+` FROM connector_proposals WHERE id=? AND owner_id=? AND artifact_id=? AND EXISTS(SELECT 1 FROM artifacts WHERE id=? AND owner_id=?)`, id, ownerID, artifactID, artifactID, ownerID))
}

// ResolveConnectorProposal commits the decision, and on approval the account,
// its link to the artifact and the site permission, together. Repeated
// decisions return the original terminal result, including denial. reviewed is
// the revision the owner was shown, and c is the validated, sealed account to
// create, or nil when the owner entered no key.
func (s *SQLiteStore) ResolveConnectorProposal(ctx context.Context, ownerID int64, artifactID, id string, approve bool, reviewed string, c *ConnectionRecord, limit int, verify ProposalCredentialVerifier) (*ConnectorProposalRecord, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := lockProposalArtifact(ctx, tx, ownerID, artifactID); err != nil {
		return nil, err
	}
	p, err := scanConnectorProposal(tx.QueryRowContext(ctx, `SELECT `+connectorProposalColumns+` FROM connector_proposals WHERE id=? AND owner_id=? AND artifact_id=?`, id, ownerID, artifactID))
	if err != nil {
		return nil, err
	}
	if p.State != "pending" {
		return p, tx.Commit()
	}
	p.State = "denied"
	if approve {
		var current string
		p.ConnectionID, current, err = reviewProposalTx(ctx, tx, p, verify)
		if err != nil {
			return nil, err
		}
		if current != reviewed {
			return nil, ErrProposalChanged
		}
		if p.ConnectionID == "" {
			if err := createProposedConnectionTx(ctx, tx, p, c, limit); err != nil {
				return nil, err
			}
			p.ConnectionID = c.ID
		}
		if err := linkProposedConnectionTx(ctx, tx, p); err != nil {
			return nil, err
		}
		p.State = "approved"
	}
	if _, err = tx.ExecContext(ctx, `UPDATE connector_proposals SET state=?,connection_id=? WHERE id=?`, p.State, nullString(p.ConnectionID), p.ID); err != nil {
		return nil, err
	}
	return p, tx.Commit()
}

func createProposedConnectionTx(ctx context.Context, tx *sql.Tx, p *ConnectorProposalRecord, c *ConnectionRecord, limit int) error {
	if c == nil {
		return ErrProposalNeedsKey
	}
	if c.OwnerID != p.OwnerID || c.Kind != "native" || c.Provider != p.Auth || c.EncryptedSecret == "" {
		return errors.New("invalid connector proposal approval")
	}
	origins, header, err := nativeCredentialDestination(c)
	if err != nil || len(origins) != 1 || origins[0] != p.Origin || !strings.EqualFold(header, p.Header) {
		return errors.New("connector proposal approval changed its destination")
	}
	return createConnectionTx(ctx, tx, c, limit)
}

// An existing grant is left as it is; only the proposed site is allowed.
func linkProposedConnectionTx(ctx context.Context, tx *sql.Tx, p *ConnectorProposalRecord) error {
	g := ConnectionGrantRecord{ArtifactID: p.ArtifactID, ConnectionID: p.ConnectionID, ViewerID: p.OwnerID}
	var blocked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifact_network_origins WHERE artifact_id=? AND origin=? AND decision=?)`, p.ArtifactID, p.Origin, DecisionBlock).Scan(&blocked); err != nil {
		return err
	}
	if blocked {
		return ErrProposalBlocked
	}
	var granted bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifact_connection_grants WHERE artifact_id=? AND connection_id=? AND viewer_id=?)`, g.ArtifactID, g.ConnectionID, g.ViewerID).Scan(&granted); err != nil {
		return err
	}
	if !granted {
		if err := putConnectionGrantTx(ctx, tx, g, ConnectionConsent{}); err != nil {
			return err
		}
	}
	return approveConnectionOriginsTx(ctx, tx, g, []string{p.Origin})
}

// The credential destination is its origin and header. Changing a display name
// or switching the value's authentication scheme must not overwrite an account
// or reserve another account slot for the same injection position.
func nativeCredentialDestination(c *ConnectionRecord) ([]string, string, error) {
	if c.Kind != "native" {
		return nil, "", nil
	}
	var policy struct {
		Origins []string `json:"origins"`
		Header  string   `json:"header"`
	}
	if err := json.Unmarshal([]byte(c.RecipeJSON), &policy); err != nil {
		return nil, "", err
	}
	if policy.Header == "" {
		switch c.Provider {
		case "bearer", "basic":
			policy.Header = "Authorization"
		case "api-key":
			policy.Header = "X-Api-Key"
		}
	}
	origins, err := origin.NormalizeOrigins(policy.Origins)
	return origins, strings.ToLower(policy.Header), err
}

// Unverified metadata can reserve a destination against duplicate creation,
// but only a verified account can satisfy a proposal. Older databases may
// have multiple accounts at the same destination; the one the artifact already
// uses comes first, so it is never reported as standing in its own way.
func (verify ProposalCredentialVerifier) reusableAccount(ctx context.Context, tx *sql.Tx, p *ConnectorProposalRecord) (string, error) {
	if verify == nil {
		return "", errors.New("missing proposal credential verifier")
	}
	ids, err := nativeCredentialMatches(ctx, tx, p.OwnerID, []string{p.Origin}, p.Header)
	if err != nil {
		return "", err
	}
	granted := map[string]bool{}
	for _, id := range ids {
		var linked bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifact_connection_grants WHERE artifact_id=? AND connection_id=? AND viewer_id=?)`, p.ArtifactID, id, p.OwnerID).Scan(&linked); err != nil {
			return "", err
		}
		granted[id] = linked
	}
	slices.SortStableFunc(ids, func(a, b string) int {
		switch {
		case granted[a] == granted[b]:
			return 0
		case granted[a]:
			return -1
		}
		return 1
	})
	var unavailable error
	for _, id := range ids {
		c, err := scanConnection(tx.QueryRowContext(ctx, `SELECT `+connectionColumns+` FROM connections WHERE id=? AND owner_id=?`, id, p.OwnerID))
		if err != nil {
			return "", err
		}
		if err := verify(c); err != nil {
			unavailable = err
			continue
		}
		return id, nil
	}
	return "", unavailable
}

func nativeCredentialMatches(ctx context.Context, tx *sql.Tx, ownerID int64, origins []string, header string) ([]string, error) {
	if len(origins) == 0 || header == "" {
		return nil, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,provider,recipe_json FROM connections WHERE owner_id=? AND kind='native' AND status='active' ORDER BY created_at,id`, ownerID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		c := ConnectionRecord{Kind: "native"}
		if err := rows.Scan(&c.ID, &c.Provider, &c.RecipeJSON); err != nil {
			return nil, err
		}
		otherOrigins, otherHeader, err := nativeCredentialDestination(&c)
		if err != nil || !strings.EqualFold(header, otherHeader) {
			// Malformed saved policies have no usable destination. They must
			// not prevent creation or reuse of other accounts.
			continue
		}
		for _, candidate := range origins {
			if slices.Contains(otherOrigins, candidate) {
				ids = append(ids, c.ID)
				break
			}
		}
	}
	return ids, rows.Err()
}
