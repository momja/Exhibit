package api

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/momja/Exhibit/internal/actionworker"
	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The agent action routes (mct-ioe4): discovery and a call that runs the
// artifact's own handler outside any browser.
//
// The store's tests own the transaction; actionworker's own suite owns the
// engine, isolation and parity. These fix the route: what an agent is told the
// artifact accepts, whose rows a call writes, that the commit is conditional on
// the revision and source it was computed from, that a replay answers with the
// original decision, and that the committed revision is announced before the
// request — and therefore before an agent's turn — ends.

// actionFixtureBody is a portable artifact whose declarations are real (the
// ingest path activates it) and whose handlers do not need to be, because the
// fake runner below answers for them. One action is deliberately browser-only.
const actionFixtureBody = `<!doctype html>
<html><body>
<div id="history"></div>
<script type="application/json" id="exhibit-portable-manifest">
{
  "format": 1,
  "name": "Run Log",
  "state": { "key": "exhibit.test.runner.v1", "schema": { "type": "object" } },
  "actions": {
    "log_run": {
      "title": "Log a run",
      "description": "Record one run. Miles are converted to kilometres.",
      "version": 2,
      "exposed": true,
      "retry": "replay",
      "input": {
        "type": "object",
        "properties": {
          "distance": { "type": "number", "description": "How far the run was." },
          "unit": { "type": "string", "enum": ["km", "mi"], "default": "km" }
        },
        "required": ["distance"],
        "additionalProperties": false
      },
      "result": { "type": "object" }
    },
    "remove_run": {
      "title": "Remove a run",
      "description": "Delete one logged run by its id.",
      "version": 1,
      "exposed": true,
      "retry": "replay",
      "input": { "type": "object", "properties": { "runId": { "type": "string" } }, "required": ["runId"] },
      "result": { "type": "object" }
    },
    "import_state": {
      "title": "Import data",
      "description": "Replace the saved runs with an imported document.",
      "version": 1,
      "exposed": false,
      "retry": "none",
      "input": { "type": "object", "properties": { "runs": { "type": "array" } }, "required": ["runs"] },
      "result": { "type": "object" }
    }
  }
}
</script>
<script>
window.ExhibitPortable.define({ actions: {
  log_run: function (state, args, ctx) { return { state: state, result: {} }; },
  remove_run: function (state, args, ctx) { return { state: state, result: {} }; },
  import_state: function (state, args, ctx) { return { state: state, result: {} }; }
} });
</script>
</body></html>`

// actionFixtureBodyV2 is the same artifact with its handler text changed, for
// proving a call resolved from the old source cannot commit under the new one.
const actionFixtureBodyV2 = `<!doctype html>
<html><body>
<div id="history"></div>
<script type="application/json" id="exhibit-portable-manifest">
{
  "format": 1,
  "name": "Run Log",
  "state": { "key": "exhibit.test.runner.v1", "schema": { "type": "object" } },
  "actions": {
    "log_run": {
      "title": "Log a run",
      "description": "Record one run, gathered differently now.",
      "version": 2,
      "exposed": true,
      "retry": "replay",
      "input": { "type": "object", "properties": { "distance": { "type": "number" } }, "required": ["distance"] },
      "result": { "type": "object" }
    }
  }
}
</script>
<script>
window.ExhibitPortable.define({ actions: {
  log_run: function (state, args, ctx) { /* the edited handler */ return { state: state, result: {} }; }
} });
</script>
</body></html>`

// fakeActionRunner answers for the artifact's handlers so the route's own
// decisions can be driven one at a time. Its default behaviour mirrors the
// sample tracker: append a run whose id is the operation id.
type fakeActionRunner struct {
	mu      sync.Mutex
	runs    []actionworker.Request
	runFunc func(ctx context.Context, req actionworker.Request) (actionworker.Outcome, error)
}

func (f *fakeActionRunner) Run(ctx context.Context, req actionworker.Request) (actionworker.Outcome, error) {
	f.mu.Lock()
	f.runs = append(f.runs, req)
	run := f.runFunc
	f.mu.Unlock()
	if run != nil {
		return run(ctx, req)
	}
	var args struct {
		Distance float64 `json:"distance"`
		Unit     string  `json:"unit"`
	}
	if err := json.Unmarshal(req.Args, &args); err != nil {
		return actionworker.Outcome{Failure: &actionworker.Failure{Code: actionworker.CodeInvalidArgs, Message: "bad args"}}, nil
	}
	km := args.Distance
	if args.Unit == "mi" {
		km *= 1.609344
	}
	km = math.Round(km*100) / 100
	var state struct {
		Runs []map[string]any `json:"runs"`
	}
	if err := json.Unmarshal(req.State, &state); err != nil {
		return actionworker.Outcome{}, err
	}
	date := req.Today
	if req.Date != "" {
		date = req.Date
	}
	state.Runs = append(state.Runs, map[string]any{"id": req.OperationID, "date": date, "km": km})
	next, err := json.Marshal(state)
	if err != nil {
		return actionworker.Outcome{}, err
	}
	result, err := json.Marshal(map[string]any{"run": state.Runs[len(state.Runs)-1]})
	if err != nil {
		return actionworker.Outcome{}, err
	}
	return actionworker.Outcome{State: next, Result: result}, nil
}

func (f *fakeActionRunner) recorded() []actionworker.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]actionworker.Request(nil), f.runs...)
}

// newActionRouter is the ordinary test router with an injected runner, so a
// route test never compiles a JavaScript engine of its own.
func newActionRouter(t *testing.T, runner ActionRunner) *Router {
	t.Helper()
	r := newTestRouter(t)
	r.cfg.ActionRunner = runner
	return r
}

func createActionArtifact(t *testing.T, r *Router, title, body string) string {
	t.Helper()
	return createArtifact(t, r, map[string]any{"title": title, "body": body, "network_allowlist": []string{}})
}

func listActionsView(t *testing.T, r *Router, artifactID string) actionListView {
	t.Helper()
	w := doJSON(t, r, http.MethodGet, "/api/artifacts/"+artifactID+"/actions", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var view actionListView
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view))
	return view
}

func callAction(t *testing.T, r *Router, artifactID string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return doJSON(t, r, http.MethodPost, "/api/artifacts/"+artifactID+"/actions", body)
}

func decodeActionCall(t *testing.T, w *httptest.ResponseRecorder) actionCallView {
	t.Helper()
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var view actionCallView
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view))
	return view
}

func actionRefusalCode(w *httptest.ResponseRecorder) string {
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &body)
	return body.Code
}

// Discovery is a read of the manifest: no handler runs, only exposed actions
// are offered, and a legacy document honestly answers "none".
func TestListArtifactActionsReadsTheManifestWithoutRunningIt(t *testing.T) {
	runner := &fakeActionRunner{}
	r := newActionRouter(t, runner)
	id := createActionArtifact(t, r, "Run Log", actionFixtureBody)

	view := listActionsView(t, r, id)
	assert.Equal(t, id, view.ArtifactID)
	assert.Equal(t, store.PortableProtocolV2, view.Protocol)
	assert.Equal(t, "exhibit.test.runner.v1", view.StateKey)
	assert.NotEmpty(t, view.SourceRevision)

	names := make([]string, 0, len(view.Actions))
	for _, action := range view.Actions {
		names = append(names, action.Name)
	}
	assert.Equal(t, []string{"log_run", "remove_run"}, names,
		"only exposed actions are agent surfaces; import_state is browser-only")

	logRun := view.Actions[0]
	assert.Equal(t, "Log a run", logRun.Title)
	assert.Equal(t, 2, logRun.Version)
	assert.Equal(t, "replay", logRun.Retry)
	require.NotNil(t, logRun.Input)
	assert.Equal(t, "object", logRun.Input.Type)
	assert.Equal(t, []string{"distance"}, logRun.Input.Required)
	assert.False(t, logRun.Input.AdditionalProperties, "additionalProperties:false reaches the agent as data")
	require.Contains(t, logRun.Input.Properties, "distance")
	assert.Equal(t, "number", logRun.Input.Properties["distance"].Type)
	require.Contains(t, logRun.Input.Properties, "unit")
	assert.Len(t, logRun.Input.Properties["unit"].Enum, 2)

	assert.Empty(t, runner.recorded(), "discovery executes no artifact code")

	legacy := createActionArtifact(t, r, "Plain", "<html><body>no manifest</body></html>")
	legacyView := listActionsView(t, r, legacy)
	assert.Empty(t, legacyView.Actions)
	assert.Zero(t, legacyView.Protocol, "a legacy artifact reports protocol 0 rather than an error")
	assert.Empty(t, legacyView.StateKey)
}

// A call commits the handler's whole state document under the manifest's state
// key, at the revision it read, and announces the committed revision before it
// answers — which is what lets an open page update while the agent is still
// composing its reply.
func TestCallArtifactActionCommitsAtTheRevisionItRead(t *testing.T) {
	runner := &fakeActionRunner{}
	r := newActionRouter(t, runner)
	id := createActionArtifact(t, r, "Run Log", actionFixtureBody)

	// Subscribe as the state principal before the call: a notification that
	// only arrives after the response would still pass a naive assertion, so
	// this one reads the channel before the call has returned.
	sub := r.stateEventHub.subscribe(stateEventScope{artifactID: id, principal: store.ViewerID(defaultOwnerID)})
	defer sub.close()

	w := callAction(t, r, id, map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 5.0, "unit": "mi"},
		"operation_id": "op-route-1", "date": "2026-08-01", "today": "2026-08-02",
	})
	view := decodeActionCall(t, w)
	assert.Equal(t, "op-route-1", view.OperationID)
	assert.Equal(t, "log_run", view.Action)
	assert.Equal(t, 2, view.ActionVersion)
	assert.NotEqual(t, store.StateRevisionInitial, view.Revision)
	assert.False(t, view.Replayed)
	assert.NotEmpty(t, view.Result)

	select {
	case revision := <-sub.revisions():
		assert.Equal(t, view.Revision, revision, "the announced revision is the one the commit returned")
	default:
		t.Fatal("the commit was not announced during the request: an open page would stay stale until the turn ended")
	}

	runs := runner.recorded()
	require.Len(t, runs, 1)
	assert.Equal(t, "log_run", runs[0].Action, "the worker runs the declared action")
	assert.Equal(t, 2, runs[0].ActionVersion, "and the version the manifest declares")
	assert.Equal(t, "op-route-1", runs[0].OperationID)
	assert.Equal(t, "2026-08-02", runs[0].Today)
	assert.Equal(t, "2026-08-01", runs[0].Date)
	assert.True(t, runs[0].ExposedOnly)
	assert.JSONEq(t, `{}`, string(runs[0].State), "no saved document yet reads as the empty object")

	saved, err := r.stateStore.ReadPortableState(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	assert.Equal(t, view.Revision, saved.Revision)
	var document struct {
		Runs []struct {
			ID   string  `json:"id"`
			Date string  `json:"date"`
			Km   float64 `json:"km"`
		} `json:"runs"`
	}
	require.NoError(t, json.Unmarshal([]byte(saved.State["exhibit.test.runner.v1"]), &document))
	require.Len(t, document.Runs, 1)
	assert.Equal(t, "op-route-1", document.Runs[0].ID)
	assert.Equal(t, "2026-08-01", document.Runs[0].Date)
	assert.Equal(t, 8.05, document.Runs[0].Km)

	// A caller that did not name an operation id gets one back to keep.
	second := decodeActionCall(t, callAction(t, r, id, map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 1.0}, "today": "2026-08-02",
	}))
	assert.Regexp(t, `^op-`, second.OperationID)
	assert.NotEqual(t, view.Revision, second.Revision)
}

// A lost acknowledgement is the case receipts exist for: re-sending the same
// operation answers with the decision the first attempt recorded, applies
// nothing, and leaves the revision alone.
func TestCallArtifactActionReplaysTheOriginalResponse(t *testing.T) {
	attempts := 0
	runner := &fakeActionRunner{runFunc: func(_ context.Context, req actionworker.Request) (actionworker.Outcome, error) {
		attempts++
		// The state is a function of the arguments, as a real handler's is, so
		// the same operation id with a different change fingerprints differently.
		state, err := json.Marshal(map[string]any{"runs": []any{
			map[string]any{"id": "op-replay", "args": json.RawMessage(req.Args)},
		}})
		if err != nil {
			return actionworker.Outcome{}, err
		}
		return actionworker.Outcome{
			State:  state,
			Result: json.RawMessage(fmt.Sprintf(`{"attempt":%d}`, attempts)),
		}, nil
	}}
	r := newActionRouter(t, runner)
	id := createActionArtifact(t, r, "Run Log", actionFixtureBody)

	body := map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 5.0},
		"operation_id": "op-replay", "today": "2026-08-02",
	}
	first := decodeActionCall(t, callAction(t, r, id, body))
	assert.JSONEq(t, `{"attempt":1}`, string(first.Result))
	assert.False(t, first.Replayed)

	replay := decodeActionCall(t, callAction(t, r, id, body))
	assert.True(t, replay.Replayed)
	assert.Equal(t, first.Revision, replay.Revision, "a replay changes nothing, not even the revision")
	assert.JSONEq(t, `{"attempt":1}`, string(replay.Result),
		"the answer is the original decision, not whatever a re-run produced")

	saved, err := r.stateStore.ReadPortableState(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	assert.Contains(t, saved.State["exhibit.test.runner.v1"], `"op-replay"`)

	// The same id for a different change is not a retry.
	reused := callAction(t, r, id, map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 6.0},
		"operation_id": "op-replay", "today": "2026-08-02",
	})
	require.Equal(t, http.StatusConflict, reused.Code, reused.Body.String())
	assert.Equal(t, "operation_reused", actionRefusalCode(reused))
}

// The commit is a compare-and-swap: a writer that lands between the read and
// the commit wins, and the action is refused rather than overwriting it.
func TestCallArtifactActionConflictsWithAConcurrentWrite(t *testing.T) {
	r := newActionRouter(t, &fakeActionRunner{})
	id := createActionArtifact(t, r, "Run Log", actionFixtureBody)

	read, err := r.stateStore.ReadPortableState(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)

	runner := &fakeActionRunner{runFunc: func(ctx context.Context, req actionworker.Request) (actionworker.Outcome, error) {
		// Another writer — a second agent, a browser tab, an import — commits
		// on top of the revision this call read.
		_, err := r.stateStore.CommitPortableState(ctx, store.ViewerID(defaultOwnerID), id, store.PortableStateCommit{
			ExpectedRevision: read.Revision,
			OperationID:      "op-concurrent",
			ActionHash:       "concurrent@v1",
			Set:              map[string]string{"exhibit.test.runner.v1": `{"runs":[{"id":"theirs"}]}`},
		})
		require.NoError(t, err)
		return actionworker.Outcome{State: json.RawMessage(`{"runs":[{"id":"op-loser"}]}`), Result: json.RawMessage(`{}`)}, nil
	}}
	r.cfg.ActionRunner = runner

	w := callAction(t, r, id, map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 5.0},
		"operation_id": "op-loser", "today": "2026-08-02",
	})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, "state_conflict", actionRefusalCode(w))

	saved, err := r.stateStore.ReadPortableState(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	assert.JSONEq(t, `{"runs":[{"id":"theirs"}]}`, saved.State["exhibit.test.runner.v1"],
		"the competing write survives; the stale action did not overwrite it")
}

// A handler resolved from a source that has since been replaced must not commit:
// the state revision cannot see a body edit, so the source is pinned separately.
func TestCallArtifactActionRefusesASourceThatChangedUnderIt(t *testing.T) {
	r := newActionRouter(t, &fakeActionRunner{})
	id := createActionArtifact(t, r, "Run Log", actionFixtureBody)
	_, revision := sourceSnapshot(t, r, id)

	runner := &fakeActionRunner{runFunc: func(context.Context, actionworker.Request) (actionworker.Outcome, error) {
		edit := doJSON(t, r, http.MethodPatch, "/api/artifacts/"+id, map[string]any{
			"body": actionFixtureBodyV2, "expected_source_revision": revision,
		})
		require.Equal(t, http.StatusOK, edit.Code, edit.Body.String())
		return actionworker.Outcome{State: json.RawMessage(`{"runs":[]}`), Result: json.RawMessage(`{}`)}, nil
	}}
	r.cfg.ActionRunner = runner

	w := callAction(t, r, id, map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 5.0}, "today": "2026-08-02",
	})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, "source_conflict", actionRefusalCode(w))

	saved, err := r.stateStore.ReadPortableState(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	assert.Empty(t, saved.State, "nothing was written under the replaced source")
}

// Every refusal keeps the caller's next step visible: bad arguments and the
// artifact's own refusal are 422 with the artifact's message, an undeclared or
// browser-only action says so, and a legacy artifact is refused before its code
// is loaded.
func TestCallArtifactActionReportsTheArtifactsOwnRefusals(t *testing.T) {
	runner := &fakeActionRunner{runFunc: func(context.Context, actionworker.Request) (actionworker.Outcome, error) {
		return actionworker.Outcome{Failure: &actionworker.Failure{
			Code:    actionworker.CodeInvalidArgs,
			Message: "Enter a distance greater than zero.",
			Field:   "distance",
		}}, nil
	}}
	r := newActionRouter(t, runner)
	id := createActionArtifact(t, r, "Run Log", actionFixtureBody)
	legacy := createActionArtifact(t, r, "Plain", "<html><body>no manifest</body></html>")

	refused := callAction(t, r, id, map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 0.0}, "today": "2026-08-02",
	})
	require.Equal(t, http.StatusUnprocessableEntity, refused.Code, refused.Body.String())
	var failure struct {
		Code  string `json:"code"`
		Error string `json:"error"`
		Field string `json:"field"`
	}
	require.NoError(t, json.Unmarshal(refused.Body.Bytes(), &failure))
	assert.Equal(t, actionworker.CodeInvalidArgs, failure.Code)
	assert.Equal(t, "Enter a distance greater than zero.", failure.Error)
	assert.Equal(t, "distance", failure.Field)

	// The artifact's refusal happened inside the runner, so the runner was
	// called; nothing was committed.
	saved, err := r.stateStore.ReadPortableState(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	assert.Empty(t, saved.State)

	unexposed := callAction(t, r, id, map[string]any{
		"name": "import_state", "args": map[string]any{"runs": []any{}}, "today": "2026-08-02",
	})
	require.Equal(t, http.StatusUnprocessableEntity, unexposed.Code, unexposed.Body.String())
	assert.Equal(t, actionworker.CodeNotExposed, actionRefusalCode(unexposed))

	unknown := callAction(t, r, id, map[string]any{"name": "log_a_walk", "today": "2026-08-02"})
	require.Equal(t, http.StatusUnprocessableEntity, unknown.Code)
	assert.Equal(t, actionworker.CodeUnknownAction, actionRefusalCode(unknown))

	assert.Equal(t, http.StatusBadRequest, callAction(t, r, id, map[string]any{
		"name": "LOG_RUN", "today": "2026-08-02",
	}).Code)
	assert.Equal(t, http.StatusBadRequest, callAction(t, r, id, map[string]any{
		"name": "log_run", "args": "5", "today": "2026-08-02",
	}).Code)
	assert.Equal(t, http.StatusBadRequest, callAction(t, r, id, map[string]any{
		"name": "log_run", "operation_id": "has spaces", "today": "2026-08-02",
	}).Code)
	assert.Equal(t, http.StatusBadRequest, callAction(t, r, id, map[string]any{
		"name": "log_run", "today": "02/08/2026",
	}).Code)

	notPortable := callAction(t, r, legacy, map[string]any{"name": "log_run", "today": "2026-08-02"})
	require.Equal(t, http.StatusConflict, notPortable.Code, notPortable.Body.String())
	assert.Equal(t, "artifact_not_portable", actionRefusalCode(notPortable))
}

// The routes use the same authorization as the state routes: a person may act
// on what they can read, an agent only on what it owns, and anything else is
// the 404 a missing id gets.
func TestArtifactActionsAuthorizeTheOwnerAndOnlyItsAgents(t *testing.T) {
	r, reg := newScopedTestRouter(t)
	r.cfg.ActionRunner = &fakeActionRunner{}
	id := createActionArtifact(t, r, "Run Log", actionFixtureBody)
	foreign := seedForeignArtifact(t, r)

	assert.NotEmpty(t, listActionsView(t, r, id).Actions, "the owner reaches their own actions")

	w := doJSON(t, r, http.MethodGet, "/api/artifacts/"+foreign+"/actions", nil)
	assert.Equal(t, http.StatusNotFound, w.Code, "a person cannot read another owner's artifact")
	w = callAction(t, r, foreign, map[string]any{"name": "log_run", "today": "2026-08-02"})
	assert.Equal(t, http.StatusNotFound, w.Code)

	// An agent grant on its owner's artifact reaches that artifact.
	ownGrant, err := reg.Issue(otherOwner, foreign, "")
	require.NoError(t, err)
	w = doWithToken(t, r, http.MethodGet, "/api/artifacts/"+foreign+"/actions", ownGrant.Token(), nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var foreignView actionListView
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &foreignView))
	assert.Empty(t, foreignView.Actions, "that artifact is legacy and declares no actions")
	w = doWithToken(t, r, http.MethodPost, "/api/artifacts/"+foreign+"/actions", ownGrant.Token(),
		map[string]any{"name": "log_run", "today": "2026-08-02"})
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())
	assert.Equal(t, "artifact_not_portable", actionRefusalCode(w),
		"a legacy artifact is refused before its code is loaded")

	// A grant scoped to an artifact somebody else owns reaches nothing.
	foreignGrant, err := reg.Issue(otherOwner, id, "")
	require.NoError(t, err)
	w = doWithToken(t, r, http.MethodGet, "/api/artifacts/"+id+"/actions", foreignGrant.Token(), nil)
	assert.Equal(t, http.StatusNotFound, w.Code,
		"an agent credential cannot spend an artifact shared with its owner")
	w = doWithToken(t, r, http.MethodPost, "/api/artifacts/"+id+"/actions", foreignGrant.Token(),
		map[string]any{"name": "log_run", "today": "2026-08-02"})
	assert.Equal(t, http.StatusNotFound, w.Code)

	// An agent reaches the actions route but never a raw portable commit.
	w = doWithToken(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit", foreignGrant.Token(),
		map[string]any{"expected_revision": "0", "operation_id": "op", "action_hash": "h", "set": map[string]string{"k": "v"}})
	assert.Equal(t, http.StatusForbidden, w.Code, "a grant cannot name keys and values directly")
}

// The commit writes the effective state principal's rows, which is the viewer's
// unless the artifact shares one board. Two people with their own state must not
// see each other's runs.
func TestArtifactActionsWriteTheViewersOwnState(t *testing.T) {
	in := newTwoOwnerInstance(t)
	in.ro.cfg.ActionRunner = &fakeActionRunner{}
	ownerCookie := sessionCookieFor(t, in.ro.cfg.Store, in.ownerOne, "portable-action-owner")

	created := doAs(t, in.ro, http.MethodPost, "/api/artifacts", ownerCookie, map[string]any{
		"title": "Owner one's tracker", "body": actionFixtureBody, "network_allowlist": []string{},
	})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var payload map[string]any
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &payload))
	artifactID := payload["artifact"].(map[string]any)["id"].(string)
	_, err := in.ro.cfg.Store.CreateGrant(t.Context(), in.ownerOne, artifactID, in.ownerTwo)
	require.NoError(t, err)

	call := map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 5.0},
		"operation_id": "op-owner", "date": "2026-08-01", "today": "2026-08-02",
	}
	first := doAs(t, in.ro, http.MethodPost, "/api/artifacts/"+artifactID+"/actions", ownerCookie, call)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())

	recipientCall := map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 3.0},
		"operation_id": "op-recipient", "date": "2026-08-02", "today": "2026-08-02",
	}
	second := doAs(t, in.ro, http.MethodPost, "/api/artifacts/"+artifactID+"/actions", in.cookieTwo, recipientCall)
	require.Equal(t, http.StatusOK, second.Code, second.Body.String())

	ownerEverView := func(cookie *http.Cookie) map[string]string {
		w := doAs(t, in.ro, http.MethodGet, "/api/artifacts/"+artifactID+"/portable-state", cookie, nil)
		require.Equal(t, http.StatusOK, w.Code, w.Body.String())
		var view portableStateView
		require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view))
		return view.State
	}
	ownerState := ownerEverView(ownerCookie)
	recipientState := ownerEverView(in.cookieTwo)
	assert.Contains(t, ownerState["exhibit.test.runner.v1"], "op-owner")
	assert.NotContains(t, ownerState["exhibit.test.runner.v1"], "op-recipient",
		"an 'own' artifact gives each viewer their own rows")
	assert.Contains(t, recipientState["exhibit.test.runner.v1"], "op-recipient")
}

// The packaged handler runs with no browser, no DOM and no network at all: the
// same sample the browser and the standalone download use, invoked through the
// route and the real worker.
func TestCallArtifactActionRunsThePackagedHandlerWithoutABrowser(t *testing.T) {
	source, err := os.ReadFile("../../dev/samples/run-tracker/artifact.html")
	require.NoError(t, err)

	runner := actionworker.NewRunner(actionworker.Config{})
	t.Cleanup(func() { _ = runner.Close() })
	r := newActionRouter(t, runner)
	id := createActionArtifact(t, r, "Run Log", string(source))

	view := listActionsView(t, r, id)
	names := make([]string, 0, len(view.Actions))
	for _, action := range view.Actions {
		names = append(names, action.Name)
	}
	assert.Equal(t, []string{"log_run", "remove_run"}, names)

	body := map[string]any{
		"name":         "log_run",
		"args":         map[string]any{"distance": 5.0, "unit": "mi", "note": "  easy loop  "},
		"operation_id": "op-worker-1", "today": "2026-08-02",
	}
	first := decodeActionCall(t, callAction(t, r, id, body))
	var result struct {
		Run struct {
			ID   string  `json:"id"`
			Date string  `json:"date"`
			Km   float64 `json:"km"`
			Note string  `json:"note"`
		} `json:"run"`
		TotalKm float64 `json:"totalKm"`
	}
	require.NoError(t, json.Unmarshal(first.Result, &result))
	assert.Equal(t, "op-worker-1", result.Run.ID, "the handler derives the run id from the operation id")
	assert.Equal(t, "2026-08-02", result.Run.Date)
	assert.Equal(t, 8.05, result.Run.Km, "five miles is stored in kilometres, rounded to two places")
	assert.Equal(t, "easy loop", result.Run.Note)
	assert.Equal(t, 8.05, result.TotalKm)

	// Re-sent, the same command replays: one run, the original answer.
	replay := decodeActionCall(t, callAction(t, r, id, body))
	assert.True(t, replay.Replayed)
	assert.JSONEq(t, string(first.Result), string(replay.Result))

	saved, err := r.stateStore.ReadPortableState(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	var document struct {
		Runs []struct {
			ID string `json:"id"`
		} `json:"runs"`
	}
	require.NoError(t, json.Unmarshal([]byte(saved.State["exhibit.run-tracker.v1"]), &document))
	require.Len(t, document.Runs, 1, "a replayed command is one run")
	assert.Equal(t, "op-worker-1", document.Runs[0].ID)

	// The handler's own rule refuses, and nothing is written.
	refused := callAction(t, r, id, map[string]any{
		"name": "log_run", "args": map[string]any{"distance": -1.0}, "today": "2026-08-02",
	})
	require.Equal(t, http.StatusUnprocessableEntity, refused.Code, refused.Body.String())
	assert.Equal(t, actionworker.CodeInvalidArgs, actionRefusalCode(refused))

	after, err := r.stateStore.ReadPortableState(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	assert.Equal(t, saved.Revision, after.Revision, "a refused action does not advance the revision")
}

// countingRunner counts how many times a handler actually ran, so a test can
// assert that a retry did not execute it — the one thing a route answering from
// a receipt must never do.
type countingRunner struct {
	inner ActionRunner
	mu    sync.Mutex
	runs  int
}

func (c *countingRunner) Run(ctx context.Context, req actionworker.Request) (actionworker.Outcome, error) {
	c.mu.Lock()
	c.runs++
	c.mu.Unlock()
	return c.inner.Run(ctx, req)
}

func (c *countingRunner) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.runs
}

// A command is answered from its receipt, so a retry stays correct across
// everything that can happen after it landed. The sample tracker is the real
// artifact and the real worker: A logs a run, B logs another, and re-sending A
// returns A's own revision and answer with B untouched. Removing A and
// re-sending A again does not resurrect it — the same rule the browser's replay
// depends on — and neither retry runs the handler.
func TestCallArtifactActionRetriesAcrossLaterCommandsWithoutResurrectingState(t *testing.T) {
	source, err := os.ReadFile("../../dev/samples/run-tracker/artifact.html")
	require.NoError(t, err)

	worker := actionworker.NewRunner(actionworker.Config{})
	t.Cleanup(func() { _ = worker.Close() })
	runner := &countingRunner{inner: worker}
	r := newActionRouter(t, runner)
	id := createActionArtifact(t, r, "Run Log", string(source))

	first := map[string]any{
		"name":         "log_run",
		"args":         map[string]any{"distance": 5.0, "unit": "mi"},
		"operation_id": "op-retry-a", "today": "2026-08-02",
	}
	runA := decodeActionCall(t, callAction(t, r, id, first))
	require.Equal(t, 1, runner.count())

	runB := decodeActionCall(t, callAction(t, r, id, map[string]any{
		"name":         "log_run",
		"args":         map[string]any{"distance": 3.0},
		"operation_id": "op-retry-b", "today": "2026-08-02",
	}))
	require.Equal(t, 2, runner.count())
	assert.NotEqual(t, runA.Revision, runB.Revision)

	stateAfterB := readRunIDs(t, r, id)
	assert.ElementsMatch(t, []string{"op-retry-a", "op-retry-b"}, stateAfterB)

	// A retry after another command: the original revision and answer, and no
	// second execution.
	replay := decodeActionCall(t, callAction(t, r, id, first))
	assert.True(t, replay.Replayed)
	assert.Equal(t, runA.Revision, replay.Revision,
		"a replay reports the revision its own command produced, not the newest one")
	assert.JSONEq(t, string(runA.Result), string(replay.Result),
		"the answer is the one the original commit recorded")
	assert.Equal(t, 2, runner.count(), "a retry answers from the receipt and runs nothing")
	assert.ElementsMatch(t, []string{"op-retry-a", "op-retry-b"}, readRunIDs(t, r, id),
		"the command that landed in between survives the replay")

	// Remove A, then retry A: an operation that already landed cannot undo a
	// later change by being replayed.
	removed := decodeActionCall(t, callAction(t, r, id, map[string]any{
		"name":         "remove_run",
		"args":         map[string]any{"runId": "op-retry-a"},
		"operation_id": "op-retry-remove", "today": "2026-08-02",
	}))
	assert.NotEqual(t, runB.Revision, removed.Revision)
	assert.Equal(t, []string{"op-retry-b"}, readRunIDs(t, r, id))

	afterDelete := decodeActionCall(t, callAction(t, r, id, first))
	assert.True(t, afterDelete.Replayed)
	assert.Equal(t, runA.Revision, afterDelete.Revision)
	assert.JSONEq(t, string(runA.Result), string(afterDelete.Result))
	assert.Equal(t, 3, runner.count(), "the retry after a deletion runs nothing either")
	assert.Equal(t, []string{"op-retry-b"}, readRunIDs(t, r, id),
		"a replayed command leaves the state another command produced exactly as it was")
}

// readRunIDs is the tracker's saved run ids, in stored order.
func readRunIDs(t *testing.T, r *Router, artifactID string) []string {
	t.Helper()
	state, err := r.stateStore.ReadPortableState(t.Context(), store.ViewerID(defaultOwnerID), artifactID)
	require.NoError(t, err)
	var document struct {
		Runs []struct {
			ID string `json:"id"`
		} `json:"runs"`
	}
	require.NoError(t, json.Unmarshal([]byte(state.State["exhibit.run-tracker.v1"]), &document))
	ids := make([]string, 0, len(document.Runs))
	for _, run := range document.Runs {
		ids = append(ids, run.ID)
	}
	return ids
}

// The receipt is keyed by the command, not by the state the command produced, so
// a duplicate that ran the handler while the first attempt was still committing
// is answered from the receipt. The two runs produced different documents here —
// which is ordinary for a handler that stamps a time or a run id — and the
// second one still replays instead of being refused as a reused id.
func TestCallArtifactActionAnswersARacingDuplicateFromTheReceipt(t *testing.T) {
	runner := &fakeActionRunner{}
	r := newActionRouter(t, runner)
	id := createActionArtifact(t, r, "Run Log", actionFixtureBody)
	body := map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 5.0},
		"operation_id": "op-race", "today": "2026-08-02",
	}

	// Both callers run the handler before either commits, so both run on the
	// same state and each stamps its own run number — as a handler that records
	// a time or an id does. The nested call is the one that commits first; the
	// outer call then arrives at the commit with its own, different, document.
	sequence := 0
	nested := false
	var winner actionCallView
	runner.runFunc = func(ctx context.Context, req actionworker.Request) (actionworker.Outcome, error) {
		sequence++
		attempt := sequence
		// A plain flag rather than sync.Once: the nested call is made from
		// inside this very call, and a Once is not reentrant.
		if !nested {
			nested = true
			winner = decodeActionCall(t, callAction(t, r, id, body))
		}
		state, err := json.Marshal(map[string]any{"runs": []any{
			map[string]any{"id": "op-race", "attempt": attempt},
		}})
		if err != nil {
			return actionworker.Outcome{}, err
		}
		return actionworker.Outcome{
			State:  state,
			Result: json.RawMessage(fmt.Sprintf(`{"attempt":%d}`, attempt)),
		}, nil
	}

	loser := decodeActionCall(t, callAction(t, r, id, body))
	assert.Equal(t, 2, sequence, "both callers ran their handler: the race is at the commit")
	assert.False(t, winner.Replayed, "the caller that committed first applied the command")
	assert.True(t, loser.Replayed, "the other is a duplicate of a command that already landed")
	assert.Equal(t, winner.Revision, loser.Revision)
	assert.JSONEq(t, `{"attempt":2}`, string(winner.Result))
	assert.JSONEq(t, string(winner.Result), string(loser.Result),
		"the duplicate is answered with what the landed command decided, not with its own run")

	saved, err := r.stateStore.ReadPortableState(t.Context(), store.ViewerID(defaultOwnerID), id)
	require.NoError(t, err)
	assert.JSONEq(t, `{"runs":[{"id":"op-race","attempt":2}]}`, saved.State["exhibit.test.runner.v1"],
		"the command is applied once, by whichever caller won")
}

// A reused operation id is a different command unless everything the caller can
// name is the same. Two calls that happen to leave identical state are still two
// commands: matching them would silently drop the second one's arguments.
func TestCallArtifactActionRefusesAReusedCommandEvenWhenTheOutputIsIdentical(t *testing.T) {
	runner := &fakeActionRunner{runFunc: func(context.Context, actionworker.Request) (actionworker.Outcome, error) {
		return actionworker.Outcome{
			State:  json.RawMessage(`{"runs":[{"id":"constant"}]}`),
			Result: json.RawMessage(`{"ok":true}`),
		}, nil
	}}
	r := newActionRouter(t, runner)
	id := createActionArtifact(t, r, "Run Log", actionFixtureBody)

	first := decodeActionCall(t, callAction(t, r, id, map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 5.0},
		"operation_id": "op-constant", "today": "2026-08-02",
	}))
	assert.False(t, first.Replayed)

	for name, body := range map[string]map[string]any{
		"different arguments": {"name": "log_run", "args": map[string]any{"distance": 6.0}, "operation_id": "op-constant", "today": "2026-08-02"},
		"different day":       {"name": "log_run", "args": map[string]any{"distance": 5.0}, "operation_id": "op-constant", "date": "2026-08-01", "today": "2026-08-02"},
		"different action":    {"name": "remove_run", "args": map[string]any{"runId": "x"}, "operation_id": "op-constant", "today": "2026-08-02"},
	} {
		t.Run(name, func(t *testing.T) {
			reused := callAction(t, r, id, body)
			require.Equal(t, http.StatusConflict, reused.Code, reused.Body.String())
			assert.Equal(t, "operation_reused", actionRefusalCode(reused))
		})
	}

	// The original command still replays: one reused id that was refused does not
	// poison the command that owns it.
	replay := decodeActionCall(t, callAction(t, r, id, map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 5.0},
		"operation_id": "op-constant", "today": "2026-08-02",
	}))
	assert.True(t, replay.Replayed)
	assert.Equal(t, first.Revision, replay.Revision)
}

// A command outlives the source that ran it: the retry is answered from the
// receipt without resolving a handler out of code that has since changed, so a
// bumped version or an edited action cannot turn a lost acknowledgement into a
// failure. A *fresh* call that pinned a version is a different matter, and is
// refused when the declaration has moved on.
func TestCallArtifactActionReplaysEvenAfterTheSourceChanged(t *testing.T) {
	attempts := 0
	runner := &fakeActionRunner{runFunc: func(context.Context, actionworker.Request) (actionworker.Outcome, error) {
		attempts++
		return actionworker.Outcome{
			State:  json.RawMessage(fmt.Sprintf(`{"runs":[{"id":"op-source","attempt":%d}]}`, attempts)),
			Result: json.RawMessage(fmt.Sprintf(`{"attempt":%d}`, attempts)),
		}, nil
	}}
	r := newActionRouter(t, runner)
	id := createActionArtifact(t, r, "Run Log", actionFixtureBody)

	pinned := map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 5.0},
		"operation_id": "op-source", "today": "2026-08-02", "version": 2,
	}
	first := decodeActionCall(t, callAction(t, r, id, pinned))
	assert.Equal(t, 2, first.ActionVersion)

	// The declaration moves to version 3 with the same handler text: a fresh call
	// pinned to 2 is refused, the landed command still replays.
	_, revision := sourceSnapshot(t, r, id)
	edit := doJSON(t, r, http.MethodPatch, "/api/artifacts/"+id, map[string]any{
		"body":                     strings.Replace(actionFixtureBody, `"version": 2,`, `"version": 3,`, 1),
		"expected_source_revision": revision,
	})
	require.Equal(t, http.StatusOK, edit.Code, edit.Body.String())

	replay := decodeActionCall(t, callAction(t, r, id, pinned))
	assert.True(t, replay.Replayed)
	assert.Equal(t, first.Revision, replay.Revision)
	assert.JSONEq(t, string(first.Result), string(replay.Result))
	assert.Equal(t, 1, attempts, "the retry ran no handler, in the old source or the new one")

	fresh := callAction(t, r, id, map[string]any{
		"name": "log_run", "args": map[string]any{"distance": 5.0},
		"operation_id": "op-source-fresh", "today": "2026-08-02", "version": 2,
	})
	require.Equal(t, http.StatusConflict, fresh.Code, fresh.Body.String())
	assert.Equal(t, "action_version_changed", actionRefusalCode(fresh))
	assert.Equal(t, 1, attempts, "a version the artifact no longer declares runs nothing")
}
