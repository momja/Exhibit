package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/artifactactions"
	"github.com/momja/Exhibit/internal/blob"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/momja/Exhibit/internal/rendertoken"
	"github.com/momja/Exhibit/internal/secrets"
	"github.com/momja/Exhibit/internal/store"
)

// fakeActionRunner records the pages it was asked to load and answers from
// fixed values, so these tests pin the handlers' half: who may ask, whose
// state the run sees, and what gets written back.
type fakeActionRunner struct {
	mu      sync.Mutex
	pages   []string
	lists   int
	actions []artifactactions.Action
	result  *artifactactions.Result
	err     error
}

func (f *fakeActionRunner) List(_ context.Context, page string) ([]artifactactions.Action, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pages = append(f.pages, page)
	f.lists++
	return f.actions, f.err
}

func (f *fakeActionRunner) Call(_ context.Context, page, _ string, _ json.RawMessage) (*artifactactions.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pages = append(f.pages, page)
	return f.result, f.err
}

func strp(s string) *string { return &s }

func TestActionsAnswer503WithoutABrowser(t *testing.T) {
	r := newTestRouter(t)
	id := createArtifact(t, r, map[string]any{"title": "Runs", "body": "<p>runs</p>"})
	for _, w := range []*httptest.ResponseRecorder{
		doJSON(t, r, "GET", "/api/artifacts/"+id+"/actions", nil),
		doJSON(t, r, "POST", "/api/artifacts/"+id+"/actions", map[string]any{"name": "add_run"}),
	} {
		assert.Equal(t, http.StatusServiceUnavailable, w.Code)
		assert.Contains(t, w.Body.String(), "actions_unavailable")
	}
}

func TestListActionsRendersForTheCallerAndCachesPerSource(t *testing.T) {
	r := newTestRouter(t)
	fake := &fakeActionRunner{actions: []artifactactions.Action{{Name: "add_run", Description: "Log a run.", Params: json.RawMessage(`{"type":"object"}`)}}}
	r.cfg.ActionRunner = fake
	id := createArtifact(t, r, map[string]any{"title": "Runs", "body": "<p>runs</p>"})

	for range 2 {
		w := doJSON(t, r, "GET", "/api/artifacts/"+id+"/actions", nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.JSONEq(t, `{"actions":[{"name":"add_run","description":"Log a run.","params":{"type":"object"}}]}`, w.Body.String())
	}
	assert.Equal(t, 1, fake.lists, "an unchanged source is listed once")

	// The page is a top-level render of this artifact under a token for the
	// caller, on the render origin.
	page, err := url.Parse(fake.pages[0])
	require.NoError(t, err)
	assert.Equal(t, "http://render.test/a/"+id, page.Scheme+"://"+page.Host+page.Path)
	claims, err := r.tokens.Verify(page.Query().Get(rendertoken.Param), id)
	require.NoError(t, err)
	assert.Equal(t, int64(1), claims.OwnerID)
	assert.Equal(t, int64(1), claims.ViewerID)

	// A new source is a new list.
	w := doJSON(t, r, "PATCH", "/api/artifacts/"+id, map[string]any{"body": "<p>runs v2</p>"})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	require.Equal(t, http.StatusOK, doJSON(t, r, "GET", "/api/artifacts/"+id+"/actions", nil).Code)
	assert.Equal(t, 2, fake.lists)
}

func TestCallActionWritesBackOnlyWhatTheRunChanged(t *testing.T) {
	r := newTestRouter(t)
	fake := &fakeActionRunner{result: &artifactactions.Result{
		Result:  json.RawMessage(`{"id":"r2","minutes":20}`),
		Changes: map[string]*string{"runs": strp(`[{"id":"r1"},{"id":"r2"}]`), "draft": nil},
	}}
	r.cfg.ActionRunner = fake
	id := createArtifact(t, r, map[string]any{"title": "Runs", "body": "<p>runs</p>"})
	putState(t, r, id, "runs", `[{"id":"r1"}]`)
	putState(t, r, id, "draft", "x")
	putState(t, r, id, "settings", `{"unit":"min"}`)

	w := doJSON(t, r, "POST", "/api/artifacts/"+id+"/actions", map[string]any{"name": "add_run", "args": map[string]any{"minutes": 20}})
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.JSONEq(t, `{"result":{"id":"r2","minutes":20},"changed_keys":["draft","runs"]}`, w.Body.String())
	assert.Equal(t, map[string]string{"runs": `[{"id":"r1"},{"id":"r2"}]`, "settings": `{"unit":"min"}`}, getState(t, r, id))
}

func TestCallActionPassesTheArtifactsRefusalOn(t *testing.T) {
	r := newTestRouter(t)
	r.cfg.ActionRunner = &fakeActionRunner{err: &artifactactions.Error{Code: "invalid_args", Message: "args.minutes must be at least 1"}}
	id := createArtifact(t, r, map[string]any{"title": "Runs", "body": "<p>runs</p>"})
	putState(t, r, id, "runs", "[]")

	w := doJSON(t, r, "POST", "/api/artifacts/"+id+"/actions", map[string]any{"name": "add_run", "args": map[string]any{"minutes": 0}})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.JSONEq(t, `{"error":"args.minutes must be at least 1","code":"invalid_args"}`, w.Body.String())
	assert.Equal(t, map[string]string{"runs": "[]"}, getState(t, r, id))
}

func TestCallActionRefusesMalformedRequestsBeforeRunning(t *testing.T) {
	r := newTestRouter(t)
	fake := &fakeActionRunner{result: &artifactactions.Result{}}
	r.cfg.ActionRunner = fake
	id := createArtifact(t, r, map[string]any{"title": "Runs", "body": "<p>runs</p>"})
	for _, body := range []map[string]any{
		{"name": "Add Run"},
		{"name": ""},
		{"name": "add_run", "args": []int{1}},
		{"name": "add_run", "args": "minutes=20"},
	} {
		w := doJSON(t, r, "POST", "/api/artifacts/"+id+"/actions", body)
		assert.Equal(t, http.StatusBadRequest, w.Code, "%v", body)
	}
	assert.Empty(t, fake.pages)
	assert.Equal(t, http.StatusNotFound, doJSON(t, r, "POST", "/api/artifacts/00000000-0000-4000-8000-000000000000/actions", map[string]any{"name": "add_run"}).Code)
}

func TestAgentsReachActionsOnTheirOwnArtifactsOnly(t *testing.T) {
	pi := agentscope.Scope{OwnerID: 1, ArtifactID: "abc"}
	library := agentscope.Scope{OwnerID: 1, Library: true}
	for _, scope := range []agentscope.Scope{pi, library} {
		assert.True(t, agentScopeAllows(scope, "GET", "/api/artifacts/abc/actions"))
		assert.True(t, agentScopeAllows(scope, "POST", "/api/artifacts/abc/actions"))
		assert.False(t, agentScopeAllows(scope, "DELETE", "/api/artifacts/abc/actions"))
		assert.False(t, agentScopeAllows(scope, "POST", "/api/artifacts/abc/actions/add_run"))
	}
	assert.False(t, agentScopeAllows(pi, "POST", "/api/artifacts/abd/actions"))
	// A library grant still writes no raw state: actions are the way in.
	assert.False(t, agentScopeAllows(library, "PUT", "/api/artifacts/abc/state"))
}

// actionsRunTracker is the demo artifact's logic in miniature (see
// docs/demos/run-tracker.html for the real one).
const actionsRunTracker = `<!doctype html><html><head><title>Runs</title></head><body><ul id="runs"></ul><script>
function runs() { return JSON.parse(localStorage.getItem('runs') || '[]'); }
exhibit.actions.define('add_run', {
  description: 'Log a run. Only its duration is tracked.',
  params: { type: 'object', properties: { minutes: { type: 'number', exclusiveMinimum: 0 } }, required: ['minutes'], additionalProperties: false }
}, function (args) {
  var list = runs();
  var run = { id: 'r' + (list.length + 1), minutes: args.minutes };
  list.push(run);
  localStorage.setItem('runs', JSON.stringify(list));
  return run;
});
</script></body></html>`

// TestActionsRunTheRenderedArtifactEndToEnd is the whole path with a real
// browser: the API mints a render token, Chromium loads the artifact from the
// render surface with the caller's state inlined, the artifact's own handler
// runs, and its change lands in the store. Two calls in a row must both land,
// which only holds if each run starts from what the previous one wrote.
func TestActionsRunTheRenderedArtifactEndToEnd(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)

	dbFile, err := os.CreateTemp("", "test-actions-*.db")
	require.NoError(t, err)
	dbFile.Close()
	t.Cleanup(func() { os.Remove(dbFile.Name()) })
	st, err := store.OpenSQLite(dbFile.Name())
	require.NoError(t, err)
	t.Cleanup(func() { st.Close() })
	bl, err := blob.NewFSStore(t.TempDir())
	require.NoError(t, err)
	box, err := secrets.Load("test-secret", "")
	require.NoError(t, err)

	var render http.Handler
	renderSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { render.ServeHTTP(w, req) }))
	t.Cleanup(renderSrv.Close)
	r := NewRouter(Config{Store: st, Blob: bl, AppOrigin: "http://app.test", RenderOrigin: renderSrv.URL,
		AuthToken: "secret", Secrets: box, Chromium: browser})
	render = r.RenderHandler(st)

	id := createArtifact(t, r, map[string]any{"title": "Runs", "body": actionsRunTracker})

	w := doJSON(t, r, "GET", "/api/artifacts/"+id+"/actions", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	assert.Contains(t, w.Body.String(), `"name":"add_run"`)

	for i, want := range []string{
		`[{"id":"r1","minutes":20}]`,
		`[{"id":"r1","minutes":20},{"id":"r2","minutes":35}]`,
	} {
		minutes := []int{20, 35}[i]
		w := doJSON(t, r, "POST", "/api/artifacts/"+id+"/actions", map[string]any{"name": "add_run", "args": map[string]any{"minutes": minutes}})
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		assert.JSONEq(t, want, getState(t, r, id)["runs"])
	}

	w = doJSON(t, r, "POST", "/api/artifacts/"+id+"/actions", map[string]any{"name": "add_run", "args": map[string]any{"minutes": -5}})
	assert.Equal(t, http.StatusUnprocessableEntity, w.Code)
	assert.Contains(t, w.Body.String(), "args.minutes must be greater than 0")
}
