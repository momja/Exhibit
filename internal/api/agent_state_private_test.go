package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Exh-uf6a: the owner can keep an artifact's saved data private from agents,
// as the artifact's default or for one Modify conversation. The API refuses
// state and hosted actions to the agent's credential; nothing an agent can
// send changes either choice.

const privateSecret = "hunter2-private-secret"

func savePrivateSecret(t *testing.T, r *Router, id string) {
	t.Helper()
	w := doJSON(t, r, "PUT", "/api/artifacts/"+id+"/state", map[string]any{"key": "secret", "value": privateSecret})
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
}

func setArtifactStatePrivate(t *testing.T, r *Router, id string, private bool) {
	t.Helper()
	require.NoError(t, r.cfg.Store.UpdateArtifact(context.Background(), defaultOwnerID, id, map[string]any{"agent_state_private": private}))
}

func artifactStatePrivate(t *testing.T, r *Router, id string) bool {
	t.Helper()
	a, err := r.cfg.Store.GetArtifact(context.Background(), defaultOwnerID, id)
	require.NoError(t, err)
	return a.AgentStatePrivate
}

func assertStatePrivateRefusal(t *testing.T, w *httptest.ResponseRecorder, what string) {
	t.Helper()
	require.Equal(t, http.StatusForbidden, w.Code, what+": "+w.Body.String())
	var refusal struct {
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &refusal), what)
	assert.Equal(t, agentStatePrivateCode, refusal.Code, what)
	assert.Contains(t, refusal.Error, "private", what)
	assert.NotContains(t, w.Body.String(), privateSecret, what)
}

// The default is the owner's to set, from Exhibit's own page: a strict
// boolean, refused to a cross-site request and to every agent credential.
func TestPatchAgentStatePrivate(t *testing.T) {
	r, reg := newScopedTestRouter(t)
	r.cfg.MCPURL = "https://agents.example.test/mcp"
	id := createArtifact(t, r, map[string]any{"title": "Journal", "body": "<html><body>j</body></html>"})
	patch := func(body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPatch, "/api/artifacts/"+id, strings.NewReader(body))
		req.Header.Set("Authorization", authHeader())
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	w := patch(`{"agent_state_private":"yes"}`, nil)
	assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	w = patch(`{"agent_state_private":true}`, map[string]string{"Origin": "https://render.example.test", "Sec-Fetch-Site": "same-site"})
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
	assert.False(t, artifactStatePrivate(t, r, id))

	w = patch(`{"agent_state_private":true}`, map[string]string{"Sec-Fetch-Site": "same-origin"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"agent_state_private":true`)
	assert.True(t, artifactStatePrivate(t, r, id))

	pi, err := reg.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)
	library := issueAgentGrant(t, r, "agent")
	for name, token := range map[string]string{"pi": pi.Token(), "library": library.Token} {
		w = doWithToken(t, r, "PATCH", "/api/artifacts/"+id, token, map[string]any{"agent_state_private": false})
		assert.Equal(t, http.StatusBadRequest, w.Code, name+": "+w.Body.String())
		assert.True(t, artifactStatePrivate(t, r, id), name+" cannot clear it")
	}
}

// With the default set, every kind of agent credential is refused the saved
// data and the actions on it — the built-in conversation that made no choice,
// a connected agent and a background widget job — while the owner's own page
// and the rest of the artifact stay reachable.
func TestPrivateArtifactKeepsSavedDataFromEveryAgent(t *testing.T) {
	r, reg := newScopedTestRouter(t)
	r.cfg.MCPURL = "https://agents.example.test/mcp"
	id := createArtifact(t, r, map[string]any{"title": "Journal", "body": "<html><body>j</body></html>"})
	savePrivateSecret(t, r, id)
	setArtifactStatePrivate(t, r, id, true)

	pi, err := reg.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)
	widget, err := reg.IssueDocument(defaultOwnerID, id, "", agentscope.Gallery)
	require.NoError(t, err)
	library := issueAgentGrant(t, r, "agent")

	state := "/api/artifacts/" + id + "/state"
	actions := "/api/artifacts/" + id + "/actions"
	for name, token := range map[string]string{"pi": pi.Token(), "widget job": widget.Token(), "library": library.Token} {
		assertStatePrivateRefusal(t, doWithToken(t, r, "GET", state, token, nil), name+" GET state")
		w := doWithToken(t, r, "GET", "/api/artifacts/"+id+"?body=true", token, nil)
		assert.Equal(t, http.StatusOK, w.Code, name+" still reads the source")
	}
	assertStatePrivateRefusal(t, doWithToken(t, r, "PUT", state, pi.Token(), map[string]any{"key": "secret", "value": "x"}), "pi PUT state")
	assertStatePrivateRefusal(t, doWithToken(t, r, "DELETE", state+"?key=secret", pi.Token(), nil), "pi DELETE key")
	assertStatePrivateRefusal(t, doWithToken(t, r, "DELETE", state, pi.Token(), nil), "pi DELETE all")
	for name, token := range map[string]string{"pi": pi.Token(), "library": library.Token} {
		assertStatePrivateRefusal(t, doWithToken(t, r, "GET", actions, token, nil), name+" GET actions")
		assertStatePrivateRefusal(t, doWithToken(t, r, "POST", actions, token, map[string]any{"name": "reset"}), name+" POST actions")
	}

	w := doJSON(t, r, "GET", state, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), privateSecret, "the owner's page still has the data, untouched")
}

// A conversation's own choice wins over the default in both directions,
// because the owner is the one making it; without one, the default decides.
func TestConversationChoiceOverridesTheArtifactDefault(t *testing.T) {
	r, reg := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Journal", "body": "<html><body>j</body></html>"})
	savePrivateSecret(t, r, id)
	state := "/api/artifacts/" + id + "/state"

	grant, err := reg.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)
	w := doWithToken(t, r, "GET", state, grant.Token(), nil)
	require.Equal(t, http.StatusOK, w.Code, "not private by default")

	grant.SetStatePrivate(true)
	assertStatePrivateRefusal(t, doWithToken(t, r, "GET", state, grant.Token(), nil), "private conversation")

	setArtifactStatePrivate(t, r, id, true)
	grant.SetStatePrivate(false)
	w = doWithToken(t, r, "GET", state, grant.Token(), nil)
	require.Equal(t, http.StatusOK, w.Code, "the conversation turned it off for itself")
	assert.Contains(t, w.Body.String(), privateSecret)

	other, err := reg.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)
	assertStatePrivateRefusal(t, doWithToken(t, r, "GET", state, other.Token(), nil), "another conversation keeps the default")
}

// The toggle's route is outside every agent credential's reach, so a session
// cannot turn its own privacy off.
func TestAgentCredentialCannotChangeConversationPrivacy(t *testing.T) {
	r, reg := newScopedTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Journal", "body": "<html><body>j</body></html>"})
	grant, err := reg.Issue(defaultOwnerID, id, "session-1")
	require.NoError(t, err)
	w := doWithToken(t, r, "PUT", "/api/agent/sessions/session-1/privacy", grant.Token(), map[string]any{"private_state": false})
	assert.Equal(t, http.StatusForbidden, w.Code, w.Body.String())
}

func TestSavedDataRouteNamesStateAndActionsOnly(t *testing.T) {
	for path, want := range map[string]string{
		"/api/artifacts/a1/state":       "a1",
		"/api/artifacts/a1/actions":     "a1",
		"/api/artifacts/a%2D1/state":    "a-1",
		"/api/artifacts/a1/state/extra": "",
		"/api/artifacts/a1":             "",
		"/api/artifacts/a1/widget":      "",
		"/api/artifacts/a1/stateful":    "",
		"/api/artifactsx/a1/state":      "",
		"/api/agent/credential":         "",
	} {
		got, ok := savedDataRoute(path)
		assert.Equal(t, want != "", ok, path)
		assert.Equal(t, want, got, path)
	}
}

// End to end with a real Pi subprocess: a private turn's get_state comes back
// to the model as the refusal, never the value; turning it off mid-conversation
// gives the next read the data; and a private write changes nothing.
func TestPrivateConversationKeepsSavedDataFromTheModel(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	id := createArtifact(t, r, map[string]any{"title": "Counter", "body": counterBody})
	savePrivateSecret(t, r, id)
	session := startSessionFor(t, r, id)

	// One subscription for the whole test: a new one would replay the earlier
	// turns' settlements and stop waiting too soon.
	events, unsubscribe, _ := r.cfg.Agent.Get(defaultOwnerID, session).Subscribe()
	defer unsubscribe()
	// Each admitted prompt reports what its turn is held to, and so does a
	// fresh ticket, which is how a page joining the conversation learns it.
	reported := func(w *httptest.ResponseRecorder) bool {
		t.Helper()
		var got struct {
			PrivateState *bool `json:"private_state"`
		}
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got), w.Body.String())
		require.NotNil(t, got.PrivateState, w.Body.String())
		return *got.PrivateState
	}
	send := func(body map[string]any, wantPrivate bool) {
		t.Helper()
		w := doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/prompt", body)
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
		assert.Equal(t, wantPrivate, reported(w), "the prompt reports its turn's privacy")
		settles(t, events, 1)
	}
	ticket := func() bool {
		t.Helper()
		w := doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/ticket", nil)
		require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
		return reported(w)
	}
	assert.False(t, ticket(), "the artifact's default, before any choice")

	send(map[string]any{"message": "show state", "private_state": true}, true)
	assert.True(t, ticket(), "the conversation's choice")
	tools := strings.Join(h.llm.messagesInRole("tool"), "\n")
	assert.Contains(t, tools, "private from agents")
	assert.NotContains(t, tools, privateSecret)

	w := doJSON(t, r, "PUT", "/api/agent/sessions/"+session+"/privacy", map[string]any{})
	assert.Equal(t, http.StatusBadRequest, w.Code, "the route needs an answer")
	w = doJSON(t, r, "PUT", "/api/agent/sessions/"+session+"/privacy", map[string]any{"private_state": false})
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	send(map[string]any{"message": "show state"}, false)
	assert.Contains(t, strings.Join(h.llm.messagesInRole("tool"), "\n"), privateSecret)

	send(map[string]any{"message": "set state secret to leaked", "private_state": true}, true)
	w = doJSON(t, r, "GET", "/api/artifacts/"+id+"/state", nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), privateSecret, "a private write changed nothing")
}

// A connected agent is told, in words, that the data is private, for every
// tool that reaches saved data. An action refusal is an instruction rather
// than an action result, so it is not passed on as JSON to act on.
func TestMCPToolsTellAConnectedAgentTheDataIsPrivate(t *testing.T) {
	h := newMCPToolsHarness(t)
	savePrivateSecret(t, h.r, h.id)
	setArtifactStatePrivate(t, h.r, h.id, true)

	for _, call := range []struct {
		tool string
		args map[string]any
	}{
		{"get_state", nil},
		{"list_actions", nil},
		{"call_action", map[string]any{"name": "log", "arguments": map[string]any{}, "version": "v", "revision": 1, "operation_id": "op"}},
	} {
		out, isErr := h.call(t, call.tool, call.args)
		assert.True(t, isErr, call.tool)
		assert.Contains(t, out, "private from agents", call.tool)
		assert.Contains(t, out, "Nothing was read or changed", call.tool)
		assert.NotContains(t, out, agentStatePrivateCode, call.tool)
		assert.NotContains(t, out, privateSecret, call.tool)
	}

	setArtifactStatePrivate(t, h.r, h.id, false)
	out, isErr := h.call(t, "get_state", nil)
	require.False(t, isErr, out)
	assert.Contains(t, out, privateSecret)
}

// The owner's two controls: Edit always shows the default, since a grant
// issued earlier outlives the instance's MCP setting, and Modify's toggle
// starts from it.
func TestPagesOfferPrivateSavedDataFromTheDefault(t *testing.T) {
	r := newTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Journal", "body": "<html><body>j</body></html>"})
	edit := getPage(t, r, "/artifacts/"+id+"/edit")
	assert.Contains(t, edit, `id="agent-state-select"`)
	assert.Contains(t, edit, "let agentStatePrivate = false;")

	r.cfg.Agent = &agent.Manager{} // Presence only: Modify renders, no sidecar starts.
	assert.NotContains(t, getPage(t, r, "/artifacts/"+id+"?modify=1"), `data-modify-private`)
	setArtifactStatePrivate(t, r, id, true)
	assert.Contains(t, getPage(t, r, "/artifacts/"+id+"/edit"), "let agentStatePrivate = true;")
	modify := getPage(t, r, "/artifacts/"+id+"?modify=1")
	assert.Contains(t, modify, `data-modify-private="true"`)
	assert.Contains(t, modify, `id="modify-private-toggle" aria-pressed="false"`, "the page script presses it from the default")
}

// chi routes on the decoded path when the request needs no RawPath, and the
// handler decodes its id segment again. An id escaped twice therefore reads as
// one artifact to the middleware and another to the handler, so an agent
// credential is refused any id that still carries an escape once decoded:
// otherwise the privacy check would look up a missing artifact while the
// handler served the private one.
func TestATwiceEscapedIDCannotSlipPastThePrivacyCheck(t *testing.T) {
	r, reg := newScopedTestRouter(t)
	r.cfg.MCPURL = "https://agents.example.test/mcp"
	id := createArtifact(t, r, map[string]any{"title": "Journal", "body": "<html><body>j</body></html>"})
	savePrivateSecret(t, r, id)
	setArtifactStatePrivate(t, r, id, true)
	library := issueAgentGrant(t, r, "agent")
	pi, err := reg.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)

	twice := fmt.Sprintf("%%25%02X", id[0]) + id[1:]
	for name, token := range map[string]string{"library": library.Token, "pi": pi.Token()} {
		for _, path := range []string{"/api/artifacts/" + twice + "/state", "/api/artifacts/" + twice + "/actions", "/api/artifacts/" + twice} {
			w := doWithToken(t, r, "GET", path, token, nil)
			assert.Equal(t, http.StatusForbidden, w.Code, name+" "+path)
			assert.NotContains(t, w.Body.String(), privateSecret, name+" "+path)
		}
	}
}

// The choice a prompt carries is applied only when the prompt is admitted:
// one refused because the turn is waiting on the person (another tab, say)
// leaves the conversation's privacy as it was.
func TestARefusedPromptLeavesTheConversationPrivate(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	id := createArtifact(t, r, map[string]any{"title": "Planner", "body": counterBody})
	savePrivateSecret(t, r, id)
	session := startSessionFor(t, r, id)
	events, unsubscribe, _ := r.cfg.Agent.Get(defaultOwnerID, session).Subscribe()
	defer unsubscribe()
	prompt := "/api/agent/sessions/" + session + "/prompt"

	w := doJSON(t, r, "POST", prompt, map[string]any{"message": "mock-ask-questions", "private_state": true})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	awaitEvent(t, events, func(line string) bool { return strings.Contains(line, `"exhibit_interaction"`) }, "the agent to ask questions")
	w = doJSON(t, r, "POST", prompt, map[string]any{"message": "show state", "private_state": false})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	w = doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/abort", nil)
	require.Less(t, w.Code, 300, w.Body.String())
	settles(t, events, 1)
	w = doJSON(t, r, "POST", prompt, map[string]any{"message": "show state"})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	settles(t, events, 1)
	tools := strings.Join(h.llm.messagesInRole("tool"), "\n")
	assert.Contains(t, tools, "private from agents")
	assert.NotContains(t, tools, privateSecret)
}

// reportedPrivate is what a page joining the conversation is told it is held
// to: a fresh ticket's private_state.
func reportedPrivate(t *testing.T, r *Router, session string) bool {
	t.Helper()
	w := doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/ticket", nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var got struct {
		PrivateState *bool `json:"private_state"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got), w.Body.String())
	require.NotNil(t, got.PrivateState, w.Body.String())
	return *got.PrivateState
}

// A conversation continued after its process ended is held to the choice it
// made, not to the artifact's setting: a choice a prompt carried, and one made
// between turns.
func TestAContinuedConversationKeepsItsPrivacyChoice(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	id := createArtifact(t, r, map[string]any{"title": "Counter", "body": counterBody})
	savePrivateSecret(t, r, id)
	session := startSessionFor(t, r, id)
	events, unsubscribe, _ := r.cfg.Agent.Get(defaultOwnerID, session).Subscribe()
	w := doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/prompt", map[string]any{"message": "show state", "private_state": true})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	settles(t, events, 1)
	unsubscribe()
	keptConversation(t, r, id, session, 1)
	closeAndWait(t, r, session)

	resumed := resume(t, r, id, session)
	assert.True(t, reportedPrivate(t, r, resumed), "the choice outlives the process")
	prompt(t, r, resumed, "show state")
	tools := strings.Join(h.llm.messagesInRole("tool"), "\n")
	assert.Contains(t, tools, "private from agents")
	assert.NotContains(t, tools, privateSecret, "the continued turn was refused too")

	w = doJSON(t, r, "PUT", "/api/agent/sessions/"+resumed+"/privacy", map[string]any{"private_state": false})
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	closeAndWait(t, r, resumed)
	assert.False(t, reportedPrivate(t, r, resume(t, r, id, session)), "a change between turns is kept too")
}
