package agent

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/store"
)

// Exercise the materialized extension through Pi's actual tool protocol.
// An HTTP error that only reached the UI would leave the model guessing.
func TestRealPiHostedActionConflict(t *testing.T) {
	pi, err := exec.LookPath("pi")
	if err != nil {
		t.Skip("pi is not installed")
	}
	m := newLimitedManager(t)
	m.cfg.PiBin = pi
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/artifacts/artifact/actions":
			calls.Add(1)
			assert.Equal(t, "POST", r.Method)
			var body struct {
				Arguments map[string]any `json:"arguments"`
			}
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
			assert.Equal(t, float64(5), body.Arguments["miles"])
			w.WriteHeader(409)
			fmt.Fprint(w, `{"code":"state_conflict","committed":false,"expected_revision":4,"current_revision":5}`)
		case "/api/artifacts/artifact/assets":
			fmt.Fprint(w, `{"assets":[]}`)
		default:
			fmt.Fprint(w, `{"id":"artifact","title":"Title","source_revision":"r1","body":"<p>Tracker</p>"}`)
		}
	}))
	defer api.Close()
	result := make(chan string, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
			Messages []struct {
				Role    string          `json:"role"`
				Content json.RawMessage `json:"content"`
				ToolID  string          `json:"tool_call_id"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		var names []string
		for _, tool := range req.Tools {
			names = append(names, tool.Function.Name)
		}
		assert.Contains(t, names, "call_action")
		assert.Contains(t, names, "list_actions")
		assert.NotContains(t, names, "set_state")
		assert.NotContains(t, names, "delete_state")
		w.Header().Set("Content-Type", "text/event-stream")
		for _, msg := range req.Messages {
			if msg.Role == "tool" && msg.ToolID == "call_run" {
				select {
				case result <- string(msg.Content):
				default:
				}
				fmt.Fprint(w, `data: {"id":"reply","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","content":"The data changed."},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n")
				return
			}
		}
		fmt.Fprint(w, `data: {"id":"call","object":"chat.completion.chunk","choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_run","type":"function","function":{"name":"call_action","arguments":"{\"name\":\"log_run\",\"arguments\":{\"miles\":5},\"operation_id\":\"first\",\"revision\":4,\"version\":\"v\"}"}}]},"finish_reason":null}]}

data: {"id":"call","object":"chat.completion.chunk","choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: [DONE]

`)
	}))
	defer provider.Close()
	m.cfg.APIBaseURL, m.cfg.MockLLMURL = api.URL, provider.URL
	require.NoError(t, m.st.(*store.SQLiteStore).PutArtifact(t.Context(), &store.Artifact{ID: "artifact", OwnerID: 7, Title: "Tracker", SourceBlobID: "body", Tier: 1}))
	s, err := m.Create(t.Context(), CreateOpts{OwnerID: 7, ArtifactID: "artifact", Provider: "exhibit-mock", Model: "exhibit-mock-1", APIKey: "test", HostedActions: true})
	require.NoError(t, err)
	require.NoError(t, s.Prompt(t.Context(), "Log five miles", nil, nil, "", nil))
	select {
	case raw := <-result:
		text := strings.ReplaceAll(raw, `\"`, `"`)
		for _, field := range []string{"state_conflict", `"committed":false`, `"expected_revision":4`, `"current_revision":5`} {
			assert.Contains(t, text, field)
		}
		require.EqualValues(t, 1, calls.Load())
	case <-time.After(30 * time.Second):
		t.Fatalf("Pi did not report the tool result to the model after %d calls", calls.Load())
	}
}
