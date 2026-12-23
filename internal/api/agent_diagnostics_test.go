package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/stretchr/testify/require"
)

func TestDiagnosticsRequireTheExactLiveModifyGrant(t *testing.T) {
	r, reg := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Counter", "body": counterBody})
	path := "/api/artifacts/" + id + "/agent-diagnostics"
	g, err := reg.Issue(1, id, "not-live")
	require.NoError(t, err)
	require.True(t, agentScopeAllows(g.Scope(), "GET", path))
	require.False(t, agentScopeAllows(g.Scope(), "GET", "/api/artifacts/other/agent-diagnostics"))
	require.False(t, agentScopeAllows(g.Scope(), "POST", path))
	require.False(t, agentScopeAllows(g.Scope(), "POST", "/api/agent/sessions/not-live/diagnostics"))
	require.Equal(t, http.StatusForbidden, doWithToken(t, r, "GET", path, g.Token(), nil).Code)
	require.Equal(t, http.StatusForbidden, doJSON(t, r, "GET", path, nil).Code)
	require.False(t, agentScopeAllows(agentscope.Persisted(1, "mcp", "").Scope(), "GET", path))
	for _, tc := range []struct{ document, device string }{
		{agentscope.Gallery, ""}, {agentscope.Home, ""}, {agentscope.ThemeSource, ""}, {"", "phone"},
	} {
		grant, err := reg.IssueSession(1, id, "no-preview", tc.document, tc.device)
		require.NoError(t, err)
		require.False(t, agentScopeAllows(grant.Scope(), "GET", path))
	}
}

// Run the next action after the default commits but before the handler
// has notified the session. Nesting two saves fixes their ordering without
// relying on the scheduler.
type privacyCommitStore struct {
	Store
	afterCommit func(private bool)
}

func (s *privacyCommitStore) UpdateArtifact(ctx context.Context, ownerID int64, id string, updates map[string]any) error {
	err := s.Store.UpdateArtifact(ctx, ownerID, id, updates)
	if private, ok := updates["agent_state_private"].(bool); ok && err == nil && s.afterCommit != nil {
		s.afterCommit(private)
	}
	return err
}

// Call the actual extension through Pi. Answer its request as the browser
// would, then turn Private on between the next request and the reply.
func TestDiagnosticsBoundToTurnAndPrivacy(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	commits := &privacyCommitStore{Store: r.cfg.Store}
	r.cfg.Store = commits
	id := createArtifact(t, r, map[string]any{"title": "Counter", "body": counterBody})
	session := startSessionFor(t, r, id)
	defer closeAndWait(t, r, session)
	s := r.cfg.Agent.Get(defaultOwnerID, session)
	events, unsubscribe, _ := s.Subscribe()
	defer unsubscribe()
	path := "/api/agent/sessions/" + session
	ask := func() string {
		t.Helper()
		w := doJSON(t, r, "POST", path+"/prompt", map[string]string{"message": "Check preview diagnostics"})
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
		var event struct {
			Type      string `json:"type"`
			RequestID string `json:"request_id"`
		}
		awaitEvent(t, events, func(line string) bool {
			return json.Unmarshal([]byte(line), &event) == nil &&
				(event.Type == "jigsmith_diagnostics_requested" || event.Type == "agent_settled")
		}, "a preview query")
		require.Equal(t, "jigsmith_diagnostics_requested", event.Type)
		require.NotEmpty(t, event.RequestID)
		return event.RequestID
	}
	channel := r.tokens.ArtifactChannel(id, defaultOwnerID)
	send := func(stream, viewer, request, preview string) int {
		t.Helper()
		body := `{"request_id":"` + request + `","preview":` + preview + `}`
		req := httptest.NewRequest("POST", path+"/diagnostics?stream_id="+stream, strings.NewReader(body))
		req.Header.Set("Authorization", authHeader())
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Jigsmith-State-Channel", viewer)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	const snapshot = `{"version":1,"events":[{"kind":"error","detail":"TypeError","line":731,"count":1}]}`
	request := ask()
	require.Equal(t, http.StatusForbidden, send("other", channel, request, snapshot))
	require.Equal(t, http.StatusForbidden, send(s.StreamID, "other", request, snapshot))
	require.Equal(t, http.StatusNotFound, send(s.StreamID, channel, "late", snapshot))
	require.Equal(t, http.StatusBadRequest, send(s.StreamID, channel, request, strings.Replace(snapshot, "TypeError", privateSecret, 1)))
	require.Equal(t, http.StatusBadRequest, send(s.StreamID, channel, request, `{"version":1,"events":[],"secret":"private"}`))
	require.Equal(t, http.StatusRequestEntityTooLarge, send(s.StreamID, channel, request, strings.Repeat(" ", 8192)+snapshot))
	require.Equal(t, http.StatusNoContent, send(s.StreamID, channel, request, snapshot))
	require.Equal(t, http.StatusNotFound, send(s.StreamID, channel, request, snapshot))
	settles(t, events, 1)
	tools := h.llm.messagesInRole("tool")
	require.Contains(t, tools[len(tools)-1], `"line":731`)
	require.NotContains(t, strings.Join(h.llm.messagesInRole("user"), ""), "731")
	require.NotContains(t, strings.Join(tools, ""), privateSecret)

	// Neither notice has run when the reply arrives. The saved default
	// already looks shared again and the page still has its original cutoff.
	crossed := ask()
	save := func(private bool) {
		t.Helper()
		w := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]bool{"agent_state_private": private})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	commits.afterCommit = func(private bool) {
		if private {
			save(false)
			return
		}
		require.Equal(t, http.StatusNoContent, send(s.StreamID, channel, crossed, strings.Replace(snapshot, "731", "9427", 1)))
		settles(t, events, 1)
	}
	save(true)
	tools = h.llm.messagesInRole("tool")
	require.NotContains(t, strings.Join(tools, ""), `"line":9427`)
	require.Contains(t, tools[len(tools)-1], "No diagnostics were read")

	next := ask()
	require.NotEqual(t, request, next)
	setConversationPrivate(t, r, session, true)
	require.Equal(t, http.StatusForbidden, send(s.StreamID, channel, next, snapshot))
	settles(t, events, 1)
	tools = h.llm.messagesInRole("tool")
	require.Contains(t, tools[len(tools)-1], "Private mode blocks preview diagnostics")
	require.NotContains(t, tools[len(tools)-1], "731")
	kept := keptConversation(t, r, id, session, 3)
	require.NotContains(t, kept.SessionFile, privateSecret)
	require.NotContains(t, strings.ReplaceAll(kept.SessionFile, `\`, ""), `"line":9427`)
}
