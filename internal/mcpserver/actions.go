package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type actionInput struct {
	artifactInput
	Name        string         `json:"name" jsonschema:"the declared action name"`
	Version     string         `json:"version" jsonschema:"opaque action version returned by list_actions"`
	Revision    int64          `json:"revision" jsonschema:"saved data revision returned by list_actions"`
	OperationID string         `json:"operation_id" jsonschema:"fresh ID from list_actions. Reuse only for the identical request after a lost response"`
	Arguments   map[string]any `json:"arguments" jsonschema:"inputs matching the action parameters"`
}

func (t *tools) listActions(ctx context.Context, _ *mcp.CallToolRequest, in artifactInput) (*mcp.CallToolResult, any, error) {
	return t.actions(ctx, in.ArtifactID, http.MethodGet, nil)
}

func (t *tools) callAction(ctx context.Context, _ *mcp.CallToolRequest, in actionInput) (*mcp.CallToolResult, any, error) {
	return t.actions(ctx, in.ArtifactID, http.MethodPost, map[string]any{
		"name": in.Name, "arguments": in.Arguments, "version": in.Version, "revision": in.Revision, "operation_id": in.OperationID,
	})
}

// Preserve the API's machine-readable failure, including both revisions.
// A state conflict must never be rewritten as a source editing instruction.
func (t *tools) actions(ctx context.Context, id, method string, body any) (*mcp.CallToolResult, any, error) {
	path, err := artifactPath(id, "/actions")
	if err != nil {
		return nil, nil, err
	}
	resp, err := t.api.Do(ctx, method, path, body)
	if err != nil {
		return nil, nil, err
	}
	var data map[string]any
	failed := resp.Status != http.StatusOK
	// A private-data refusal is an instruction, not an action result.
	if json.Unmarshal(resp.Body, &data) != nil || data == nil || (failed && (data["code"] == nil || data["code"] == agentStatePrivateCode)) {
		if failed {
			return nil, nil, refusal(method, path, resp)
		}
		return nil, nil, errors.New("action response unavailable; check the saved data before retrying")
	}
	if !failed && method == http.MethodPost && data["committed"] != true {
		return nil, nil, errors.New("action not confirmed; check the saved data before retrying")
	}
	result := text(string(resp.Body))
	result.IsError = failed
	result.StructuredContent = data
	return result, nil, nil
}
