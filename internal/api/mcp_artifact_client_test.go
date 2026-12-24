package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/mcpapi"
	"github.com/momja/Jigsmith/internal/mcpserver"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// Run the actual Streamable HTTP service with an internal core address and
// separate public app, MCP and render origins. Each connection starts with
// empty revision history and uses only the library grant.
func streamArtifactClient(t *testing.T, r *Router, token string, kinds ...string) mcpHarness {
	t.Helper()
	core := httptest.NewServer(r)
	t.Cleanup(core.Close)
	handler, err := mcpserver.NewHTTPHandler(mcpserver.HTTPConfig{
		BaseURL: core.URL, PublicURL: r.cfg.MCPURL, JigsmithPublicURL: r.cfg.AppOrigin,
		AIKinds: kinds, Version: "test",
	})
	require.NoError(t, err)
	service := httptest.NewServer(handler)
	t.Cleanup(service.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	client := mcp.NewClient(&mcp.Implementation{Name: "artifact-client", Version: "test"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:   service.URL + "/mcp",
		HTTPClient: oauth2.NewClient(ctx, oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token})),
	}, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return mcpHarness{r: r, session: session}
}

func TestMCPArtifactClientBuildAndRevisit(t *testing.T) {
	ctx := context.Background()
	r := newTestRouter(t)
	r.cfg.MCPURL = "https://agents.example.test/mcp"
	r.cfg.AppOrigin = "https://library.example.test:8443"
	enableCalendarConnections(r)
	runtime := withPlatformInference(t, r)
	grant := issueAgentGrant(t, r, "Briefing builder")
	h := streamArtifactClient(t, r, grant.Token, "complete")
	instructions := h.session.InitializeResult().Instructions
	assert.Contains(t, instructions, "window.jigsmith.ai.available()")
	assert.Contains(t, instructions, "complete({")
	assert.NotContains(t, instructions, "decide({")
	assert.Contains(t, instructions, "Open in Jigsmith")

	// Each wire response must keep personal details and transport URLs private.
	call := func(name string, args map[string]any) string {
		t.Helper()
		out, failed := h.call(t, name, args)
		require.False(t, failed, out)
		for _, private := range []string{grant.Token, "private-", "account-work", "account-home", "encrypted_secret",
			"vendor_spec", "fingerprint", "platform-secret", r.cfg.MCPURL, r.cfg.RenderOrigin, "127.0.0.1"} {
			assert.NotContains(t, out, private)
		}
		return out
	}
	discover := func(args map[string]any) mcpapi.Directory {
		t.Helper()
		var directory mcpapi.Directory
		require.NoError(t, json.Unmarshal([]byte(call("list_connections", args)), &directory))
		require.NotNil(t, directory.Enabled)
		require.True(t, *directory.Enabled)
		require.Len(t, directory.Providers, 1)
		assert.Equal(t, "team-calendar", directory.Providers[0].ID)
		assert.Equal(t, []string{"https://calendar.example.test"}, directory.Providers[0].Origins)
		return directory
	}
	assert.False(t, discover(nil).Providers[0].Saved)
	work := saveCalendarAccount(t, r, "account-work", "private-work")
	saveCalendarAccount(t, r, "account-home", "private-home")
	directory := discover(nil)
	assert.True(t, directory.Providers[0].Saved)
	assert.Empty(t, directory.Connections)

	setup := map[string]any{
		"connections": []map[string]any{{"provider": "team-calendar", "reason": "Show upcoming meetings."}},
		"ai":          map[string]any{"reason": "Summarize selected meetings.", "optional": true},
	}
	body := `<!doctype html><html class="jigsmith-ui-v1"><body><h1>Meetings</h1><button>Refresh</button><script>async function refresh() {
const links = await window.jigsmith.connections.list()
if (links.some(c => c.provider === 'team-calendar' && c.status === 'active' && c.origins.includes('https://calendar.example.test'))) {
  return fetch('https://calendar.example.test/events')
}
}</script></body></html>`
	created := call("create_artifact", map[string]any{"title": "Calendar briefing", "body": body, "setup": setup})
	var saved struct {
		ID     string             `json:"id"`
		Status mcpapi.SetupStatus `json:"setup_status"`
	}
	require.NoError(t, json.Unmarshal([]byte(created), &saved))
	require.NotEmpty(t, saved.ID)
	h.id = saved.ID
	link := r.cfg.AppOrigin + "/artifacts/" + saved.ID
	checkLink := func(out string) {
		t.Helper()
		assert.Contains(t, out, `"artifact_url":"`+link+`"`)
		assert.Contains(t, out, "[Open in Jigsmith]("+link+")")
		assert.Contains(t, out, `"theme_marker":true`)
		assert.Contains(t, out, `"setup_supported":true`)
		assert.NotContains(t, out, "theme_hint")
	}
	checkLink(created)
	assert.True(t, saved.Status.NeedsReview)
	assert.Contains(t, created, "still needs review")
	assert.Contains(t, created, `"kind":"ai"`)
	assert.Contains(t, created, `"kind":"relay"`)
	assert.Contains(t, created, `"kind":"site"`)
	assert.Contains(t, created, `"kind":"connection"`)
	require.NoError(t, h.session.Close())

	h = streamArtifactClient(t, r, grant.Token, "complete")
	h.id = saved.ID
	read := call("get_artifact", nil)
	checkLink(read)
	assert.Contains(t, read, "Summarize selected meetings.")
	assert.Contains(t, read, `"optional":true`)
	assert.True(t, strings.HasSuffix(read, body))
	artifact := map[string]any{"artifact_id": saved.ID}
	directory = discover(artifact)
	assert.Empty(t, directory.Connections)
	assert.Equal(t, []string{"team-calendar"}, directory.PendingRequests)
	require.NotNil(t, directory.SetupStatus)
	assert.Equal(t, saved.Status, *directory.SetupStatus)

	// The person chooses an account and separately grants site and relay access.
	_, err := r.cfg.Connections.Grant(ctx, 1, saved.ID, connectors.GrantRequest{ConnectionID: work.ID})
	require.NoError(t, err)
	directory = discover(artifact)
	require.Len(t, directory.Connections, 1)
	assert.True(t, directory.Connections[0].Linked)
	assert.Equal(t, []string{"https://calendar.example.test"}, directory.Connections[0].MissingOrigins)
	assert.False(t, directory.Connections[0].RelayAllowed)
	s := r.cfg.Store.(*store.SQLiteStore)
	require.NoError(t, s.SetOriginDecision(ctx, 1, saved.ID, "https://calendar.example.test", store.DecisionAllow, "user"))
	require.NoError(t, s.SetRelayGrant(ctx, 1, saved.ID, store.RelayGrant{Allowed: true}))
	directory = discover(artifact)
	assert.Empty(t, directory.Connections[0].MissingOrigins)
	assert.True(t, directory.Connections[0].RelayAllowed)
	assert.Equal(t, "active", directory.Connections[0].Status)

	edit := call("edit_artifact", map[string]any{
		"edits": []map[string]string{{"oldText": "<h1>Meetings</h1>", "newText": "<h1>Today</h1>"}}, "setup": setup,
	})
	checkLink(edit)
	assert.Contains(t, edit, "Summarize selected meetings.")
	assert.NotContains(t, edit, "blocked until")
	rewritten := call("write_artifact", map[string]any{
		"body": strings.Replace(body, "Refresh", "Reload", 1), "title": "Renamed briefing", "setup": setup,
	})
	checkLink(rewritten)
	assert.Contains(t, rewritten, "Show upcoming meetings.")
	read = call("get_artifact", nil)
	checkLink(read)
	assert.Contains(t, read, "title: Renamed briefing")
	assert.Contains(t, read, "<button>Reload</button>")
	require.NoError(t, s.MarkVendorConnectionReconnect(ctx, 1, work.ID))
	assert.Equal(t, "needs_reconnect", discover(artifact).Connections[0].Status)
	// A healthy alternative account cannot replace a broken grant.
	page := doJSON(t, r, http.MethodGet, "/artifacts/"+saved.ID, nil)
	require.Equal(t, http.StatusOK, page.Code)
	assert.Contains(t, page.Body.String(), `aria-label="Reconnect private-work"`)
	assert.Contains(t, page.Body.String(), "reconnect=account-work#connection-setup")
	assert.NotContains(t, page.Body.String(), "private-home")
	assert.NotContains(t, page.Body.String(), "private-ref")
	assert.NotContains(t, page.Body.String(), "account-home")
	assert.NotContains(t, page.Body.String(), "add=1")
	withdrawn := call("write_artifact", map[string]any{"body": body, "setup": map[string]any{}})
	checkLink(withdrawn)
	assert.Contains(t, withdrawn, `"setup":{}`)
	assert.NotContains(t, withdrawn, "Summarize selected meetings.")
	assert.True(t, discover(artifact).Connections[0].Linked, "withdrawing suggestions leaves grants in place")
	assert.Zero(t, runtime.calls())
}

func TestMCPThemeMarkerAndPrivateLinkOnSourceChanges(t *testing.T) {
	h := newMCPToolsHarness(t)
	// Lookalike classes, CSS and JavaScript strings do not opt in.
	custom := `<html class="jigsmith-ui-v10"><style>.jigsmith-ui-v1{color:red}</style><script>const markup = '<html class="jigsmith-ui-v1">'</script><p>Custom</p></html>`
	out, failed := h.call(t, "create_artifact", map[string]any{"title": "A title /?redirect=attacker", "body": custom})
	require.False(t, failed, out)
	var saved struct{ ID string }
	require.NoError(t, json.Unmarshal([]byte(out), &saved))
	h.id = saved.ID
	assert.Contains(t, out, `"theme_marker":false`)
	assert.Contains(t, out, "theme_hint")
	assert.NotContains(t, out, "attacker")
	assert.Equal(t, custom, h.body(t))
	link := h.r.cfg.AppOrigin + "/artifacts/" + h.id
	assert.Contains(t, out, link)
	edit := func(before, after string) string {
		t.Helper()
		result, failed := h.call(t, "edit_artifact", map[string]any{"edits": []map[string]string{{"oldText": before, "newText": after}}})
		require.False(t, failed, result)
		assert.Contains(t, result, link)
		return result
	}
	assert.NotContains(t, edit("Custom", "Custom design"), "theme_hint")
	marked := `<section class="note jigsmith-ui-v1">Custom design</section>`
	assert.Contains(t, edit("<p>Custom design</p>", marked), `"theme_marker":true`)
	out, failed = h.call(t, "get_artifact", nil)
	require.False(t, failed, out)
	assert.Contains(t, out, `"theme_marker":true`)
	assert.Contains(t, out, marked)
	assert.Contains(t, edit(marked, "<p>Custom</p>"), "theme_hint")
	out, failed = h.call(t, "write_artifact", map[string]any{"body": `<html class="jigsmith-ui-v1"><body style="color:red">Fixed ink</body></html>`})
	require.False(t, failed, out)
	assert.Contains(t, out, `"theme_marker":true`)
	assert.NotContains(t, out, "theme_hint")
	out, failed = h.call(t, "write_artifact", map[string]any{"body": custom})
	require.False(t, failed, out)
	assert.Contains(t, out, "theme_hint")
	assert.Contains(t, out, link)
	assert.Equal(t, custom, h.body(t))
}

type lostCreateResponse struct{ mcpserver.API }

func (api lostCreateResponse) Do(ctx context.Context, method, path string, payload any) (*mcpserver.Response, error) {
	resp, err := api.API.Do(ctx, method, path, payload)
	if method == http.MethodPost && path == "/api/artifacts" && err == nil && resp.Status == http.StatusCreated {
		return nil, errors.New("lost response from private-core")
	}
	return resp, err
}

func TestMCPRecoversLostCreateWithoutDuplicatingIt(t *testing.T) {
	h := newMCPToolsHarness(t)
	h.session = newMCPHarness(t, lostCreateResponse{h.api})
	out, failed := h.call(t, "create_artifact", map[string]any{"title": "Lost briefing", "body": "<h1>Saved once</h1>"})
	require.True(t, failed)
	assert.Contains(t, out, "search_artifacts")
	assert.Contains(t, out, "get_artifact")
	assert.NotContains(t, out, "private-core")
	assert.NotContains(t, out, "Open in Jigsmith")
	out, failed = h.call(t, "search_artifacts", map[string]any{"query": "Lost briefing"})
	require.False(t, failed, out)
	var hits []struct{ ID string }
	require.NoError(t, json.Unmarshal([]byte(out), &hits))
	require.Len(t, hits, 1)
	out, failed = h.call(t, "get_artifact", map[string]any{"artifact_id": hits[0].ID})
	require.False(t, failed, out)
	assert.Contains(t, out, h.r.cfg.AppOrigin+"/artifacts/"+hits[0].ID)
	assert.Contains(t, out, "Saved once")
}

// Invalid inputs must fail before the agent can accidentally replace a valid
// declaration with a zero-value object or approve a permission itself.
func TestMCPClientRejectsIncompleteOrUnauthorizedSetup(t *testing.T) {
	r := newTestRouter(t)
	r.cfg.MCPURL = "https://agents.example.test/mcp"
	grant := issueAgentGrant(t, r, "Briefing builder")
	h := streamArtifactClient(t, r, grant.Token)
	disabled, failed := h.call(t, "list_connections", nil)
	require.False(t, failed, disabled)
	assert.Contains(t, disabled, `"enabled":false`)
	create := map[string]any{"title": "Briefing", "body": "<p>Today</p>"}
	for name, setup := range map[string]any{
		"null":      nil,
		"null list": map[string]any{"connections": nil},
		"null AI":   map[string]any{"ai": nil},
		"account":   map[string]any{"connections": []any{map[string]string{"provider": "calendar", "reason": "Show meetings.", "account_id": "private-account"}}},
		"grant":     map[string]any{"ai": map[string]any{"reason": "Summarize", "approved": true}},
		"origin":    map[string]any{"sites": []string{"https://private.example"}},
	} {
		t.Run(name, func(t *testing.T) {
			create["setup"] = setup
			// Input-schema violations are rejected by the SDK as invalid params.
			out, err := h.session.CallTool(t.Context(), &mcp.CallToolParams{Name: "create_artifact", Arguments: create})
			if err != nil {
				require.Contains(t, err.Error(), "invalid")
				assert.NotContains(t, err.Error(), "private-account")
				return
			}
			require.True(t, out.IsError)
		})
	}
	for _, setup := range []map[string]any{
		{"ai": map[string]any{"reason": "Summarize"}},
		{"connections": []any{map[string]any{"provider": "calendar", "reason": "Show meetings."}}},
	} {
		create["setup"] = setup
		result, failed := h.call(t, "create_artifact", create)
		require.True(t, failed, result)
		assert.NotContains(t, result, "artifact_url")
		assert.NotContains(t, result, "Open in Jigsmith")
		assert.Contains(t, result, "Nothing was saved")
	}
	results, failed := h.call(t, "search_artifacts", map[string]any{"query": "Briefing"})
	require.False(t, failed, results)
	assert.JSONEq(t, "[]", results)
	delete(create, "setup")
	result, failed := h.call(t, "create_artifact", create)
	require.False(t, failed, result)
	assert.Contains(t, result, `"needs_review":false`)
	assert.Contains(t, result, "Open in Jigsmith")
	assert.NotContains(t, result, "still needs review")
	assert.NotContains(t, result, "Network origins")
	require.NoError(t, r.cfg.Store.DeleteAgentGrant(t.Context(), 1, grant.Grant.ID))
	_, err := h.session.CallTool(t.Context(), &mcp.CallToolParams{Name: "list_connections", Arguments: map[string]any{}})
	require.Error(t, err, "an established MCP session lost its grant")
}

// The HTML revision alone cannot guard a declaration-only write. A later
// edit that omits setup would otherwise silently withdraw a newer request.
func TestMCPConcurrentSetupWithUnchangedSource(t *testing.T) {
	r := newTestRouter(t)
	withPlatformInference(t, r)
	token := libraryGrantForSave(t, r)
	first := streamArtifactClient(t, r, token, "complete")
	second := streamArtifactClient(t, r, token, "complete")
	const body = "<h1>Today</h1>"
	created, failed := first.call(t, "create_artifact", map[string]any{"title": "Briefing", "body": body})
	require.False(t, failed, created)
	var result struct{ ID string }
	require.NoError(t, json.Unmarshal([]byte(created), &result))
	first.id, second.id = result.ID, result.ID
	initial := readSavedSetup(t, r, result.ID)
	read, failed := second.call(t, "get_artifact", nil)
	require.False(t, failed, read)
	setup := map[string]any{"ai": map[string]any{"reason": "Summarize the selected meetings."}}
	write := map[string]any{"body": body, "setup": setup}
	saved, failed := second.call(t, "write_artifact", write)
	require.False(t, failed, saved)
	current := readSavedSetup(t, r, result.ID)
	require.Equal(t, initial.SourceRevision, current.SourceRevision)
	require.NotEqual(t, initial.ID, current.ID)
	for _, out := range []string{created, read, saved} {
		for _, private := range []string{"setup_revision", initial.ID, current.ID, store.ContentRevision(initial.ID), store.ContentRevision(current.ID)} {
			assert.NotContains(t, out, private)
		}
	}
	edits := []map[string]string{{"oldText": "Today", "newText": "Tomorrow"}}
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"write_artifact", map[string]any{"body": body, "setup": map[string]any{}}},
		{"edit_artifact", map[string]any{"edits": edits}},
	} {
		out, failed := first.call(t, tc.tool, tc.args)
		require.True(t, failed, out)
		assert.Contains(t, out, "changed since you read it")
		assert.Contains(t, out, "get_artifact")
		assert.NotContains(t, out, "Open in Jigsmith")
		require.Equal(t, current, readSavedSetup(t, r, result.ID))
	}
	// Resubmitting the same manifest keeps the owner's choice and the
	// revision already cached by the successful writer.
	require.Equal(t, 200, submitReview(t, r, ownerReview(t, r, result.ID), "", "defer").Code)
	repeated, failed := second.call(t, "write_artifact", write)
	require.False(t, failed, repeated)
	require.Contains(t, repeated, `"needs_review":false`)
	require.Equal(t, current.ID, readSavedSetup(t, r, result.ID).ID)
	read, failed = first.call(t, "get_artifact", nil)
	require.False(t, failed, read)
	require.Contains(t, read, "Summarize the selected meetings.")
	updated, failed := first.call(t, "edit_artifact", map[string]any{"edits": edits, "setup": setup})
	require.False(t, failed, updated)
	assert.Contains(t, updated, `"needs_review":false`)
	assert.Contains(t, first.body(t), "Tomorrow")
}
