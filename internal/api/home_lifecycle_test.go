package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func TestHomeBrowserHandoff(t *testing.T) {
	f := newHomeFixture(t)
	g := f.pair(f.ownerTwo)
	path := f.install(g)
	link := "/mobile/open/" + strings.TrimPrefix(path, "/bindings/")
	w := doWithCookie(t, f.ro, "GET", link, f.cookieTwo, nil)
	require.Equal(t, 303, w.Code)
	require.Equal(t, "/artifacts/"+f.artifactTwo, w.Header().Get("Location"))
	require.Equal(t, "no-referrer", w.Header().Get("Referrer-Policy"))
	mismatch := doWithCookie(t, f.ro, "GET", link, sessionCookieFor(t, f.ro.cfg.Store, f.ownerOne, "home-owner-one"), nil)
	require.Equal(t, 404, mismatch.Code)
	require.Equal(t, "private, no-store", mismatch.Header().Get("Cache-Control"))
	require.Empty(t, mismatch.Header().Get("Location"))
	require.Contains(t, mismatch.Body.String(), `href="/settings"`)
	require.NotContains(t, mismatch.Body.String(), f.artifactTwo)
	require.NotContains(t, mismatch.Body.String(), strings.TrimPrefix(path, "/bindings/"))
	require.NotContains(t, mismatch.Body.String(), "mobile/authorize")
	require.Equal(t, 404, doWithCookie(t, f.ro, "GET", link+"?next=https://bad.example/", f.cookieTwo, nil).Code)
	require.Equal(t, 403, doWithToken(t, f.ro, "GET", link, g.App.Access, nil).Code)
	require.Equal(t, 204, f.call(g, "POST", path+"/pause", nil).Code)
	require.Equal(t, 404, doWithCookie(t, f.ro, "GET", link, f.cookieTwo, nil).Code)
	w = f.call(g, "GET", path+"/projection", nil)
	require.Equal(t, 409, w.Code)
	require.Equal(t, "review", w.Header().Get("Jigsmith-Widget-Status"))
	require.Equal(t, "review", w.Header().Get("Exhibit-Widget-Status"), "read by the app from before the rename (Exh-i55c)")
}

func TestHomeLegacyBrowserHandoff(t *testing.T) {
	ro := newTestRouter(t)
	grant := pairLegacyDevice(t, ro)
	app := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return doWithToken(t, ro, method, mobileRoot+path, grant.App.Access, body)
	}
	in := map[string]any{"kind": "daily", "title": "Water", "goal": 8}
	created := homeJSON[struct{ Tool store.MobileTool }](t, app("POST", "/templates", in), 201)
	id := created.Tool.ID
	review := homeJSON[store.HomeResult](t, app("GET", "/library/"+id+"/review", nil), 200)
	approve := map[string]string{"artifact_id": id, "review_token": review.Review.Token}
	accepted := homeJSON[store.HomeResult](t, app("POST", "/bindings", approve), 200)
	link := "/mobile/open/" + accepted.Binding.ID

	// No login cookie exists. Only the page group's owner middleware
	// can establish the same viewer that the artifact page uses.
	open := func() *httptest.ResponseRecorder { return doWithCookie(t, ro, "GET", link, nil, nil) }
	w := open()
	require.Equal(t, 303, w.Code)
	require.Equal(t, "/artifacts/"+id, w.Header().Get("Location"))
	require.NoError(t, ro.cfg.Store.RevokeDevice(t.Context(), defaultOwnerID, grant.Device.ID))
	w = open()
	require.Equal(t, 404, w.Code)
	require.Empty(t, w.Header().Get("Location"))
	require.NotContains(t, w.Body.String(), id)
}

func TestHomeBrowserPredecessor(t *testing.T) {
	f := newHomeFixture(t)
	g := f.pair(f.ownerTwo)
	path := f.install(g)
	api := "/api/artifacts/" + f.artifactTwo + "/state"
	read := func() map[string]string {
		return homeJSON[map[string]string](t, doWithCookie(t, f.ro, "GET", api, f.cookieTwo, nil), 200)
	}
	snapshot := read()
	c := f.command(g, path, 3)
	require.Equal(t, 200, f.call(g, "POST", path+"/actions", c).Code)
	apply := func(method, q string, expected any) int {
		body, err := json.Marshal(map[string]any{"key": "water.v1", "value": "obsolete", "expected": expected})
		require.NoError(t, err)
		r := httptest.NewRequest(method, api+q, bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Jigsmith-Version", strconv.Itoa(c.HeadSeq))
		r.Header.Set("X-Jigsmith-State-Match", "1")
		r.AddCookie(f.cookieTwo)
		w := httptest.NewRecorder()
		f.ro.ServeHTTP(w, r)
		return w.Code
	}
	for _, method := range []string{"PUT", "DELETE"} {
		require.Equal(t, 409, apply(method, "?key=water.v1", store.StateMatch{Value: ptrString(snapshot["water.v1"])}))
	}
	require.Equal(t, 409, apply("DELETE", "", store.StateMatch{All: snapshot}))
	f.command(g, path, 4)
	require.Equal(t, 204, apply("DELETE", "?key=water.v1", store.StateMatch{Value: ptrString(read()["water.v1"])}))
	require.Equal(t, 204, apply("DELETE", "", store.StateMatch{All: read()}))
	require.Empty(t, read())
}
func ptrString(v string) *string { return &v }

func TestHomeQuotaAndBlobLifecycle(t *testing.T) {
	r, dir := newTestRouterWithBlobDir(t)
	id := createArtifact(t, r, map[string]any{"body": "12345678"})
	raw, err := os.ReadFile("../homewidget/examples/daily.json")
	require.NoError(t, err)
	api := "/api/artifacts/" + id + "/home-widget"
	current := homeJSON[homeDocument](t, doJSON(t, r, "GET", api, nil), 200)
	n := int64(len(raw))
	draft := homeDraft{Body: string(raw), ExpectedHome: &current.HomeRevision, ExpectedSource: &current.SourceRevision}
	r.cfg.Entitlements = enforcing(7 + n)
	before := quotaBlobContents(t, dir)
	quotaRefusal(t, doJSON(t, r, "PUT", api, draft), 7+n, 8, n, n)
	require.Equal(t, before, quotaBlobContents(t, dir))
	r.cfg.Entitlements = enforcing(8 + n)
	current = homeJSON[homeDocument](t, doJSON(t, r, "PUT", api, draft), 200)
	require.Equal(t, n+8, storageUsed(t, r))
	require.Equal(t, current, homeJSON[homeDocument](t, doJSON(t, r, "PUT", api, draft), 200))
	current = homeJSON[homeDocument](t, doJSON(t, r, "DELETE", api, draft), 200)
	require.Empty(t, current.Body)
	require.Equal(t, n+8, storageUsed(t, r))
	require.Equal(t, 204, doJSON(t, r, "DELETE", "/api/artifacts/"+id, nil).Code)
	require.Empty(t, quotaBlobContents(t, dir))
}

func TestHomeSuspensionAndRateLimit(t *testing.T) {
	f := newHomeFixture(t)
	g := f.pair(f.ownerTwo)
	path := f.install(g)
	cmd := f.command(g, path, 3)
	f.ro.cfg.Mobile.StopWrites = true
	blocked := f.call(g, "POST", path+"/actions", cmd)
	require.Equal(t, 403, blocked.Code)
	require.Equal(t, "paused", blocked.Header().Get("Jigsmith-Widget-Status"))
	require.Equal(t, "paused", blocked.Header().Get("Exhibit-Widget-Status"))
	require.NotContains(t, f.call(g, "GET", path+"/projection", nil).Body.String(), "action_ref")
	f.ro.cfg.Mobile.StopWrites = false
	f.command(g, path, 3)
	var throttled bool
	for range 30 {
		w := f.call(g, "POST", path+"/actions", cmd)
		if w.Code == 429 {
			require.NotEmpty(t, w.Header().Get("Retry-After"))
			throttled = true
			break
		}
		require.Equal(t, 200, w.Code, w.Body.String())
	}
	require.True(t, throttled)
	f.command(g, path, 4)
}

func TestHomeSimultaneousSave(t *testing.T) {
	ctx := context.Background()
	f := newHomeFixture(t)
	doc := f.document
	results := make(chan error, 2)
	for _, title := range []string{"Blue", "Green"} {
		go func() {
			_, err := f.ro.saveHome(ctx, f.ownerTwo, f.artifactTwo, homeDraft{Body: strings.Replace(doc.Body, "Water", title, 1),
				ExpectedHome: &doc.HomeRevision, ExpectedSource: &doc.SourceRevision}, false, store.Provenance{})
			results <- err
		}()
	}
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	require.NoError(t, a)
	require.ErrorIs(t, b, store.ErrHomeChanged)
	head, err := f.ro.cfg.Store.HeadVersionSeq(ctx, f.ownerTwo, f.artifactTwo)
	require.NoError(t, err)
	require.Equal(t, doc.HeadSeq+1, head)
}

func TestHomeActionsHonorHostedProtection(t *testing.T) {
	f := newHomeFixture(t)
	g := f.pair(f.ownerTwo)
	path := f.install(g)
	cmd := f.command(g, path, 3)
	ctx := t.Context()
	s := f.ro.cfg.Store
	viewer := store.ViewerID(f.ownerTwo)
	before, err := s.GetStateAsViewer(ctx, viewer, f.artifactTwo)
	require.NoError(t, err)
	revision := f.document.SourceRevision
	require.NoError(t, s.SetActionPolicy(ctx, f.ownerTwo, f.artifactTwo, revision, store.ActionPolicy{SourceRevision: revision}))

	// Even a control issued before approval can no longer change raw state.
	require.Equal(t, 403, f.call(g, "POST", path+"/actions", cmd).Code)
	projection := f.call(g, "GET", path+"/projection", nil)
	require.Equal(t, 200, projection.Code)
	require.NotContains(t, projection.Body.String(), "action_ref")
	edit := store.StateEdit{Version: cmd.HeadSeq, Expected: &store.StateMatch{All: before}}
	require.ErrorIs(t, s.CompareStateAsViewer(ctx, viewer, f.artifactTwo, edit), store.ErrActionRequired)
	after, err := s.GetStateAsViewer(ctx, viewer, f.artifactTwo)
	require.NoError(t, err)
	require.Equal(t, before, after)
}
