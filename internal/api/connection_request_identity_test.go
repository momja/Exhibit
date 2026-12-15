package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/momja/Exhibit/internal/connectors"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

func TestConnectionSuggestionCannotFollowAReassignedAlias(t *testing.T) {
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	st := ro.cfg.Store.(*store.SQLiteStore)
	configure := func(name, toolkit string) {
		ro.cfg.Connections = connectors.New(connectors.Config{Store: st, Box: ro.cfg.Secrets, VendorEnabled: true,
			Vendor: connectors.VendorConfig{ComposioAPIKey: "fixture", Providers: map[string]connectors.VendorProvider{
				"team": {Name: name, Toolkit: toolkit, Engine: "composio", AuthConfigID: "ac_fixture", Origins: []string{"https://api.example.test"}},
			}},
		})
	}
	suggest := func(id, reason string) store.ArtifactConnectionRequest {
		t.Helper()
		w := doJSON(t, ro, http.MethodPost, "/api/artifacts/"+id+"/agent-connections", map[string]string{"provider": "team", "reason": reason})
		require.Equal(t, http.StatusAccepted, w.Code)
		var got struct {
			Request store.ArtifactConnectionRequest
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		return got.Request
	}
	review := func(id string) string {
		t.Helper()
		w := doJSON(t, ro, http.MethodGet, "/partials/agent-connection-requests?artifact="+id, nil)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}

	configure("Linear", "linear")
	viewed, retried := createOwnArtifact(t, ro), createOwnArtifact(t, ro)
	suggest(viewed, "Show my issues")
	old := suggest(retried, "Show my issues")
	require.Contains(t, review(viewed), "Show my issues")

	// The alias, engine and approved API host are unchanged.
	configure("Google Calendar", "googlecalendar")
	page := review(viewed)
	require.NotContains(t, page, "Show my issues")
	require.NotContains(t, page, "Connect Google Calendar")
	rows, err := st.ListArtifactConnectionRequests(t.Context(), 1, viewed)
	require.NoError(t, err)
	require.Empty(t, rows)

	// A new agent request can arrive before anyone opens the review page.
	fresh := suggest(retried, "Show my meetings")
	require.NotEqual(t, old.ID, fresh.ID)
	require.Equal(t, "Show my meetings", fresh.Reason)
	page = review(retried)
	require.Contains(t, page, "Connect Google Calendar")
	require.Contains(t, page, fresh.Reason)
	require.NotContains(t, page, old.Reason)
}
