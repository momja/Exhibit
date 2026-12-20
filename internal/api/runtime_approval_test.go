package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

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
					r.Header.Set("X-Exhibit-Source-Revision", a.SourceRevision)
				} else {
					r.Header.Set("X-Exhibit-Relay-Policy", policy)
				}
				if revision != "" {
					r.Header.Set("X-Exhibit-Prompt-Revision", revision)
				}
				w := httptest.NewRecorder()
				ro.ServeHTTP(w, r)
				return w
			}
			inspect := func() string {
				t.Helper()
				w := call("GET", view, "", "")
				require.Equal(t, 200, w.Code, w.Body.String())
				return w.Header().Get("X-Exhibit-Prompt-Revision")
			}
			approve := func(rev string) int { return call(method, save, payload, rev).Code }
			original := inspect()
			declare := func(setup map[string]any) {
				t.Helper()
				readLibrarySave(t, doWithToken(t, ro, "PATCH", path, token, map[string]any{
					"body": body, "setup": setup, "expected_source_revision": a.SourceRevision,
					"expected_setup_revision": readSavedSetup(t, ro, a.ID).DeclarationRevision(),
				}), 200)
			}
			declare(map[string]any{"ai": map[string]any{"reason": "Summarize."}, "connections": []map[string]string{{"provider": "team-calendar", "reason": "Show meetings."}}})
			beforeDecision := inspect()
			require.Equal(t, 200, submitReview(t, ro, ownerReview(t, ro, a.ID), kind, "decline").Code)
			require.Equal(t, 409, approve(original), "a prompt from before the declaration must not override the later refusal")
			require.NotEmpty(t, original)
			require.NotEmpty(t, beforeDecision)
			require.NotEqual(t, original, beforeDecision)
			require.Equal(t, 409, approve(beforeDecision))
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
			require.Equal(t, 200, approve(inspect()))
		})
	}
}
