package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/mcpapi"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type librarySave struct {
	Artifact       *store.Artifact     `json:"artifact"`
	URL            string              `json:"artifact_url"`
	Marker         *bool               `json:"theme_marker"`
	SetupSupported bool                `json:"setup_supported"`
	SetupRevision  string              `json:"setup_revision"`
	Setup          json.RawMessage     `json:"setup"`
	Status         *mcpapi.SetupStatus `json:"setup_status"`
}

func readLibrarySave(t *testing.T, w *httptest.ResponseRecorder, status int) librarySave {
	t.Helper()
	require.Equal(t, status, w.Code, w.Body.String())
	var response librarySave
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	require.NotNil(t, response.Artifact)
	require.NotEmpty(t, response.Artifact.ID)
	require.NotEmpty(t, response.Artifact.SourceRevision)
	require.True(t, response.SetupSupported)
	require.NotNil(t, response.Marker)
	require.Contains(t, response.URL, "/artifacts/"+response.Artifact.ID)
	return response
}

func libraryGrantForSave(t *testing.T, ro *Router) string {
	t.Helper()
	ro.cfg.MCPURL = "https://agents.example.test/mcp"
	return issueAgentGrant(t, ro, "Calendar builder").Token
}

func readSavedSetup(t *testing.T, ro *Router, id string) *store.ArtifactSetup {
	t.Helper()
	current, err := ro.cfg.Store.GetArtifactSetup(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.NotNil(t, current)
	return current
}

// The core checks the complete request even when the caller skips every
// advertised MCP tool and sends its library credential to the API directly.
func TestLibrarySaveRejectsPermissionFieldsWithoutSideEffects(t *testing.T) {
	ro := newTestRouter(t)
	token := libraryGrantForSave(t, ro)
	runtime := withPlatformInference(t, ro)
	enableCalendarConnections(ro)
	setup := map[string]any{"ai": map[string]string{"reason": "Summarize meetings."}}
	created := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{
		"title": "Before", "body": "<h1>Calendar</h1>", "setup": setup,
	}), http.StatusCreated)
	id := created.Artifact.ID
	path := "/api/artifacts/" + id
	ctx := t.Context()
	// Establish independent owner choices. Attempts to clear even a false
	// flag are rejected in exactly the same way as attempts to enable one.
	approved := map[string]any{"network_allowlist": []string{"https://events.example.test"}, "network_unrestricted": true}
	for _, key := range store.ApprovalColumns {
		approved[key] = true
	}
	w := doJSON(t, ro, "PATCH", path, approved)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	account := saveCalendarAccount(t, ro, "saved-account", "Work")
	_, err := ro.cfg.Connections.Grant(ctx, defaultOwnerID, id, connectors.GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)
	rs := ro.cfg.Store.(store.RelayStore)
	require.NoError(t, rs.SetRelayGrant(ctx, defaultOwnerID, id, store.RelayGrant{Allowed: true}))
	original, err := ro.cfg.Store.GetArtifact(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, original.InferenceApproved)
	require.True(t, original.NetworkUnrestricted)
	require.True(t, original.DownloadsApproved)
	current := readSavedSetup(t, ro, id)

	reject := func(key string, value any) {
		t.Helper()
		fields := map[string]any{"body": "<p>Rejected</p>", "title": "Replaced", "setup": map[string]any{}, key: value}
		w := doWithToken(t, ro, "POST", "/api/artifacts", token, fields)
		require.Equal(t, http.StatusBadRequest, w.Code, "create with %s=%v", key, value)
		fields["expected_source_revision"] = original.SourceRevision
		w = doWithToken(t, ro, "PATCH", path, token, fields)
		require.Equal(t, http.StatusBadRequest, w.Code, "patch with %s=%v", key, value)
	}
	for _, key := range append([]string{"network_unrestricted", "relay_approved", "connections_approved", "share_approved"}, store.ApprovalColumns...) {
		for _, value := range []any{true, false, nil} {
			reject(key, value)
		}
	}
	for _, sites := range []any{[]string{"https://new.example.test"}, []string{}, nil} {
		reject("network_allowlist", sites)
	}
	reject("Network_Allowlist", []string{"https://new.example.test"})
	reject("share_state_mode", store.ShareStateShared)
	reject("share_attribution", "show")
	reject("look", store.LookFolio)
	reject("connection_id", account.ID)
	for _, method := range []string{"GET", "PUT", "DELETE"} {
		w := doWithToken(t, ro, method, path+"/setup", token, map[string]string{"decision": "defer"})
		require.Equal(t, http.StatusForbidden, w.Code)
	}
	got, err := ro.cfg.Store.GetArtifact(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	require.Equal(t, original, got)
	require.Equal(t, current, readSavedSetup(t, ro, id))
	list, err := ro.cfg.Store.ListArtifacts(ctx, store.ListOptions{OwnerID: defaultOwnerID})
	require.NoError(t, err)
	require.Len(t, list, 1)
	grants, err := ro.cfg.Connections.Grants(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	require.Len(t, grants, 1)
	require.Equal(t, account.ID, grants[0].Connection.ID)
	relay, err := rs.GetRelayGrant(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, relay.Allowed)
	require.Zero(t, runtime.calls())

	for key := range approved {
		approved[key] = false
	}
	approved["network_allowlist"] = []string{}
	w = doJSON(t, ro, "PATCH", path, approved)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	got, err = ro.cfg.Store.GetArtifact(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	require.False(t, got.InferenceApproved)
	require.False(t, got.NetworkUnrestricted)
	require.False(t, got.DownloadsApproved)
	require.Empty(t, got.NetworkAllowlist)
}

func TestOAuthLibrarySaveHasSamePermissionBoundary(t *testing.T) {
	in := newOAuthInstance(t)
	clientID := in.clientID(t)
	verifier, challenge := pkcePair()
	code := in.code(t, clientID, challenge, in.cookieOne)
	status, response := in.exchange(t, in.tokenForm(clientID, code, verifier))
	require.Equal(t, http.StatusOK, status)
	token := response["access_token"].(string)
	ro := in.ro
	fields := map[string]any{"title": "Calendar", "body": "<p>Today</p>", "network_allowlist": []string{}}
	w := doWithToken(t, ro, "POST", "/api/artifacts", token, fields)
	require.Equal(t, http.StatusBadRequest, w.Code)
	delete(fields, "network_allowlist")
	initial := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, fields), http.StatusCreated)
	path := "/api/artifacts/" + initial.Artifact.ID
	fields["expected_source_revision"] = initial.Artifact.SourceRevision
	fields["body"] = "<p>Tomorrow</p>"
	fields["clipboard_approved"] = false
	w = doWithToken(t, ro, "PATCH", path, token, fields)
	require.Equal(t, http.StatusBadRequest, w.Code)
	delete(fields, "clipboard_approved")
	saved := readLibrarySave(t, doWithToken(t, ro, "PATCH", path, token, fields), http.StatusOK)
	require.Equal(t, 2, saved.Artifact.VersionSeq)
	require.Equal(t, in.ownerOne, saved.Artifact.OwnerID)
	stored, err := ro.cfg.Store.GetArtifactSetup(t.Context(), in.ownerOne, saved.Artifact.ID)
	require.NoError(t, err)
	require.Equal(t, "Test Agent", stored.Agent)
}

func TestLibraryManifestInvalidSavesAreAtomic(t *testing.T) {
	ro := newTestRouter(t)
	token := libraryGrantForSave(t, ro)
	enableCalendarConnections(ro)
	rt := withPlatformInference(t, ro)
	const calendar = `{"provider":"team-calendar","reason":"Show my upcoming meetings."}`
	const valid = `{"connections":[` + calendar + `],"ai":{"reason":"Suggest an agenda."}}`
	initial := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{
		"title": "Before", "body": "<p>Before</p>", "setup": json.RawMessage(valid),
	}), http.StatusCreated)
	id := initial.Artifact.ID
	path := "/api/artifacts/" + id
	current := readSavedSetup(t, ro, id)
	for _, raw := range []string{
		`null`, `[]`, `false`, `{"agent":"Jigsmith"}`, `{"sites":["https://calendar.example.test"]}`,
		`{"ai":null}`, `{"ai":{}}`, `{"ai":{"reason":false}}`, `{"ai":{"reason":"   "}}`,
		`{"ai":{"reason":"Summary","optional":null}}`, `{"ai":{"reason":"Summary","optional":"true"}}`,
		`{"ai":{"reason":"Summary","approved":true}}`, `{"ai":{"reason":"a","reason":"b"}}`,
		`{"ai":{"reason":"a"},"\u0061i":{"reason":"b"}}`,
		`{"connections":null}`, `{"connections":{}}`, `{"connections":[null]}`,
		`{"connections":[` + calendar + `,` + calendar + `]}`,
		`{"connections":[` + strings.Repeat(calendar+",", store.MaxConnectionRequests) + calendar + `]}`,
		`{"connections":[` + calendar + `,{"provider":"unknown","reason":"Tasks"}]}`,
		`{"connections":[{"provider":"basic","reason":"Something"}]}`,
		`{"connections":[{"provider":"team-calendar","reason":"Meetings","account_id":"private-raw"}]}`,
		`{"connections":[{"provider":"team-calendar","reason":"Meetings","secret":"private-raw"}]}`,
		`{"connections":[{"provider":"team-calendar","reason":"Meetings","url":"https://private-raw.example.test"}]}`,
		`{"connections":[{"provider":"team-calendar","reason":"Meetings","approved":false}]}`,
		`{"connections":[{"provider":"team-calendar","reason":"https://private-raw.example.test/path"}]}`,
		`{"ai":{"reason":"Bearer private-raw"}}`, `{"ai":{"reason":"Basic dXNlcjpwYXNz"}}`, `{"ai":{"reason":"token=private-raw"}}`,
		`{"ai":{"reason":"<b>private-raw</b>"}}`, `{"ai":{"reason":"Summary\nPrivate"}}`,
		`{"ai":{"reason":"` + strings.Repeat("日", store.MaxConnectionReasonRunes+1) + `"}}`,
	} {
		fields := map[string]any{"title": "After", "body": "<p>After</p>", "setup": json.RawMessage(raw)}
		for _, method := range []string{"POST", "PATCH"} {
			route := "/api/artifacts"
			if method == "PATCH" {
				fields["expected_source_revision"] = initial.Artifact.SourceRevision
				route = path
			}
			w := doWithToken(t, ro, method, route, token, fields)
			require.Equal(t, http.StatusBadRequest, w.Code, "%s %.100s", method, raw)
			require.NotContains(t, w.Body.String(), "private-raw")
			require.NotContains(t, w.Body.String(), token)
			require.Contains(t, w.Body.String(), "error")
		}
	}
	for _, raw := range []string{
		`{"title":"After","setup":{},"\u0073etup":{}}`,
		`{"title":"After"} {"setup":{}}`,
		`{"title":"After","\u006eetwork_allowlist":[]}`,
		`{"title":"After","setup":{"ai":{"reason":"first"}}}`,
	} {
		r := httptest.NewRequest(http.MethodPatch, path, strings.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, r)
		require.Equal(t, http.StatusBadRequest, w.Code)
	}
	ro.cfg.Inference = nil
	w := doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{"body": "<p>Summary</p>", "setup": json.RawMessage(valid)})
	require.Equal(t, http.StatusBadRequest, w.Code)
	assert.Contains(t, w.Body.String(), "Omit setup.ai")
	ro.cfg.Relay.Enabled = false
	w = doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{"body": "<p>Calendar</p>", "setup": json.RawMessage(`{"connections":[` + calendar + `]}`)})
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Contains(t, w.Body.String(), "list_connections")

	require.Equal(t, current, readSavedSetup(t, ro, id))
	list, err := ro.cfg.Store.ListArtifacts(t.Context(), store.ListOptions{OwnerID: defaultOwnerID})
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, 1, list[0].VersionSeq)
	require.Equal(t, "Before", list[0].Title)
	require.Equal(t, initial.Artifact.SourceRevision, list[0].SourceRevision)
	require.Zero(t, rt.calls())
	require.Zero(t, rt.lookups)
}

func TestLibraryManifestFollowsOnlyCurrentSource(t *testing.T) {
	ro, registry := newScopedTestRouter(t)
	token := libraryGrantForSave(t, ro)
	runtime := withPlatformInference(t, ro)
	ro.cfg.Relay.Enabled = true
	ro.cfg.Connections = connectors.New(connectors.Config{
		Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets, VendorEnabled: true,
		Vendor: connectors.VendorConfig{SecretKey: "private-operator-key", Providers: map[string]connectors.VendorProvider{
			"calendar": {Name: "Calendar", Toolkit: "calendar", Origins: []string{"https://calendar.example.test"}},
			"tasks":    {Name: "Tasks", Toolkit: "tasks", Origins: []string{"https://tasks.example.test"}},
		}},
	})
	const body = `<html class="jigsmith-ui-v1"><img src="https://tasks.example.test/b"><img src="https://Calendar.example.test:443/a"><p>Today</p></html>`
	const manifest = `{"connections":[{"provider":"calendar","reason":"Show my meetings."},{"provider":"tasks","reason":"Show tasks.","optional":true}],"ai":{"reason":"Summarize my meetings.","optional":true}}`
	initial := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{
		"title": "Calendar", "body": body, "setup": json.RawMessage(manifest),
	}), http.StatusCreated)
	require.JSONEq(t, manifest, string(initial.Setup))
	require.True(t, *initial.Marker)
	require.True(t, initial.Status.NeedsReview)
	require.Len(t, initial.Status.Items, 6, "two accounts, two unique origins, relay and AI")
	require.Empty(t, initial.Artifact.NetworkAllowlist)
	require.False(t, initial.Artifact.InferenceApproved)
	id := initial.Artifact.ID
	path := "/api/artifacts/" + id
	current := readSavedSetup(t, ro, id)
	require.Equal(t, "Calendar builder", current.Agent)
	require.Equal(t, current.DeclarationRevision(), initial.SetupRevision)
	require.False(t, current.Updated)
	require.Equal(t, initial.Artifact.SourceRevision, current.SourceRevision)
	require.Equal(t, []string{"https://calendar.example.test", "https://tasks.example.test"}, current.Sites)
	require.Empty(t, current.Decisions)
	require.Len(t, current.Connections, 2)
	require.NotEmpty(t, current.Connections[0].Fingerprint)
	for _, suffix := range []string{"", "?body=true"} {
		w := doWithToken(t, ro, "GET", path+suffix, token, nil)
		require.Equal(t, http.StatusOK, w.Code)
		var got librarySave
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &got))
		require.JSONEq(t, manifest, string(got.Setup))
		require.Equal(t, initial.Status, got.Status)
		require.Equal(t, initial.SetupRevision, got.SetupRevision)
		require.NotContains(t, w.Body.String(), current.ID)
		require.NotContains(t, w.Body.String(), current.Connections[0].Fingerprint)
		require.NotContains(t, w.Body.String(), "private-operator-key")
		require.NotContains(t, w.Body.String(), "Calendar builder")
	}
	// The private declaration must not be appended to the generic artifact
	// read, the built-in chat's existing API or the source itself.
	pi, err := registry.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)
	for _, own := range []string{"secret", pi.Token()} {
		w := doWithToken(t, ro, "GET", path+"?body=true", own, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		require.NotContains(t, w.Body.String(), "Summarize my meetings.")
		require.NotContains(t, w.Body.String(), "setup_status")
		require.NotContains(t, w.Body.String(), "setup_revision")
	}
	w := doWithToken(t, ro, "POST", path+"/agent-connections", pi.Token(), map[string]any{"provider": "tasks", "reason": "Built-in suggestion"})
	require.Equal(t, http.StatusAccepted, w.Code, w.Body.String())
	firstRevision := initial.Artifact.SourceRevision
	setupRevision := initial.SetupRevision
	patch := func(fields map[string]any) librarySave {
		t.Helper()
		if _, ok := fields["expected_source_revision"]; ok {
			fields["expected_setup_revision"] = setupRevision
		}
		saved := readLibrarySave(t, doWithToken(t, ro, "PATCH", path, token, fields), http.StatusOK)
		require.NotEmpty(t, saved.SetupRevision)
		setupRevision = saved.SetupRevision
		return saved
	}
	patch(map[string]any{"title": "Renamed"})
	patch(map[string]any{"body": body, "expected_source_revision": firstRevision})
	patch(map[string]any{"body": body, "expected_source_revision": firstRevision, "setup": json.RawMessage(manifest)})
	require.Equal(t, current, readSavedSetup(t, ro, id), "retrying the same declaration cannot invalidate sign-in")
	const ai = `{"ai":{"reason":"Draft a summary."}}`
	edited := patch(map[string]any{"edits": []map[string]string{{"oldText": "Today", "newText": "Tomorrow"}}, "setup": json.RawMessage(ai), "expected_source_revision": firstRevision})
	require.JSONEq(t, ai, string(edited.Setup))
	require.NotEqual(t, firstRevision, edited.Artifact.SourceRevision)
	require.Len(t, edited.Status.Items, 3)
	require.Equal(t, 2, edited.Artifact.VersionSeq)
	next := readSavedSetup(t, ro, id)
	require.True(t, next.Updated)
	require.NotEqual(t, current.ID, next.ID)
	require.Equal(t, edited.Artifact.SourceRevision, next.SourceRevision)
	require.Empty(t, next.Connections)
	require.Equal(t, current.Sites, next.Sites)
	for _, tc := range []struct {
		revision string
		want     int
	}{{"", http.StatusPreconditionRequired}, {firstRevision, http.StatusConflict}} {
		fields := map[string]any{"body": "<p>Wrong version</p>", "title": "Bad rename", "setup": json.RawMessage(manifest)}
		if tc.revision != "" {
			fields["expected_source_revision"] = tc.revision
		}
		w := doWithToken(t, ro, "PATCH", path, token, fields)
		require.Equal(t, tc.want, w.Code, w.Body.String())
		require.Equal(t, next, readSavedSetup(t, ro, id))
	}
	w = doWithToken(t, ro, "PATCH", path, token, map[string]any{
		"edits": []map[string]string{{"oldText": "unknown", "newText": "wrong"}}, "setup": json.RawMessage(manifest), "expected_source_revision": next.SourceRevision,
	})
	require.NotEqual(t, http.StatusOK, w.Code)
	require.Equal(t, next, readSavedSetup(t, ro, id))
	content := strings.Replace(body, "Today", "Tomorrow", 1)
	withdrawn := patch(map[string]any{"body": content, "expected_source_revision": next.SourceRevision, "setup": map[string]any{}})
	require.JSONEq(t, `{}`, string(withdrawn.Setup))
	require.Equal(t, next.SourceRevision, withdrawn.Artifact.SourceRevision)
	require.Equal(t, 2, withdrawn.Artifact.VersionSeq)
	require.Len(t, withdrawn.Status.Items, 2, "scanned sites stay visible on withdrawal")
	rewrite := patch(map[string]any{"body": "<p>Now</p>", "expected_source_revision": next.SourceRevision, "setup": json.RawMessage(manifest)})
	require.JSONEq(t, manifest, string(rewrite.Setup))
	require.False(t, *rewrite.Marker)
	plain := patch(map[string]any{"body": `<img src="https://new.example.test/private.png">`, "expected_source_revision": rewrite.Artifact.SourceRevision})
	require.JSONEq(t, `{}`, string(plain.Setup))
	require.Equal(t, []string{"https://new.example.test"}, readSavedSetup(t, ro, id).Sites)
	require.Len(t, plain.Status.Items, 1)
	require.Equal(t, "https://new.example.test", plain.Status.Items[0].Origin)
	require.True(t, plain.Status.NeedsReview)
	requests, err := ro.cfg.Connections.Requests().ListArtifactConnectionRequests(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Len(t, requests, 1)
	require.Equal(t, "Built-in suggestion", requests[0].Reason)
	grants, err := ro.cfg.Connections.Grants(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.Empty(t, grants)
	relay, err := ro.cfg.Store.(store.RelayStore).GetRelayGrant(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.False(t, relay.Allowed)
	require.Zero(t, runtime.lookups)
	require.Zero(t, runtime.calls())
}

func TestLibrarySaveURLIngestDoesNotAuthorizeScannedOrigins(t *testing.T) {
	ro := newTestRouter(t)
	token := libraryGrantForSave(t, ro)
	var calls atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>Imported</title></head><body><img src="/logo.png"></body></html>`))
	}))
	t.Cleanup(origin.Close)
	fields := map[string]any{"url": origin.URL + "/path", "network_allowlist": []string{origin.URL}, "setup": map[string]any{}}
	w := doWithToken(t, ro, "POST", "/api/artifacts", token, fields)
	require.Equal(t, http.StatusBadRequest, w.Code)
	require.Zero(t, calls.Load(), "the envelope must be checked before starting a URL import")
	delete(fields, "network_allowlist")
	initial := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, fields), http.StatusCreated)
	require.EqualValues(t, 1, calls.Load())
	require.Empty(t, initial.Artifact.NetworkAllowlist)
	require.True(t, initial.Status.NeedsReview)
	require.Len(t, initial.Status.Items, 1)
	require.Equal(t, origin.URL, initial.Status.Items[0].Origin)
	require.Equal(t, []string{origin.URL}, readSavedSetup(t, ro, initial.Artifact.ID).Sites)
	decisions, err := ro.cfg.Store.ListOriginDecisions(t.Context(), defaultOwnerID, initial.Artifact.ID)
	require.NoError(t, err)
	require.Empty(t, decisions)
}

type failedReceiptStore struct{ Store }

func (s failedReceiptStore) GetArtifactSetup(context.Context, int64, string) (*store.ArtifactSetup, error) {
	return nil, errors.New("receipt unavailable")
}

func TestLibrarySaveKeepsConfirmationWhenReadBackFails(t *testing.T) {
	ro := newTestRouter(t)
	token := libraryGrantForSave(t, ro)
	withPlatformInference(t, ro)
	real := ro.cfg.Store
	ro.cfg.Store = failedReceiptStore{Store: real}
	initial := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{
		"body": "<p>My meetings</p>", "setup": map[string]any{"ai": map[string]string{"reason": "Summarize meetings."}},
	}), http.StatusCreated)
	require.Nil(t, initial.Status)
	require.Empty(t, initial.SetupRevision)
	require.Equal(t, "null", string(initial.Setup))
	ro.cfg.Store = real
	saved := readSavedSetup(t, ro, initial.Artifact.ID)
	require.Equal(t, "Summarize meetings.", saved.AI.Reason)
	path := "/api/artifacts/" + initial.Artifact.ID
	for _, later := range []string{"<p>Later</p>", "<p>Earlier</p>"} {
		wrapped := &advanceBeforeReloadStore{Store: real}
		wrapped.beforeRead = func() {
			// A second writer changes the declaration between our commit
			// and our receipt, possibly without updating the HTML.
			a, err := real.GetArtifact(t.Context(), defaultOwnerID, initial.Artifact.ID)
			require.NoError(t, err)
			readLibrarySave(t, doWithToken(t, ro, "PATCH", path, token, map[string]any{
				"body": later, "expected_source_revision": a.SourceRevision, "setup": map[string]any{},
				"expected_setup_revision": readSavedSetup(t, ro, initial.Artifact.ID).DeclarationRevision(),
			}), http.StatusOK)
		}
		ro.cfg.Store = wrapped
		patch := readLibrarySave(t, doWithToken(t, ro, "PATCH", path, token, map[string]any{
			"body": "<p>Earlier</p>", "expected_source_revision": saved.SourceRevision,
			"expected_setup_revision": saved.DeclarationRevision(), "setup": map[string]any{"ai": map[string]string{"reason": "Suggest a meeting."}},
		}), http.StatusOK)
		require.Nil(t, patch.Status, "never attach a later writer's setup to this revision")
		require.Empty(t, patch.SetupRevision)
		require.Equal(t, "null", string(patch.Setup))
		saved = readSavedSetup(t, ro, initial.Artifact.ID)
		require.Nil(t, saved.AI)
		require.Equal(t, later == "<p>Earlier</p>", patch.Artifact.SourceRevision == saved.SourceRevision)
		earlier, err := ro.readBlobString(t.Context(), patch.Artifact.SourceBlobID)
		require.NoError(t, err)
		require.Equal(t, "<p>Earlier</p>", earlier)
	}
}

func TestLibraryManifestLimits(t *testing.T) {
	ro := newTestRouter(t)
	ro.cfg.Relay.Enabled = true
	services := make(map[string]connectors.VendorProvider)
	var requests []map[string]string
	for i := 0; i <= store.MaxConnectionRequests; i++ {
		id := fmt.Sprintf("calendar-%d", i)
		services[id] = connectors.VendorProvider{Name: id, Toolkit: "calendar", Origins: []string{"https://" + id + ".example.test"}}
		requests = append(requests, map[string]string{"provider": id, "reason": "Show basic meeting details."})
	}
	requests[0]["reason"] = strings.Repeat("日", store.MaxConnectionReasonRunes)
	ro.cfg.Connections = connectors.New(connectors.Config{
		Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets, VendorEnabled: true,
		Vendor: connectors.VendorConfig{SecretKey: "private-operator-key", Providers: services},
	})
	submit := func(count int) error {
		t.Helper()
		data, err := json.Marshal(map[string]any{"connections": requests[:count]})
		require.NoError(t, err)
		_, err = ro.parseArtifactSetup(data)
		return err
	}
	require.NoError(t, submit(store.MaxConnectionRequests))
	require.ErrorContains(t, submit(store.MaxConnectionRequests+1), "at most")
}

func TestLibraryManifestChecksIndependentSetupRevision(t *testing.T) {
	ro := newTestRouter(t)
	token := libraryGrantForSave(t, ro)
	withPlatformInference(t, ro)
	const html = "<p>Today</p>"
	id := createArtifact(t, ro, map[string]any{"title": "Before", "body": html})
	path := "/api/artifacts/" + id
	w := doWithToken(t, ro, "GET", path+"?body=true", token, nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var baseline struct {
		SourceRevision string `json:"source_revision"`
		SetupRevision  string `json:"setup_revision"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &baseline))
	require.NotEmpty(t, baseline.SourceRevision)
	require.Equal(t, "none", baseline.SetupRevision)
	setup := map[string]any{"ai": map[string]string{"reason": "Draft my calendar."}}
	patch := func(fields map[string]any, status int) *httptest.ResponseRecorder {
		t.Helper()
		fields["expected_source_revision"] = baseline.SourceRevision
		result := doWithToken(t, ro, "PATCH", path, token, fields)
		require.Equal(t, status, result.Code, result.Body.String())
		return result
	}
	w = patch(map[string]any{"body": html, "setup": setup}, http.StatusPreconditionRequired)
	require.Contains(t, w.Body.String(), `"resource":"setup"`)
	for _, bad := range []any{"", nil, false} {
		patch(map[string]any{"body": html, "setup": setup, "expected_setup_revision": bad}, http.StatusBadRequest)
	}
	first := readLibrarySave(t, patch(map[string]any{
		"body": html, "setup": setup, "expected_setup_revision": baseline.SetupRevision,
	}, http.StatusOK), http.StatusOK)
	require.Equal(t, baseline.SourceRevision, first.Artifact.SourceRevision)
	require.NotEqual(t, baseline.SetupRevision, first.SetupRevision)
	require.Equal(t, 1, first.Artifact.VersionSeq)
	require.Equal(t, http.StatusOK, submitReview(t, ro, ownerReview(t, ro, id), "ai", "decline").Code)
	reviewed := readSavedSetup(t, ro, id)
	require.Equal(t, "denied", reviewed.Decisions["ai"])
	require.Equal(t, reviewed.DeclarationRevision(), first.SetupRevision)

	for _, stale := range []map[string]any{
		{"body": html, "setup": map[string]any{}},
		{"body": "<p>Tomorrow</p>"},
		{"edits": []map[string]string{{"oldText": "Today", "newText": "Tomorrow"}}},
		{},
	} {
		stale["title"] = "Stale"
		stale["expected_setup_revision"] = baseline.SetupRevision
		w = patch(stale, http.StatusConflict)
		require.Contains(t, w.Body.String(), "source_conflict")
	}
	patch(map[string]any{"body": "<p>Tomorrow</p>"}, http.StatusPreconditionRequired)
	require.Equal(t, reviewed, readSavedSetup(t, ro, id))
	require.Equal(t, html, getArtifactBody(t, ro, id))
	require.Equal(t, "Before", getArtifactMetadata(t, ro, id)["title"])

	// Owner decisions survive an identical save. Legacy metadata-only
	// writes are still independent of either precondition.
	retry := readLibrarySave(t, patch(map[string]any{
		"body": html, "setup": setup, "expected_setup_revision": first.SetupRevision,
	}, http.StatusOK), http.StatusOK)
	require.Equal(t, first.SetupRevision, retry.SetupRevision)
	require.Equal(t, 1, retry.Artifact.VersionSeq)
	renamed := readLibrarySave(t, doWithToken(t, ro, "PATCH", path, token, map[string]any{"title": "Renamed"}), http.StatusOK)
	require.Equal(t, "Renamed", renamed.Artifact.Title)
	require.Equal(t, reviewed, readSavedSetup(t, ro, id))
	cleared := readLibrarySave(t, patch(map[string]any{
		"body": "<p>Tomorrow</p>", "expected_setup_revision": first.SetupRevision,
	}, http.StatusOK), http.StatusOK)
	require.JSONEq(t, "{}", string(cleared.Setup))
	require.NotEqual(t, first.SetupRevision, cleared.SetupRevision)
	// Without an explicit request to remove, older library clients can
	// continue editing HTML using only the source precondition.
	legacy := readLibrarySave(t, doWithToken(t, ro, "PATCH", path, token, map[string]any{
		"body": "<p>Yesterday</p>", "expected_source_revision": cleared.Artifact.SourceRevision,
	}), http.StatusOK)
	require.Equal(t, 3, legacy.Artifact.VersionSeq)
}
