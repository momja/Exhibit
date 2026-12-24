package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/actionworker"
	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/momja/Jigsmith/internal/mcpserver"
	"github.com/momja/Jigsmith/internal/store"
)

// The worker re-execs the current binary. Give the test binary the same
// private entry point as cmd/server without configuring a server or database.
func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == actionworker.Subcommand {
		if actionworker.Serve(os.Stdin, os.Stdout) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func testActionRunner(t *testing.T) *actionworker.Runner {
	t.Helper()
	worker := actionworker.New()
	t.Cleanup(worker.Close)
	return worker
}

func hostedTracker(t *testing.T, r *Router) string {
	t.Helper()
	r.cfg.Actions = testActionRunner(t)
	return createArtifact(t, r, map[string]any{"title": "Run log", "body": runTrackerSource(t)})
}

func approveTracker(t *testing.T, r *Router, id string, grants ...string) {
	t.Helper()
	a, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	res := doJSON(t, r, "PUT", "/api/artifacts/"+id+"/actions/approval", map[string]any{
		"source_revision": a.SourceRevision, "modify": true, "grants": grants,
	})
	require.Equal(t, 204, res.Code, res.Body.String())
}

func logRunRequest(t *testing.T, list string) map[string]any {
	t.Helper()
	var l map[string]any
	require.NoError(t, json.Unmarshal([]byte(list), &l))
	require.Equal(t, "ready", l["status"], list)
	return map[string]any{
		"version": l["version"], "revision": l["revision"], "operation_id": l["operation_id"],
		"name": "log_run", "arguments": map[string]any{"miles": 5, "date": "2026-12-13", "note": "  trail  "},
	}
}

func TestHostedActionsWithoutOpenBrowser(t *testing.T) {
	r, reg := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	r.cfg.MCPURL = "https://agents.example.test/mcp"
	issued := issueAgentGrant(t, r, "Trail assistant")
	other := issueAgentGrant(t, r, "Another assistant")
	pi, err := reg.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	h := mcpHarness{id: id, session: newMCPHarness(t, &mcpserver.HTTPAPI{BaseURL: srv.URL, Token: issued.Token})}
	path := "/api/artifacts/" + id + "/actions"
	before, failed := h.call(t, "list_actions", nil)
	require.False(t, failed, before)
	require.Contains(t, before, "approval_required")
	require.NotContains(t, before, "remove_run")
	for _, token := range []string{pi.Token(), issued.Token} {
		require.Equal(t, 403, doWithToken(t, r, "PUT", path+"/approval", token, nil).Code)
		require.Equal(t, 403, doWithToken(t, r, "PUT", "/api/artifacts/"+id+"/state", token, map[string]any{"key": "k", "value": "raw"}).Code)
	}
	approveTracker(t, r, id, issued.Grant.ID)
	require.Contains(t, doWithToken(t, r, "GET", path, other.Token, nil).Body.String(), "approval_required")
	require.Equal(t, 409, doJSON(t, r, "DELETE", "/api/artifacts/"+id+"/state", nil).Code)

	piInput := logRunRequest(t, doWithToken(t, r, "GET", path, pi.Token(), nil).Body.String())
	list, failed := h.call(t, "list_actions", nil)
	require.False(t, failed, list)
	args := logRunRequest(t, list)
	saved, failed := h.call(t, "call_action", args)
	require.False(t, failed, saved)
	require.Contains(t, saved, `"committed":true`)
	replay, failed := h.call(t, "call_action", args)
	require.False(t, failed, replay)
	require.JSONEq(t, saved, replay)
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	require.Contains(t, state[trackerKey], `"km":8.05`)
	require.Contains(t, state[trackerKey], `"note":"trail"`)

	stale := doWithToken(t, r, "POST", path, pi.Token(), piInput)
	require.Equal(t, 409, stale.Code, stale.Body.String())
	var conflict map[string]any
	require.NoError(t, json.Unmarshal(stale.Body.Bytes(), &conflict))
	require.Equal(t, "state_conflict", conflict["code"])
	require.Equal(t, false, conflict["committed"])
	require.Equal(t, float64(0), conflict["expected_revision"])
	require.Equal(t, float64(1), conflict["current_revision"])
	args["operation_id"] = "another-attempt"
	res, err := h.session.CallTool(t.Context(), &mcp.CallToolParams{Name: "call_action", Arguments: args})
	require.NoError(t, err)
	require.True(t, res.IsError)
	require.Equal(t, conflict, res.StructuredContent)

	oversized := logRunRequest(t, list)
	oversized["artifact_id"] = id
	oversized["arguments"] = map[string]any{"note": strings.Repeat("x", 64<<10)}
	res, err = h.session.CallTool(t.Context(), &mcp.CallToolParams{Name: "call_action", Arguments: oversized})
	require.NoError(t, err)
	require.True(t, res.IsError)
	refused, ok := res.StructuredContent.(map[string]any)
	require.True(t, ok)
	require.Equal(t, "request_too_large", refused["code"])
	require.Equal(t, false, refused["committed"])
	require.EqualValues(t, 64<<10, refused["limit_bytes"])

	args["name"] = "remove_run"
	piInput["name"] = "remove_run"
	require.Equal(t, 403, doWithToken(t, r, "POST", path, pi.Token(), piInput).Code)
	denied, failed := h.call(t, "call_action", args)
	require.True(t, failed)
	require.Contains(t, denied, "not_allowed")
	args = logRunRequest(t, doWithToken(t, r, "GET", path, pi.Token(), nil).Body.String())
	args["arguments"] = map[string]any{"date": "2026-02-30", "km": 2}
	rejected := doWithToken(t, r, "POST", path, pi.Token(), args)
	require.Equal(t, 422, rejected.Code, rejected.Body.String())
	require.Contains(t, rejected.Body.String(), "action_rejected")
	after, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	require.Equal(t, state, after)
}

type actionFunc func(context.Context, actionworker.Invocation) (json.RawMessage, error)

func (f actionFunc) Run(ctx context.Context, in actionworker.Invocation) (json.RawMessage, error) {
	return f(ctx, in)
}

func TestHostedActionConflictWhileRunning(t *testing.T) {
	r := newTestRouter(t)
	id := hostedTracker(t, r)
	approveTracker(t, r, id)
	path := "/api/artifacts/" + id + "/actions"
	args := logRunRequest(t, doJSON(t, r, "GET", path, nil).Body.String())
	calls := 0
	r.cfg.Actions = actionFunc(func(ctx context.Context, in actionworker.Invocation) (json.RawMessage, error) {
		calls++
		// A competing owner import must finish while the worker is running.
		err := r.cfg.Store.ImportState(ctx, defaultOwnerID, id, map[string]string{trackerKey: `{"runs":[],"imported":true}`}, true)
		require.NoError(t, err)
		return json.Marshal(map[string]any{"append": map[string]any{"collection": "runs", "record": map[string]any{"id": in.Context.ID, "km": 8.05, "date": "2026-12-13", "note": ""}}})
	})
	resp := doJSON(t, r, "POST", path, args)
	require.Equal(t, 409, resp.Code, resp.Body.String())
	require.Contains(t, resp.Body.String(), "state_conflict")
	require.Equal(t, 1, calls)
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	require.JSONEq(t, `{"runs":[],"imported":true}`, state[trackerKey])
}

// A credential that can author HTML still cannot switch protected data back
// to unrestricted storage or give itself new action privileges.
func TestHostedActionAuthorCannotEscalate(t *testing.T) {
	r, reg := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	pi, err := reg.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)
	approveTracker(t, r, id)
	path := "/api/artifacts/" + id
	old := logRunRequest(t, doWithToken(t, r, "GET", path+"/actions", pi.Token(), nil).Body.String())
	original := contentRevisionForTest(t, r, id)
	policy, err := r.stateStore.GetActionPolicy(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)

	// Another editor cannot broaden the grant from a stale settings view.
	stale := doJSON(t, r, "PUT", path+"/actions/approval", map[string]any{"source_revision": original, "modify": true})
	require.Equal(t, 409, stale.Code, stale.Body.String())
	edit := func(body string) {
		t.Helper()
		change := doWithToken(t, r, "PATCH", path, pi.Token(), map[string]any{"body": body, "expected_source_revision": contentRevisionForTest(t, r, id)})
		require.Equal(t, 200, change.Code, change.Body.String())
	}
	edit(runTrackerSource(t) + "<!-- edited -->")
	list := doWithToken(t, r, "GET", path+"/actions", pi.Token(), nil)
	require.Contains(t, list.Body.String(), "approval_required")
	require.Equal(t, 403, doWithToken(t, r, "POST", path+"/actions", pi.Token(), old).Code)
	stale = doJSON(t, r, "PUT", path+"/actions/approval", map[string]any{"source_revision": original, "approval": policy.Approval, "modify": true})
	require.Equal(t, 409, stale.Code, stale.Body.String())
	edit("<p>Legacy HTML</p>")
	require.Equal(t, 403, doWithToken(t, r, "POST", path+"/state/import", pi.Token(), map[string]string{}).Code)
	for _, runner := range []ActionRunner{r.cfg.Actions, nil} {
		r.cfg.Actions = runner
		for _, method := range []string{"PUT", "DELETE"} {
			w := doJSON(t, r, method, path+"/state", map[string]string{"key": "any", "value": "raw"})
			require.Equal(t, 409, w.Code, w.Body.String())
			require.Contains(t, w.Body.String(), "action_required")
		}
	}
}

func TestHostedActionRejectsWorkerOverreachAndRevocation(t *testing.T) {
	r, reg := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	pi, err := reg.Issue(defaultOwnerID, id, "")
	require.NoError(t, err)
	approveTracker(t, r, id)
	path := "/api/artifacts/" + id + "/actions"
	args := logRunRequest(t, doWithToken(t, r, "GET", path, pi.Token(), nil).Body.String())
	r.cfg.Actions = actionFunc(func(context.Context, actionworker.Invocation) (json.RawMessage, error) {
		return json.RawMessage(`{"remove":{"collection":"runs","id":"other"}}`), nil
	})
	w := doWithToken(t, r, "POST", path, pi.Token(), args)
	require.Equal(t, 422, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "invalid_effect")
	r.cfg.Actions = actionFunc(func(_ context.Context, in actionworker.Invocation) (json.RawMessage, error) {
		reg.Revoke(pi)
		return json.Marshal(map[string]any{"append": map[string]any{"collection": "runs", "record": map[string]any{"id": in.Context.ID, "km": 8.05, "date": "2026-12-13", "note": ""}}})
	})
	w = doWithToken(t, r, "POST", path, pi.Token(), args)
	require.Equal(t, 403, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), "revoked")
	state, err := r.stateStore.GetStateAsViewer(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	require.Empty(t, state)
}

func TestHostedActionRefusesWidgetSession(t *testing.T) {
	r, reg := newScopedTestRouter(t)
	id := hostedTracker(t, r)
	approveTracker(t, r, id)
	home, err := reg.IssueDocument(defaultOwnerID, id, "native", agentscope.Home)
	require.NoError(t, err)
	homeCredential := doWithToken(t, r, "GET", "/api/agent/credential", home.Token(), nil)
	require.Equal(t, 200, homeCredential.Code)
	require.JSONEq(t, `{"scope":"artifact","artifact_id":"`+id+`","widget_only":true}`, homeCredential.Body.String())
	widget, err := reg.IssueDocument(defaultOwnerID, id, "background", agentscope.Gallery)
	require.NoError(t, err)
	credential := doWithToken(t, r, "GET", "/api/agent/credential", widget.Token(), nil)
	require.Equal(t, 200, credential.Code)
	require.JSONEq(t, `{"scope":"artifact","artifact_id":"`+id+`","widget_only":true}`, credential.Body.String())
	path := "/api/artifacts/" + id
	input := logRunRequest(t, doJSON(t, r, "GET", path+"/actions", nil).Body.String())
	for _, tc := range []struct {
		method, sub string
		status      int
	}{
		{"GET", "", 200}, {"GET", "/state", 200}, {"GET", "/assets", 200},
		{"GET", "/actions", 403}, {"POST", "/actions", 403},
		{"PUT", "/state", 403}, {"DELETE", "/state", 403}, {"PATCH", "", 403}, {"DELETE", "/widget", 403},
	} {
		for _, grant := range []*agentscope.Grant{widget, home} {
			w := doWithToken(t, r, tc.method, path+tc.sub, grant.Token(), input)
			require.Equal(t, tc.status, w.Code, "%s %s: %s", tc.method, tc.sub, w.Body.String())
		}
	}
	a, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	w := doWithToken(t, r, "PUT", path+"/widget", widget.Token(), map[string]any{"body": "<p>Tile</p>", "expected_widget_revision": a.WidgetRevision})
	require.Equal(t, 200, w.Code, w.Body.String())
}

func TestHostedActionQueueBoundsPreparation(t *testing.T) {
	r := newTestRouter(t)
	id := hostedTracker(t, r)
	approveTracker(t, r, id)
	path := "/api/artifacts/" + id + "/actions"
	args := logRunRequest(t, doJSON(t, r, "GET", path, nil).Body.String())
	r.actionQueue = newActionQueue(1)
	release, ok := r.actionQueue.enter(t.Context())
	require.True(t, ok)
	// A stale request would produce 409 if it had read the log. It must
	// instead be rejected before discovery, preparation or execution.
	args["revision"] = 100
	resp := doJSON(t, r, "POST", path, args)
	require.Equal(t, 503, resp.Code, resp.Body.String())
	require.Contains(t, resp.Body.String(), `"code":"busy"`)
	release()
	for range 2 {
		resp = doJSON(t, r, "POST", path, args)
		require.Equal(t, 409, resp.Code, "a failed call must release its slot")
	}
}

func TestActionQueueCancellationReleasesAdmission(t *testing.T) {
	q := newActionQueue(2)
	release, ok := q.enter(t.Context())
	require.True(t, ok)
	defer release()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, ok = q.enter(ctx)
	require.False(t, ok)
	require.Len(t, q.admitted, 1)
}

func TestProtectedActionPanelWhenWorkerDisabled(t *testing.T) {
	r := newTestRouter(t)
	id := hostedTracker(t, r)
	approveTracker(t, r, id)
	r.cfg.Actions = nil
	w := doJSON(t, r, "GET", "/partials/edit-actions?artifact="+id, nil)
	require.Equal(t, 200, w.Code, w.Body.String())
	require.Contains(t, w.Body.String(), `id="action-protected"`)
	require.Contains(t, w.Body.String(), "Actions are disabled on this server")
	require.NotContains(t, w.Body.String(), "action-settings#save")
}
