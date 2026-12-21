package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

var ErrConnectionRequestLimit = errors.New("this artifact already has 8 pending connection requests; finish or dismiss one first")

const (
	MaxConnectionRequests    = 8
	MaxConnectionReasonRunes = 1000
)

// ArtifactConnectionRequest asks for acquisition in the app UI. It contains no
// credential, recipe or grant, and creating one never changes access policy.
type ArtifactConnectionRequest struct {
	ID         string    `json:"id"`
	OwnerID    int64     `json:"-"`
	ArtifactID string    `json:"artifact_id"`
	Provider   string    `json:"provider"`
	Reason     string    `json:"reason"`
	CreatedAt  time.Time `json:"created_at"`
	Seen       bool      `json:"-"`
}

// ConnectionRequestStore is separate from Store so existing optional database
// implementations can leave experimental connectors disabled.
type ConnectionRequestStore interface {
	RequestArtifactConnection(context.Context, int64, string, string, string) (*ArtifactConnectionRequest, error)
	ListArtifactConnectionRequests(context.Context, int64, string) ([]ArtifactConnectionRequest, error)
	MarkConnectionRequestsSeen(context.Context, int64, string, []string) error
	DeleteArtifactConnectionRequest(context.Context, int64, string, string) error
}

// The connector service supplies pure comparisons for active grants and
// pending suggestions. A raw store has no operator catalog.
type connectionRequests struct {
	*SQLiteStore
	matches           func(*ConnectionRecord) bool
	fingerprint       func(string) string
	verifyCredentials bool
}

func (s *SQLiteStore) ConnectionRequests(matches func(*ConnectionRecord) bool, fingerprint func(string) string) ConnectionRequestStore {
	return connectionRequests{SQLiteStore: s, matches: matches, fingerprint: fingerprint}
}

// VerifiedConnectionRequests allows the connector verifier to authenticate
// a saved account inside the transaction. Ordinary metadata matchers never
// receive ciphertext or a managed account reference.
func (s *SQLiteStore) VerifiedConnectionRequests(verify func(*ConnectionRecord) bool, fingerprint func(string) string) ConnectionRequestStore {
	return connectionRequests{SQLiteStore: s, matches: verify, fingerprint: fingerprint, verifyCredentials: true}
}

// Reconcile a request with the owner's active, named grants in the same
// transaction that inserts it and counts the remaining eight slots. Retire
// legacy requests left by old repairs, so unlinking never revives them.
// Unrelated services can use the same native recipe and must always be
// resolved by a specific, reviewed grant.
func (s connectionRequests) reconcile(ctx context.Context, tx *sql.Tx, ownerID int64, artifactID, provider string) (bool, error) {
	columns := "c.provider,c.kind,c.engine,c.recipe_json"
	if s.verifyCredentials {
		columns = prefixedConnectionColumns()
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+columns+`
 FROM artifact_connection_grants g
 JOIN connections c ON c.id=g.connection_id AND c.owner_id=g.viewer_id
 JOIN artifacts a ON a.id=g.artifact_id AND a.owner_id=g.viewer_id
 WHERE g.artifact_id=? AND g.viewer_id=? AND c.status='active' AND c.kind!='native'
   AND (c.provider=? OR c.provider IN (
     SELECT provider FROM artifact_connection_requests WHERE artifact_id=g.artifact_id AND owner_id=g.viewer_id
   ))`, artifactID, ownerID, provider)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	var resolved []string
	linked := false
	for rows.Next() {
		c := &ConnectionRecord{}
		if s.verifyCredentials {
			c, err = scanConnection(rows)
		} else {
			err = rows.Scan(&c.Provider, &c.Kind, &c.Engine, &c.RecipeJSON)
		}
		if err != nil {
			return false, err
		}
		if s.matches == nil || s.matches(c) {
			resolved = append(resolved, c.Provider)
			linked = linked || c.Provider == provider
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	for _, id := range resolved {
		if _, err := tx.ExecContext(ctx, `DELETE FROM artifact_connection_requests
 WHERE artifact_id=? AND owner_id=? AND provider=?`, artifactID, ownerID, id); err != nil {
			return false, err
		}
	}
	return linked, nil
}

var connectionProviderPattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,79}$`)

func ValidConnectionProvider(provider string) bool {
	return connectionProviderPattern.MatchString(provider)
}

func (s *SQLiteStore) RequestArtifactConnection(ctx context.Context, ownerID int64, artifactID, provider, reason string) (*ArtifactConnectionRequest, error) {
	return s.ConnectionRequests(nil, nil).RequestArtifactConnection(ctx, ownerID, artifactID, provider, reason)
}

// A nil request with a nil error means the service is already linked.
func (s connectionRequests) RequestArtifactConnection(ctx context.Context, ownerID int64, artifactID, provider, reason string) (*ArtifactConnectionRequest, error) {
	reason = strings.TrimSpace(reason)
	if !ValidConnectionProvider(provider) || reason == "" || utf8.RuneCountInString(reason) > MaxConnectionReasonRunes {
		return nil, fmt.Errorf("provider and a reason of at most 1000 characters are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	var owned bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM artifacts WHERE id=? AND owner_id=?)`, artifactID, ownerID).Scan(&owned); err != nil {
		return nil, err
	}
	if !owned {
		return nil, ErrNotFound
	}
	linked, err := s.reconcile(ctx, tx, ownerID, artifactID, provider)
	if err != nil {
		return nil, err
	}
	if linked {
		return nil, tx.Commit()
	}
	pending, err := s.pending(ctx, tx, ownerID, artifactID)
	if err != nil {
		return nil, err
	}
	for _, request := range pending {
		if request.Provider == provider {
			// Idempotent retries retain the original explanation for this app.
			return &request, tx.Commit()
		}
	}
	if len(pending) >= MaxConnectionRequests {
		return nil, ErrConnectionRequestLimit
	}
	id := uuid.NewString()
	if s.fingerprint != nil {
		key := s.fingerprint(provider)
		if key == "" {
			return nil, fmt.Errorf("unknown connection provider")
		}
		id += "." + key
	}
	request := &ArtifactConnectionRequest{ID: id, OwnerID: ownerID, ArtifactID: artifactID, Provider: provider, Reason: reason, CreatedAt: time.Now().UTC().Truncate(time.Second)}
	if _, err := tx.ExecContext(ctx, `INSERT INTO artifact_connection_requests(id,owner_id,artifact_id,provider,reason,created_at) VALUES(?,?,?,?,?,?)`,
		request.ID, ownerID, artifactID, provider, reason, request.CreatedAt.Format(time.RFC3339)); err != nil {
		return nil, err
	}
	return request, tx.Commit()
}

func scanConnectionRequest(row interface{ Scan(...any) error }) (*ArtifactConnectionRequest, error) {
	var request ArtifactConnectionRequest
	var createdAt any
	if err := row.Scan(&request.ID, &request.OwnerID, &request.ArtifactID, &request.Provider, &request.Reason, &createdAt, &request.Seen); err != nil {
		return nil, err
	}
	request.CreatedAt = anyToTime(createdAt)
	return &request, nil
}

func (s *SQLiteStore) ListArtifactConnectionRequests(ctx context.Context, ownerID int64, artifactID string) ([]ArtifactConnectionRequest, error) {
	return s.ConnectionRequests(nil, nil).ListArtifactConnectionRequests(ctx, ownerID, artifactID)
}

func (s connectionRequests) ListArtifactConnectionRequests(ctx context.Context, ownerID int64, artifactID string) ([]ArtifactConnectionRequest, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	// A raw store read cannot establish compatibility with today's provider.
	if s.matches != nil {
		if _, err := s.reconcile(ctx, tx, ownerID, artifactID, ""); err != nil {
			return nil, err
		}
	}
	requests, err := s.pending(ctx, tx, ownerID, artifactID)
	if err != nil {
		return nil, err
	}
	return requests, tx.Commit()
}

// The opaque ID pairs a random UUID with the non-secret service fingerprint
// at creation. An alias alone (older rows) cannot identify the intended app.
// Retire unbound or reassigned requests before display, retry or quota checks.
func (s connectionRequests) pending(ctx context.Context, tx *sql.Tx, ownerID int64, artifactID string) ([]ArtifactConnectionRequest, error) {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.owner_id,r.artifact_id,r.provider,r.reason,r.created_at,r.seen
		FROM artifact_connection_requests r JOIN artifacts a ON a.id=r.artifact_id AND a.owner_id=r.owner_id
		WHERE r.owner_id=? AND r.artifact_id=? ORDER BY r.created_at,r.id`, ownerID, artifactID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	requests := make([]ArtifactConnectionRequest, 0)
	var stale []string
	for rows.Next() {
		request, err := scanConnectionRequest(rows)
		if err != nil {
			return nil, err
		}
		if s.fingerprint != nil {
			_, saved, _ := strings.Cut(request.ID, ".")
			current := s.fingerprint(request.Provider)
			if saved == "" || (current != "" && current != saved) {
				stale = append(stale, request.ID)
				continue
			}
		}
		requests = append(requests, *request)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, id := range stale {
		if _, err := tx.ExecContext(ctx, `DELETE FROM artifact_connection_requests WHERE id=? AND owner_id=? AND artifact_id=?`, id, ownerID, artifactID); err != nil {
			return nil, err
		}
	}
	return requests, nil
}

// The same suggestion can be shown in a conversation, the account directory,
// or the first-open review. Only acknowledge the exact rows presented there.
// A delayed response must not hide a later request for the same service.
func (s *SQLiteStore) MarkConnectionRequestsSeen(ctx context.Context, ownerID int64, artifactID string, ids []string) error {
	data, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `UPDATE artifact_connection_requests SET seen=1
		WHERE owner_id=? AND artifact_id=? AND seen=0 AND id IN (SELECT value FROM json_each(?))
		AND EXISTS(SELECT 1 FROM artifacts WHERE id=? AND owner_id=?)`, ownerID, artifactID, string(data), artifactID, ownerID)
	return err
}

func (s *SQLiteStore) DeleteArtifactConnectionRequest(ctx context.Context, ownerID int64, artifactID, requestID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM artifact_connection_requests WHERE id=? AND owner_id=? AND artifact_id=?
		AND EXISTS(SELECT 1 FROM artifacts WHERE id=? AND owner_id=?)`, requestID, ownerID, artifactID, artifactID, ownerID)
	return err
}
