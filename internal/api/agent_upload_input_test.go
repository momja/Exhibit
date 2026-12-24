package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dispositionPi answers the first prompt with Pi's handled disposition (and,
// in guard-input mode, the guard extension's manifest failure signal). Later
// prompts are accepted with a started disposition and bind their marker.
func dispositionPi(t *testing.T, writes, counter, mode string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "pi")
	body := `#!/bin/sh
while IFS= read -r line; do
  case "$line" in
    *'"type":"prompt"'*)
      printf '%s\n' "$line" >> '` + writes + `'
      n=0
      [ -f '` + counter + `' ] && n=$(cat '` + counter + `')
      n=$((n+1))
      printf '%s' "$n" > '` + counter + `'
      id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
      ref=$(sed -n 's/.*"ref":"\([^"]*\)".*/\1/p' "$EXHIBIT_ATTACHMENTS_FILE" 2>/dev/null | head -n 1)
      if [ "$n" -eq 1 ]; then
        if [ '` + mode + `' = "guard-input" ]; then
          printf '{"type":"extension_ui_request","method":"notify","message":"exhibit_guard:error attachment manifest unavailable admission=%s"}\n' "$ref"
        fi
        printf '{"type":"response","id":"%s","success":true,"data":{"disposition":"handled"}}\n' "$id"
      else
        if [ -n "$ref" ]; then
          printf '{"type":"extension_ui_request","method":"notify","message":"exhibit_attachments:bound %s"}\n' "$ref"
        fi
        printf '{"type":"response","id":"%s","success":true,"data":{"disposition":"started"}}\n' "$id"
      fi
      ;;
  esac
done
`
	require.NoError(t, os.WriteFile(script, []byte(body), 0700))
	return script
}

func newDispositionAttachmentSession(t *testing.T, r *Router, artifactID, mode string) (*agent.Manager, *agent.Session, string) {
	t.Helper()
	writes := filepath.Join(t.TempDir(), "prompts")
	counter := filepath.Join(t.TempDir(), "count")
	script := dispositionPi(t, writes, counter, mode)
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: script, WorkRoot: t.TempDir(), Credentials: creds}, r.cfg.Store)
	require.NoError(t, err)
	session, err := mgr.Create(context.Background(), agent.CreateOpts{
		OwnerID: defaultOwnerID, ArtifactID: artifactID, Provider: "anthropic", APIKey: "test",
	})
	require.NoError(t, err)
	r.cfg.Agent = mgr
	r.cfg.AgentCredentials = creds
	t.Cleanup(func() { mgr.Close(defaultOwnerID, session.ID) })
	return mgr, session, writes
}

func TestAgentPromptHandledInputReturns422AndRetrySucceeds(t *testing.T) {
	for _, mode := range []string{"handled", "guard-input"} {
		t.Run(mode, func(t *testing.T) {
			r, _ := newTestRouterWithBlobDir(t)
			r.cfg.ModifyAttachmentsEnabled = true
			ctx := context.Background()
			id := createArtifact(t, r, map[string]any{"title": "Handled input", "body": "<html><body>x</body></html>"})
			_, session, writes := newDispositionAttachmentSession(t, r, id, mode)
			path := "/api/agent/sessions/" + session.ID + "/prompt?idle_only=1&stream_id=" + session.StreamID
			request := map[string]any{"message": "attach a file", "submission_id": "handled-1", "attachment_revision": 0}
			files := []agentUploadTestFile{{name: "handled.txt", contentType: "text/plain", data: []byte("HANDLED_PRIVATE_MARKER")}}

			w := doAgentUploadMultipart(t, r, path, request, files)
			require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
			var refusal struct {
				Error string `json:"error"`
				Code  string `json:"code"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &refusal))
			assert.Equal(t, "attachment_input_unavailable", refusal.Code)
			assert.Equal(t, messages.Text(messages.EnglishUS, "server.api.agentUpload.attachmentInputUnavailable"), refusal.Error)
			assert.NotEqual(t, messages.Text(messages.EnglishUS, "server.api.agentUpload.attachmentGuardRefused"), refusal.Error,
				"a pre-acceptance input failure must be distinct from a usage-policy refusal")
			assert.NotContains(t, w.Body.String(), "HANDLED_PRIVATE_MARKER")
			assert.NotContains(t, w.Body.String(), "exhibit_guard_blocked")
			assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"))
			assert.False(t, session.PromptBlockedByGuardrail())

			rows, err := r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
			require.NoError(t, err)
			assert.Empty(t, rows, "a handled input releases the request's staged rows")
			assert.Empty(t, session.ActiveAttachments().Attachments)
			assert.Zero(t, session.ActiveAttachments().AttachmentRevision)

			// The exact same submission retries cleanly: no phantom turn was
			// accepted, and the retry's staged file binds once.
			w = doAgentUploadMultipart(t, r, path, request, files)
			require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
			assert.Empty(t, w.Header().Get("X-Exhibit-Submission-Replayed"))
			var accepted struct {
				Accepted bool   `json:"accepted"`
				TurnID   string `json:"turn_id"`
			}
			require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
			assert.True(t, accepted.Accepted)
			assert.NotEmpty(t, accepted.TurnID)
			assert.Equal(t, 2, len(promptLines(t, writes)), "both attempts reached Pi; only the retry was accepted")
			rows, err = r.cfg.Store.ListAttachments(ctx, defaultOwnerID, id, session.ID)
			require.NoError(t, err)
			assert.Len(t, rows, 1)
			active := session.ActiveAttachments()
			require.Len(t, active.Attachments, 1)
			assert.Equal(t, "handled.txt", active.Attachments[0].Name)
		})
	}
}

func TestAgentPromptPlainHandledInputReturns422AndRetries(t *testing.T) {
	r, _ := newTestRouterWithBlobDir(t)
	id := createArtifact(t, r, map[string]any{"title": "Plain handled", "body": "<html><body>x</body></html>"})
	_, session, writes := newDispositionAttachmentSession(t, r, id, "handled")
	path := "/api/agent/sessions/" + session.ID + "/prompt"

	w := doJSON(t, r, http.MethodPost, path, map[string]any{"message": "first plain prompt"})
	require.Equal(t, http.StatusUnprocessableEntity, w.Code, w.Body.String())
	var refusal struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &refusal))
	assert.Equal(t, messages.Text(messages.EnglishUS, "server.api.agent.promptInputUnavailable"), refusal.Error)
	assert.Empty(t, refusal.Code)
	assert.False(t, session.PromptBlockedByGuardrail())
	assert.Equal(t, 1, len(promptLines(t, writes)))

	w = doJSON(t, r, http.MethodPost, path, map[string]any{"message": "fresh plain prompt"})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	var accepted struct {
		Accepted bool `json:"accepted"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &accepted))
	assert.True(t, accepted.Accepted)
	assert.Equal(t, 2, len(promptLines(t, writes)))
}
