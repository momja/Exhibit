package portableactions

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

func sampleArtifact(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile("../../dev/samples/run-tracker/artifact.html")
	if err != nil {
		t.Fatalf("read sample artifact: %v", err)
	}
	return string(body)
}

func TestParseRunTracker(t *testing.T) {
	m, found, err := Parse(sampleArtifact(t))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !found {
		t.Fatal("the sample artifact declares a manifest, found=false")
	}
	if m.Format != FormatVersion {
		t.Errorf("format = %d, want %d", m.Format, FormatVersion)
	}
	if m.Name != "Run Log" {
		t.Errorf("name = %q", m.Name)
	}
	if m.State.Key != "exhibit.run-tracker.v1" {
		t.Errorf("state key = %q (the tracker's data contract is pinned)", m.State.Key)
	}
	if got, want := m.ActionNames(), []string{"import_state", "log_run", "remove_run"}; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("actions = %v, want %v", got, want)
	}
	exposed := m.ExposedActions()
	if len(exposed) != 2 || exposed[0].ID != "log_run" || exposed[1].ID != "remove_run" {
		t.Errorf("exposed actions = %+v", exposed)
	}
	if m.Actions["log_run"].Retry != RetryReplay {
		t.Errorf("log_run retry = %q, want replay", m.Actions["log_run"].Retry)
	}
	if m.Actions["import_state"].Retry != RetryNone {
		t.Errorf("import_state must not be replayed automatically")
	}
	if m.Actions["log_run"].Handler != "log_run" {
		t.Errorf("handler defaults to the action id, got %q", m.Actions["log_run"].Handler)
	}
	if len(m.Regions) != 5 {
		t.Errorf("regions = %d, want 5", len(m.Regions))
	}
	if m.Status != "status" {
		t.Errorf("status region = %q", m.Status)
	}
	if m.Standalone == nil || !m.Standalone.DataImport {
		t.Error("the sample asks for standalone data import")
	}
}

func TestParseLegacyArtifact(t *testing.T) {
	m, found, err := Parse("<!doctype html><html><body><p>plain</p></body></html>")
	if err != nil {
		t.Fatalf("Parse legacy: %v", err)
	}
	if found || m != nil {
		t.Fatalf("a document with no manifest must report found=false, got %v", m)
	}
}

func TestParseIgnoresTheIdOutsideAnElement(t *testing.T) {
	// The literal can appear in a comment or a string long before the element.
	body := `<html><head><!-- <script id="exhibit-portable-manifest">{}</script> --></head><body>` +
		`<script>var s = '<script id="exhibit-portable-manifest">';</script>` +
		`<script type="application/json" id="exhibit-portable-manifest">` + minimalManifest + `</script></body></html>`
	m, found, err := Parse(body)
	if err != nil || !found || m == nil {
		t.Fatalf("Parse: m=%v found=%v err=%v", m, found, err)
	}
}

const minimalManifest = `{"format":1,"state":{"key":"k"},"actions":{},"regions":{}}`

func TestParseRejects(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		expect string
	}{
		{"wrong format", `{"format":2,"state":{"key":"k"}}`, "unsupported format"},
		{"missing format", `{"state":{"key":"k"}}`, `"format" is required`},
		{"unknown top-level key", `{"format":1,"state":{"key":"k"},"actons":{}}`, `unknown key "actons"`},
		{"missing state", `{"format":1}`, "state is required"},
		{"bad state key", `{"format":1,"state":{"key":"a b"}}`, "not a valid storage key"},
		{"two regions, one target", `{"format":1,"state":{"key":"k"},"regions":{"a":{"target":"#x"},"b":{"target":"#x"}}}`, "target the same element"},
		{"region selector not an id", `{"format":1,"state":{"key":"k"},"regions":{"a":{"target":".x"}}}`, "must be an id selector"},
		{"region swap outside the subset", `{"format":1,"state":{"key":"k"},"regions":{"a":{"target":"#x","swap":"outerMorph"}}}`, "innerHTML or outerHTML"},
		{"region role outside the subset", `{"format":1,"state":{"key":"k"},"regions":{"a":{"target":"#x","role":"banner"}}}`, "role must be content or status"},
		{"status names nothing", `{"format":1,"state":{"key":"k"},"status":"nope"}`, "undeclared region"},
		{"action without exposed", `{"format":1,"state":{"key":"k"},"actions":{"a":{"version":1,"retry":"none","input":{"type":"object"},"result":{"type":"object"}}}}`, `"exposed" is required`},
		{"action retry outside the subset", `{"format":1,"state":{"key":"k"},"actions":{"a":{"version":1,"exposed":true,"retry":"maybe","input":{"type":"object"},"result":{"type":"object"}}}}`, "retry must be"},
		{"action input not an object schema", `{"format":1,"state":{"key":"k"},"actions":{"a":{"version":1,"exposed":true,"retry":"none","input":{"type":"string"},"result":{"type":"object"}}}}`, "type object"},
		{"action id not a slug", `{"format":1,"state":{"key":"k"},"actions":{"Log Run":{"version":1,"exposed":true,"retry":"none","input":{"type":"object"},"result":{"type":"object"}}}}`, "must match"},
		{"handler not an identifier", `{"format":1,"state":{"key":"k"},"actions":{"a":{"version":1,"exposed":true,"retry":"none","handler":"a();rm -rf","input":{"type":"object"},"result":{"type":"object"}}}}`, "JavaScript identifier"},
		{"schema keyword outside the subset", `{"format":1,"state":{"key":"k","schema":{"type":"string","oneOf":[]}}}`, `unknown key "oneOf"`},
		{"schema default does not fit", `{"format":1,"state":{"key":"k"},"actions":{"a":{"version":1,"exposed":true,"retry":"none","input":{"type":"object","properties":{"n":{"type":"number","minimum":5,"default":1}}},"result":{"type":"object"}}}}`, "does not fit its own schema"},
		{"required names nothing declared", `{"format":1,"state":{"key":"k"},"actions":{"a":{"version":1,"exposed":true,"retry":"none","input":{"type":"object","required":["x"]},"result":{"type":"object"}}}}`, "not declared"},
		{"pattern does not compile", `{"format":1,"state":{"key":"k"},"actions":{"a":{"version":1,"exposed":true,"retry":"none","input":{"type":"object","properties":{"x":{"type":"string","pattern":"("}}},"result":{"type":"object"}}}}`, "does not compile"},
		{"standalone import action unknown", `{"format":1,"state":{"key":"k"},"actions":{},"standalone":{"dataImport":true,"importAction":"import_state"}}`, "undeclared action"},
		{"enum entry of the wrong type", `{"format":1,"state":{"key":"k"},"actions":{"a":{"version":1,"exposed":true,"retry":"none","input":{"type":"object","properties":{"x":{"type":"string","enum":["a",2]}}},"result":{"type":"object"}}}}`, "does not match type"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := `<script type="application/json" id="exhibit-portable-manifest">` + tc.body + `</script>`
			_, found, err := Parse(body)
			if !found {
				t.Fatalf("found=false; a present-but-invalid manifest must report found=true")
			}
			if err == nil {
				t.Fatalf("expected an error containing %q", tc.expect)
			}
			if tc.expect != "" && !strings.Contains(err.Error(), tc.expect) {
				t.Fatalf("error = %q, want it to contain %q", err, tc.expect)
			}
		})
	}
}

func TestParseRejectsTwoManifests(t *testing.T) {
	body := `<script type="application/json" id="exhibit-portable-manifest">` + minimalManifest + `</script>` +
		`<script type="application/json" id="exhibit-portable-manifest">` + minimalManifest + `</script>`
	if _, _, err := Parse(body); err == nil || !strings.Contains(err.Error(), "more than one") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseRejectsWrongType(t *testing.T) {
	body := `<script type="text/plain" id="exhibit-portable-manifest">` + minimalManifest + `</script>`
	if _, _, err := Parse(body); err == nil || !strings.Contains(err.Error(), "application/json") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseRejectsHugeManifest(t *testing.T) {
	body := `{"format":1,"state":{"key":"k"},"name":"` + strings.Repeat("x", MaxManifestBytes) + `"}`
	if _, err := ParseManifest([]byte(body)); err == nil {
		t.Fatal("expected a size limit")
	}
}

// TestFixturesValidate pins Go's argument validation to the shared fixture
// list: every case the fixture file expects the schema to refuse must be
// refused here too, at the same field, and every other case must pass the
// schema so the handler gets to decide.
func TestFixturesValidate(t *testing.T) {
	raw, err := os.ReadFile("testdata/run-tracker-actions.json")
	if err != nil {
		t.Fatalf("read fixtures: %v", err)
	}
	var fixtures struct {
		Cases []struct {
			Name string          `json:"name"`
			Act  string          `json:"action"`
			Args json.RawMessage `json:"args"`
			Want struct {
				SchemaError bool   `json:"schemaError"`
				Field       string `json:"field"`
			} `json:"want"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatalf("decode fixtures: %v", err)
	}
	if len(fixtures.Cases) < 10 {
		t.Fatalf("fixtures cover %d cases; expected the full parity list", len(fixtures.Cases))
	}
	m, _, err := Parse(sampleArtifact(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range fixtures.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			err := m.ValidateArgs(tc.Act, tc.Args)
			if !tc.Want.SchemaError {
				if err != nil {
					t.Fatalf("schema refused valid-looking fixture args: %v", err)
				}
				return
			}
			var verr *ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("expected a ValidationError, got %v", err)
			}
			if verr.Field != tc.Want.Field {
				t.Fatalf("field = %q, want %q (message %q)", verr.Field, tc.Want.Field, verr.Message)
			}
		})
	}
}

func TestValidateArgsMessages(t *testing.T) {
	m, _, err := Parse(sampleArtifact(t))
	if err != nil {
		t.Fatal(err)
	}
	// The exact wording is part of the browser/Go parity contract; the browser
	// test asserts these same strings.
	cases := map[string]string{
		`{"distance":5,"date":"2026-08-01","colour":"blue"}`:      `Unknown argument “colour”.`,
		`{"distance":5,"unit":"furlongs"}`:                        `“unit” must be one of km, mi.`,
		`{"distance":5,"note":"` + strings.Repeat("x", 81) + `"}`: `“note” is too long.`,
	}
	for args, want := range cases {
		err := m.ValidateArgs("log_run", json.RawMessage(args))
		if err == nil || err.Error() != want {
			t.Errorf("ValidateArgs(%s) = %v, want %q", args, err, want)
		}
	}
	if err := m.ValidateArgs("nope", json.RawMessage(`{}`)); err == nil {
		t.Error("an unknown action must be an error")
	}
}

func TestBundleIsIntact(t *testing.T) {
	assets := Bundle()
	if err := validateBundle(assets); err != nil {
		t.Fatal(err)
	}
	if len(assets.HTMXLicense) == 0 {
		t.Error("the export ships htmx's licence; the embedded copy must have one")
	}
	if !strings.Contains(string(assets.HTMX), HTMXVersion) {
		t.Errorf("embedded htmx does not declare %s", HTMXVersion)
	}
}
