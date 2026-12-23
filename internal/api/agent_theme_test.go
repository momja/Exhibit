package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func askMockTheme(t *testing.T, h *piHarness) (session, artifact, requestID string, events <-chan agent.StreamEvent, unsubscribe func()) {
	t.Helper()
	return askMockThemeWithBody(t, h, counterBody)
}

func askMockThemeWithBody(t *testing.T, h *piHarness, body string) (session, artifact, requestID string, events <-chan agent.StreamEvent, unsubscribe func()) {
	t.Helper()
	artifact = createArtifact(t, h.router, map[string]any{"title": "Theme demo", "body": body})
	session = startSessionFor(t, h.router, artifact)
	events, unsubscribe, _ = h.router.cfg.Agent.Get(defaultOwnerID, session).Subscribe()
	w := doJSON(t, h.router, http.MethodPost, "/api/agent/sessions/"+session+"/prompt", map[string]string{"message": "mock-choose-theme"})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	seen := awaitEvent(t, events, func(line string) bool { return strings.Contains(line, `"jigsmith_interaction"`) }, "the agent to offer themes")
	var event struct {
		RequestID string `json:"requestId"`
	}
	require.NoError(t, json.Unmarshal([]byte(seen[len(seen)-1]), &event))
	require.NotEmpty(t, event.RequestID)
	return session, artifact, event.RequestID, events, unsubscribe
}

func TestAgentThemeChoiceRoundTripAndHistory(t *testing.T) {
	h := newPiHarness(t)
	require.NoError(t, h.router.cfg.Store.SetLibraryLook(context.Background(), store.OwnerID(defaultOwnerID), store.LookGrove))
	session, artifact, requestID, events, unsubscribe := askMockTheme(t, h)
	defer unsubscribe()
	path := "/api/agent/sessions/" + session + "/interactions/" + requestID
	w := doJSON(t, h.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	fragment := w.Body.String()
	assert.Contains(t, fragment, `data-interaction-kind="theme"`)
	assert.Contains(t, fragment, `data-controller="agent-theme"`)
	assert.Contains(t, fragment, `data-controller="theme-strip"`)
	assert.Equal(t, len(themeChoices(messages.EnglishUS)), strings.Count(fragment, `name="theme"`))
	assert.Regexp(t, regexp.MustCompile(`value="grove"[^>]* checked>`), fragment)
	for _, choice := range themeChoices(messages.EnglishUS) {
		assert.Contains(t, fragment, `value="`+choice.ID+`" aria-label="`+choice.Name+`"`)
		assert.Contains(t, fragment, `data-gallery-theme="`+choice.ID+`"`)
	}
	assert.Equal(t, "no-store", w.Header().Get("Cache-Control"))

	// A pending blocking theme card pauses ordinary prompts like a question card.
	w = doJSON(t, h.router, http.MethodPost, "/api/agent/sessions/"+session+"/prompt", map[string]string{"message": "something else"})
	assert.Equal(t, http.StatusConflict, w.Code)
	assert.Contains(t, w.Body.String(), "Choose a theme in the conversation")

	// A cross-site browser request cannot change the library theme, even with
	// the owner's session cookie and a valid interaction revision.
	crossSite, err := json.Marshal(map[string]any{"revision": 1, "action": "choose", "look": "studio"})
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(crossSite))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	w = httptest.NewRecorder()
	h.router.ServeHTTP(w, req)
	assert.Equal(t, http.StatusForbidden, w.Code)
	currentLook, err := h.router.cfg.Store.GetLibraryLook(context.Background(), store.OwnerID(defaultOwnerID))
	require.NoError(t, err)
	assert.Equal(t, store.LookGrove, currentLook, "a cross-site theme choice changes nothing")

	for _, body := range []map[string]any{
		{"action": "choose", "look": "studio"},
		{"revision": 0, "action": "choose", "look": "studio"},
		{"revision": 1, "action": "choose", "look": "midnight"},
		{"revision": 1, "action": "choose"},
		{"revision": 1, "action": "cancel", "look": "studio"},
		{"revision": 1, "action": "reconcile"},
		{"revision": 1, "action": "approve", "look": "studio"},
		{"revision": 1, "action": "choose", "look": "studio", "secret": "private"},
	} {
		w = doJSON(t, h.router, http.MethodPost, path, body)
		assert.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())
	}
	grant, err := h.router.cfg.AgentCredentials.Issue(defaultOwnerID, artifact, session)
	require.NoError(t, err)
	defer h.router.cfg.AgentCredentials.Revoke(grant)
	w = doWithToken(t, h.router, http.MethodPost, path, grant.Token(), map[string]any{"revision": 1, "action": "choose", "look": "studio"})
	assert.Equal(t, http.StatusForbidden, w.Code, "an agent cannot choose a theme for the person")

	w = doJSON(t, h.router, http.MethodPost, path, map[string]any{"revision": 1, "action": "choose", "look": "studio"})
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	settles(t, events, 1)
	look, err := h.router.cfg.Store.GetLibraryLook(context.Background(), store.OwnerID(defaultOwnerID))
	require.NoError(t, err)
	assert.Equal(t, store.LookStudio, look)
	w = doJSON(t, h.router, http.MethodPost, path, map[string]any{"revision": 1, "action": "choose", "look": "studio"})
	assert.Equal(t, http.StatusConflict, w.Code, "a second tab cannot choose again")
	current, _ := h.router.cfg.Agent.Get(defaultOwnerID, session).Interaction(requestID)
	w = doJSON(t, h.router, http.MethodPost, path, map[string]any{"revision": current.Revision, "action": "reconcile"})
	assert.Equal(t, http.StatusConflict, w.Code, "a duplicate Continue is a lifecycle conflict")
	assert.Contains(t, w.Body.String(), "interaction_closed")
	w = doJSON(t, h.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Theme set to Studio.")
	assert.NotContains(t, w.Body.String(), `data-controller="agent-theme"`)
	assert.NotContains(t, w.Body.String(), `name="theme"`)

	kept := keptConversation(t, h.router, artifact, session, 1)
	var projected *agent.ThemeRequest
	for _, message := range agent.Messages(kept) {
		if message.Role == "theme" {
			projected = message.Theme
		}
	}
	require.NotNil(t, projected, "the theme choice survives Pi's persisted session file")
	assert.Equal(t, store.LookStudio, projected.Look)
	assert.False(t, projected.Pending)
	assert.False(t, projected.Cancelled)
	history := getPage(t, h.router, "/partials/agent-transcript?artifact="+artifact+"&session="+session)
	assert.Contains(t, history, "Theme set to Studio.")
	assert.NotContains(t, history, `name="theme"`)
}

func TestAgentThemeChoiceIsHistoryBeforeSettlement(t *testing.T) {
	h := newPiHarness(t)
	session, artifact, requestID, _, unsubscribe := askMockTheme(t, h)
	defer unsubscribe()
	// Keep Pi's closing response unanswered so Close always ends the session
	// before it can settle and save a transcript.
	release := h.llm.holdResponses()
	defer release()
	path := "/api/agent/sessions/" + session + "/interactions/" + requestID
	w := doJSON(t, h.router, http.MethodPost, path, map[string]any{"revision": 1, "action": "choose", "look": "studio"})
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	// Stop ends the process before Pi can settle and persist its session file.
	h.router.cfg.Agent.Close(defaultOwnerID, session)

	kept, err := h.router.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, artifact, session)
	require.NoError(t, err)
	require.NotNil(t, kept, "the committed choice kept a history entry without settlement")
	assert.False(t, kept.Resumable, "a half-finished turn is readable, never resumable")
	var projected *agent.ThemeRequest
	for _, message := range agent.Messages(kept) {
		if message.Role == "theme" && message.Theme != nil {
			projected = message.Theme
		}
	}
	require.NotNil(t, projected)
	assert.Equal(t, store.LookStudio, projected.Look)
	assert.False(t, projected.Cancelled)
	history := getPage(t, h.router, "/partials/agent-transcript?artifact="+artifact+"&session="+session)
	assert.Contains(t, history, "Theme set to Studio.")
	assert.Contains(t, history, `data-theme-outcome="saved"`)
}

func TestAgentThemeCancelIsHistoryBeforeSettlement(t *testing.T) {
	h := newPiHarness(t)
	require.NoError(t, h.router.cfg.Store.SetLibraryLook(context.Background(), store.OwnerID(defaultOwnerID), store.LookIris))
	session, artifact, requestID, _, unsubscribe := askMockTheme(t, h)
	defer unsubscribe()
	release := h.llm.holdResponses()
	defer release()
	path := "/api/agent/sessions/" + session + "/interactions/" + requestID
	w := doJSON(t, h.router, http.MethodPost, path, map[string]any{"revision": 1, "action": "cancel"})
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	h.router.cfg.Agent.Close(defaultOwnerID, session)

	kept, err := h.router.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, artifact, session)
	require.NoError(t, err)
	require.NotNil(t, kept, "a delivered cancellation keeps a history entry without settlement")
	assert.False(t, kept.Resumable)
	var projected *agent.ThemeRequest
	for _, message := range agent.Messages(kept) {
		if message.Role == "theme" && message.Theme != nil {
			projected = message.Theme
		}
	}
	require.NotNil(t, projected)
	assert.True(t, projected.Cancelled)
	assert.Empty(t, projected.Look)
	look, err := h.router.cfg.Store.GetLibraryLook(context.Background(), store.OwnerID(defaultOwnerID))
	require.NoError(t, err)
	assert.Equal(t, store.LookIris, look)
	history := getPage(t, h.router, "/partials/agent-transcript?artifact="+artifact+"&session="+session)
	assert.Contains(t, history, "Theme not changed.")
	assert.Contains(t, history, `data-theme-outcome="unchanged"`)
}

func TestAgentThemeCancelLeavesLibraryThemeUnchanged(t *testing.T) {
	h := newPiHarness(t)
	require.NoError(t, h.router.cfg.Store.SetLibraryLook(context.Background(), store.OwnerID(defaultOwnerID), store.LookIris))
	session, artifact, requestID, events, unsubscribe := askMockTheme(t, h)
	defer unsubscribe()
	path := "/api/agent/sessions/" + session + "/interactions/" + requestID
	w := doJSON(t, h.router, http.MethodPost, path, map[string]any{"revision": 1, "action": "cancel"})
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())
	settles(t, events, 1)
	look, err := h.router.cfg.Store.GetLibraryLook(context.Background(), store.OwnerID(defaultOwnerID))
	require.NoError(t, err)
	assert.Equal(t, store.LookIris, look)
	w = doJSON(t, h.router, http.MethodGet, path, nil)
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), "Theme not changed.")
	assert.NotContains(t, w.Body.String(), `name="theme"`)
	kept := keptConversation(t, h.router, artifact, session, 1)
	var projected *agent.ThemeRequest
	for _, message := range agent.Messages(kept) {
		if message.Role == "theme" {
			projected = message.Theme
		}
	}
	require.NotNil(t, projected)
	assert.True(t, projected.Cancelled)
	assert.False(t, projected.Expired)
	assert.Empty(t, projected.Look)
	history := getPage(t, h.router, "/partials/agent-transcript?artifact="+artifact+"&session="+session)
	assert.Contains(t, history, "Theme not changed.")
}

func TestAgentThemeDeliveryPendingTemplateOffersContinue(t *testing.T) {
	fragment, err := renderPage(messages.EnglishUS, "agentInteraction", agentInteractionData{
		Interaction: agent.Interaction{
			ID: "t", Kind: agent.InteractionTheme, State: agent.InteractionPending,
			Revision: 2, Blocking: true, DeliveryPending: true, Theme: &agent.ThemeRequest{Look: store.LookGrove},
		},
		SessionID: "s", CurrentTheme: store.LookIris,
	})
	require.NoError(t, err)
	assert.Contains(t, fragment, "Theme set to Grove.")
	assert.NotContains(t, fragment, "Theme set to Iris.")
	assert.Contains(t, fragment, "Your choice is saved. Send it to the agent to continue.")
	assert.Contains(t, fragment, `data-action="submit->agent-theme#resume"`)
	assert.Contains(t, fragment, "Continue")
	assert.NotContains(t, fragment, `name="theme"`)
}

func TestAgentThemeExpiredTemplateShowsClosedSummary(t *testing.T) {
	fragment, err := renderPage(messages.EnglishUS, "agentInteraction", agentInteractionData{
		Interaction: agent.Interaction{
			ID: "t", Kind: agent.InteractionTheme, State: agent.InteractionExpired,
			Revision: 2, Blocking: true, Theme: &agent.ThemeRequest{Expired: true, Cancelled: true},
		},
		SessionID: "s", CurrentTheme: store.LookFolio,
	})
	require.NoError(t, err)
	assert.Contains(t, fragment, "Theme choice closed.")
	assert.NotContains(t, fragment, `name="theme"`)

	fragment, err = renderPage(messages.EnglishUS, "agentInteraction", agentInteractionData{
		Interaction: agent.Interaction{
			ID: "t", Kind: agent.InteractionTheme, State: agent.InteractionExpired,
			Revision: 2, Blocking: true, Theme: &agent.ThemeRequest{Look: store.LookGrove, Expired: true},
		},
		SessionID: "s", CurrentTheme: store.LookIris,
	})
	require.NoError(t, err)
	assert.Contains(t, fragment, "Theme set to Grove.")
	assert.NotContains(t, fragment, "Theme choice closed.")

	for _, test := range []struct {
		theme   *agent.ThemeRequest
		outcome string
	}{
		{&agent.ThemeRequest{Expired: true, Cancelled: true}, "closed"},
		{&agent.ThemeRequest{Look: store.LookGrove, Expired: true}, "saved"},
		{&agent.ThemeRequest{Cancelled: true}, "unchanged"},
	} {
		history, err := renderPage(messages.EnglishUS, "agentThemeHistory", test.theme)
		require.NoError(t, err)
		assert.Contains(t, history, `data-theme-outcome="`+test.outcome+`"`)
	}
}
