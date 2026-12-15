package api

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/require"
)

func pairChatDevice(t *testing.T, r *Router) store.MobileGrant {
	t.Helper()
	r.cfg.AppOrigin = "https://app.test"
	r.cfg.Mobile.LegacyPairing = true
	db := r.cfg.Store.(*store.SQLiteStore)
	code, err := db.CreatePairingCode(t.Context(), r.cfg.AppOrigin)
	require.NoError(t, err)
	grant, err := db.EnrollDevice(t.Context(), store.MobileEnrollment{Issuer: r.cfg.AppOrigin, OwnerID: defaultOwnerID, Label: "iPhone", PairingCode: code})
	require.NoError(t, err)
	return grant
}

type mobileChatHarness struct {
	*piHarness
	t      *testing.T
	device store.MobileGrant
	chat   agent.MobileChat
}

func (m *mobileChatHarness) call(token, method, path string, body any) *httptest.ResponseRecorder {
	m.t.Helper()
	return doWithToken(m.t, m.router, method, mobileRoot+path, token, body)
}

func (m *mobileChatHarness) path(suffix string) string {
	return "/sessions/" + m.chat.SessionID + suffix + "?stream_id=" + m.chat.StreamID
}

func (m *mobileChatHarness) wait(until func(agent.MobileChat) bool) {
	m.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !until(m.chat) && time.Now().Before(deadline) {
		path := m.path("/events") + fmt.Sprintf("&since=%d", m.chat.Revision)
		response := m.call(m.device.App.Access, "GET", path, nil)
		for _, forbidden := range []string{"toolResult", "<!doctype", "session_file", "provider", "exhibit-mock", "water.v1\\\":", "Authorization", "sse_ticket", "api_key", "toolCallId"} {
			require.NotContains(m.t, response.Body.String(), forbidden)
		}
		state := homeJSON[agent.MobileChat](m.t, response, 200)
		require.GreaterOrEqual(m.t, state.Revision, m.chat.Revision)
		m.chat = state
	}
	require.True(m.t, until(m.chat), "phase %s tools %v", m.chat.Phase, m.llm.toolCallNames())
}

func newMobileChatHarness(t *testing.T) *mobileChatHarness {
	t.Helper()
	h := newPlatformPiHarness(t)
	m := &mobileChatHarness{piHarness: h, t: t, device: pairChatDevice(t, h.router)}
	require.JSONEq(t, `{"status":"ready"}`, m.call(m.device.App.Access, "GET", "/agent", nil).Body.String())
	m.chat = homeJSON[agent.MobileChat](t, m.call(m.device.App.Access, "POST", "/sessions", map[string]string{}), 201)
	t.Cleanup(func() { h.router.cfg.Agent.Close(defaultOwnerID, m.chat.SessionID) })
	return m
}

func TestMobileChatCreateReconnectAndRevoke(t *testing.T) {
	m := newMobileChatHarness(t)
	token := m.device.App.Access
	other := pairChatDevice(t, m.router)
	require.Equal(t, 403, m.call(m.device.Widget.Access, "POST", "/sessions", map[string]string{}).Code)
	require.Equal(t, 400, m.call(token, "POST", "/sessions", map[string]string{"provider": "exhibit-mock"}).Code)
	require.Equal(t, 404, m.call(token, "GET", "/sessions/"+m.chat.SessionID+"/events", nil).Code)
	require.Equal(t, 404, m.call(other.App.Access, "GET", m.path("/events"), nil).Code)
	require.Equal(t, 404, m.call(other.App.Access, "POST", m.path("/abort"), nil).Code)
	require.Equal(t, 404, m.call(other.App.Access, "DELETE", m.path(""), nil).Code)
	require.Equal(t, 403, m.call(m.device.Widget.Access, "GET", m.path("/events"), nil).Code)
	turn := map[string]string{"message": "Make me a water tracker with a goal of eight glasses and a one-tap button", "time_zone": "America/New_York", "request_id": uuid.NewString()}
	send := func() int { return m.call(token, "POST", m.path("/prompt"), turn).Code }
	require.Equal(t, 202, send())
	// Even if the app missed all stream events and the HTTP response, the
	// next read is a complete replacement and the original turn is unique.
	m.wait(func(c agent.MobileChat) bool {
		return c.HomeSaved == 1 && c.Phase == "ready" && c.LastRequest == turn["request_id"]
	})
	require.Equal(t, 202, send())
	turn["message"] = "send something else"
	require.Equal(t, 409, send())
	require.Equal(t, 2, headSeq(t, m.router, m.chat.ArtifactID))
	require.Len(t, messagesWithRole(lastTurn(t, m.llm), "user"), 1)
	require.Contains(t, m.chat.Messages[0].Text, "water tracker")
	require.Contains(t, m.chat.Messages[len(m.chat.Messages)-1].Text, "Home Screen")
	require.Equal(t, 2, int(m.chat.Saved))
	keptConversation(t, m.router, m.chat.ArtifactID, m.chat.SessionID, 1)
	root := "/library/" + m.chat.ArtifactID + "/transcripts"
	history := homeJSON[transcriptListResponse](t, m.call(token, "GET", root, nil), 200)
	require.Len(t, history.Transcripts, 1)
	require.Equal(t, 200, m.call(token, "GET", root+"/"+m.chat.SessionID, nil).Code)
	require.Equal(t, 403, m.call(m.device.Widget.Access, "GET", root, nil).Code)
	resume := map[string]string{"resume_session_id": m.chat.SessionID, "artifact_id": m.chat.ArtifactID}
	require.Equal(t, 409, m.call(other.App.Access, "POST", "/sessions", resume).Code)
	require.Equal(t, 200, m.call(token, "POST", "/sessions", resume).Code)
	require.Equal(t, 204, m.call(token, "POST", "/logout", nil).Code)
	require.Nil(t, m.router.cfg.Agent.Get(defaultOwnerID, m.chat.SessionID))
	require.Equal(t, 401, m.call(token, "GET", m.path("/events"), nil).Code)
}

func TestMobileChatQuestionsAndCancel(t *testing.T) {
	m := newMobileChatHarness(t)
	token := m.device.App.Access
	ask := func() {
		body := map[string]string{"message": "mock-ask-questions-mixed", "request_id": uuid.NewString()}
		require.Equal(t, 202, m.call(token, "POST", m.path("/prompt"), body).Code)
		m.wait(func(c agent.MobileChat) bool { return c.Pending != nil })
	}
	ask()
	q := m.chat.Pending
	require.Len(t, q.Questions, 3)
	require.True(t, q.Questions[1].MultiSelect)
	reply := map[string]any{"id": q.ID, "action": "message", "revision": q.Revision, "message": "Use the weekly view, please."}
	require.Equal(t, 403, m.call(m.device.Widget.Access, "POST", m.path("/answer"), reply).Code)
	require.Equal(t, 204, m.call(token, "POST", m.path("/answer"), reply).Code)
	require.Equal(t, 409, m.call(token, "POST", m.path("/answer"), reply).Code)
	m.wait(func(c agent.MobileChat) bool { return c.Pending == nil && c.Phase == "ready" })
	require.Contains(t, strings.Join(m.llm.messagesInRole("tool"), "\n"), "Use the weekly view")
	ask()
	require.Equal(t, 204, m.call(token, "POST", m.path("/abort"), nil).Code)
	m.wait(func(c agent.MobileChat) bool { return c.Pending == nil && c.Phase != "working" })
	require.Equal(t, 204, m.call(token, "DELETE", m.path(""), nil).Code)
}

func TestMobileChatStatusAndHistoryAreFree(t *testing.T) {
	f := newHomeFixture(t)
	owner := f.pair(f.ownerTwo)
	stranger := f.pair(f.ownerOne)
	require.JSONEq(t, `{"status":"unavailable"}`, f.call(owner, "GET", "/agent", nil).Body.String())
	require.Equal(t, 503, f.call(owner, "POST", "/sessions", map[string]any{}).Code)
	history := "/library/" + f.artifactTwo + "/transcripts"
	require.Equal(t, 404, f.call(stranger, "GET", history, nil).Code)
	require.Equal(t, 404, f.call(stranger, "GET", history+"/none", nil).Code)
	require.Equal(t, 200, f.call(owner, "GET", history, nil).Code)
	require.Equal(t, 403, doWithToken(t, f.ro, "GET", mobileRoot+"/agent", owner.Widget.Access, nil).Code)
	var data map[string]any
	require.NoError(t, json.Unmarshal(f.call(owner, "GET", history, nil).Body.Bytes(), &data))
	require.Len(t, data["transcripts"], 1)
	require.Nil(t, f.ro.cfg.Agent)
}
