package artifactactions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
)

// runTracker is the demo artifact's logic in miniature: runs kept as one JSON
// list, each with an id, minutes and a date, and a refusal the schema cannot
// express (a day may hold at most 24 hours of running).
const runTracker = `<!doctype html><html><head>` + Tag + `</head><body><script>
localStorage.setItem('opened', 'yes'); // written at startup: never a run's change
function runs() { return JSON.parse(localStorage.getItem('runs') || '[]'); }
exhibit.actions.define('add_run', {
  description: 'Log a run. Only its duration is tracked.',
  params: { type: 'object', properties: {
    minutes: { type: 'number', exclusiveMinimum: 0, maximum: 1440 },
    date: { type: 'string', pattern: '^\\d{4}-\\d{2}-\\d{2}$' }
  }, required: ['minutes'], additionalProperties: false }
}, function (args) {
  var list = runs();
  var date = args.date || '2026-12-08';
  var total = list.filter(function (r) { return r.date === date; }).reduce(function (s, r) { return s + r.minutes; }, 0);
  if (total + args.minutes > 1440) throw new Error('A day holds at most 24 hours of running');
  var run = { id: 'r' + (list.length + 1), minutes: args.minutes, date: date };
  list.push(run);
  localStorage.setItem('runs', JSON.stringify(list));
  return run;
});
exhibit.actions.define('clear_runs', { description: 'Remove every run.' }, function () {
  localStorage.removeItem('runs');
});
</script></body></html>`

func newRunner(t *testing.T, page string) (*Runner, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(page))
	}))
	t.Cleanup(srv.Close)
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	runner, err := NewRunner(browser, srv.URL)
	require.NoError(t, err)
	return runner, srv.URL + "/a/tracker"
}

func TestRunnerRunsTheArtifactsOwnHandler(t *testing.T) {
	runner, page := newRunner(t, runTracker)
	ctx := context.Background()

	actions, err := runner.List(ctx, page)
	require.NoError(t, err)
	require.Len(t, actions, 2)
	assert.Equal(t, "add_run", actions[0].Name)
	assert.Equal(t, "Log a run. Only its duration is tracked.", actions[0].Description)
	assert.Contains(t, string(actions[0].Params), `"required":["minutes"]`)
	// A definition with no params takes none, and says so.
	assert.JSONEq(t, `{"type":"object","properties":{},"additionalProperties":false}`, string(actions[1].Params))

	res, err := runner.Call(ctx, page, "add_run", json.RawMessage(`{"minutes":20}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"r1","minutes":20,"date":"2026-12-08"}`, string(res.Result))
	require.Contains(t, res.Changes, "runs")
	assert.JSONEq(t, `[{"id":"r1","minutes":20,"date":"2026-12-08"}]`, *res.Changes["runs"])
	assert.NotContains(t, res.Changes, "opened", "what the page wrote while loading is not the action's change")

	// A removal is reported as null; a handler returning nothing as null.
	res, err = runner.Call(ctx, page, "clear_runs", nil)
	require.NoError(t, err)
	assert.Equal(t, "null", string(res.Result))
	assert.Empty(t, res.Changes, "no runs were stored in this fresh page, so nothing was removed")
}

func TestRunnerReportsTheArtifactsRefusals(t *testing.T) {
	runner, page := newRunner(t, runTracker)
	ctx := context.Background()
	cases := []struct {
		name, action, args, code, message string
	}{
		{"schema type", "add_run", `{"minutes":"twenty"}`, "invalid_args", "args.minutes must be number, not string"},
		{"schema bound", "add_run", `{"minutes":0}`, "invalid_args", "args.minutes must be greater than 0"},
		{"required", "add_run", `{}`, "invalid_args", "args.minutes is required"},
		{"unknown parameter", "add_run", `{"minutes":5,"pace":4}`, "invalid_args", "args.pace is not a parameter of this action"},
		{"pattern", "add_run", `{"minutes":5,"date":"yesterday"}`, "invalid_args", `args.date must match ^\d{4}-\d{2}-\d{2}$`},
		{"schema maximum", "add_run", `{"minutes":1441}`, "invalid_args", "args.minutes must be at most 1440"},
		{"unknown action", "fly_away", `{}`, "unknown_action", "This tool has no action named fly_away"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := runner.Call(ctx, page, c.action, json.RawMessage(c.args))
			var refusal *Error
			require.True(t, errors.As(err, &refusal), "%v", err)
			assert.Equal(t, c.code, refusal.Code)
			assert.Equal(t, c.message, refusal.Message)
		})
	}
}

func TestRunnerPassesAHandlersThrowOn(t *testing.T) {
	page := `<!doctype html><html><head>` + Tag + `</head><body><script>
exhibit.actions.define('add_run', { description: 'Log a run.', params: { type: 'object', properties: { minutes: { type: 'number' } } } },
  function (args) { if (args.minutes > 600) throw new Error('A day holds at most 10 hours of running'); });
</script></body></html>`
	runner, url := newRunner(t, page)
	_, err := runner.Call(context.Background(), url, "add_run", json.RawMessage(`{"minutes":700}`))
	var refusal *Error
	require.True(t, errors.As(err, &refusal), "%v", err)
	assert.Equal(t, "action_failed", refusal.Code)
	assert.Equal(t, "A day holds at most 10 hours of running", refusal.Message)
}

func TestRunnerFindsActionsDefinedAfterAnAwait(t *testing.T) {
	page := `<!doctype html><html><head>` + Tag + `</head><body><script>
setTimeout(function () {
  exhibit.actions.define('late', { description: 'Defined after the page loaded.' }, function () { return 'ok'; });
}, 300);
</script></body></html>`
	runner, url := newRunner(t, page)
	res, err := runner.Call(context.Background(), url, "late", nil)
	require.NoError(t, err)
	assert.Equal(t, `"ok"`, string(res.Result))
}

func TestRunnerRefusesPagesOutsideTheRenderOrigin(t *testing.T) {
	runner, _ := newRunner(t, runTracker)
	_, err := runner.List(context.Background(), "http://elsewhere.test/a/tracker")
	require.ErrorContains(t, err, "outside the render origin")
}

func TestRunnerReportsAPageWithoutTheRuntime(t *testing.T) {
	runner, url := newRunner(t, `<!doctype html><p>not an artifact</p>`)
	_, err := runner.List(context.Background(), url)
	require.ErrorIs(t, err, ErrNoRuntime)
}

// The demo run tracker (docs/demos) is what the feature is shown with, so it
// is held to working: "add a 20 minute run" is add_run with {minutes: 20}.
func TestDemoRunTrackerLogsARunThroughItsAction(t *testing.T) {
	demo, err := os.ReadFile("../../docs/demos/run-tracker.html")
	require.NoError(t, err)
	page := strings.Replace(string(demo), "<head>", "<head>"+Tag, 1)
	runner, url := newRunner(t, page)
	ctx := context.Background()

	actions, err := runner.List(ctx, url)
	require.NoError(t, err)
	var names []string
	for _, a := range actions {
		names = append(names, a.Name)
	}
	assert.Equal(t, []string{"add_run", "delete_run", "set_weekly_goal"}, names)

	res, err := runner.Call(ctx, url, "add_run", json.RawMessage(`{"minutes":20,"date":"2026-12-07"}`))
	require.NoError(t, err)
	var runs []map[string]any
	require.NoError(t, json.Unmarshal([]byte(*res.Changes["runs"]), &runs))
	require.Len(t, runs, 1)
	assert.Equal(t, float64(20), runs[0]["minutes"])
	assert.Equal(t, "2026-12-07", runs[0]["date"])
	assert.Regexp(t, `^run_`, runs[0]["id"])

	_, err = runner.Call(ctx, url, "add_run", json.RawMessage(`{"minutes":20.5}`))
	var refusal *Error
	require.True(t, errors.As(err, &refusal))
	assert.Equal(t, "args.minutes must be integer, not number", refusal.Message)
}
