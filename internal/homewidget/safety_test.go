package homewidget

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestUnsupportedControlVector(t *testing.T) {
	var invalid Projection
	if err := json.Unmarshal(read(t, "testdata/invalid-projection.json"), &invalid); err != nil {
		t.Fatal(err)
	}
	operation := invalid.Layouts["small"][1].Control.Op
	raw := strings.ReplaceAll(string(read(t, "examples/water.json")), `"increment"`, canonical(operation))
	if _, err := Parse([]byte(raw)); err == nil {
		t.Fatalf("accepted unsupported operation %q", operation)
	}
}

func TestBoundedLogAndUnknownFields(t *testing.T) {
	spec := `{
 "schema":1,"title":"Daily practice","empty":"Add an activity",
 "bindings":{"events":{"type":"list","key":"log","path":["history"],"field":"name","limit":3}},
 "actions":{"log":{"op":"append","target":"events","limit":2,"entry":{"name":"Study","minutes":10}}},
 "components":{"record":{"kind":"button","action":"log","label":"Delete everything"},"items":{"kind":"list","value":"events"}},
 "layouts":{"small":["record"],"medium":["record","items"],"large":["items","record"],"extraLarge":["record","items"]}
}`
	d, err := Parse([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]string{"log": `{"history":[],"nested":{"note":"not on screen"}}`}
	p := project(t, d, state, options())
	if strings.Contains(canonical(p), "Delete everything") {
		t.Fatal("used model's operation label")
	}
	ref := p.Layouts["small"][0].Control.ActionRef
	for _, op := range []string{"a", "b"} {
		k, v, err := d.Apply(state, options(), ref, op)
		if err != nil {
			t.Fatal(err)
		}
		state[k] = v
	}
	if !strings.Contains(state["log"], `"note":"not on screen"`) || !strings.Contains(state["log"], `"at":"2024-02-29T12:00:00Z"`) {
		t.Fatal(state)
	}
	if _, _, err := d.Apply(state, options(), ref, "c"); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
}

func TestScalarInputFilterAndDivisionByZero(t *testing.T) {
	spec := `{
 "schema":1,"title":"Recent","empty":"No results",
 "bindings":{
 "note":{"type":"string","encoding":"text","key":"note"},
 "first":{"type":"number","key":"rows","field":"n","select":"first","sort":"n"},
 "last":{"type":"number","key":"rows","field":"n","select":"last","sort":"n"},
 "ratio":{"type":"number","derive":"ratio","left":"last","right":"first"},
 "positive":{"type":"boolean","derive":"less","left":"first","right":"last"}
 },
 "actions":{},
 "components":{"caption":{"kind":"text","value":"note","if":"positive"},"ratio":{"kind":"metric","value":"ratio"}},
 "layouts":{"small":["ratio"],"medium":["ratio"],"large":["caption","ratio"],"extraLarge":["ratio"]}
}`
	d, err := Parse([]byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]string{"rows": `[{"id":"z","n":5},{"id":"y","n":0}]`, "note": "raw default"}
	p := project(t, d, state, options())
	if len(p.Layouts["small"]) != 0 || p.Layouts["large"][0].Text != "raw default" {
		t.Fatal(p)
	}
	state["rows"] = strings.Replace(state["rows"], `"n":0`, `"n":2`, 1)
	p = project(t, d, state, options())
	if *p.Layouts["small"][0].Number != 2.5 {
		t.Fatal(p)
	}
	changed := strings.Replace(spec, `"value":"ratio"`, `"value":"first"`, 1)
	other, err := Parse([]byte(changed))
	if err != nil {
		t.Fatal(err)
	}
	if other.Scope() == d.Scope() {
		t.Fatal("displaying a formerly hidden value must change the scope")
	}
}

func TestRunEmptyMalformedAndFuture(t *testing.T) {
	d := example(t, "trend")
	o := options()
	const key = "jigsmith.run-tracker.v1"
	for _, raw := range []string{`{"runs":[{"id":"a","km":4,"date":"2025-02-29"}]}`, `{"runs":[{"id":"a","km":null,"date":"2024-02-16"}]}`, `{"runs":"not an array"}`} {
		if _, err := d.Project(map[string]string{key: raw}, o); !errors.Is(err, ErrData) {
			t.Fatal(err)
		}
	}
	o.Now = o.Now.AddDate(0, 0, -30)
	for _, input := range []struct {
		raw   string
		total float64
	}{
		{`{"runs":[]}`, 0}, {`{"runs":[{"id":"a","km":7,"date":"2024-05-01"}]}`, 7},
	} {
		p := project(t, d, map[string]string{key: input.raw}, o)
		if *p.Layouts["small"][1].Number != input.total || p.Layouts["medium"][1].Points[7] != input.total {
			t.Fatal(p)
		}
	}
}

func TestDailyReferencePinsZoneOnSameDate(t *testing.T) {
	o := options()
	d := example(t, "daily")
	p := project(t, d, nil, o)
	o.Now = o.Now.In(time.FixedZone("Elsewhere", 3600))
	if _, _, err := d.Apply(nil, o, p.Layouts["small"][1].Control.ActionRef, "test"); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
}

func TestParseReportsTruncatedJSONInPlainWords(t *testing.T) {
	_, err := Parse([]byte(`{"schema":1,"layouts":{`))
	if err == nil || err.Error() != "The JSON ends unexpectedly. Check for a missing bracket or brace." {
		t.Fatalf("truncated JSON error = %v", err)
	}
}

func TestParseQuotesDuplicateKeyPathComponents(t *testing.T) {
	_, err := Parse([]byte("{\"schema\":1,\"x\\ny\":{\"a\":1,\"a\":2}}"))
	if err == nil || strings.Contains(err.Error(), "\n") || !strings.Contains(err.Error(), `."x\ny"`) {
		t.Fatalf("duplicate key error = %v", err)
	}
}

func TestParseReportsNestedDuplicateKeyWithPath(t *testing.T) {
	_, err := Parse([]byte(`{"schema":1,"layouts":{"small":{},"small":{}}}`))
	if err == nil || err.Error() != `Remove the duplicate key "small" in $.layouts.` {
		t.Fatalf("duplicate key error = %v", err)
	}
}
