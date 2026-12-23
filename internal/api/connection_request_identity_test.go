package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/store"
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
	type suggestion struct {
		Request   store.ArtifactConnectionRequest
		ManageURL string `json:"manage_url"`
	}
	suggest := func(id, reason string) suggestion {
		t.Helper()
		w := doJSON(t, ro, http.MethodPost, "/api/artifacts/"+id+"/agent-connections", map[string]string{"provider": "team", "reason": reason})
		require.Equal(t, http.StatusAccepted, w.Code)
		var got suggestion
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		require.Contains(t, got.ManageURL, "request="+got.Request.ID)
		return got
	}
	review := func(id string) string {
		t.Helper()
		w := doJSON(t, ro, http.MethodGet, "/partials/agent-connection-requests?artifact="+id, nil)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}

	configure("Linear", "linear")
	viewed, retried := createOwnArtifact(t, ro), createOwnArtifact(t, ro)
	original := suggest(viewed, "Show my issues")
	target, err := url.Parse(original.ManageURL)
	require.NoError(t, err)
	query := target.Query()
	query.Set("handoff", "71aacdf0-9c94-49a9-9b81-3ea06fe2c16e")
	setup := func() string {
		t.Helper()
		target.RawQuery = query.Encode()
		w := doJSON(t, ro, http.MethodGet, target.RequestURI(), nil)
		require.Equal(t, http.StatusOK, w.Code)
		return w.Body.String()
	}
	require.Contains(t, setup(), "Continue to Linear")
	old := suggest(retried, "Show my issues")
	require.Contains(t, review(viewed), "Show my issues")

	// The alias, engine and approved API host are unchanged.
	configure("Google Calendar", "googlecalendar")
	// A person can still click a Review link in an old conversation,
	// even if no fresh request list has been rendered in that tab.
	expired := setup()
	require.Contains(t, expired, "This suggestion is no longer available")
	require.NotContains(t, expired, "Continue to Google Calendar")
	require.NotContains(t, expired, "connect-submit")
	require.NotContains(t, expired, "Show my issues")
	// A bookmarked setup link from an older chat has no bound ID.
	query.Del("request")
	require.Contains(t, setup(), "This suggestion is no longer available")
	query.Del("handoff")
	require.Contains(t, setup(), "Continue to Google Calendar", "ordinary directory setup remains available")
	page := review(viewed)
	require.NotContains(t, page, "Show my issues")
	require.NotContains(t, page, `aria-label="Review Google Calendar"`)
	rows, err := st.ListArtifactConnectionRequests(t.Context(), 1, viewed)
	require.NoError(t, err)
	require.Empty(t, rows)

	// A new agent request can arrive before anyone opens the review page.
	fresh := suggest(retried, "Show my meetings")
	require.NotEqual(t, old.Request.ID, fresh.Request.ID)
	require.Equal(t, "Show my meetings", fresh.Request.Reason)
	page = review(retried)
	require.Contains(t, page, `aria-label="Review Google Calendar"`)
	require.Contains(t, page, fresh.Request.Reason)
	require.NotContains(t, page, old.Request.Reason)
}
