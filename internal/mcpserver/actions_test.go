package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// scriptedAPI answers each request from a fixed table keyed by method and
// path, and keeps what it was sent.
type scriptedAPI struct {
	answers map[string]*Response
	sent    []map[string]any
	paths   []string
}

func (a *scriptedAPI) Do(_ context.Context, method, path string, body any) (*Response, error) {
	a.paths = append(a.paths, method+" "+path)
	if body != nil {
		b, _ := json.Marshal(body)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		a.sent = append(a.sent, m)
	}
	if r, ok := a.answers[method+" "+path]; ok {
		return r, nil
	}
	return &Response{Status: 404}, nil
}

const actionsID = "01234567-89ab-4cde-8abc-0123456789ab"

func newActionTools(answers map[string]*Response) (*tools, *scriptedAPI) {
	api := &scriptedAPI{answers: answers}
	return &tools{api: api, artifacts: make(map[string]*artifactRevisions)}, api
}

func resultText(t *testing.T, res any) string {
	t.Helper()
	b, _ := json.Marshal(res)
	return string(b)
}

func TestListActionsShowsEachActionsDescriptionAndSchema(t *testing.T) {
	tools, api := newActionTools(map[string]*Response{
		"GET /api/artifacts/" + actionsID + "/actions": {Status: 200, Body: []byte(`{"actions":[{"name":"add_run","description":"Log a run. Only its duration is tracked.","params":{"type":"object","properties":{"minutes":{"type":"number"}},"required":["minutes"]}}]}`)},
	})
	res, _, err := tools.listActions(context.Background(), nil, artifactInput{actionsID})
	if err != nil {
		t.Fatal(err)
	}
	got := resultText(t, res)
	for _, want := range []string{"--- action: add_run ---", "Log a run. Only its duration is tracked.", `\"required\":[\"minutes\"]`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	if len(api.paths) != 1 {
		t.Errorf("requests: %v", api.paths)
	}
}

func TestListActionsSaysWhenThereAreNone(t *testing.T) {
	tools, _ := newActionTools(map[string]*Response{
		"GET /api/artifacts/" + actionsID + "/actions": {Status: 200, Body: []byte(`{"actions":[]}`)},
	})
	res, _, err := tools.listActions(context.Background(), nil, artifactInput{actionsID})
	if err != nil {
		t.Fatal(err)
	}
	if got := resultText(t, res); !strings.Contains(got, "defines no actions") {
		t.Errorf("got %s", got)
	}
}

func TestCallActionSendsNameAndArgsAndReportsTheChange(t *testing.T) {
	tools, api := newActionTools(map[string]*Response{
		"POST /api/artifacts/" + actionsID + "/actions": {Status: 200, Body: []byte(`{"result":{"id":"r3","minutes":20},"changed_keys":["runs"]}`)},
	})
	res, _, err := tools.callAction(context.Background(), nil, callActionInput{artifactInput: artifactInput{actionsID}, Name: "add_run", Args: map[string]any{"minutes": 20}})
	if err != nil {
		t.Fatal(err)
	}
	if got := api.sent[0]; got["name"] != "add_run" || got["args"].(map[string]any)["minutes"] != float64(20) {
		t.Errorf("sent %v", got)
	}
	got := resultText(t, res)
	for _, want := range []string{"Ran add_run.", `Saved data keys changed: \"runs\".`, `result: {\"id\":\"r3\",\"minutes\":20}`} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}

func TestCallActionPassesRefusalsOnWithNothingSaved(t *testing.T) {
	for status, want := range map[int]string{
		422: "the artifact refused add_run (invalid_args): args.minutes must be greater than 0. Nothing was saved",
		503: "Exhibit could not run the action: no headless browser. Nothing was saved",
	} {
		body := `{"error":"args.minutes must be greater than 0","code":"invalid_args"}`
		if status == 503 {
			body = `{"error":"no headless browser","code":"actions_unavailable"}`
		}
		tools, _ := newActionTools(map[string]*Response{
			"POST /api/artifacts/" + actionsID + "/actions": {Status: status, Body: []byte(body)},
		})
		_, _, err := tools.callAction(context.Background(), nil, callActionInput{artifactInput: artifactInput{actionsID}, Name: "add_run", Args: map[string]any{"minutes": 0}})
		if err == nil || err.Error() != want {
			t.Errorf("%d: got %v", status, err)
		}
	}
}

func TestActionToolsRejectInvalidIDsBeforeCalling(t *testing.T) {
	tools, api := newActionTools(nil)
	if _, _, err := tools.listActions(context.Background(), nil, artifactInput{"garbage"}); err == nil {
		t.Error("list accepted a bad id")
	}
	if _, _, err := tools.callAction(context.Background(), nil, callActionInput{artifactInput: artifactInput{"garbage"}, Name: "x"}); err == nil {
		t.Error("call accepted a bad id")
	}
	if len(api.paths) != 0 {
		t.Errorf("requests: %v", api.paths)
	}
}
