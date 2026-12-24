package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/mcpapi"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ownerReview(t *testing.T, ro *Router, id string) *accessReview {
	t.Helper()
	a, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.NotNil(t, a)
	v, err := ro.currentReview(t.Context(), a)
	require.NoError(t, err)
	require.NotNil(t, v)
	return v
}

func submitReview(t *testing.T, ro *Router, v *accessReview, key, decision string, alter ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	in, err := json.Marshal(reviewRequest{Revision: v.Revision, Item: key, Decision: decision})
	require.NoError(t, err)
	id := v.Setup.ArtifactID
	r := httptest.NewRequest(http.MethodPut, "/api/artifacts/"+id+"/setup", bytes.NewReader(in))
	r.Header.Set("Authorization", authHeader())
	r.Header.Set("Origin", ro.cfg.AppOrigin)
	r.Header.Set("X-Jigsmith-State-Channel", ro.tokens.ArtifactChannel(id, defaultOwnerID))
	r.Header.Set("Content-Type", "application/json")
	for _, fn := range alter {
		fn(r)
	}
	w := httptest.NewRecorder()
	ro.ServeHTTP(w, r)
	return w
}

type editDuringDetailRead struct {
	Store
	afterRead func()
}

func (s editDuringDetailRead) GetArtifactReadableBy(ctx context.Context, viewer store.ViewerID, id string) (*store.Artifact, error) {
	a, err := s.Store.GetArtifactReadableBy(ctx, viewer, id)
	if a != nil && err == nil {
		s.afterRead()
	}
	return a, err
}

func TestOwnerReviewDuringSourceEdit(t *testing.T) {
	ro := newTestRouter(t)
	withPlatformInference(t, ro)
	token := libraryGrantForSave(t, ro)
	setup := func(reason string) map[string]any {
		return map[string]any{"ai": map[string]string{"reason": reason}}
	}
	saved := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{
		"title": "First draft", "body": "<p>One</p>", "setup": setup("Summarize the draft."),
	}), http.StatusCreated)
	path := "/artifacts/" + saved.Artifact.ID
	// Commit the edit after the viewer read but before the setup lookup.
	edits := []string{"Second draft"}
	reads := 0
	ro.cfg.Store = editDuringDetailRead{Store: ro.cfg.Store, afterRead: func() {
		reads++
		if len(edits) == 0 {
			return
		}
		name := edits[0]
		edits = edits[1:]
		saved = readLibrarySave(t, doWithToken(t, ro, "PATCH", "/api"+path, token, map[string]any{
			"title": name, "body": "<p>" + name + "</p>", "setup": setup("Suggest a title."),
			"expected_source_revision": saved.Artifact.SourceRevision, "expected_setup_revision": saved.SetupRevision,
		}), http.StatusOK)
	}}
	w := doJSON(t, ro, "GET", path, nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, 2, reads)
	require.Contains(t, w.Body.String(), "Second draft")
	require.Contains(t, w.Body.String(), "Suggest a title.")
	require.Contains(t, w.Body.String(), "data-review-src=")
	require.NotContains(t, w.Body.String(), "First draft")

	// Constant edits must neither loop nor mix versions.
	reads, edits = 0, []string{"Third draft", "Fourth draft"}
	w = doJSON(t, ro, "GET", path, nil)
	require.Equal(t, http.StatusConflict, w.Code)
	require.Equal(t, 2, reads)
	require.NotContains(t, w.Body.String(), "data-review-src=")
	require.True(t, ownerReview(t, ro, saved.Artifact.ID).NeedsReview())
}

func TestOwnerReviewTracksOnlyNewNeeds(t *testing.T) {
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	ai := withPlatformInference(t, ro)
	token := libraryGrantForSave(t, ro)
	manifest := func(why string) map[string]any {
		return map[string]any{"ai": map[string]any{"reason": why, "optional": true}, "connections": []map[string]string{{"provider": "team-calendar", "reason": "Show meetings."}}}
	}
	body := `<script>fetch('https://calendar.example.test/list')</script>`
	first := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{"title": "Briefing", "body": body, "setup": manifest("Pick an agenda.")}), 201)
	id := first.Artifact.ID
	path := "/api/artifacts/" + id
	initial := ownerReview(t, ro, id)
	require.Len(t, initial.Items, 4, "one site, even though the scan and service identify it")
	require.True(t, initial.NeedsReview())
	for _, p := range []string{"/artifacts/" + id, "/artifacts/" + id + "?review_access=untrusted"} {
		w := doJSON(t, ro, http.MethodGet, p, nil)
		require.Equal(t, 200, w.Code)
		require.Contains(t, w.Body.String(), "data-review-src=")
		require.Contains(t, w.Body.String(), "Pick an agenda.")
		require.Contains(t, w.Body.String(), "Calendar builder")
		require.Equal(t, 1, strings.Count(w.Body.String(), assetURL("connections/google-calendar-2020.svg")),
			"the service gets its configured toolkit logo, even when the provider ID is an alias")
	}
	require.Equal(t, initial.Revision, ownerReview(t, ro, id).Revision, "GET must not record a decision")
	require.Zero(t, ai.calls())
	require.Zero(t, ai.lookups)
	for _, bad := range []struct{ key, action string }{{"site:https://other.test", "allow"}, {"ai", "spend"}, {initial.Items[0].Key, "allow"}, {"", "allow"}} {
		require.Equal(t, 400, submitReview(t, ro, initial, bad.key, bad.action).Code)
	}
	site := "site:https://calendar.example.test"
	require.Equal(t, 200, submitReview(t, ro, initial, site, "allow").Code)
	require.Equal(t, 409, submitReview(t, ro, initial, site, "allow").Code, "lost response does not replay a decision")
	require.Equal(t, 409, submitReview(t, ro, initial, "ai", "allow").Code, "stale tab")
	second := ownerReview(t, ro, id)
	require.Equal(t, 200, submitReview(t, ro, second, "ai", "decline").Code)
	require.Equal(t, 200, submitReview(t, ro, ownerReview(t, ro, id), "", "defer").Code)
	later := ownerReview(t, ro, id)
	require.False(t, later.NeedsReview())
	require.Equal(t, "deferred", later.Items[0].Status)
	require.Equal(t, "approved", later.Items[1].Status)
	require.Equal(t, "deferred", later.Items[2].Status)
	require.Equal(t, "denied", later.Items[3].Status)
	require.NotContains(t, doJSON(t, ro, "GET", "/artifacts/"+id, nil).Body.String(), "data-review-src=")
	save := func(html string, setup map[string]any) *accessReview {
		t.Helper()
		readLibrarySave(t, doWithToken(t, ro, "PATCH", path, token, map[string]any{
			"body": html, "setup": setup, "expected_source_revision": contentRevisionForTest(t, ro, id),
			"expected_setup_revision": readSavedSetup(t, ro, id).DeclarationRevision(),
		}), 200)
		return ownerReview(t, ro, id)
	}
	updated := save(body+"<p>New title</p>", manifest("A new reason."))
	require.False(t, updated.NeedsReview())
	require.Equal(t, 409, submitReview(t, ro, later, "ai", "allow").Code)
	require.Empty(t, save("<main>Offline</main>", map[string]any{}).Items)
	readded := save(body, manifest("One more reason."))
	require.False(t, readded.NeedsReview())
	require.Equal(t, "denied", readded.Items[3].Status)
	withSite := save(body+`<img src="https://new.example.test/file"><img src="http://insecure.example.test/file">`, manifest("Pick an agenda."))
	var fresh []string
	for _, it := range withSite.Items {
		if it.New {
			fresh = append(fresh, it.Key)
		}
	}
	require.Equal(t, []string{"site:https://new.example.test"}, fresh)
	require.Equal(t, 400, submitReview(t, ro, withSite, "site:http://insecure.example.test", "allow").Code)
	require.Equal(t, 200, submitReview(t, ro, withSite, "site:https://new.example.test", "decline").Code)
	require.False(t, ownerReview(t, ro, id).NeedsReview())
	require.Equal(t, 200, submitReview(t, ro, ownerReview(t, ro, id), "ai", "allow").Code)
	a, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.True(t, a.InferenceApproved)
	require.Equal(t, []string{"https://calendar.example.test"}, a.NetworkAllowlist)
	require.Zero(t, ai.calls())
}

func TestReviewRemembersRevocationsAfterOwnerEdit(t *testing.T) {
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	withPlatformInference(t, ro)
	ctx := t.Context()
	token := libraryGrantForSave(t, ro)
	id := createArtifact(t, ro, map[string]any{"title": "Events", "body": "<h1>My events</h1>"})
	path := "/api/artifacts/" + id
	ownerSave := func(fields map[string]any) {
		t.Helper()
		w := doJSON(t, ro, http.MethodPatch, path, fields)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	}
	account := saveCalendarAccount(t, ro, "work", "Work")
	_, err := ro.cfg.Connections.Grant(ctx, defaultOwnerID, id, connectors.GrantRequest{ConnectionID: account.ID})
	require.NoError(t, err)
	relay := ro.cfg.Store.(store.RelayStore)
	require.NoError(t, relay.SetRelayGrant(ctx, defaultOwnerID, id, store.RelayGrant{Allowed: true}))
	ownerSave(map[string]any{"inference_approved": true, "network_allowlist": []string{
		"https://calendar.example.test", "https://weather.example.test", "https://unrelated.example.test",
	}})

	// One site comes only from the service, the other only from the source.
	// None of the already satisfied requests needs an initial review.
	request := func() *mcpapi.SetupStatus {
		t.Helper()
		saved := readLibrarySave(t, doWithToken(t, ro, http.MethodPatch, path, token, map[string]any{
			"body": `<script>fetch('https://weather.example.test/today')</script>`,
			"setup": map[string]any{
				"ai":          map[string]string{"reason": "Summarize my day."},
				"connections": []map[string]string{{"provider": "team-calendar", "reason": "Read meetings."}},
			},
			"expected_source_revision": contentRevisionForTest(t, ro, id), "expected_setup_revision": "none",
		}), http.StatusOK)
		require.NotNil(t, saved.Status)
		require.Len(t, saved.Status.Items, 5)
		return saved.Status
	}
	require.False(t, request().NeedsReview)
	require.Empty(t, readSavedSetup(t, ro, id).Decisions)
	ownerSave(map[string]any{"body": "<h1>My changes</h1>", "expected_source_revision": contentRevisionForTest(t, ro, id)})
	retired, err := ro.cfg.Store.GetArtifactSetup(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	require.Nil(t, retired)
	ownerSave(map[string]any{"inference_approved": false, "network_allowlist": []string{}})
	require.NoError(t, relay.SetRelayGrant(ctx, defaultOwnerID, id, store.RelayGrant{}))

	renewed := request()
	assert.Equal(t, map[string]string{
		"ai": "denied", "relay": "denied",
		"site:https://calendar.example.test": "denied", "site:https://weather.example.test": "denied",
	}, readSavedSetup(t, ro, id).Decisions)
	assert.False(t, renewed.NeedsReview)
	assert.False(t, ownerReview(t, ro, id).NeedsReview())
	assert.NotContains(t, doJSON(t, ro, "GET", "/artifacts/"+id, nil).Body.String(), "data-review-src=")
}

func TestReviewPrivateAcrossAccountSwitchAndSharing(t *testing.T) {
	in := newGrantedInstance(t)
	ro := in.ro
	ro.cfg.MCPURL = "https://agents.example.test/mcp"
	withPlatformInference(t, ro)
	enableCalendarConnections(ro)
	account := saveCalendarAccount(t, ro, "my-private-calendar", "Personal calendar account")
	token := func(cookie *http.Cookie) string {
		return decodeIssuedAgentGrant(t, doWithCookie(t, ro, "POST", "/api/agent-grants", cookie, map[string]string{"label": "Home assistant"})).Token
	}
	one, two := token(in.cookieOne), token(in.cookieTwo)
	const reason = "Private suggested feature."
	result := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", one, map[string]any{"title": "Private briefing", "body": "<h1>Today</h1>", "setup": map[string]any{
		"ai":          map[string]string{"reason": reason},
		"connections": []map[string]string{{"provider": "team-calendar", "reason": "Show my meetings."}},
	}}), 201)
	id := result.Artifact.ID
	path := "/artifacts/" + id
	discover := "/api/agent/connections?artifact_id=" + id
	ownerPage := in.get(t, path, in.cookieOne)
	require.Contains(t, ownerPage.Body.String(), `aria-label="Review Personal calendar account"`)
	require.NotContains(t, ownerPage.Body.String(), account.ExternalRef)
	checkMissing := func() {
		t.Helper()
		w := in.get(t, path, in.cookieTwo)
		require.Equal(t, 404, w.Code)
		require.Contains(t, w.Body.String(), "Check your account")
		for _, private := range []string{reason, "Private briefing", "Home assistant", account.Name, account.ID} {
			require.NotContains(t, w.Body.String(), private)
		}
		require.Equal(t, 404, doWithToken(t, ro, "GET", discover, two, nil).Code)
	}
	checkMissing()
	v := ownerReview(t, ro, id)
	for _, alter := range []func(*http.Request){
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+one) },
		func(r *http.Request) { r.Header.Del("Authorization"); r.AddCookie(in.cookieTwo) },
		func(r *http.Request) {
			r.Header.Del("Authorization")
			r.AddCookie(in.cookieOne)
			r.Header.Del("X-Jigsmith-State-Channel")
		},
		func(r *http.Request) {
			r.Header.Del("Authorization")
			r.AddCookie(in.cookieOne)
			r.Header.Set("Origin", ro.cfg.RenderOrigin)
		},
	} {
		w := submitReview(t, ro, v, "ai", "allow", alter)
		require.Equal(t, 403, w.Code, w.Body.String())
	}
	_, err := ro.cfg.Store.CreateGrant(t.Context(), in.ownerOne, id, in.ownerTwo)
	require.NoError(t, err)
	// The recipient can make an independent relay decision. Even the
	// presence of an owner's request stays out of their prompt lookup.
	policy, err := ro.relayPolicy(t.Context(), in.ownerTwo, result.Artifact)
	require.NoError(t, err)
	req := httptest.NewRequest(http.MethodGet, "/api"+path+"/relay-grant", nil)
	req.AddCookie(in.cookieTwo)
	req.Header.Set("X-Jigsmith-Relay-Policy", policy)
	grant := httptest.NewRecorder()
	ro.ServeHTTP(grant, req)
	require.Equal(t, http.StatusOK, grant.Code)
	require.JSONEq(t, `{"allowed":false}`, grant.Body.String())
	require.NotEmpty(t, grant.Header().Get(promptRevisionHeader))

	share, err := ro.cfg.Store.CreateAnonymousLink(t.Context(), in.ownerOne, id)
	require.NoError(t, err)
	owner := func(r *http.Request) { r.Header.Del("Authorization"); r.AddCookie(in.cookieOne) }
	require.Equal(t, 409, submitReview(t, ro, v, "ai", "allow", owner).Code, "new recipients change the warning")
	require.Equal(t, 404, doWithToken(t, ro, "GET", discover, two, nil).Code)
	require.Equal(t, 404, submitReview(t, ro, v, "ai", "allow", func(r *http.Request) {
		r.Header.Del("Authorization")
		r.AddCookie(in.cookieTwo)
		r.Header.Set("X-Jigsmith-State-Channel", ro.tokens.ArtifactChannel(id, in.ownerTwo))
	}).Code)
	preview := func(viewer int64, cookie *http.Cookie) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api"+path+"/preview", nil)
		req.AddCookie(cookie)
		req.Header.Set("X-Jigsmith-State-Channel", ro.tokens.ArtifactChannel(id, viewer))
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, req)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		return w
	}
	ownerPreview := preview(in.ownerOne, in.cookieOne)
	require.Contains(t, ownerPreview.Body.String(), `"setup_id":"`+v.Setup.ID+`"`)
	require.NotContains(t, ownerPreview.Body.String(), reason)
	for _, res := range []*httptest.ResponseRecorder{
		in.get(t, path+"?review_access="+v.Setup.ID, in.cookieTwo),
		preview(in.ownerTwo, in.cookieTwo),
		renderGet(t, ro, ro.shareURL(share.ID)),
		doWithCookie(t, ro, "GET", "/api"+path+"/export", in.cookieOne, nil),
	} {
		require.Equal(t, 200, res.Code)
		for _, private := range []string{reason, "Home assistant", account.Name, account.ID, v.Setup.ID, `id="access-review"`, `id="review-access-open"`} {
			assert.NotContains(t, res.Body.String(), private)
		}
	}
	v = ownerReview(t, ro, id)
	require.True(t, v.Shared)
	require.Equal(t, 200, submitReview(t, ro, v, "ai", "allow", owner).Code)
	// A subsequent non-MCP edit retires the declaration. The host must
	// open a fresh page instead of mixing new code with these old prompts.
	require.Equal(t, 200, doWithCookie(t, ro, "PATCH", "/api"+path, in.cookieOne, map[string]string{"body": "<p>Updated</p>"}).Code)
	require.NotContains(t, preview(in.ownerOne, in.cookieOne).Body.String(), "setup_id")
	_, err = ro.cfg.Store.DeleteArtifact(t.Context(), in.ownerOne, id)
	require.NoError(t, err)
	checkMissing()
}

func TestDiscoveryDuringSourceEdit(t *testing.T) {
	ro := newTestRouter(t)
	token := libraryGrantForSave(t, ro)
	saved := readLibrarySave(t, doWithToken(t, ro, "POST", "/api/artifacts", token, map[string]any{
		"body": `<img src="https://first.example.test/photo">`,
	}), http.StatusCreated)
	id := saved.Artifact.ID
	path := "/api/agent/connections?artifact_id=" + id
	wrapped := &advanceBeforeReloadStore{Store: ro.cfg.Store}
	ro.cfg.Store = wrapped
	changeSite := func(host string) {
		saved = readLibrarySave(t, doWithToken(t, ro, "PATCH", "/api/artifacts/"+id, token, map[string]any{
			"body":                     `<img src="https://` + host + `.example.test/photo">`,
			"expected_source_revision": saved.Artifact.SourceRevision, "expected_setup_revision": saved.SetupRevision,
		}), http.StatusOK)
	}
	wrapped.afterRead = func() { changeSite("second") }
	w := doWithToken(t, ro, "GET", path, token, nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Contains(t, w.Body.String(), "https://second.example.test")
	require.NotContains(t, w.Body.String(), "first.example.test")

	wrapped.afterRead = func() {
		changeSite("third")
		wrapped.afterRead = func() { changeSite("fourth") }
	}
	w = doWithToken(t, ro, "GET", path, token, nil)
	require.Equal(t, http.StatusConflict, w.Code)
	require.NotContains(t, w.Body.String(), "setup_status")
}

func TestDiscoveryScopeAndCustomOriginPrivacy(t *testing.T) {
	ro, reg := newScopedTestRouter(t)
	token := libraryGrantForSave(t, ro)
	id := createOwnArtifact(t, ro)
	scope, err := reg.Issue(1, id, "")
	require.NoError(t, err)
	const path = "/api/agent/connections"
	for _, cred := range []string{scope.Token(), "secret"} {
		require.Equal(t, 403, doWithToken(t, ro, "GET", path, cred, nil).Code)
	}
	w := doWithToken(t, ro, "GET", path, token, nil)
	require.Equal(t, 200, w.Code)
	require.Contains(t, w.Body.String(), `"enabled":false`)
	require.Contains(t, w.Header().Get("Cache-Control"), "no-store")
	ro.cfg.Relay.Enabled = true
	cfg := connectors.Config{CustomEnabled: true, Store: ro.cfg.Store.(*store.SQLiteStore), Box: ro.cfg.Secrets}
	ro.cfg.Connections = connectors.New(cfg)
	for _, host := range []string{"linked.example.test", "hidden.example.test"} {
		account, err := ro.cfg.Connections.Create(t.Context(), 1, connectors.CreateRequest{Name: "Secret account", Recipe: "basic", AccessURL: "https://person:password@" + host + "/private/path"}, connectors.UnlimitedLimits())
		require.NoError(t, err)
		if strings.HasPrefix(host, "linked") {
			_, err = ro.cfg.Connections.Grant(t.Context(), 1, id, connectors.GrantRequest{ConnectionID: account.ID})
			require.NoError(t, err)
		}
	}
	cfg.CustomEnabled = false
	ro.cfg.Connections = connectors.New(cfg)
	for _, suffix := range []string{"", "?artifact_id=" + id} {
		w := doWithToken(t, ro, "GET", path+suffix, token, nil)
		require.Equal(t, 200, w.Code)
		for _, private := range []string{"Secret account", "person", "password", "/private", "hidden.example.test", "basic", "endpoint", "header", "connection_id"} {
			require.NotContains(t, w.Body.String(), private)
		}
		var out mcpapi.Directory
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &out))
		require.NotNil(t, out.Enabled)
		require.True(t, *out.Enabled)
		require.Empty(t, out.Providers)
		if suffix == "" {
			require.Empty(t, out.Connections)
			continue
		}
		require.Len(t, out.Connections, 1)
		require.Equal(t, "active", out.Connections[0].Status)
		require.Equal(t, []string{"https://linked.example.test"}, out.Connections[0].Origins)
	}
}

func TestOnlyForegroundPresentationConsumesTheFirstReview(t *testing.T) {
	ro := newTestRouter(t)
	withPlatformInference(t, ro)
	token := libraryGrantForSave(t, ro)
	saved := readLibrarySave(t, doWithToken(t, ro, http.MethodPost, "/api/artifacts", token, map[string]any{
		"body":  "<main>Daily briefing</main>",
		"setup": map[string]any{"ai": map[string]string{"reason": "Summarize the day."}},
	}), http.StatusCreated)
	id := saved.Artifact.ID
	page := "/artifacts/" + id
	v := ownerReview(t, ro, id)
	for _, value := range []string{"prefetch", "prefetch;prerender"} {
		r := httptest.NewRequest(http.MethodGet, page, nil)
		r.Header.Set("Authorization", authHeader())
		r.Header.Set("Sec-Purpose", value)
		w := httptest.NewRecorder()
		ro.ServeHTTP(w, r)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, w.Body.String(), "data-review-src=")
	}
	require.True(t, ownerReview(t, ro, id).NeedsReview())
	require.Equal(t, 400, submitReview(t, ro, v, "ai", "seen").Code)
	require.Equal(t, 200, submitReview(t, ro, v, "", "seen").Code)
	require.Equal(t, 409, submitReview(t, ro, v, "ai", "allow").Code)
	seen := ownerReview(t, ro, id)
	require.False(t, seen.NeedsReview())
	require.Equal(t, "pending", seen.Items[0].Status)
	require.True(t, seen.Items[0].Unanswered)
	later := doJSON(t, ro, http.MethodGet, page, nil).Body.String()
	require.NotContains(t, later, "data-review-src=")
	require.Contains(t, later, `id="review-access-open"`)
	a, err := ro.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.False(t, a.InferenceApproved)
	require.Equal(t, 200, submitReview(t, ro, seen, "", "defer").Code)
	require.Equal(t, "deferred", ownerReview(t, ro, id).Items[0].Status)
}

func TestReviewReflectsOperatorRestrictionsAndOptionalDependencies(t *testing.T) {
	ro := newTestRouter(t)
	enableCalendarConnections(ro)
	token := libraryGrantForSave(t, ro)
	const site = "https://calendar.example.test"
	req := map[string]any{
		"body": "<main>Agenda</main>",
		"setup": map[string]any{"connections": []map[string]any{{
			"provider": "team-calendar", "reason": "Show scheduled meetings.", "optional": true,
		}}},
	}
	save := func() *httptest.ResponseRecorder {
		return doWithToken(t, ro, http.MethodPost, "/api/artifacts", token, req)
	}
	id := readLibrarySave(t, save(), 201).Artifact.ID
	v := ownerReview(t, ro, id)
	require.Len(t, v.Items, 3)
	for _, item := range v.Items {
		require.True(t, item.Optional, item.Kind)
	}
	require.Equal(t, "Google Calendar", v.Items[1].Services)
	ro.cfg.Relay.OperatorDenyOrigins = []string{site}
	disabled := ownerReview(t, ro, id)
	require.Len(t, disabled.Items, 1)
	require.Equal(t, "unavailable", disabled.Items[0].Status)
	require.False(t, disabled.NeedsReview())
	page := doJSON(t, ro, "GET", "/artifacts/"+id, nil)
	require.Equal(t, http.StatusOK, page.Code)
	require.NotContains(t, page.Body.String(), "google-calendar-2020.svg")
	require.Contains(t, page.Body.String(), `class="ph ph-plugs"`)
	require.Equal(t, 409, submitReview(t, ro, v, "relay", "allow").Code)
	services := doWithToken(t, ro, http.MethodGet, "/api/agent/connections", token, nil)
	require.Equal(t, http.StatusOK, services.Code)
	require.NotContains(t, services.Body.String(), "team-calendar")
	require.Equal(t, 400, save().Code)
}

func TestSetupEventsStayPrivateOnSharedBoards(t *testing.T) {
	in := newGrantedInstance(t)
	require.NoError(t, in.ro.cfg.Store.UpdateArtifact(t.Context(), in.ownerOne, in.granted,
		map[string]any{"share_state_mode": store.ShareStateShared}))
	srv := httptest.NewServer(in.ro)
	t.Cleanup(srv.Close)
	owner := openStateStream(t, srv, in.granted, in.cookieOne)
	recipient := openStateStream(t, srv, in.granted, in.cookieTwo)
	in.ro.setupFeed.Publish(in.granted, in.ownerOne)
	require.Equal(t, "setup", owner.next(t))
	recipient.quiet(t, "sharing saved data doesn't share the owner's requests")
}
