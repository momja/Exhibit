package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/agentscope"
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

// The default is the owner's to set, from Jigsmith's own page: a strict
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
	assertStatePrivateRefusal(t, doWithToken(t, r, "GET", "/api/artifacts/"+id+"/agent-diagnostics", pi.Token(), nil), "pi preview diagnostics")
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

func TestSavedDataRouteNamesPrivateResourcesOnly(t *testing.T) {
	for path, want := range map[string]string{
		"/api/artifacts/a1/state":                   "a1",
		"/api/artifacts/a1/actions":                 "a1",
		"/api/artifacts/a1/agent-diagnostics":       "a1",
		"/api/artifacts/a1/agent-diagnostics/extra": "",
		"/api/artifacts/a%2D1/state":                "a-1",
		"/api/artifacts/a1/state/extra":             "",
		"/api/artifacts/a1":                         "",
		"/api/artifacts/a1/widget":                  "",
		"/api/artifacts/a1/stateful":                "",
		"/api/artifactsx/a1/state":                  "",
		"/api/agent/credential":                     "",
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
	send := func(message string) {
		t.Helper()
		w := doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/prompt", map[string]any{"message": message})
		require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
		settles(t, events, 1)
	}
	private, revision := reportedPrivacy(t, r, session)
	assert.False(t, private, "the artifact's default, before any choice")
	assert.Zero(t, revision)
	assert.True(t, ticketPrepared(t, r, session), "started ahead of its first prompt")

	w := doJSON(t, r, "PUT", "/api/agent/sessions/"+session+"/privacy?stream_id=another-process", map[string]any{"private_state": true})
	assert.Equal(t, http.StatusNotFound, w.Code, "a change meant for another process of this conversation is refused")
	assert.Equal(t, uint64(1), setConversationPrivate(t, r, session, true))
	assert.False(t, ticketPrepared(t, r, session), "a choice is using the conversation, so it is kept like one that has had a prompt")
	awaitEvent(t, events, func(line string) bool {
		return strings.Contains(line, `"jigsmith_privacy"`) && strings.Contains(line, `"privacy_revision":1`) && strings.Contains(line, `"private_state":true`)
	}, "every watching page to hear the change")
	private, revision = reportedPrivacy(t, r, session)
	assert.True(t, private, "the conversation's choice")
	assert.Equal(t, uint64(1), revision)
	w = doJSON(t, r, "GET", "/api/agent/sessions/"+session+"/privacy", nil)
	assert.Equal(t, http.StatusBadRequest, w.Code, "a report names the process too")
	w = doJSON(t, r, "GET", privacyRoute(t, r, session), nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	private, revision = decodePrivacy(t, w)
	assert.True(t, private, "a page whose change went unanswered can ask what holds")
	assert.Equal(t, uint64(1), revision)

	asked := len(h.llm.messagesInRole("user"))
	w = doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/prompt",
		map[string]any{"message": "show state", "expect_private_state": false})
	require.Equal(t, http.StatusConflict, w.Code, "sent while the lock showed open, so not started private")
	assert.Contains(t, w.Body.String(), `"code":"privacy_changed"`)
	private, revision = decodePrivacy(t, w)
	assert.True(t, private, "the answer says what the conversation is held to")
	assert.Equal(t, uint64(1), revision)
	assert.Len(t, h.llm.messagesInRole("user"), asked, "the model was sent nothing")
	w = doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/prompt",
		map[string]any{"message": "show state", "expect_private_state": true})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	settles(t, events, 1)
	tools := strings.Join(h.llm.messagesInRole("tool"), "\n")
	assert.Contains(t, tools, "private from agents")
	assert.NotContains(t, tools, privateSecret)

	w = doJSON(t, r, "PUT", "/api/agent/sessions/"+session+"/privacy", map[string]any{"private_state": false})
	assert.Equal(t, http.StatusBadRequest, w.Code, "the route needs to know which process the page is on")
	w = doJSON(t, r, "PUT", privacyRoute(t, r, session), map[string]any{})
	assert.Equal(t, http.StatusBadRequest, w.Code, "the route needs an answer")
	assert.Equal(t, uint64(2), setConversationPrivate(t, r, session, false))
	send("show state")
	assert.Contains(t, strings.Join(h.llm.messagesInRole("tool"), "\n"), privateSecret)

	setConversationPrivate(t, r, session, true)
	send("set state secret to leaked")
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

// reportedPrivacy is what a page joining the conversation is told it is held
// to: a fresh ticket's private_state, and the revision of that choice.
func reportedPrivacy(t *testing.T, r *Router, session string) (bool, uint64) {
	t.Helper()
	w := doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/ticket", nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	return decodePrivacy(t, w)
}

// privacyRoute is the page's route for changing the conversation's choice,
// naming the process the conversation is running in now.
func privacyRoute(t *testing.T, r *Router, session string) string {
	t.Helper()
	s := r.cfg.Agent.Get(defaultOwnerID, session)
	require.NotNil(t, s, "the conversation is running")
	return "/api/agent/sessions/" + session + "/privacy?stream_id=" + s.StreamID
}

// setConversationPrivate makes the conversation's choice through the page's
// route and returns the choice's revision.
func setConversationPrivate(t *testing.T, r *Router, session string, private bool) uint64 {
	t.Helper()
	w := doJSON(t, r, "PUT", privacyRoute(t, r, session), map[string]any{"private_state": private})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got, revision := decodePrivacy(t, w)
	require.Equal(t, private, got, "the answer is the choice now held")
	return revision
}

func ticketPrepared(t *testing.T, r *Router, session string) bool {
	t.Helper()
	w := doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/ticket", nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var got struct {
		Prepared bool `json:"prepared"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got), w.Body.String())
	return got.Prepared
}

func decodePrivacy(t *testing.T, w *httptest.ResponseRecorder) (bool, uint64) {
	t.Helper()
	var got struct {
		PrivateState    *bool   `json:"private_state"`
		PrivacyRevision *uint64 `json:"privacy_revision"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got), w.Body.String())
	require.NotNil(t, got.PrivateState, w.Body.String())
	require.NotNil(t, got.PrivacyRevision, w.Body.String())
	return *got.PrivateState, *got.PrivacyRevision
}

// A conversation continued after its process ended is held to the choice it
// made, not to the artifact's setting: one made before its first turn was kept,
// and one made between turns. An ended conversation cannot be changed: what
// continues it reads the kept record.
func TestAContinuedConversationKeepsItsPrivacyChoice(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	id := createArtifact(t, r, map[string]any{"title": "Counter", "body": counterBody})
	savePrivateSecret(t, r, id)
	session := startSessionFor(t, r, id)
	setConversationPrivate(t, r, session, true)
	prompt(t, r, session, "show state")
	keptConversation(t, r, id, session, 1)
	closeAndWait(t, r, session)

	resumed := resume(t, r, id, session)
	private, _ := reportedPrivacy(t, r, resumed)
	assert.True(t, private, "the choice outlives the process")
	prompt(t, r, resumed, "show state")
	tools := strings.Join(h.llm.messagesInRole("tool"), "\n")
	assert.Contains(t, tools, "private from agents")
	assert.NotContains(t, tools, privateSecret, "the continued turn was refused too")

	setConversationPrivate(t, r, resumed, false)
	route := privacyRoute(t, r, resumed)
	closeAndWait(t, r, resumed)
	w := doJSON(t, r, "PUT", route, map[string]any{"private_state": true})
	assert.Equal(t, http.StatusNotFound, w.Code, "an ended conversation is not changed")
	private, _ = reportedPrivacy(t, r, resume(t, r, id, session))
	assert.False(t, private, "a change between turns is kept too")
}

// Changing the artifact's default reaches the live conversations that follow
// it, so no page goes on showing the old default. One that made its own
// choice is held to that and hears nothing.
func TestChangingTheDefaultReachesConversationsThatFollowIt(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	id := createArtifact(t, r, map[string]any{"title": "Journal", "body": counterBody})
	following := startSessionFor(t, r, id)
	chosen := startSessionFor(t, r, id)
	setConversationPrivate(t, r, chosen, false)
	events, unsubscribe, _ := r.cfg.Agent.Get(defaultOwnerID, following).Subscribe()
	defer unsubscribe()

	req := httptest.NewRequest(http.MethodPatch, "/api/artifacts/"+id, strings.NewReader(`{"agent_state_private":true}`))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	awaitEvent(t, events, func(line string) bool {
		return strings.Contains(line, `"jigsmith_privacy"`) && strings.Contains(line, `"private_state":true`) && strings.Contains(line, `"privacy_revision":1`)
	}, "the page on the following conversation to hear the new default")
	private, revision := reportedPrivacy(t, r, following)
	assert.True(t, private)
	assert.Equal(t, uint64(1), revision)
	private, revision = reportedPrivacy(t, r, chosen)
	assert.False(t, private, "its own choice still holds")
	assert.Equal(t, uint64(1), revision, "and nothing it holds to changed")
}

// The session checks the privacy a prompt was sent under as the prompt
// reaches the agent, so a change that lands while it waits — a press, or a new
// default the conversation follows — refuses it, and the model is sent nothing.
func TestAPromptIsSentOnlyUnderThePrivacyItWasSentUnder(t *testing.T) {
	h := newPiHarness(t)
	r := h.router
	id := createArtifact(t, r, map[string]any{"title": "Counter", "body": counterBody})
	following := startSessionFor(t, r, id)
	chosen := startSessionFor(t, r, id)
	setConversationPrivate(t, r, chosen, true)
	held := func(session string, expectPrivate bool) error {
		s := r.cfg.Agent.Get(defaultOwnerID, session)
		return s.PromptHeldTo(context.Background(), expectPrivate, r.artifactPrivacyDefault(context.Background(), s),
			false, "show state", nil, nil, "")
	}

	asked := len(h.llm.messagesInRole("user"))
	require.ErrorIs(t, held(chosen, false), agent.ErrPrivacyChanged, "sent open, but the conversation was made private")
	setArtifactStatePrivate(t, r, id, true)
	require.ErrorIs(t, held(following, false), agent.ErrPrivacyChanged, "sent open, but the default it follows became private")
	assert.Len(t, h.llm.messagesInRole("user"), asked, "the model was sent nothing")

	events, unsubscribe, _ := r.cfg.Agent.Get(defaultOwnerID, following).Subscribe()
	defer unsubscribe()
	require.NoError(t, held(following, true))
	settles(t, events, 1)
}

// The choice belongs to Modify. A conversation unlocked in Modify and then
// continued from the native app, which has no lock, follows the artifact's
// setting there; its saves keep the choice, so continued in Modify again it is
// held to the choice once more.
func TestTheNativeAppFollowsTheSettingAndKeepsModifysChoice(t *testing.T) {
	m := newMobileChatHarness(t)
	r := m.router
	id := createArtifact(t, r, map[string]any{"title": "Counter", "body": counterBody})
	setArtifactStatePrivate(t, r, id, true)
	session := startSessionFor(t, r, id)
	setConversationPrivate(t, r, session, false)
	prompt(t, r, session, "show state")
	keptConversation(t, r, id, session, 1)
	closeAndWait(t, r, session)

	// As in resume: the ended process holds the conversation until it is saved.
	continued := map[string]string{"resume_session_id": session, "artifact_id": id}
	var w *httptest.ResponseRecorder
	require.Eventually(t, func() bool {
		w = m.call(m.device.App.Access, "POST", "/sessions", continued)
		return w.Code != http.StatusConflict
	}, 5*time.Second, 20*time.Millisecond)
	native := homeJSON[agent.MobileChat](t, w, 201)
	require.Equal(t, session, native.SessionID, "the same conversation, continued")
	private, _, err := r.sessionPrivacy(context.Background(), r.cfg.Agent.Get(defaultOwnerID, session))
	require.NoError(t, err)
	assert.True(t, private, "the native app follows the artifact's setting")
	m.chat = native
	turn := map[string]string{"message": "show state", "time_zone": "UTC", "request_id": uuid.NewString()}
	require.Equal(t, http.StatusAccepted, m.call(m.device.App.Access, "POST", m.path("/prompt"), turn).Code)
	m.wait(func(c agent.MobileChat) bool { return c.LastRequest == turn["request_id"] && c.Phase == "ready" })

	// Modify does not take over the native app's process, which has no lock:
	// not by continuing the conversation, nor through a saved link's routes.
	w = doJSON(t, r, "POST", "/api/agent/sessions", continued)
	assert.Equal(t, http.StatusConflict, w.Code)
	w = doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/ticket", nil)
	assert.Equal(t, http.StatusConflict, w.Code)
	w = doJSON(t, r, "POST", "/api/agent/sessions/"+session+"/prompt", map[string]any{"message": "show state"})
	assert.Equal(t, http.StatusConflict, w.Code)
	closeAndWait(t, r, session)

	private, _ = reportedPrivacy(t, r, resume(t, r, id, session))
	assert.False(t, private, "continued in Modify, the conversation's own choice holds again")
}
