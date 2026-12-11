package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The action tools' error surface (mct-ioe4). A refusal is a decision — the
// command did not land — but a failure to answer at all is not, and the caller
// is left holding a request it cannot safely repeat unless it knows the id it
// sent. These pin that: the id travels in the message, so the next attempt is a
// replay instead of a second change.

type stubAPI struct {
	resp *Response
	err  error
	sent map[string]any
}

func (s *stubAPI) Do(_ context.Context, _, _ string, body any) (*Response, error) {
	if raw, ok := body.(map[string]any); ok {
		s.sent = raw
	}
	if s.err != nil {
		return nil, s.err
	}
	return s.resp, nil
}

func stubTools(api API) *tools {
	return &tools{api: api, artifacts: make(map[string]*artifactRevisions)}
}

func TestCallActionNamesTheOperationIDWhenTheOutcomeIsUnknown(t *testing.T) {
	const artifactID = "b7f0f0f0-0000-4000-8000-000000000000"
	for _, tc := range []struct {
		name string
		want string
		api  *stubAPI
	}{
		{
			name: "no answer at all",
			want: "nothing confirms whether it was saved",
			api: &stubAPI{err: errors.New("no response from Exhibit (dial tcp: connection refused); " +
				"nothing confirms whether it was saved, so read it back before assuming either way")},
		},
		{
			name: "a server that failed mid-request",
			want: "may or may not have been saved",
			api:  &stubAPI{resp: &Response{Status: http.StatusServiceUnavailable, Body: []byte("upstream unavailable")}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := stubTools(tc.api).callAction(context.Background(), nil, callActionInput{
				artifactInput: artifactInput{ArtifactID: artifactID},
				Name:          "log_run",
				Args:          map[string]any{"distance": 5},
			})
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			sentID, _ := tc.api.sent["operation_id"].(string)
			require.Regexp(t, `^op-`, sentID)
			assert.Contains(t, err.Error(), "operation_id: "+sentID,
				"the id that was sent is the one the caller is told to re-send")
		})
	}
}

// A caller that names its own id keeps it: the id in the message is the one
// whose receipt the next attempt will match.
func TestCallActionKeepsASuppliedOperationID(t *testing.T) {
	api := &stubAPI{resp: &Response{Status: http.StatusOK, Body: []byte(`{
		"action": "log_run", "action_version": 2, "operation_id": "op-supplied",
		"revision": "7", "replayed": true, "retired": false, "result": {"run": {"id": "op-supplied"}}
	}`)}}
	result, _, err := stubTools(api).callAction(context.Background(), nil, callActionInput{
		artifactInput: artifactInput{ArtifactID: "b7f0f0f0-0000-4000-8000-000000000000"},
		Name:          "log_run",
		OperationID:   "op-supplied",
	})
	require.NoError(t, err)
	assert.Equal(t, "op-supplied", api.sent["operation_id"])
	content, ok := result.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	assert.Contains(t, content.Text, "already been applied")
}

// The refusal the API's own codes carry is preserved: a reused id, a version
// that moved on, and a command that landed in the meantime each name their own
// recovery, because the wrong one sends the agent round the same loop.
func TestActionRefusalsNameTheirRecovery(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		want   string
	}{
		{http.StatusConflict, "operation_reused", "without operation_id"},
		{http.StatusConflict, "action_version_changed", "version it reports"},
		{http.StatusConflict, "state_conflict", "Call log_run again"},
		{http.StatusConflict, "source_conflict", "get_artifact"},
		{http.StatusUnprocessableEntity, "invalid_args", "Nothing was saved"},
	} {
		body, err := json.Marshal(apiError{Code: tc.code, Error: "refused"})
		require.NoError(t, err)
		refusal := actionRefusal("/api/artifacts/x/actions", "log_run", "op-1", &Response{Status: tc.status, Body: body})
		assert.Contains(t, refusal.Error(), tc.want, tc.code)
	}
}
