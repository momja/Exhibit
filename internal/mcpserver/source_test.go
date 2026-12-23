package mcpserver

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/agentguidance"
	"github.com/momja/Jigsmith/internal/mcpapi"
)

func TestArtifactLinkRequiresTrustedAppRoute(t *testing.T) {
	id := retentionID(1)
	link := "https://app.example:8843/artifacts/" + id
	server := &tools{}
	assert.Equal(t, link, server.artifactURL(id, link))
	for _, bad := range []string{
		"", "/artifacts/" + id, "https://user@app.example/artifacts/" + id,
		"https://render.example/a/" + id, "https://app.example/artifacts/" + retentionID(2),
		"https://app.example/artifacts%2f" + id, link + "?token=secret", link + "#share",
	} {
		assert.Empty(t, server.artifactURL(id, bad))
	}
	server.appOrigin = "https://app.example:8843"
	assert.Equal(t, link, server.artifactURL(id, ""))
	assert.Equal(t, link, server.artifactURL(id, "https://another-host.example/artifacts/"+id))
}

func TestSourceSchemasAdvertiseOnlyConfiguredMethods(t *testing.T) {
	for _, ai := range []agentguidance.AI{{}, {Complete: true}, {Decide: true}, {Complete: true, Decide: true}, {Complete: true, Images: true}} {
		setup := sourceSchema[createInput](ai).Properties["setup"]
		inference := setup.Properties["ai"]
		assert.Equal(t, "object", inference.Type)
		assert.Equal(t, []string{"reason"}, inference.Required)
		for method, offered := range map[string]bool{
			"window.jigsmith.ai.available()": ai.Any(), "complete()": ai.Complete, "decide()": ai.Decide, "available().images": ai.Images,
		} {
			if offered {
				assert.Contains(t, inference.Description, method)
			} else {
				assert.NotContains(t, inference.Description, method)
			}
		}
		assert.Equal(t, "array", setup.Properties["connections"].Type)
		connection := setup.Properties["connections"].Items
		assert.ElementsMatch(t, []string{"provider", "reason"}, connection.Required)
		assert.Contains(t, connection.Properties, "optional")
	}
}

// An old core can ignore unknown write fields and save only the source.
// A successful HTTP response alone never confirms a setup request.
func TestOlderCoreReportsUnconfirmedSetupAndDiscovery(t *testing.T) {
	api := &retentionAPI{}
	server := &tools{api: api, artifacts: make(map[string]*artifactRevisions)}
	id := retentionID(1)
	server.remember(id, artifactRevisions{sourceRevision: "before"})
	patch := map[string]any{"body": "<html></html>"}
	result, _, err := server.saveSource(context.Background(), id, patch, &mcpapi.Manifest{AI: &mcpapi.RequestDetails{Reason: "Summarize a note."}})
	assert.NotContains(t, patch, "expected_setup_revision")
	require.NoError(t, err)
	out := result.Content[0].(*mcp.TextContent).Text
	assert.Contains(t, out, "Saved the artifact.")
	assert.Contains(t, out, `"setup_supported":false`)
	assert.Contains(t, out, "did not confirm setup")
	assert.Contains(t, out, "get_artifact")
	assert.NotContains(t, out, "artifact_url")
	assert.NotContains(t, out, "theme_marker")
	assert.Equal(t, "saved", server.revisions(id).sourceRevision)
	api.fail = true
	_, _, err = server.listConnections(context.Background(), nil, connectionsInput{})
	require.ErrorContains(t, err, "discovery is unavailable")
	_, _, err = server.listConnections(context.Background(), nil, connectionsInput{ArtifactID: id})
	require.ErrorContains(t, err, "does not exist in this library")
	calls := api.calls
	_, _, err = server.listConnections(context.Background(), nil, connectionsInput{ArtifactID: id + "&artifact_id=" + retentionID(2)})
	require.ErrorContains(t, err, "canonical UUID")
	assert.Equal(t, calls, api.calls)
}

type discoveryAPI struct{ status int }

func (api discoveryAPI) Do(context.Context, string, string, any) (*Response, error) {
	if api.status != 0 {
		return &Response{Status: api.status}, nil
	}
	return &Response{Status: http.StatusOK, Body: []byte(`{
		"enabled":true,
		"providers":[{"id":"calendar","name":"Calendar","origins":["https://calendar.example"],"saved":true,"token":"private-key"}],
		"connections":[{"provider":"calendar","name":"private-label","account_id":"private-id","endpoint":"https://calendar.example/private-path","linked":true,"origins":["https://calendar.example"],"status":"active","missing_origins":[],"relay_allowed":true}],
		"pending_requests":[],"setup_status":{"needs_review":false,"items":[],"decision":"private-choice"},
		"standin":"private-credential"
	}`)}, nil
}

func TestConnectionDiscoveryConflictAsksForAnotherRead(t *testing.T) {
	server := &tools{api: discoveryAPI{status: http.StatusConflict}}
	_, _, err := server.listConnections(context.Background(), nil, connectionsInput{ArtifactID: retentionID(1)})
	require.ErrorContains(t, err, "Retry discovery")
	assert.NotContains(t, err.Error(), "save again")
}

func TestConnectionDiscoveryIgnoresPrivateFields(t *testing.T) {
	server := &tools{api: discoveryAPI{}}
	result, _, err := server.listConnections(context.Background(), nil, connectionsInput{ArtifactID: retentionID(1)})
	require.NoError(t, err)
	out := result.Content[0].(*mcp.TextContent).Text
	require.True(t, json.Valid([]byte(out)))
	assert.Contains(t, out, "https://calendar.example")
	assert.Contains(t, out, `"relay_allowed":true`)
	assert.NotContains(t, out, "private-")
}

func TestReceiptDistinguishesAbsentStatusFromApproval(t *testing.T) {
	server := &tools{appOrigin: "https://app.example.test"}
	manifest := &mcpapi.Manifest{AI: &mcpapi.RequestDetails{Reason: "Summarize the selection."}}
	for _, tc := range []struct {
		name      string
		requested *mcpapi.Manifest
		saved     sourceMetadata
		want      string
	}{
		{"status lookup failed after commit", manifest, sourceMetadata{SetupSupported: true}, "Check get_artifact"},
		{"status lookup failed during read", nil, sourceMetadata{SetupSupported: true, Setup: manifest}, "Check list_connections"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			note := server.receipt(retentionID(1), tc.saved, "Current source.", tc.requested, false).Note
			assert.Contains(t, note, tc.want)
			assert.Contains(t, note, "Open in Jigsmith")
			assert.NotContains(t, note, "still needs review")
		})
	}
}

func TestUnknownSetupAfterCommitRequiresFreshRead(t *testing.T) {
	api := &retentionAPI{}
	server := &tools{api: api, artifacts: map[string]*artifactRevisions{}}
	id := retentionID(1)
	r := artifactRevisions{sourceRevision: "before", setupRevision: "old"}
	r.pinSource("after", sourceSnapshot{sourceMetadata: sourceMetadata{SetupSupported: true}})
	server.remember(id, r)
	_, _, err := server.saveSource(t.Context(), id, map[string]any{"body": "<p>changed</p>"}, nil)
	require.ErrorContains(t, err, "get_artifact")
	require.Zero(t, api.calls)

	// A confirmed absence is different from an unknown revision. Sending
	// "none" catches a first declaration added by another writer meanwhile.
	r.pinSource("after", sourceSnapshot{sourceMetadata: sourceMetadata{SetupSupported: true, Setup: &mcpapi.Manifest{}}, SetupRevision: "none"})
	server.remember(id, r)
	patch := map[string]any{"body": "<p>changed</p>"}
	_, _, err = server.saveSource(t.Context(), id, patch, nil)
	require.NoError(t, err)
	assert.Equal(t, "none", patch["expected_setup_revision"])
}
