package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/momja/Jigsmith/internal/agentguidance"
	"github.com/momja/Jigsmith/internal/mcpapi"
)

// Omitted setup and an explicit {} have different meanings on an unchanged
// body. Pass the declaration through with the source, never as a second write.
type setupInput struct {
	Setup *mcpapi.Manifest `json:"setup,omitempty" jsonschema:"Entire desired set of requests for the owner to review in Jigsmith. Carry still-needed items on every source change. Omission on a changed body retires previous suggestions. {} withdraws them. Neither affects existing grants."`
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
		inference.Description = "Request viewer consent for built-in AI. Check await window.jigsmith.ai.available() before using " +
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
		return nil, nil, errors.New("Jigsmith could not check connections. Retry discovery before assuming what is available")
	}
	if resp.Status == http.StatusForbidden || (resp.Status == http.StatusNotFound && in.ArtifactID == "") {
		return nil, nil, errors.New("connection discovery is unavailable with this Jigsmith version or grant. Do not assume there are no connections")
	}
	if resp.Status != http.StatusOK {
		return nil, nil, refusal(http.MethodGet, path, resp)
	}
	var directory mcpapi.Directory
	if err := json.Unmarshal(resp.Body, &directory); err != nil || directory.Enabled == nil {
		return nil, nil, errors.New("Jigsmith did not confirm connection availability")
	}
	return jsonText(directory)
}
