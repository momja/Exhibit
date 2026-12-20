package api

import (
	"net/http"
	"testing"

	"github.com/momja/Exhibit/internal/connectors"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

func TestArtifactConnectionWithdrawalAfterRequestRemoval(t *testing.T) {
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	ctx := t.Context()
	token := libraryGrantForSave(t, ro)
	const html = "<p>My meetings</p>"
	first := readLibrarySave(t, doWithToken(t, ro, http.MethodPost, "/api/artifacts", token, map[string]any{"body": html}), http.StatusCreated)
	id := first.Artifact.ID
	path := "/api/artifacts/" + id

	// All three permissions are in place before the agent asks. There
	// will be no foreground review or owner decision for this request.
	account := saveCalendarAccount(t, ro, "work", "Work")
	_, err := ro.cfg.Connections.Grant(ctx, defaultOwnerID, id, connectors.GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)
	require.NoError(t, ro.cfg.Store.(store.RelayStore).SetRelayGrant(ctx, defaultOwnerID, id, store.RelayGrant{Allowed: true}))
	w := doJSON(t, ro, http.MethodPatch, path, map[string]any{"network_allowlist": []string{"https://calendar.example.test"}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	previous := first.SetupRevision
	declare := func(manifest map[string]any) *reviewStatus {
		t.Helper()
		saved := readLibrarySave(t, doWithToken(t, ro, http.MethodPatch, path, token, map[string]any{
			"body": html, "setup": manifest,
			"expected_source_revision": first.Artifact.SourceRevision, "expected_setup_revision": previous,
		}), http.StatusOK)
		previous = saved.SetupRevision
		require.NotNil(t, saved.Status)
		return saved.Status
	}
	request := map[string]any{"connections": []map[string]string{{"provider": "team-calendar", "reason": "Show my meetings."}}}
	satisfied := declare(request)
	require.False(t, satisfied.NeedsReview)
	require.Equal(t, "approved", satisfied.Items[0].Status)
	require.Empty(t, readSavedSetup(t, ro, id).Decisions)
	require.Empty(t, declare(map[string]any{}).Items)
	require.NoError(t, ro.cfg.Connections.Ungrant(ctx, defaultOwnerID, id, account.ID))
	renewed := declare(request)
	require.Equal(t, "denied", renewed.Items[0].Status)
	require.False(t, renewed.NeedsReview)
	require.False(t, ownerReview(t, ro, id).NeedsReview())

	// Reusing an alias for a different service must not inherit this
	// withdrawal, even if the configured origin has stayed the same.
	ro.cfg.Connections = connectors.New(connectors.Config{
		Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets, VendorEnabled: true,
		Vendor: connectors.VendorConfig{SecretKey: "private-operator-key", Providers: map[string]connectors.VendorProvider{
			"team-calendar": {Name: "Team tasks", Toolkit: "tasks", Origins: []string{"https://calendar.example.test"}},
		}},
	})
	different := declare(request)
	require.Equal(t, "pending", different.Items[0].Status)
	require.True(t, different.NeedsReview)
	require.True(t, ownerReview(t, ro, id).NeedsReview())
}
