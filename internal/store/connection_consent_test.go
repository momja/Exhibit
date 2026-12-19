package store

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConnectionConsentRollsBackEverySiteGrantAndSuggestion(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	putVersioned(t, s, "planner")
	const first = "https://calendar.example.test"
	const second = "https://tasks.example.test"
	require.NoError(t, s.SetOriginDecision(ctx, 1, "planner", first, DecisionBlock, "runtime"))
	require.NoError(t, s.CreateConnection(ctx, &ConnectionRecord{
		ID: "work", OwnerID: 1, Name: "Work", Provider: "calendar", Kind: "vendor",
		RecipeJSON: `{"origins":["https://calendar.example.test","https://tasks.example.test"]}`, EncryptedSecret: "fixture",
	}, -1))
	request, err := s.RequestArtifactConnection(ctx, 1, "planner", "calendar", "Show my meetings")
	require.NoError(t, err)
	_, err = s.db.ExecContext(ctx, `CREATE TRIGGER reject_second BEFORE INSERT ON artifact_network_origins
 WHEN NEW.origin='https://tasks.example.test' AND EXISTS (
  SELECT 1 FROM artifact_network_origins WHERE artifact_id=NEW.artifact_id AND origin='https://calendar.example.test' AND decision='allow'
 ) BEGIN SELECT RAISE(ABORT, 'second site failed'); END`)
	require.NoError(t, err)

	grant := ConnectionGrantRecord{ViewerID: 1, ArtifactID: "planner", ConnectionID: "work"}
	consent := ConnectionConsent{ResolveProvider: "calendar", RequestID: request.ID, ApproveOrigins: []string{first, second}}
	require.ErrorContains(t, s.SaveConnectionConsent(ctx, grant, consent), "second site failed")
	sites, err := s.ListOriginDecisions(ctx, 1, "planner")
	require.NoError(t, err)
	require.Len(t, sites, 1)
	require.Equal(t, DecisionBlock, sites[0].Decision)
	require.Equal(t, "runtime", sites[0].Source)
	grants, err := s.ListConnectionGrants(ctx, 1, "planner")
	require.NoError(t, err)
	require.Empty(t, grants)
	policies, err := s.ListConnectionDataPolicies(ctx, 1, "planner")
	require.NoError(t, err)
	require.Empty(t, policies)
	pending, err := s.ListArtifactConnectionRequests(ctx, 1, "planner")
	require.NoError(t, err)
	require.Len(t, pending, 1)
	require.Equal(t, request.ID, pending[0].ID)

	_, err = s.db.ExecContext(ctx, `DROP TRIGGER reject_second`)
	require.NoError(t, err)
	require.NoError(t, s.SaveConnectionConsent(ctx, grant, consent))
	allowed, err := s.AllowedOrigins(ctx, 1, "planner")
	require.NoError(t, err)
	require.Equal(t, []string{first, second}, allowed)
	pending, err = s.ListArtifactConnectionRequests(ctx, 1, "planner")
	require.NoError(t, err)
	require.Empty(t, pending)
}

func TestConnectionConsentChecksActiveGrantAndOriginInTransaction(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	putVersioned(t, s, "planner")
	const site = "https://api.example.test"
	putPolicyConnection(t, s, 1, "original", site)
	require.NoError(t, s.CreateConnection(ctx, &ConnectionRecord{
		ID: "conflict", OwnerID: 1, Name: "Home", Provider: "test", Kind: "vendor",
		RecipeJSON: `{"origins":["https://api.example.test"]}`, EncryptedSecret: "fixture",
	}, -1))
	grant := ConnectionGrantRecord{ViewerID: 1, ArtifactID: "planner", ConnectionID: "original", PermittedEgress: []string{"https://metadata.example.test"}}
	require.NoError(t, s.PutConnectionGrant(ctx, grant))
	before, err := s.ListConnectionGrants(ctx, 1, "planner")
	require.NoError(t, err)
	other := ConnectionGrantRecord{ViewerID: 1, ArtifactID: "planner", ConnectionID: "conflict"}
	consent := ConnectionConsent{ApproveOrigins: []string{site}}
	require.ErrorIs(t, s.SaveConnectionConsent(ctx, other, consent), ErrConnectionOverlap)
	consent.LinkedOnly = true
	require.ErrorIs(t, s.SaveConnectionConsent(ctx, other, consent), ErrNotFound)
	require.ErrorIs(t, s.SaveConnectionConsent(ctx, grant, ConnectionConsent{LinkedOnly: true, ApproveOrigins: []string{"https://other.example.test"}}), ErrNotFound)
	allowed, err := s.AllowedOrigins(ctx, 1, "planner")
	require.NoError(t, err)
	require.Empty(t, allowed)
	grant.PermittedEgress = nil
	require.NoError(t, s.SetOriginDecision(ctx, 1, "planner", site, DecisionAllow, "runtime"))
	require.NoError(t, s.SaveConnectionConsent(ctx, grant, consent))
	after, err := s.ListConnectionGrants(ctx, 1, "planner")
	require.NoError(t, err)
	require.Equal(t, before, after)
	sites, err := s.ListOriginDecisions(ctx, 1, "planner")
	require.NoError(t, err)
	require.Len(t, sites, 1)
	require.Equal(t, "runtime", sites[0].Source)
}

func TestConnectionConsentIsolatesMalformedGrantedRecipe(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	putVersioned(t, s, "planner")
	const original = "https://calendar.example.test"
	const other = "https://tasks.example.test"
	putPolicyConnection(t, s, alice, "calendar", original)
	putPolicyConnection(t, s, alice, "tasks", other)
	require.NoError(t, s.CreateConnection(ctx, &ConnectionRecord{
		ID: "conflict", OwnerID: alice, Name: "Tasks", Provider: "tasks", Kind: "vendor",
		RecipeJSON: `{"origins":["https://tasks.example.test"]}`, EncryptedSecret: "fixture",
	}, -1))
	broken := ConnectionGrantRecord{ViewerID: alice, ArtifactID: "planner", ConnectionID: "calendar", PermittedEgress: []string{"https://metadata.example.test"}}
	require.NoError(t, s.PutConnectionGrant(ctx, broken))
	before, err := s.ListConnectionDataPolicies(ctx, alice, "planner")
	require.NoError(t, err)
	require.Len(t, before, 1)
	healthy := ConnectionGrantRecord{ViewerID: alice, ArtifactID: "planner", ConnectionID: "tasks"}
	conflict := ConnectionGrantRecord{ViewerID: alice, ArtifactID: "planner", ConnectionID: "conflict"}
	broken.PermittedEgress = nil
	for _, malformed := range []string{"{", `[]`, `{"origins":"https://calendar.example.test"}`, `{"origins":["https://calendar.example.test",1]}`} {
		_, err = s.db.ExecContext(ctx, `UPDATE connections SET recipe_json=? WHERE id='calendar'`, malformed)
		require.NoError(t, err)
		require.NoError(t, s.SaveConnectionConsent(ctx, healthy, ConnectionConsent{ApproveOrigins: []string{other}}))
		require.ErrorIs(t, s.PutConnectionGrant(ctx, conflict), ErrConnectionOverlap)
		require.ErrorIs(t, s.PutConnectionGrant(ctx, broken), ErrNotFound)
		require.ErrorIs(t, s.SaveConnectionConsent(ctx, broken, ConnectionConsent{LinkedOnly: true, ApproveOrigins: []string{original}}), ErrNotFound)
	}
	allowed, err := s.AllowedOrigins(ctx, alice, "planner")
	require.NoError(t, err)
	require.Equal(t, []string{other}, allowed)
	after, err := s.ListConnectionDataPolicies(ctx, alice, "planner")
	require.NoError(t, err)
	require.Len(t, after, 2)
	require.Contains(t, after, before[0])
}
