package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Artifact actions on the MCP surface (mct-ioe4).
//
// A portable artifact declares the changes its saved data accepts, and the
// handler behind each declaration is the same code a person's button runs. These
// tools are how an agent reaches that code: discovery lists the declarations and
// their argument schemas, and a call runs one and commits what it returned. The
// raw state write these replace is not on this surface at all — this connection
// has never been able to write state keys, and a portable artifact refuses an
// unconditional write anyway.

type actionDiscovery struct {
	StateKey       string `json:"state_key"`
	SourceRevision string `json:"source_revision"`
	Actions        []struct {
		Name        string          `json:"name"`
		Title       string          `json:"title"`
		Description string          `json:"description"`
		Version     int             `json:"version"`
		Retry       string          `json:"retry"`
		Input       json.RawMessage `json:"input"`
		Result      json.RawMessage `json:"result"`
	} `json:"actions"`
}

type callActionInput struct {
	artifactInput
	Name string         `json:"name" jsonschema:"an action name from list_actions"`
	Args map[string]any `json:"args,omitempty" jsonschema:"the action's arguments, matching the action's input schema; omit when it takes none"`
	// OperationID is the retry key. The tool mints one when omitted and reports
	// it, so a caller whose answer was lost can re-send the same command.
	OperationID string `json:"operation_id,omitempty" jsonschema:"the command's stable id; reuse it to re-send a command whose outcome is unknown"`
	Date        string `json:"date,omitempty" jsonschema:"the day the change applies to (YYYY-MM-DD); omit for the artifact's default (usually today)"`
	Version     int    `json:"version,omitempty" jsonschema:"the action's version from list_actions, to pin the declaration this call was written against"`
}

type actionCallResult struct {
	Action        string          `json:"action"`
	ActionVersion int             `json:"action_version"`
	OperationID   string          `json:"operation_id"`
	Revision      string          `json:"revision"`
	Replayed      bool            `json:"replayed"`
	Retired       bool            `json:"retired"`
	Result        json.RawMessage `json:"result"`
}

func (t *tools) listActions(ctx context.Context, _ *mcp.CallToolRequest, in artifactInput) (*mcp.CallToolResult, any, error) {
	path, err := artifactPath(in.ArtifactID, "/actions")
	if err != nil {
		return nil, nil, err
	}
	var view actionDiscovery
	if err := t.call(ctx, http.MethodGet, path, nil, &view); err != nil {
		return nil, nil, err
	}
	return text(formatActionDiscovery(view)), nil, nil
}

// formatActionDiscovery renders the declarations as blocks rather than one JSON
// blob: the schemas are what the agent copies arguments from, and a block per
// action keeps a long description readable.
func formatActionDiscovery(view actionDiscovery) string {
	if len(view.Actions) == 0 {
		return "This artifact declares no actions, so there is no way for an agent to change its saved data. " +
			"Its own UI may still save data. If the user asks for a change the artifact cannot do, say so; " +
			"with their agreement, add an action to its manifest and a handler to its script, then call it."
	}
	blocks := make([]string, 0, len(view.Actions))
	for _, action := range view.Actions {
		input := "{}"
		if len(action.Input) > 0 {
			input = string(action.Input)
		}
		blocks = append(blocks, fmt.Sprintf(
			"--- action: %s ---\ntitle: %s\nversion: %d\nretry: %s\ndescription: %s\ninput: %s",
			action.Name, action.Title, action.Version, action.Retry, action.Description, input))
	}
	return "Actions this artifact declares for changing its saved data (call one with call_action):\n\n" +
		strings.Join(blocks, "\n\n")
}

func (t *tools) callAction(ctx context.Context, _ *mcp.CallToolRequest, in callActionInput) (*mcp.CallToolResult, any, error) {
	path, err := artifactPath(in.ArtifactID, "/actions")
	if err != nil {
		return nil, nil, err
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return nil, nil, errors.New("name is required: call list_actions to see the actions this artifact declares")
	}
	operationID := in.OperationID
	if operationID == "" {
		operationID = "op-" + uuid.NewString()
	}
	body := map[string]any{"name": name, "operation_id": operationID}
	if len(in.Args) > 0 {
		body["args"] = in.Args
	}
	if in.Date != "" {
		body["date"] = in.Date
	}
	if in.Version != 0 {
		body["version"] = in.Version
	}
	resp, err := t.api.Do(ctx, http.MethodPost, path, body)
	if err != nil {
		// No answer at all, so nothing here can say whether the command landed.
		// The id is the one thing that makes the next attempt safe, so it rides
		// in the error: a caller that re-sends with it makes an applied command
		// replay instead of applying it twice.
		return nil, nil, fmt.Errorf("%v\noperation_id: %s — re-send with that id: if the command landed, "+
			"it answers with the original result instead of running again", err, operationID)
	}
	if resp.Status != http.StatusOK {
		return nil, nil, actionRefusal(path, name, operationID, resp)
	}
	var result actionCallResult
	if err := json.Unmarshal(resp.Body, &result); err != nil {
		return nil, nil, fmt.Errorf("Exhibit returned an action result that is not JSON: %v", err)
	}
	msg := fmt.Sprintf("Ran %s. Saved at revision %s", name, result.Revision)
	if result.Replayed {
		msg += " (this command had already been applied, so nothing was applied again)"
	} else if result.Retired {
		msg += " (this command had already been applied; its original result is no longer retained)"
	}
	if len(result.Result) > 0 && string(result.Result) != "null" {
		msg += ".\nresult: " + truncate(string(result.Result), 4000)
	}
	msg += fmt.Sprintf("\noperation_id: %s", result.OperationID)
	if result.Replayed || result.Retired {
		msg += " (a re-send with this id is a no-op)"
	}
	return text(msg), nil, nil
}

// actionRefusal turns an action call's refusal into what the agent should do
// next. The API's codes distinguish the recoveries — retry the same command,
// re-read the source, correct the arguments, or tell the person — and a single
// "it failed" would lose that.
func actionRefusal(path, name, operationID string, resp *Response) error {
	var body apiError
	_ = json.Unmarshal(resp.Body, &body)
	switch resp.Status {
	case http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		// A server-side failure is not a decision about the command: it may have
		// committed before the failure. Say so, and name the id that makes the
		// retry a no-op rather than a second change.
		return fmt.Errorf("%s may or may not have been saved: Exhibit answered %d. "+
			"Re-send it with operation_id: %s — if it landed, that answers with the original "+
			"result instead of running again", name, resp.Status, operationID)
	case http.StatusUnprocessableEntity:
		switch body.Code {
		case "not_exposed", "unknown_action":
			return fmt.Errorf("%q is not an action this artifact offers to agents (%s). "+
				"Call list_actions to see the ones it does; nothing was saved", name, firstNonEmpty(body.Code, "unknown_action"))
		}
		message := firstNonEmpty(body.Error, "the artifact refused the change")
		if body.Code == "invalid_args" {
			return fmt.Errorf("%s was not applied: %s Nothing was saved. Correct the arguments and call again", name, message)
		}
		return fmt.Errorf("%s was not applied: %s Nothing was saved", name, message)
	case http.StatusConflict:
		switch body.Code {
		case "state_conflict":
			return fmt.Errorf("the artifact's saved data changed while %s was running, so nothing was saved. "+
				"Call %s again", name, name)
		case "source_conflict":
			return fmt.Errorf("the artifact's code changed while %s was running, so nothing was saved. "+
				"Read it with get_artifact, then call the action again", name)
		case "operation_reused":
			return fmt.Errorf("that operation id was already used for a different change, so nothing was saved. "+
				"Call %s again without operation_id", name)
		case "action_version_changed":
			return fmt.Errorf("the version you pinned is not the one this artifact declares now, so nothing was saved. "+
				"Call list_actions, then call %s again with the version it reports", name)
		default:
			return fmt.Errorf("this artifact does not accept actions: %s. Its saved data cannot be changed by an agent; "+
				"tell the user", firstNonEmpty(body.Error, "it is not a portable artifact"))
		}
	}
	return refusal(http.MethodPost, path, resp)
}
