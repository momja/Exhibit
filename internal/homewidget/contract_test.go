package homewidget

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func read(t testing.TB, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
func example(t testing.TB, name string) *Definition {
	t.Helper()
	d, err := Parse(read(t, "examples/"+name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	return d
}
func options() Options {
	return Options{Now: time.Date(2024, 2, 29, 12, 0, 0, 0, time.UTC), HeadSeq: 12, AccessGeneration: 4, DataGeneration: 22, Signer: Signer{Key: []byte("synthetic test data"), Subject: "one"}}
}
func waterState() map[string]string {
	return map[string]string{"water.v1": `{"glasses":3,"goal":8,"notes":"keep this","large":999999999999999999912345}`, "secret": "also private"}
}
func project(t testing.TB, d *Definition, state map[string]string, o Options) Projection {
	t.Helper()
	p, err := d.Project(state, o)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func checkSwiftFixture(t *testing.T, name string, p Projection) []byte {
	t.Helper()
	raw, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, '\n')
	path := "testdata/" + name + "-projection.json"
	if os.Getenv("UPDATE_HOME_GOLDENS") == "1" {
		if err := os.WriteFile(path, raw, 0644); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(raw, read(t, path)) {
		t.Fatal("projection differs from shared Swift fixture:", name)
	}
	return raw
}

func TestContract(t *testing.T) {
	o := options()
	d := example(t, "water")
	state := waterState()
	p := project(t, d, state, o)
	raw := checkSwiftFixture(t, "water", p)
	for _, private := range []string{"notes", "secret", "large\": 99", "999999", "water.v1", "keep this", "target", "path", "bindings", "writable"} {
		if bytes.Contains(raw, []byte(private)) {
			t.Fatalf("projected private field %q", private)
		}
	}
	ref := p.Layouts["small"][1].Control.ActionRef
	for _, count := range []string{"4", "5"} {
		k, v, err := d.Apply(state, o, ref, "tap"+count)
		if err != nil || k != "water.v1" || !strings.Contains(v, `"glasses":`+count) || !strings.Contains(v, `"large":999999999999999999912345`) || !strings.Contains(v, "keep this") {
			t.Fatalf("tap = %s %s %v", k, v, err)
		}
		state[k] = v
	}
	for _, change := range []func(*Options){func(o *Options) { o.HeadSeq++ }, func(o *Options) { o.AccessGeneration++ }, func(o *Options) { o.Signer.Subject = "other" }, func(o *Options) { o.Now = o.Now.Add(time.Hour) }} {
		altered := o
		change(&altered)
		if _, _, err := d.Apply(state, altered, ref, "stale"); !errors.Is(err, ErrStale) {
			t.Fatal(err)
		}
	}
	o.Signer = Signer{}
	if strings.Contains(canonical(project(t, d, state, o)), "action_ref") {
		t.Fatal("live controls in preview")
	}
}

func TestRejectedDefinitions(t *testing.T) {
	raw := string(read(t, "examples/water.json"))
	for _, test := range [][2]string{
		{`"schema": 1`, `"schema": 2`}, {`"title": "Water"`, `"title":"a","title":"b"`},
		{`"label": "+1 glass"`, `"url":"external"`}, {`"action": "add"`, `"action":"unknown"`},
		{`"kind": "metric"`, `"kind":"html"`}, {`"type": "integer"`, `"type":"string"`},
		{`"by": 1`, `"by":0`}, {`"kind": "metric",`, `"kind":"stack","axis":"vertical","children":["total"],`},
		{`"glasses"`, `"glasses","glasses","a","b","c","d","e","f","g"`},
	} {
		if _, err := Parse([]byte(strings.ReplaceAll(raw, test[0], test[1]))); err == nil {
			t.Fatalf("accepted %s", test[1])
		}
	}
	cyclic := strings.Replace(string(read(t, "examples/reading.json")), `"left": "ratio"`, `"left":"percent"`, 1)
	if _, err := Parse([]byte(cyclic)); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle = %v", err)
	}
	if _, err := Parse(bytes.Repeat([]byte(" "), MaxDefinition+1)); err == nil {
		t.Fatal("accepted oversized document")
	}
}
func TestDailyHistoryBeforeFirstSave(t *testing.T) {
	d := example(t, "daily")
	for _, state := range []map[string]string{nil, {"water.v1": `{"goal":10}`}, {"water.v1": `{"glasses":{}}`}} {
		p := project(t, d, state, options())
		for _, size := range []string{"large", "extraLarge"} {
			items := p.Layouts[size]
			if len(items) != 4 || items[2].Kind != "chart" || !slices.Equal(items[2].Points, make([]float64, 7)) {
				t.Fatalf("%s should show seven empty days before the first tap: %+v", size, items)
			}
		}
	}
}

func TestDailyHistoryDefaultIsOptIn(t *testing.T) {
	// A definition that reads existing history may need to distinguish
	// missing data from a confirmed week of zeroes.
	raw := string(read(t, "examples/daily.json"))
	const fallback = `"default": {},`
	d, err := Parse([]byte(strings.Replace(raw, fallback, "", 1)))
	if err != nil {
		t.Fatal(err)
	}
	p := project(t, d, nil, options())
	if slices.ContainsFunc(p.Layouts["large"], func(item Display) bool { return item.Kind == "chart" }) {
		t.Fatal("missing history produced a chart without a default")
	}
	for _, bad := range []string{`{"2024-02-29":8}`, "0", "[]", "null"} {
		if _, err := Parse([]byte(strings.Replace(raw, fallback, `"default":`+bad+",", 1))); err == nil {
			t.Fatalf("accepted a days default of %s", bad)
		}
	}
}

func TestMalformedIsNotMissing(t *testing.T) {
	d := example(t, "daily")
	o := options()
	p := project(t, d, nil, o)
	ref := p.Layouts["small"][1].Control.ActionRef
	for _, raw := range []string{"{", "null", `{"glasses":null}`, `{"glasses":35}`, `{"glasses":{"2024-02-29":"3"}}`, `{"glasses":{},"glasses":{}}`, `{"goal":1.1}`, `{"goal":1e999}`, strings.Repeat("x", MaxInput+1)} {
		state := map[string]string{"water.v1": raw}
		if p, err := d.Project(state, o); err == nil || p.Status != "repair" || len(p.Layouts) != 0 {
			t.Fatalf("accepted %.32q", raw)
		}
		if _, _, err := d.Apply(state, o, ref, "tap"); err == nil {
			t.Fatal("reset invalid document")
		}
	}
	k, v, err := d.Apply(nil, o, ref, "create")
	if k != "water.v1" || v != `{"glasses":{"2024-02-29":1}}` || err != nil {
		t.Fatal(k, v, err)
	}
}

func TestCivilTime(t *testing.T) {
	d := example(t, "daily")
	loc, err := time.LoadLocation("America/Los_Angeles")
	if err != nil {
		t.Fatal(err)
	}
	for _, day := range []string{"2024-02-29", "2024-03-10", "2024-11-03", "2025-01-01"} {
		now, _ := time.ParseInLocation(time.DateOnly, day, loc)
		next := now.AddDate(0, 0, 1)
		o := options()
		o.Now = next.Add(-time.Minute)
		state := map[string]string{"water.v1": `{"glasses":{"` + day + `":6}}`}
		p := project(t, d, state, o)
		ref := p.Layouts["small"][1].Control.ActionRef
		if p.ValidUntil != next.Unix() || p.Day != day {
			t.Fatal(p.Day, p.ValidUntil)
		}
		for _, travel := range []time.Time{next, o.Now.UTC()} {
			o.Now = travel
			if _, _, err := d.Apply(state, o, ref, "stale"); !errors.Is(err, ErrStale) {
				t.Fatal(err)
			}
		}
		o.Now = next
		p = project(t, d, state, o)
		if *p.Layouts["small"][0].Number != 0 || p.Layouts["large"][2].Points[5] != 6 {
			t.Fatal("day did not roll")
		}
	}
}

func TestSkippedMidnightProjection(t *testing.T) {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	o := options()
	o.Now = time.Date(2025, 9, 6, 23, 59, 57, 0, loc)
	state := map[string]string{"water.v1": `{"glasses":{"2025-09-06":6}}`}
	p := project(t, example(t, "daily"), state, o)
	checkSwiftFixture(t, "midnight", p)
}

func TestDailyExpiryAcrossOffsetChanges(t *testing.T) {
	d := example(t, "daily")
	for _, tc := range []struct{ zone, start, end string }{
		// Midnight is skipped, repeated, or removed along with the entire date.
		{"America/Santiago", "2025-09-07T03:59:57Z", "2025-09-07T04:00:00Z"},
		{"America/Havana", "2024-03-10T04:59:57Z", "2024-03-10T05:00:00Z"},
		{"America/Havana", "2024-11-03T03:59:57Z", "2024-11-03T04:00:00Z"},
		{"Pacific/Apia", "2011-12-30T09:59:57Z", "2011-12-30T10:00:00Z"},
		// Midnight turns back to 23:00. The date changes one hour later.
		{"America/Santiago", "2025-04-06T02:59:57Z", "2025-04-06T04:00:00Z"},
		// Start before an offset change within the day.
		{"America/Los_Angeles", "2024-03-10T08:10:00Z", "2024-03-11T07:00:00Z"},
		{"America/Los_Angeles", "2024-11-03T08:10:00Z", "2024-11-04T08:00:00Z"},
	} {
		t.Run(tc.zone+"/"+tc.start, func(t *testing.T) {
			location, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			start, err := time.Parse(time.RFC3339, tc.start)
			if err != nil {
				t.Fatal(err)
			}
			end, err := time.Parse(time.RFC3339, tc.end)
			if err != nil {
				t.Fatal(err)
			}
			o := options()
			o.Now = start.In(location)
			state := map[string]string{}
			p := project(t, d, state, o)
			if p.ValidUntil != end.Unix() || p.Day != end.Add(-time.Second).In(location).Format(time.DateOnly) {
				t.Fatalf("%s expires %v, want %v", p.Day, time.Unix(p.ValidUntil, 0).UTC(), end)
			}
			control := p.Layouts["small"][1].Control
			if control.Expires != min(end.Unix(), start.Add(time.Hour).Unix()) {
				t.Fatal("control has a different day boundary")
			}
			o.Now = end.In(location)
			if next := project(t, d, state, o); next.Day == p.Day {
				t.Fatal("date did not change at expiry")
			}
			if _, _, err := d.Apply(state, o, control.ActionRef, "stale"); !errors.Is(err, ErrStale) {
				t.Fatal(err)
			}
		})
	}
}

func sample(t testing.TB, name string, now time.Time) map[string]string {
	raw := read(t, "../../dev/samples/"+name+"/state.json")
	re := regexp.MustCompile(`\{\{date:(-?\d+)\}\}`)
	raw = re.ReplaceAllFunc(raw, func(match []byte) []byte {
		offset, _ := strconv.Atoi(string(re.FindSubmatch(match)[1]))
		return []byte(now.AddDate(0, 0, offset).Format(time.DateOnly))
	})
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for k, v := range obj {
		out[k] = string(v)
	}
	return out
}

func TestReadingList(t *testing.T) {
	d := example(t, "reading")
	o := options()
	state := sample(t, "reading-list", o.Now)
	p := project(t, d, state, o)
	if *p.Layouts["small"][0].Number != 75 {
		t.Fatal("142/190 should round to 75%")
	}
	label := p.Layouts["small"][1].Control.Label
	if label != "+1 page read" || !strings.HasPrefix(d.Access().Writes[0], label+" · {") {
		t.Fatalf("review and button must name the same operation: %q, %q", d.Access().Writes, label)
	}
	// An earlier schema-1 installation approved this exact sample, whose data
	// key then carried the product's old name.
	approved, err := Parse(bytes.ReplaceAll(read(t, "examples/reading.json"), []byte("jigsmith.reading-list.v1"), []byte("exhibit.reading-list.v1")))
	if err != nil {
		t.Fatal(err)
	}
	if got := approved.Scope(); got != "b3df88ee1b612a738ae399e35f41a22084750f1ef58423a1c4b3b73406ff3976" {
		t.Fatalf("formatting the control changed an existing grant: %s", got)
	}
	ref := p.Layouts["small"][1].Control.ActionRef
	key, updated, err := d.Apply(state, o, ref, "tap")
	if err != nil {
		t.Fatal(err)
	}
	before, _ := decode([]byte(state[key]), true)
	books := before.(row)["books"].([]any)
	books[0].(row)["read"] = 143
	if updated != canonical(before) {
		t.Fatal("advance changed unrelated fields")
	}
	state[key] = strings.Replace(updated, `"read":143`, `"read":189`, 1)
	_, state[key], err = d.Apply(state, o, ref, "end")
	if err != nil || !strings.Contains(state[key], `"read":190`) {
		t.Fatal("page cap", err)
	}
	p = project(t, d, state, o)
	if len(p.Layouts["small"]) != 1 || *p.Layouts["small"][0].Number != 99 {
		t.Fatal("mark finished is explicit")
	}
	books[0].(row)["current"] = false
	books[1].(row)["current"] = true
	state[key] = canonical(before)
	if _, _, err := d.Apply(state, o, ref, "other"); !errors.Is(err, ErrStale) {
		t.Fatal("changed current book", err)
	}
}

func TestReadingListLimitMustDescribeSameRecord(t *testing.T) {
	original := example(t, "reading")
	var spec map[string]any
	if err := json.Unmarshal(read(t, "examples/reading.json"), &spec); err != nil {
		t.Fatal(err)
	}
	limit := spec["bindings"].(map[string]any)["pages"].(map[string]any)
	limit["where"] = map[string]any{"current": false}
	changed, err := Parse([]byte(canonical(spec)))
	if err != nil {
		t.Fatal(err)
	}
	if changed.Scope() == original.Scope() || !strings.HasPrefix(changed.Access().Writes[0], "+1 read · {") {
		t.Fatal("a different selector must require review and cannot supply the unit")
	}
}

func TestRunLog(t *testing.T) {
	d := example(t, "trend")
	o := options()
	loc, _ := time.LoadLocation("America/Los_Angeles")
	o.Now = time.Date(2024, 3, 13, 12, 0, 0, 0, loc)
	state := sample(t, "run-tracker", o.Now)
	p := project(t, d, state, o)
	want := []float64{0, 16.5, 5.0, 14.2, 12.9, 24.2, 29.9, 42.8}
	if math.Abs(*p.Layouts["small"][1].Number-109.8) > 1e-8 {
		t.Fatal("30-day total")
	}
	if !slices.EqualFunc(p.Layouts["medium"][1].Points, want, func(a, b float64) bool { return math.Abs(a-b) < 1e-8 }) {
		t.Fatal("weekly totals")
	}
}
func TestStableRows(t *testing.T) {
	d := example(t, "checklist")
	o := options()
	const key = "checklist.v1"
	a := `{"id":"a","title":"One","done":false}`
	b := `{"id":"b","title":"Two","done":false}`
	state := map[string]string{}
	set := func(l, r string) { state[key] = `{"items":[` + l + "," + r + `]}` }
	set(a, b)
	p := project(t, d, state, o)
	ref := p.Layouts["large"][0].Rows[0].Control.ActionRef
	set(b, a)
	_, raw, err := d.Apply(state, o, ref, "toggle")
	if err != nil || !strings.Contains(raw, `"done":true,"id":"a"`) {
		t.Fatal(raw, err)
	}
	state[key] = raw
	if _, _, err := d.Apply(state, o, ref, "again"); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	set(strings.Replace(a, "One", "Changed", 1), b)
	if _, _, err := d.Apply(state, o, ref, "changed"); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
	set(a, a)
	if _, err := d.Project(state, o); !errors.Is(err, ErrData) {
		t.Fatal(err)
	}
}

func BenchmarkHome(b *testing.B) {
	for _, name := range []string{"daily", "trend", "reading"} {
		data := read(b, "examples/"+name+".json")
		b.Run(fmt.Sprintf("parse/%s", name), func(b *testing.B) {
			for b.Loop() {
				if _, err := Parse(data); err != nil {
					b.Fatal(err)
				}
			}
		})
		d := example(b, name)
		state := sample(b, "reading-list", options().Now)
		if name == "trend" {
			state = sample(b, "run-tracker", options().Now)
		}
		b.Run("project/"+name, func(b *testing.B) {
			for b.Loop() {
				project(b, d, state, options())
			}
		})
	}
}
func FuzzDefinition(f *testing.F) {
	for _, name := range []string{"water", "daily", "reading", "trend", "checklist"} {
		f.Add(read(f, "examples/"+name+".json"))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if d, err := Parse(data); err == nil {
			_, _ = d.Project(waterState(), options())
		}
	})
}
func FuzzSavedDocument(f *testing.F) {
	d := example(f, "daily")
	f.Add(waterState()["water.v1"])
	f.Add(`{"glasses":{},"goal":5}`)
	f.Fuzz(func(t *testing.T, raw string) {
		state := map[string]string{"water.v1": raw}
		p, err := d.Project(state, options())
		if err != nil {
			return
		}
		for _, item := range p.Layouts["small"] {
			if item.Control != nil {
				_, _, _ = d.Apply(state, options(), item.Control.ActionRef, "example")
			}
		}
	})
}
