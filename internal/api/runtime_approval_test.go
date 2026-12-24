package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestRuntimePromptsCannotOverrideReview(t *testing.T) {
	for _, kind := range []string{"ai", "relay"} {
		t.Run(kind, func(t *testing.T) {
			ro := newTestRouter(t)
			enableCalendarConnections(ro)
			ai := withPlatformInference(t, ro)
			token := libraryGrantForSave(t, ro)
			const body = "<main>Briefing</main>"
			first := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{"title": "Briefing", "body": body}), 201)
			a := first.Artifact
			path := "/api/artifacts/" + a.ID
			policy, err := ro.relayPolicy(t.Context(), a.OwnerID, a)
			require.NoError(t, err)
			view, save, method, payload := "/inference", "", http.MethodPatch, `{"inference_approved":true,"expected_source_revision":"`+a.SourceRevision+`"}`
			if kind == "relay" {
				view, save, method, payload = "/relay-grant", "/relay-grant", http.MethodPut, `{"allowed":true}`
			}
			call := func(verb, url, data, revision string) *httptest.ResponseRecorder {
				t.Helper()
				r := httptest.NewRequest(verb, path+url, strings.NewReader(data))
				r.Header.Set("Authorization", authHeader())
				r.Header.Set("Origin", ro.cfg.AppOrigin)
				r.Header.Set("Content-Type", "application/json")
				if kind == "ai" {
					r.Header.Set(inferenceChannelHeader, ro.tokens.ArtifactChannel(a.ID, a.OwnerID))
					r.Header.Set("X-Jigsmith-Source-Revision", a.SourceRevision)
				} else {
					r.Header.Set("X-Jigsmith-Relay-Policy", policy)
				}
				if revision != "" {
					r.Header.Set("X-Jigsmith-Prompt-Revision", revision)
				}
				w := httptest.NewRecorder()
				ro.ServeHTTP(w, r)
				return w
			}
			inspect := func(wantReview bool) string {
				t.Helper()
				w := call("GET", view, "", "")
				require.Equal(t, 200, w.Code, w.Body.String())
				var state struct {
					ReviewRequired bool `json:"review_required"`
				}
				require.NoError(t, json.Unmarshal(w.Body.Bytes(), &state))
				require.Equal(t, wantReview, state.ReviewRequired, w.Body.String())
				revision := w.Header().Get("X-Jigsmith-Prompt-Revision")
				require.Equal(t, revision, w.Header().Get("X-Exhibit-Prompt-Revision"), "a tab from before the rename reads this one (Exh-i55c)")
				return revision
			}
			approve := func(rev string) int { return call(method, save, payload, rev).Code }
			original := inspect(false)
			declare := func(setup map[string]any) {
				t.Helper()
				readLibrarySave(t, doWithToken(t, ro, "PATCH", path, token, map[string]any{
					"body": body, "setup": setup, "expected_source_revision": a.SourceRevision,
					"expected_setup_revision": readSavedSetup(t, ro, a.ID).DeclarationRevision(),
				}), 200)
			}
			declare(map[string]any{"ai": map[string]any{"reason": "Summarize."}, "connections": []map[string]string{{"provider": "team-calendar", "reason": "Show meetings."}}})
			beforeDecision := inspect(true)
			// A fresh browser snapshot cannot authorize a write based on the
			// API's earlier assessment of a different declaration.
			require.ErrorIs(t, ro.cfg.Store.ApproveRuntimePrompt(t.Context(), a.OwnerID, a.ID, kind,
				beforeDecision, first.SetupRevision), store.ErrSetupConflict)
			require.Equal(t, 200, submitReview(t, ro, ownerReview(t, ro, a.ID), kind, "decline").Code)
			require.Equal(t, 409, approve(original), "a prompt from before the declaration must not override the later refusal")
			require.NotEmpty(t, original)
			require.NotEmpty(t, beforeDecision)
			require.NotEqual(t, original, beforeDecision)
			require.Equal(t, 409, approve(beforeDecision))
			require.Equal(t, 409, approve(inspect(true)), "even a fresh prompt must respect a declined review item")
			require.Equal(t, 409, approve(""))
			require.Equal(t, "denied", ownerReview(t, ro, a.ID).Setup.Decisions[kind])
			current, err := ro.cfg.Store.GetArtifact(t.Context(), a.OwnerID, a.ID)
			require.NoError(t, err)
			require.False(t, current.InferenceApproved)
			s, _ := ro.relayStore()
			grant, err := s.GetRelayGrant(t.Context(), a.OwnerID, a.ID)
			require.NoError(t, err)
			require.False(t, grant.Allowed)
			require.Zero(t, ai.calls())
			// A declaration can be retired. A new, explicit runtime choice
			// for an undeclared feature then works on the current snapshot.
			declare(map[string]any{})
			require.Equal(t, 409, approve(original))
			require.Equal(t, 200, approve(inspect(false)))
		})
	}
}

func TestRuntimeRelayWithUnavailableOptionalConnection(t *testing.T) {
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	token := libraryGrantForSave(t, ro)
	const weather = "https://weather.example.test"
	saved := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{
		"title": "Weather and meetings", "body": `<script>fetch('https://weather.example.test/today')</script>`,
		"setup": map[string]any{"connections": []map[string]any{
			{"provider": "team-calendar", "reason": "Show meetings.", "optional": true},
		}},
	}), 201)
	id := saved.Artifact.ID
	// The calendar service is disabled. The relay and weather API remain available.
	calendar := ro.cfg.Connections
	ro.cfg.Connections = nil
	v := ownerReview(t, ro, id)
	require.Len(t, v.Items, 2)
	require.Equal(t, "unavailable", v.Items[0].Status)
	require.Equal(t, "site:"+weather, v.Items[1].Key)
	require.Equal(t, 200, submitReview(t, ro, v, "site:"+weather, "allow").Code)
	a, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, []string{weather}, a.NetworkAllowlist)
	policy, err := ro.relayPolicy(t.Context(), a.OwnerID, a)
	require.NoError(t, err)
	call := func(verb, revision string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(verb, "/api/artifacts/"+id+"/relay-grant", strings.NewReader(`{"allowed":true}`))
		r.Header.Set("Authorization", authHeader())
		r.Header.Set("Origin", ro.cfg.AppOrigin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Jigsmith-Relay-Policy", policy)
		r.Header.Set(promptRevisionHeader, revision)
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, r)
		return w
	}
	prompt := call(http.MethodGet, "")
	require.Equal(t, 200, prompt.Code)
	require.JSONEq(t, `{"allowed":false}`, prompt.Body.String())
	revision := prompt.Header().Get(promptRevisionHeader)
	require.NotEmpty(t, revision)
	// Configuration can change independently of the source and declaration.
	// A currently reviewable relay request must still use the owner's review.
	ro.cfg.Connections = calendar
	require.JSONEq(t, `{"allowed":false,"review_required":true}`, call(http.MethodGet, "").Body.String())
	require.Equal(t, 409, call(http.MethodPut, revision).Code)
	ro.cfg.Connections = nil
	approved := call(http.MethodPut, revision)
	require.Equal(t, 200, approved.Code, approved.Body.String())
	require.JSONEq(t, `{"allowed":true}`, approved.Body.String())
	require.Equal(t, 409, call(http.MethodPut, revision).Code, "previous consent cannot be replayed")
}
