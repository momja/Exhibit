package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/momja/Exhibit/internal/agentguidance"
)

// Omitted setup and an explicit {} have different meanings on an unchanged
// body. Pass the declaration through with the source, never as a second write.
type setupInput struct {
	Setup *setupManifest `json:"setup,omitempty" jsonschema:"Entire desired set of requests for the owner to review in Exhibit. Carry still-needed items on every source change. Omission on a changed body retires previous suggestions. {} withdraws them. Neither affects existing grants."`
}

type setupManifest struct {
	Connections []connectionRequest `json:"connections,omitempty" jsonschema:"Up to eight providers from list_connections, one request per provider. The owner chooses the account in Exhibit."`
	AI          *setupReason        `json:"ai,omitempty" jsonschema:"This MCP service advertises no AI methods. Omit this for new tools. Preserve a still-needed declaration on edits."`
}

type connectionRequest struct {
	Provider string `json:"provider" jsonschema:"Exact provider id from list_connections"`
	setupReason
}

type setupReason struct {
	Reason   string `json:"reason" jsonschema:"Short plain-text explanation of the feature and data it uses, at most 1000 characters. No credentials, account details or links."`
	Optional bool   `json:"optional,omitempty" jsonschema:"True if this enhances an optional feature. The owner can skip any request."`
}

// The SDK permits null on pointers and slices. Require the declared types
// when supplied so null cannot turn into an unintended withdrawal.
func sourceSchema[T any](ai agentguidance.AI) *jsonschema.Schema {
	schema, err := jsonschema.For[T](nil)
	if err != nil {
		panic(err)
	}
	if body := schema.Properties["body"]; body != nil {
		body.Description += themeExample
	}
	setup := schema.Properties["setup"]
	setup.Type, setup.Types = "object", nil
	connections := setup.Properties["connections"]
	connections.Type, connections.Types = "array", nil
	inference := setup.Properties["ai"]
	inference.Type, inference.Types = "object", nil
	if ai.Any() {
		var methods []string
		if ai.Complete {
			methods = append(methods, "complete()")
		}
		if ai.Decide {
			methods = append(methods, "decide()")
		}
		inference.Description = "Request viewer consent for built-in AI. Check await window.exhibit.ai.available() before using " +
			strings.Join(methods, " or ") + ". Keep other features working if declined or unavailable."
		if ai.Images {
			inference.Description += " Check available().images before accepting image input."
		}
	}
	return schema
}

type connectionsInput struct {
	ArtifactID string `json:"artifact_id,omitempty" jsonschema:"Omit to discover available services before building. Supply an owned artifact id to check links and outstanding access."`
}

// Select only the public directory and artifact access fields. In particular
// account names, identifiers, credentials and custom paths stay in Exhibit.
type connectionDirectory struct {
	Enabled   *bool `json:"enabled"`
	Providers []struct {
		ID             string   `json:"id"`
		Name           string   `json:"name"`
		Origins        []string `json:"origins"`
		Saved          bool     `json:"saved"`
		NeedsReconnect bool     `json:"needs_reconnect"`
	} `json:"providers"`
	Connections []struct {
		Provider       string   `json:"provider"`
		Origins        []string `json:"origins"`
		Status         string   `json:"status"`
		Linked         bool     `json:"linked"`
		MissingOrigins []string `json:"missing_origins"`
		RelayAllowed   bool     `json:"relay_allowed"`
	} `json:"connections"`
	PendingRequests []string     `json:"pending_requests"`
	SetupStatus     *setupStatus `json:"setup_status,omitempty"`
}

type setupStatus struct {
	NeedsReview bool `json:"needs_review"`
	Items       []struct {
		Kind     string `json:"kind"`
		Provider string `json:"provider,omitempty"`
		Origin   string `json:"origin,omitempty"`
		Status   string `json:"status"`
	} `json:"items"`
}

func (t *tools) listConnections(ctx context.Context, _ *mcp.CallToolRequest, in connectionsInput) (*mcp.CallToolResult, any, error) {
	path := "/api/agent/connections"
	if in.ArtifactID != "" {
		if _, err := artifactPath(in.ArtifactID, ""); err != nil {
			return nil, nil, err
		}
		path += "?artifact_id=" + in.ArtifactID
	}
	resp, err := t.api.Do(ctx, http.MethodGet, path, nil)
	if err != nil || resp.Status == http.StatusConflict || resp.Status >= 500 {
		// Transport errors may name an internal service address.
		return nil, nil, errors.New("Exhibit could not check connections. Retry discovery before assuming what is available")
	}
	if resp.Status == http.StatusForbidden || (resp.Status == http.StatusNotFound && in.ArtifactID == "") {
		return nil, nil, errors.New("connection discovery is unavailable with this Exhibit version or grant. Do not assume there are no connections")
	}
	if resp.Status != http.StatusOK {
		return nil, nil, refusal(http.MethodGet, path, resp)
	}
	var directory connectionDirectory
	if err := json.Unmarshal(resp.Body, &directory); err != nil || directory.Enabled == nil {
		return nil, nil, errors.New("Exhibit did not confirm connection availability")
	}
	return jsonText(directory)
}
