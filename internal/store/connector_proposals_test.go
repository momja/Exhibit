package store

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/pressly/goose/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func verifyProposalFixture(c *ConnectionRecord) error {
	if c.EncryptedSecret != "sealed-"+c.ID {
		return fmt.Errorf("invalid fixture credential for %s", c.ID)
	}
	return nil
}

func connectorProposalFixture(t *testing.T, s *SQLiteStore, id string) *ConnectorProposalRecord {
	t.Helper()
	ctx := context.Background()
	require.NoError(t, s.PutArtifact(ctx, &Artifact{ID: id, OwnerID: alice, Title: "API client", SourceBlobID: "body", Tier: Tier1}))
	p, err := s.CreateConnectorProposal(ctx, &ConnectorProposalRecord{ID: "proposal-" + id, OwnerID: alice, ArtifactID: id, Name: "Weather", Origin: "https://api.weather.com", Auth: "api-key", Header: "X-Api-Key", Reason: "Fetch weather"}, verifyProposalFixture)
	require.NoError(t, err)
	return p
}

func connectorProposalConnection(id string) *ConnectionRecord {
	return &ConnectionRecord{ID: id, OwnerID: alice, Name: "Weather", Provider: "api-key", Kind: "native", RecipeJSON: `{"origins":["https://api.weather.com"],"header":"X-Api-Key","scheme":""}`, EncryptedSecret: "sealed-" + id}
}

func TestConnectorProposalApprovalRollsBackConnectionOnDecisionFailure(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := connectorProposalFixture(t, s, "app")
	_, err := s.ResolveConnectorProposal(ctx, alice, "app", p.ID, true, reviewOf(t, s, p), connectorProposalConnection("over-quota"), 0, verifyProposalFixture)
	assert.ErrorIs(t, err, ErrConnectionLimit)
	pending, err := s.GetConnectorProposal(ctx, alice, "app", p.ID)
	require.NoError(t, err)
	assert.Equal(t, "pending", pending.State)
	// Force the second write to fail after inserting a new connection. Neither
	// the account nor an approved result may survive this failed transaction.
	_, err = s.db.ExecContext(ctx, `CREATE TRIGGER fail_connector_approval BEFORE UPDATE ON connector_proposals WHEN NEW.state='approved' BEGIN SELECT RAISE(ABORT,'fixture decision failure'); END`)
	require.NoError(t, err)
	_, err = s.ResolveConnectorProposal(ctx, alice, "app", p.ID, true, reviewOf(t, s, p), connectorProposalConnection("new"), -1, verifyProposalFixture)
	require.Error(t, err)
	connections, err := s.ListConnections(ctx, alice)
	require.NoError(t, err)
	assert.Empty(t, connections)
	saved, err := s.GetConnectorProposal(ctx, alice, "app", p.ID)
	require.NoError(t, err)
	assert.Equal(t, "pending", saved.State)
	_, err = s.db.ExecContext(ctx, `DROP TRIGGER fail_connector_approval`)
	require.NoError(t, err)
	_, err = s.ResolveConnectorProposal(ctx, alice, "app", p.ID, true, reviewOf(t, s, p), connectorProposalConnection("new"), 0, verifyProposalFixture)
	assert.ErrorIs(t, err, ErrConnectionLimit)
	saved, err = s.GetConnectorProposal(ctx, alice, "app", p.ID)
	require.NoError(t, err)
	assert.Equal(t, "pending", saved.State)
	approved, err := s.ResolveConnectorProposal(ctx, alice, "app", p.ID, true, reviewOf(t, s, p), connectorProposalConnection("new"), 1, verifyProposalFixture)
	require.NoError(t, err)
	assert.Equal(t, "approved", approved.State)
	assert.Equal(t, "new", approved.ConnectionID)
	// Replaying a committed operation needs no new credential or entitlement.
	retry, err := s.ResolveConnectorProposal(ctx, alice, "app", p.ID, true, reviewOf(t, s, p), nil, 0, verifyProposalFixture)
	require.NoError(t, err)
	assert.Equal(t, approved, retry)
}

func TestConnectorProposalRejectsDifferentCredentialDestination(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := connectorProposalFixture(t, s, "app")
	for _, policy := range []string{
		`{"origins":["https://evil.com"],"header":"X-Api-Key"}`,
		`{"origins":["https://api.weather.com","https://evil.com"],"header":"X-Api-Key"}`,
		`{"origins":["https://api.weather.com"],"header":"Authorization"}`,
	} {
		c := connectorProposalConnection("bad")
		c.RecipeJSON = policy
		_, err := s.ResolveConnectorProposal(ctx, alice, "app", p.ID, true, reviewOf(t, s, p), c, -1, verifyProposalFixture)
		assert.Error(t, err)
	}
	_, err := s.ResolveConnectorProposal(ctx, bob, "app", p.ID, true, reviewOf(t, s, p), connectorProposalConnection("bad"), -1, verifyProposalFixture)
	assert.ErrorIs(t, err, ErrNotFound)
	denied, err := s.ResolveConnectorProposal(ctx, alice, "app", p.ID, false, "", nil, -1, verifyProposalFixture)
	require.NoError(t, err)
	assert.Equal(t, "denied", denied.State)
	connections, err := s.ListConnections(ctx, alice)
	require.NoError(t, err)
	assert.Empty(t, connections)
}

func TestConnectorProposalsConcurrentAcrossArtifactsReuseOneConnection(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	proposals := make([]*ConnectorProposalRecord, 16)
	for i := range proposals {
		proposals[i] = connectorProposalFixture(t, s, fmt.Sprintf("app-%d", i))
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan *ConnectorProposalRecord, len(proposals))
	for i, p := range proposals {
		wg.Add(1)
		go func(i int, p *ConnectorProposalRecord) {
			defer wg.Done()
			<-start
			resolved, err := s.ResolveConnectorProposal(ctx, alice, p.ArtifactID, p.ID, true, reviewOf(t, s, p), connectorProposalConnection(fmt.Sprintf("account-%d", i)), 1, verifyProposalFixture)
			if err == nil {
				results <- resolved
			} else {
				assert.ErrorIs(t, err, ErrProposalChanged)
			}
		}(i, p)
	}
	close(start)
	wg.Wait()
	close(results)
	connections, err := s.ListConnections(ctx, alice)
	require.NoError(t, err)
	require.Len(t, connections, 1)
	// The rest review the account the winner saved, then approve it.
	for _, p := range proposals {
		resolved, err := s.ResolveConnectorProposal(ctx, alice, p.ArtifactID, p.ID, true, reviewOf(t, s, p), nil, 1, verifyProposalFixture)
		require.NoError(t, err)
		assert.Equal(t, "approved", resolved.State)
		assert.Equal(t, connections[0].ID, resolved.ConnectionID)
	}
	for p := range results {
		assert.Equal(t, "approved", p.State)
		assert.Equal(t, connections[0].ID, p.ConnectionID)
	}
}

func TestConnectorProposalPendingLimitAndDenialIdempotency(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := connectorProposalFixture(t, s, "app")
	for i := 1; i < 8; i++ {
		candidate := *p
		candidate.ID, candidate.Origin = fmt.Sprintf("proposal-%d", i), fmt.Sprintf("https://api-%d.weather.com", i)
		_, err := s.CreateConnectorProposal(ctx, &candidate, verifyProposalFixture)
		require.NoError(t, err)
	}
	candidate := *p
	candidate.ID, candidate.Origin = "ninth", "https://api-9.weather.com"
	_, err := s.CreateConnectorProposal(ctx, &candidate, verifyProposalFixture)
	assert.ErrorIs(t, err, ErrConnectorProposalLimit)
	denied, err := s.ResolveConnectorProposal(ctx, alice, "app", p.ID, false, "", nil, -1, verifyProposalFixture)
	require.NoError(t, err)
	_, err = s.CreateConnectorProposal(ctx, &candidate, verifyProposalFixture)
	require.NoError(t, err, "denial frees a pending slot")
	retry := *p
	retry.ID, retry.Reason = "new-id", "Repeat request"
	repeated, err := s.CreateConnectorProposal(ctx, &retry, verifyProposalFixture)
	require.NoError(t, err)
	assert.Equal(t, denied, repeated)
}

func TestNativeCredentialDestinationDuplicateAndRevokedReplacement(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	c := connectorProposalConnection("existing")
	require.NoError(t, s.CreateConnection(ctx, c, -1))
	duplicate := connectorProposalConnection("duplicate")
	duplicate.RecipeJSON = `{"origins":["https://API.WEATHER.COM.:0443/"],"header":"x-api-key"}`
	assert.ErrorIs(t, s.CreateConnection(ctx, duplicate, -1), ErrConnectionDuplicate)
	otherOwner := *duplicate
	otherOwner.OwnerID = bob
	require.NoError(t, s.CreateConnection(ctx, &otherOwner, -1))
	otherHeader := connectorProposalConnection("other-header")
	otherHeader.RecipeJSON = `{"origins":["https://api.weather.com"],"header":"Authorization"}`
	require.NoError(t, s.CreateConnection(ctx, otherHeader, -1))
	_, err := s.db.ExecContext(ctx, `UPDATE connections SET status='revoked' WHERE id=?`, c.ID)
	require.NoError(t, err)
	duplicate.ID = "replacement"
	require.NoError(t, s.CreateConnection(ctx, duplicate, -1))
	saved, err := s.GetConnection(ctx, alice, c.ID)
	require.NoError(t, err)
	assert.Equal(t, c.EncryptedSecret, saved.EncryptedSecret, "replacement never changes a revoked key")
}

func TestConnectorProposalMigrationPreservesExistingDuplicateAccounts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "upgrade.db")
	s, err := OpenSQLite(path)
	require.NoError(t, err)
	require.NoError(t, goose.DownTo(s.db, "migrations", 56))
	for _, id := range []string{"old-first", "old-second"} {
		c := connectorProposalConnection(id)
		_, err := s.db.Exec(`INSERT INTO connections(id,owner_id,name,provider,kind,recipe_json,encrypted_secret) VALUES(?,?,?,?,?,?,?)`, c.ID, c.OwnerID, c.Name, c.Provider, c.Kind, c.RecipeJSON, c.EncryptedSecret)
		require.NoError(t, err)
	}
	require.NoError(t, s.Close())
	upgraded, err := OpenSQLite(path)
	require.NoError(t, err, "existing duplicates must not make the upgrade fail")
	defer upgraded.Close()
	ctx := t.Context()
	connections, err := upgraded.ListConnections(ctx, alice)
	require.NoError(t, err)
	assert.Len(t, connections, 2, "migration must preserve existing accounts and grants")
	// Simulate the offline upgrade with the store fixture's sealed format.
	for _, c := range connections {
		require.NoError(t, upgraded.UpdateConnectionSecret(ctx, alice, c.ID, "sealed-"+c.ID))
	}
	p := connectorProposalFixture(t, upgraded, "app")
	assert.Equal(t, "pending", p.State)
	assert.Equal(t, "old-first", p.ConnectionID)
	require.NoError(t, upgraded.UpdateConnectionSecret(ctx, alice, "old-first", "unreadable"))
	p = connectorProposalFixture(t, upgraded, "second")
	assert.Equal(t, "pending", p.State)
	assert.Equal(t, "old-second", p.ConnectionID)
}

func TestConnectorProposalNeedsNamedSiteEvenWithAnySite(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := connectorProposalFixture(t, s, "app")
	approved, err := s.ResolveConnectorProposal(ctx, alice, "app", p.ID, true, reviewOf(t, s, p), connectorProposalConnection("new"), -1, verifyProposalFixture)
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `UPDATE artifacts SET network_unrestricted=1 WHERE id='app'`)
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `DELETE FROM artifact_network_origins WHERE artifact_id='app'`)
	require.NoError(t, err)

	// "Any site" does not let the relay use the account, so the owner is asked.
	linked, err := s.ConnectorProposalLinked(ctx, alice, "app", approved.ConnectionID, p.Origin)
	require.NoError(t, err)
	assert.False(t, linked)
	again, err := s.CreateConnectorProposal(ctx, p, verifyProposalFixture)
	require.NoError(t, err)
	assert.Equal(t, "pending", again.State)
}

// reviewOf is the revision a card for p would carry now.
func reviewOf(t *testing.T, s *SQLiteStore, p *ConnectorProposalRecord) string {
	t.Helper()
	_, review, err := s.ReviewConnectorProposal(context.Background(), p, verifyProposalFixture)
	assert.NoError(t, err)
	return review
}

// The same account can be reconnected, and Any site turned on, while the card
// is open. Neither is what the owner approved.
func TestConnectorProposalRejectsAChangedReview(t *testing.T) {
	for name, change := range map[string]string{
		"replaced credential": `UPDATE connections SET encrypted_secret='replaced'`,
		"any site":            `UPDATE artifacts SET network_unrestricted=1 WHERE id='second'`,
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := context.Background()
			first := connectorProposalFixture(t, s, "app")
			_, err := s.ResolveConnectorProposal(ctx, alice, "app", first.ID, true, reviewOf(t, s, first), connectorProposalConnection("new"), -1, verifyProposalFixture)
			require.NoError(t, err)
			p := connectorProposalFixture(t, s, "second")
			reviewed := reviewOf(t, s, p)
			_, err = s.db.ExecContext(ctx, change)
			require.NoError(t, err)
			// A reconnected credential is as readable as the one it replaced.
			readable := func(*ConnectionRecord) error { return nil }
			_, err = s.ResolveConnectorProposal(ctx, alice, "second", p.ID, true, reviewed, nil, -1, readable)
			assert.ErrorIs(t, err, ErrProposalChanged)
		})
	}
}

func TestConnectorProposalCannotLiftABlock(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := connectorProposalFixture(t, s, "app")
	require.NoError(t, s.SetOriginDecision(ctx, alice, "app", p.Origin, DecisionBlock, "user"))
	_, err := s.ResolveConnectorProposal(ctx, alice, "app", p.ID, true, reviewOf(t, s, p), connectorProposalConnection("new"), -1, verifyProposalFixture)
	require.ErrorIs(t, err, ErrProposalBlocked)
	connections, err := s.ListConnections(ctx, alice)
	require.NoError(t, err)
	assert.Empty(t, connections, "a refused approval saves no account")
}

// Older databases can hold two accounts for one destination.
func TestConnectorProposalPrefersTheAccountTheArtifactUses(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	p := connectorProposalFixture(t, s, "app")
	approved, err := s.ResolveConnectorProposal(ctx, alice, "app", p.ID, true, reviewOf(t, s, p), connectorProposalConnection("used"), -1, verifyProposalFixture)
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `INSERT INTO connections(id,owner_id,name,provider,kind,engine,external_ref,recipe_json,encrypted_secret,status,created_at)
 SELECT 'older',owner_id,'Older',provider,kind,engine,'older',recipe_json,'sealed-older',status,'2000-01-01' FROM connections WHERE id=?`, approved.ConnectionID)
	require.NoError(t, err)
	id, _, err := s.ReviewConnectorProposal(ctx, p, verifyProposalFixture)
	require.NoError(t, err)
	assert.Equal(t, "used", id)
}
