package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/scanner"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNetworkWarningsFollowCreateReadAndSourceEdits(t *testing.T) {
	ro := newTestRouter(t)
	body := `<html><script>fetch('https://corsproxy.io/?url=example', {mode:'no-cors'})</script></html>`
	w := doJSON(t, ro, http.MethodPost, "/api/artifacts", map[string]any{"title": "Proxy app", "body": body})
	require.Equal(t, http.StatusCreated, w.Code)
	var created createArtifactResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &created))
	require.Len(t, created.NetworkWarnings, 2)
	assert.Equal(t, "public_cors_proxy", created.NetworkWarnings[0].Code)
	assert.Equal(t, "no_cors", created.NetworkWarnings[1].Code)

	w = doJSON(t, ro, http.MethodGet, "/api/artifacts/"+created.Artifact.ID+"?body=true", nil)
	var read struct {
		NetworkWarnings []scanner.Warning `json:"network_warnings"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &read))
	assert.Equal(t, created.NetworkWarnings, read.NetworkWarnings)

	w = doJSON(t, ro, http.MethodPatch, "/api/artifacts/"+created.Artifact.ID, map[string]any{
		"body": `<html><script>fetch('https://api.example/data')</script></html>`,
	})
	require.Equal(t, http.StatusOK, w.Code)
	var updated updateArtifactResponse
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &updated))
	assert.Empty(t, updated.NetworkWarnings, "the same-turn tool can confirm the warning was fixed")
}

func TestNetworkReviewPartialsUseSavedSourceAndPreserveBlockedDecisions(t *testing.T) {
	ro := newTestRouter(t)
	id := createArtifact(t, ro, map[string]any{"title": "Proxy app", "body": `<script>fetch('https://corsproxy.io/', {mode:'no-cors'})</script>`})
	w := doJSON(t, ro, http.MethodPost, "/api/artifacts/"+id+"/origins", map[string]any{
		"origin": "https://corsproxy.io", "decision": "block", "source": "runtime",
		"expected_source_revision": contentRevisionForTest(t, ro, id),
	})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	w = doJSON(t, ro, http.MethodGet, "/partials/network-approval?artifact="+id+"&mode=edit", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `data-network-warning="public_cors_proxy"`)
	assert.Contains(t, w.Body.String(), `data-network-warning="no_cors"`)
	assert.Contains(t, w.Body.String(), `value="https://corsproxy.io">`)
	assert.NotContains(t, w.Body.String(), `value="https://corsproxy.io" checked`)
	assert.Contains(t, w.Body.String(), `onclick="approveOrigins(event)"`)
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	w = doJSON(t, ro, http.MethodGet, "/partials/network-warnings?artifact="+id, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "opaque, unreadable")

	_, err := renderEditPage(&store.Artifact{ID: id, Title: "App"}, nil, nil, `<script>fetch('/', {mode:'no-cors'})</script>`, "", testPageCreds, testRenderURLs("https://render.example"), false, "", nil, editNavigation{})
	require.NoError(t, err, "the edit page includes the initial server-rendered warning region")
}

func TestAgentConnectionRequestNoticeEscapesReasonAndLinksToConfiguration(t *testing.T) {
	ro := newTestRouter(t)
	s := ro.cfg.Store.(*store.SQLiteStore)
	ro.cfg.Relay.Enabled = true
	ro.cfg.Connections = connectors.New(connectors.Config{CustomEnabled: true, Store: s, Box: ro.cfg.Secrets})
	id := createArtifact(t, ro, map[string]any{"title": "Budget", "body": "<h1>Budget</h1>"})
	_, err := ro.cfg.Connections.Requests().RequestArtifactConnection(context.Background(), 1, id, "basic", `<img src=x onerror=alert(1)> Read account balances`)
	require.NoError(t, err)
	w := doJSON(t, ro, http.MethodGet, "/partials/agent-connection-requests?artifact="+id, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), "/connections?artifact="+id)
	assert.Contains(t, w.Body.String(), "Read account balances")
	assert.Contains(t, w.Body.String(), "&lt;img")
	assert.NotContains(t, w.Body.String(), "<img")
}

// The platform-mode consent surface is the artifact page's runtime network
// prompt: it is rendered for every visitor and opened only for the owner, while
// the key prompt it used to sit beside is gone to Settings (Exh-mwgn). The
// Modify panel's own notice slots are package B's markup; this asserts the
// prompt and the absence of the retired key modal on the retained page.
func TestAgentNetworkApprovalIsAvailableWithPlatformCredentials(t *testing.T) {
	page, err := renderDetailPage(&store.Artifact{ID: "platform-artifact", Title: "App"}, testRenderURLs("https://render.example.com"), testPageCreds, nil, detailNetworkPolicy{Modify: true})
	require.NoError(t, err)
	assert.Contains(t, page, `id="net-modal"`)
	assert.NotContains(t, page, `id="key-modal"`)
}

// The two notices a change can need are in the Modify conversation, beside the
// reply control they belong to (Exh-xj41). What this pins is the wiring: fixed
// artifact-scoped URLs, so the trigger and the target cannot drift apart, and
// the save/request events that make either refetch.
func TestNetworkWarningsAndConnectionRequestsSlotIntoTheModifyConversation(t *testing.T) {
	r := newResumeRefusalRouter(t) // an owner page with an agent, so Modify renders
	id := createArtifact(t, r, map[string]any{"title": "Proxy app", "body": `<script>fetch('https://corsproxy.io/', {mode:'no-cors'})</script>`})

	page := getPage(t, r, "/artifacts/"+id)

	assert.Contains(t, page, `id="agent-network-warnings" class="modify-notice-slot"
             hx-get="/partials/network-warnings?artifact=`+id+`"
             hx-trigger="load, jigsmith:artifact-saved from:body, jigsmith:network-warnings-changed from:body"
             hx-swap="innerHTML" hx-sync="this:replace"`)
	assert.Contains(t, page, `id="agent-connection-requests" class="modify-notice-slot" data-connections-target="requestList"
             hx-get="/partials/agent-connection-requests?artifact=`+id+`"
             hx-trigger="load, jigsmith:artifact-saved from:body, jigsmith:connection-requested from:body, jigsmith:connections-changed from:body, connections:resume"
             hx-swap="innerHTML" hx-sync="this:replace"`)

	// Inside the live conversation, after the transcript, so a notice never
	// covers what is being read and is gone with the view History replaces.
	assert.Less(t, strings.Index(page, `id="messages"`), strings.Index(page, `id="agent-network-warnings"`))
	assert.Less(t, strings.Index(page, `id="agent-connection-requests"`), strings.Index(page, `id="history"`))
	assert.Less(t, strings.Index(page, `id="agent-connection-requests"`), strings.Index(page, `id="modify-reply"`))

	// A recipient gets the artifact, not the owner's conversation.
	a := store.Artifact{ID: id, OwnerID: defaultOwnerID, Title: "Proxy app"}
	recipientCreds := testPageCreds
	recipientCreds.ReadOnly = true
	recipient, err := renderDetailPage(&a, testRenderURLs("https://render.example.com"), recipientCreds, nil, detailNetworkPolicy{Modify: true})
	require.NoError(t, err)
	assert.NotContains(t, recipient, `id="agent-network-warnings"`)
	assert.NotContains(t, recipient, `id="agent-connection-requests"`)
}
