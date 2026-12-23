package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Save through the core's library credential so these tests exercise the
// actual declaration, its trusted provider identities and the owner view.
func artifactAccountSetup(t *testing.T, ro *Router, services ...string) *store.ArtifactSetup {
	t.Helper()
	ro.cfg.MCPURL = "https://agents.example.test/mcp"
	grant := issueAgentGrant(t, ro, "Calendar assistant")
	var connections []map[string]string
	for _, service := range services {
		reason := "Show my upcoming meetings."
		if service == "team" {
			reason = "Include unread messages in my briefing."
		}
		connections = append(connections, map[string]string{"provider": service, "reason": reason})
	}
	w := doWithToken(t, ro, http.MethodPost, "/api/artifacts", grant.Token, map[string]any{
		"title": "My briefing", "body": "<h1>My briefing</h1>",
		"setup": map[string]any{"connections": connections},
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var result struct {
		Artifact store.Artifact `json:"artifact"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &result))
	setup, err := ro.cfg.Store.GetArtifactSetup(t.Context(), result.Artifact.OwnerID, result.Artifact.ID)
	require.NoError(t, err)
	require.NotNil(t, setup)
	return setup
}

func openAccountReview(t *testing.T, ro *Router, setup *store.ArtifactSetup, account string) connectors.SetupReview {
	t.Helper()
	provider := setup.Connections[0].Provider
	path := setupConnectionURL(setup.ArtifactID, setup.ID, provider) + "&connection=" + url.QueryEscape(account)
	w := doJSON(t, ro, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), `data-action="submit->connections#grant"`)
	_, rest, ok := strings.Cut(w.Body.String(), `data-connections-review-revision-value="`)
	require.True(t, ok)
	revision, _, _ := strings.Cut(rest, `"`)
	require.NotEmpty(t, revision)
	return connectors.SetupReview{ID: setup.ID, Provider: provider, Revision: revision}
}

func TestArtifactConnectionReviewRejectsReplacedAccount(t *testing.T) {
	ro, opened := managedSignInFixture(t)
	opened.Store(1) // The fixture's second and third authorizations are ready.
	ctx := t.Context()
	setup := artifactAccountSetup(t, ro, "team")
	s := ro.cfg.Connections
	limits := connectors.UnlimitedLimits()
	work, err := s.BeginVendorBound(ctx, 1, "team", limits, "first-tab")
	require.NoError(t, err)
	account, ready, err := s.CompleteVendor(ctx, 1, "first-tab", work.ID, "Work", limits)
	require.NoError(t, err)
	require.True(t, ready)
	original := openAccountReview(t, ro, setup, account.ID)
	// Another tab explicitly replaces the saved sign-in without changing
	// the account ID, label, provider or the unlinked artifact's permissions.
	personal, err := s.BeginVendorFor(ctx, 1, "team", limits, "other-tab", connectors.SetupContext{ConnectionID: account.ID})
	require.NoError(t, err)
	_, _, err = s.CompleteVendor(ctx, 1, "other-tab", personal.ID, "Personal", limits)
	var decision *connectors.ReplacementRequired
	require.ErrorAs(t, err, &decision)
	updated, _, err := s.DecideReplacement(ctx, 1, "other-tab", account.ID, decision.ID, true)
	require.NoError(t, err)
	require.Equal(t, account.ID, updated.ID)
	require.Equal(t, account.Name, updated.Name)
	require.NotEqual(t, account.ReviewGeneration, updated.ReviewGeneration)
	link := func(review connectors.SetupReview) int {
		return doJSON(t, ro, http.MethodPost, "/api/artifacts/"+setup.ArtifactID+"/connections",
			connectors.GrantRequest{ConnectionID: account.ID, Review: &review}).Code
	}
	require.Equal(t, http.StatusConflict, link(original))
	grants, err := s.Grants(ctx, 1, setup.ArtifactID)
	require.NoError(t, err)
	require.Empty(t, grants)
	fresh := openAccountReview(t, ro, setup, account.ID)
	require.NotEqual(t, original.Revision, fresh.Revision)
	require.Equal(t, http.StatusCreated, link(fresh))
}

func TestArtifactConnectionReviewBindsConsent(t *testing.T) {
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	ctx := t.Context()
	setup := artifactAccountSetup(t, ro, "team-calendar")
	account := saveCalendarAccount(t, ro, "work-account", "Work")
	other := saveCalendarAccount(t, ro, "family-account", "Family")
	id := setup.ArtifactID
	grantURL := "/api/artifacts/" + id + "/connections"
	review := openAccountReview(t, ro, setup, account.ID)
	grant := func(status int, c connectors.GrantRequest) {
		t.Helper()
		w := doJSON(t, ro, http.MethodPost, grantURL, c)
		require.Equal(t, status, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), "private-ref")
	}
	try := func(r connectors.SetupReview) {
		t.Helper()
		grant(http.StatusConflict, connectors.GrantRequest{ConnectionID: account.ID, Review: &r})
	}
	try(connectors.SetupReview{ID: "unknown", Provider: review.Provider, Revision: review.Revision})
	try(connectors.SetupReview{ID: review.ID, Provider: "github", Revision: review.Revision})
	try(connectors.SetupReview{ID: review.ID, Provider: review.Provider, Revision: "changed"})
	try(connectors.SetupReview{ID: review.ID, Provider: review.Provider, Revision: setup.ReviewRevision()})
	grant(http.StatusConflict, connectors.GrantRequest{ConnectionID: other.ID, Review: &review})
	grant(http.StatusConflict, connectors.GrantRequest{ConnectionID: account.ID, Review: &review, ApproveOrigins: []string{"https://calendar.example.test"}})
	grant(http.StatusConflict, connectors.GrantRequest{ConnectionID: account.ID, Review: &review, RequestID: "unrelated-suggestion"})
	grant(http.StatusConflict, connectors.GrantRequest{ConnectionID: account.ID, Review: &review, PermittedEgress: []string{"https://calendar.example.test"}})
	st := ro.cfg.Store.(*store.SQLiteStore)
	require.NoError(t, st.SetOriginDecision(ctx, 1, id, "https://private.example.test", store.DecisionBlock, "user"))
	try(review) // A second tab changed independent access.
	current, err := st.GetArtifactSetup(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, current.Decisions)
	review = openAccountReview(t, ro, current, account.ID)
	grants, err := st.ListConnectionGrants(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, grants)
	grant(http.StatusCreated, connectors.GrantRequest{ConnectionID: account.ID, Review: &review})
	// A lost response, another tab's form and old browser history all fail
	// closed. None can silently select a different account.
	try(review)
	grant(http.StatusConflict, connectors.GrantRequest{ConnectionID: other.ID, Review: &review})
	grants, err = st.ListConnectionGrants(ctx, 1, id)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, account.ID, grants[0].ConnectionID)
	current, err = st.GetArtifactSetup(ctx, 1, id)
	require.NoError(t, err)
	require.Equal(t, "approved", current.Decisions["connection:team-calendar:"+setup.Connections[0].Fingerprint])
	a, err := st.GetArtifact(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, a.NetworkAllowlist)
	relay, err := st.GetRelayGrant(ctx, 1, id)
	require.NoError(t, err)
	require.False(t, relay.Allowed)
	require.NoError(t, ro.cfg.Connections.Ungrant(ctx, 1, id, account.ID))
	try(review)
	grants, err = st.ListConnectionGrants(ctx, 1, id)
	require.NoError(t, err)
	require.Empty(t, grants)
}

func TestArtifactConnectionReviewOnlyOffersCurrentService(t *testing.T) {
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	setup := artifactAccountSetup(t, ro, "team-calendar")
	acct := saveCalendarAccount(t, ro, "saved-id", "Calendar account")
	path := setupConnectionURL(setup.ArtifactID, setup.ID, "team-calendar")
	back := "/artifacts/" + setup.ArtifactID + "?review_access=" + setup.ID
	render := func(path string, available bool) {
		t.Helper()
		w := doJSON(t, ro, "GET", path, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		body := w.Body.String()
		require.Contains(t, body, back)
		require.NotContains(t, body, "private-ref")
		require.NotContains(t, body, "private-operator-key")
		require.NotContains(t, body, "attacker.example.test")
		require.NotContains(t, body, "saved_session=")
		if available {
			assert.Contains(t, body, "Show my upcoming meetings.")
			assert.Contains(t, body, "Calendar account")
			assert.Contains(t, body, `data-action="submit->connections#grant"`)
		} else {
			assert.Contains(t, body, "review access again")
			for _, private := range []string{"Show my upcoming meetings.", acct.ID, "Calendar account", "connections#grant", "connections#create", "connections#reconnect"} {
				assert.NotContains(t, body, private)
			}
		}
	}
	render(path+"&return_to="+url.QueryEscape("https://attacker.example.test/"), true)
	for _, extra := range []string{"&connection=gone", "&reconnect=gone", "&connected=1", "&provider=github", "&setup=other", "&request=unrelated", "&handoff=unrelated", "&advanced=1", "&add=1&connection=" + acct.ID, "&connection=" + acct.ID + "&reconnect=" + acct.ID} {
		render(path+extra, false)
	}
	render(setupConnectionURL(setup.ArtifactID, "stale", "team-calendar"), false)
	render(setupConnectionURL(setup.ArtifactID, setup.ID, "not-requested"), false)
	ro.cfg.Connections = connectors.New(connectors.Config{
		Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets, VendorEnabled: true,
		Vendor: connectors.VendorConfig{SecretKey: "private-operator-key", Providers: map[string]connectors.VendorProvider{
			"team-calendar": {Name: "New app", Toolkit: "new-app", Origins: []string{"https://other.example.test"}},
		}},
	})
	render(path, false)
	w := doJSON(t, ro, "POST", "/api/artifacts/"+setup.ArtifactID+"/connections", connectors.GrantRequest{
		ConnectionID: acct.ID, Review: &connectors.SetupReview{ID: setup.ID, Provider: "team-calendar", Revision: setup.ReviewRevision()},
	})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	ro.cfg.Connections = nil
	ro.cfg.Relay.Enabled = false
	render(path, false)
}

func TestArtifactConnectionReviewRejectsRecipient(t *testing.T) {
	in := newTwoOwnerInstance(t)
	ro := in.ro
	enableCalendarConnections(ro)
	const id = "shared-artifact-review"
	require.NoError(t, ro.cfg.Store.PutArtifact(t.Context(), &store.Artifact{ID: id, OwnerID: in.ownerOne, Title: "Private title", Tier: store.Tier1, SourceBlobID: "not-needed", InitialSetup: &store.ArtifactSetup{
		Connections: []store.SetupConnection{{Provider: "team-calendar", Reason: "Private reason", Fingerprint: ro.cfg.Connections.RequestFingerprint("team-calendar")}},
	}}))
	_, err := ro.cfg.Store.CreateGrant(t.Context(), in.ownerOne, id, in.ownerTwo)
	require.NoError(t, err)
	setup, err := ro.cfg.Store.GetArtifactSetup(t.Context(), in.ownerOne, id)
	require.NoError(t, err)
	require.NotNil(t, setup)
	for _, prefix := range []string{"", "/partials"} {
		w := doWithCookie(t, ro, http.MethodGet, prefix+setupConnectionURL(id, setup.ID, "team-calendar"), in.cookieTwo, nil)
		require.Equal(t, http.StatusNotFound, w.Code, w.Body.String())
		assert.NotContains(t, w.Body.String(), "Private")
	}
	w := doWithCookie(t, ro, http.MethodPost, "/api/connections/vendor/begin", in.cookieTwo, map[string]any{
		"artifact_id": id, "provider": "team-calendar", "review": connectors.SetupReview{ID: setup.ID, Provider: "team-calendar", Revision: setup.ReviewRevision()},
	})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// A recipient can manage their own account through the normal directory.
	// Unlinking it must not dismiss the owner's request.
	const other = "shared-in-reverse"
	require.NoError(t, ro.cfg.Store.PutArtifact(t.Context(), &store.Artifact{ID: other, OwnerID: in.ownerTwo,
		Title: "Shared", Tier: store.Tier1, SourceBlobID: "not-needed", InitialSetup: &store.ArtifactSetup{Connections: setup.Connections}}))
	_, err = ro.cfg.Store.CreateGrant(t.Context(), in.ownerTwo, other, in.ownerOne)
	require.NoError(t, err)
	account := saveCalendarAccount(t, ro, "shared-recipient", "My calendar")
	_, err = ro.cfg.Connections.Grant(t.Context(), in.ownerOne, other, connectors.GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)
	require.NoError(t, ro.cfg.Connections.Ungrant(t.Context(), in.ownerOne, other, account.ID))
	current, err := ro.cfg.Store.GetArtifactSetup(t.Context(), in.ownerTwo, other)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Empty(t, current.Decisions)
}

// Manual account management must have the same effect as a decision made
// from the artifact. Disconnecting an account affects only its linked requests.
func TestArtifactConnectionReviewIndependentWithdrawal(t *testing.T) {
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	st := ro.cfg.Store.(*store.SQLiteStore)
	ctx := t.Context()
	first := artifactAccountSetup(t, ro, "team-calendar")
	second := artifactAccountSetup(t, ro, "team-calendar")
	unrelated := artifactAccountSetup(t, ro, "team-calendar")
	account := saveCalendarAccount(t, ro, "work", "Work")
	for _, setup := range []*store.ArtifactSetup{first, second} {
		_, err := ro.cfg.Connections.Grant(ctx, 1, setup.ArtifactID, connectors.GrantRequest{ConnectionID: account.ID})
		require.NoError(t, err)
	}
	decision := func(setup *store.ArtifactSetup, expected string) {
		t.Helper()
		current, err := st.GetArtifactSetup(ctx, 1, setup.ArtifactID)
		require.NoError(t, err)
		require.Equal(t, expected, current.Decisions["connection:team-calendar:"+setup.Connections[0].Fingerprint])
	}
	require.NoError(t, ro.cfg.Connections.Ungrant(ctx, 1, first.ArtifactID, account.ID))
	decision(first, "denied")
	decision(second, "")
	// RevokeConnection is the post-provider transaction. A stale deletion
	// must roll back its decision instead of recording a refusal.
	stale := *account
	stale.EncryptedSecret = "changed"
	require.ErrorIs(t, st.RevokeConnection(ctx, &stale, first.Connections[0].Fingerprint), store.ErrNotFound)
	decision(second, "")
	require.NoError(t, st.RevokeConnection(ctx, account, first.Connections[0].Fingerprint))
	decision(second, "denied")
	decision(unrelated, "")
}
