package portableactions

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/net/html"
)

// ManifestScriptID is the element that carries the manifest:
//
//	<script type="application/json" id="exhibit-portable-manifest">{…}</script>
//
// The id is the contract; the position in the document is not.
const ManifestScriptID = "exhibit-portable-manifest"

// FormatVersion is the format this package reads and writes. A document that
// declares any other version is refused rather than guessed at: the manifest is
// the only description of an artifact's behaviour, so a reader that is not sure
// what it says must not act on it.
const FormatVersion = 1

// Limits. Manifest data is authored by a user or an agent and stored as part of
// the artifact body, so every collection and string a document can make big has
// a bound here. They are generous for a real artifact and small enough that a
// hostile one cannot make a render or a listing expensive.
const (
	MaxManifestBytes = 64 << 10
	maxActions       = 32
	maxRegions       = 32
	maxSchemaDepth   = 8
	maxProperties    = 64
	maxDescription   = 280
	maxTitle         = 60
	maxName          = 80
)

var (
	actionIDPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	handlerPattern  = regexp.MustCompile(`^[A-Za-z_$][A-Za-z0-9_$]{0,63}$`)
	regionTarget    = regexp.MustCompile(`^#[A-Za-z][A-Za-z0-9_-]{0,63}$`)
	stateKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,120}$`)
)

// Action retry policies (spec §2.2).
const (
	// RetryReplay means the handler is idempotent under a repeated
	// operationId, so a host may re-run it automatically after a conflict.
	RetryReplay = "replay"
	// RetryNone means the pending operation must be surfaced to the user
	// instead of re-run.
	RetryNone = "none"
)

// Manifest is a parsed, validated portable manifest.
type Manifest struct {
	Format     int
	Name       string
	State      StateSpec
	Actions    map[string]Action
	Regions    map[string]Region
	Status     string
	Standalone *StandaloneSpec
}

// StateSpec describes the state document: the storage key it has always lived
// under, and an advisory schema of its shape.
type StateSpec struct {
	Key    string
	Schema *Schema
}

// Action is one declared action.
type Action struct {
	ID          string
	Title       string
	Description string
	Version     int
	Exposed     bool
	Retry       string
	Input       *Schema
	Result      *Schema
	Handler     string
}

// Region is one replaceable region of the page.
type Region struct {
	ID     string
	Target string
	Role   string
	Swap   string
}

// StandaloneSpec controls what a materialized standalone file offers. It is
// ignored by a hosted render: the app already has state import and export.
type StandaloneSpec struct {
	DataImport   bool
	Label        string
	ImportAction string
}

// Schema is the format's small JSON Schema subset (spec §3.2).
type Schema struct {
	Type                 string
	Properties           map[string]*Schema
	Required             []string
	AdditionalProperties bool
	Items                *Schema
	Default              json.RawMessage
	Enum                 []json.RawMessage
	Minimum              *float64
	Maximum              *float64
	MinLength            *int
	MaxLength            *int
	Pattern              string
	Description          string
}

// Parse finds and validates the portable manifest in an artifact body.
//
// found is false when the document declares no manifest at all — a legacy
// artifact, which every caller must keep handling exactly as before. An error
// means a manifest is present and unusable; callers treat that as "render it as
// a plain document", never as "guess what it meant".
func Parse(body string) (m *Manifest, found bool, err error) {
	raw, ok, err := ExtractManifestScript(body)
	if err != nil {
		return nil, true, err
	}
	if !ok {
		return nil, false, nil
	}
	m, err = ParseManifest([]byte(raw))
	if err != nil {
		return nil, true, err
	}
	return m, true, nil
}

// ExtractManifestScript returns the text of the document's manifest element.
//
// It tokenizes rather than searching for the id, for the same reason
// internal/export tokenizes to place a manifest: the first occurrence of the
// string can be inside a comment or a string literal (an iframe's srcdoc is the
// common case in these artifacts), where it is not an element at all.
func ExtractManifestScript(body string) (string, bool, error) {
	z := html.NewTokenizer(strings.NewReader(body))
	var (
		found    bool
		inScript bool
		text     strings.Builder
	)
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			if inScript {
				return "", true, fmt.Errorf("portable manifest: unterminated <script>")
			}
			return text.String(), found, nil
		}
		switch tt {
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			if string(name) != "script" {
				continue
			}
			attrs := attrsOf(z, hasAttr)
			if attrs["id"] != ManifestScriptID {
				continue
			}
			if found {
				return "", true, fmt.Errorf("portable manifest: more than one %q element", ManifestScriptID)
			}
			if attrs["type"] != "application/json" {
				return "", true, fmt.Errorf("portable manifest: type must be application/json")
			}
			found = true
			inScript = true
			text.Reset()
		case html.TextToken:
			if inScript {
				if text.Len()+len(z.Raw()) > MaxManifestBytes {
					return "", true, fmt.Errorf("portable manifest: larger than %d bytes", MaxManifestBytes)
				}
				text.Write(z.Raw())
			}
		case html.EndTagToken:
			if inScript {
				name, _ := z.TagName()
				if string(name) == "script" {
					// Keep scanning: a second manifest is an error, not the one
					// that happens to come first.
					inScript = false
				}
			}
		}
	}
}

// attrsOf drains a start tag's attributes. The tokenizer requires every
// attribute to be consumed before the next token.
func attrsOf(z *html.Tokenizer, hasAttr bool) map[string]string {
	attrs := map[string]string{}
	for hasAttr {
		var key, value []byte
		key, value, hasAttr = z.TagAttr()
		attrs[string(key)] = string(value)
	}
	return attrs
}

// ParseManifest decodes and validates manifest JSON. It is exported so a
// headless surface can validate the same bytes the render surface would.
func ParseManifest(data []byte) (*Manifest, error) {
	if len(data) == 0 {
		return nil, fmt.Errorf("portable manifest: empty")
	}
	if len(data) > MaxManifestBytes {
		return nil, fmt.Errorf("portable manifest: larger than %d bytes", MaxManifestBytes)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, fmt.Errorf("portable manifest: %w", err)
	}
	if top == nil {
		return nil, fmt.Errorf("portable manifest: not a JSON object")
	}
	if err := rejectUnknown(top, "format", "name", "state", "actions", "regions", "status", "standalone"); err != nil {
		return nil, err
	}

	var format int
	if err := required(top, "format", &format); err != nil {
		return nil, err
	}
	if format != FormatVersion {
		return nil, fmt.Errorf("portable manifest: unsupported format %d (this reader knows %d)", format, FormatVersion)
	}

	m := &Manifest{Format: format, Actions: map[string]Action{}, Regions: map[string]Region{}}

	if raw, ok := top["name"]; ok {
		if err := json.Unmarshal(raw, &m.Name); err != nil || len(m.Name) > maxName {
			return nil, fmt.Errorf("portable manifest: name must be a string of at most %d characters", maxName)
		}
	}
	stateSpec, err := parseState(top["state"])
	if err != nil {
		return nil, err
	}
	m.State = stateSpec

	if raw, ok := top["actions"]; ok {
		if err := parseActions(raw, m); err != nil {
			return nil, err
		}
	}
	if raw, ok := top["regions"]; ok {
		if err := parseRegions(raw, m); err != nil {
			return nil, err
		}
	}
	if raw, ok := top["status"]; ok {
		if err := json.Unmarshal(raw, &m.Status); err != nil {
			return nil, fmt.Errorf("portable manifest: status must be a region id")
		}
		if _, ok := m.Regions[m.Status]; !ok {
			return nil, fmt.Errorf("portable manifest: status names an undeclared region %q", m.Status)
		}
	}
	if raw, ok := top["standalone"]; ok {
		spec, err := parseStandalone(raw, m)
		if err != nil {
			return nil, err
		}
		m.Standalone = spec
	}
	return m, nil
}

func parseState(raw json.RawMessage) (StateSpec, error) {
	var spec StateSpec
	if raw == nil {
		return spec, fmt.Errorf("portable manifest: state is required")
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return spec, fmt.Errorf("portable manifest: state must be an object")
	}
	if err := rejectUnknown(obj, "key", "schema"); err != nil {
		return spec, err
	}
	if err := required(obj, "key", &spec.Key); err != nil {
		return spec, err
	}
	if !stateKeyPattern.MatchString(spec.Key) {
		return spec, fmt.Errorf("portable manifest: state.key %q is not a valid storage key", spec.Key)
	}
	if rawSchema, ok := obj["schema"]; ok {
		schema, err := parseSchema(rawSchema, 0)
		if err != nil {
			return spec, err
		}
		spec.Schema = schema
	}
	return spec, nil
}

func parseActions(raw json.RawMessage, m *Manifest) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return fmt.Errorf("portable manifest: actions must be an object")
	}
	if len(obj) > maxActions {
		return fmt.Errorf("portable manifest: more than %d actions", maxActions)
	}
	for id, actionRaw := range obj {
		if !actionIDPattern.MatchString(id) {
			return fmt.Errorf("portable manifest: action id %q must match %s", id, actionIDPattern)
		}
		action, err := parseAction(id, actionRaw)
		if err != nil {
			return err
		}
		m.Actions[id] = action
	}
	return nil
}

func parseAction(id string, raw json.RawMessage) (Action, error) {
	action := Action{ID: id, Handler: id, Retry: RetryNone}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return action, fmt.Errorf("portable manifest: action %q must be an object", id)
	}
	if err := rejectUnknown(obj, "title", "description", "version", "exposed", "retry", "input", "result", "handler"); err != nil {
		return action, err
	}
	if raw, ok := obj["title"]; ok {
		if err := json.Unmarshal(raw, &action.Title); err != nil || len(action.Title) > maxTitle {
			return action, fmt.Errorf("portable manifest: action %q title must be a string of at most %d characters", id, maxTitle)
		}
	}
	if raw, ok := obj["description"]; ok {
		if err := json.Unmarshal(raw, &action.Description); err != nil || len(action.Description) > maxDescription {
			return action, fmt.Errorf("portable manifest: action %q description must be a string of at most %d characters", id, maxDescription)
		}
	}
	if err := required(obj, "version", &action.Version); err != nil {
		return action, err
	}
	if action.Version < 1 {
		return action, fmt.Errorf("portable manifest: action %q version must be at least 1", id)
	}
	if err := required(obj, "exposed", &action.Exposed); err != nil {
		return action, err
	}
	if err := required(obj, "retry", &action.Retry); err != nil {
		return action, err
	}
	if action.Retry != RetryReplay && action.Retry != RetryNone {
		return action, fmt.Errorf("portable manifest: action %q retry must be %q or %q", id, RetryReplay, RetryNone)
	}
	if raw, ok := obj["handler"]; ok {
		if err := json.Unmarshal(raw, &action.Handler); err != nil || !handlerPattern.MatchString(action.Handler) {
			return action, fmt.Errorf("portable manifest: action %q handler must be a JavaScript identifier", id)
		}
	}
	input, err := parseSchema(obj["input"], 0)
	if err != nil {
		return action, err
	}
	if input == nil || input.Type != "object" {
		return action, fmt.Errorf("portable manifest: action %q input must be a schema object with type object", id)
	}
	result, err := parseSchema(obj["result"], 0)
	if err != nil {
		return action, err
	}
	if result == nil {
		return action, fmt.Errorf("portable manifest: action %q needs a result schema", id)
	}
	action.Input, action.Result = input, result
	return action, nil
}

func parseRegions(raw json.RawMessage, m *Manifest) error {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return fmt.Errorf("portable manifest: regions must be an object")
	}
	if len(obj) > maxRegions {
		return fmt.Errorf("portable manifest: more than %d regions", maxRegions)
	}
	targets := map[string]string{}
	for id, regionRaw := range obj {
		if !actionIDPattern.MatchString(id) {
			return fmt.Errorf("portable manifest: region id %q must match %s", id, actionIDPattern)
		}
		region := Region{ID: id, Swap: "innerHTML", Role: "content"}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(regionRaw, &fields); err != nil || fields == nil {
			return fmt.Errorf("portable manifest: region %q must be an object", id)
		}
		if err := rejectUnknown(fields, "target", "role", "swap"); err != nil {
			return err
		}
		if err := required(fields, "target", &region.Target); err != nil {
			return err
		}
		if !regionTarget.MatchString(region.Target) {
			return fmt.Errorf("portable manifest: region %q target %q must be an id selector", id, region.Target)
		}
		if other, seen := targets[region.Target]; seen {
			return fmt.Errorf("portable manifest: regions %q and %q target the same element %s", other, id, region.Target)
		}
		targets[region.Target] = id
		if rawRole, ok := fields["role"]; ok {
			if err := json.Unmarshal(rawRole, &region.Role); err != nil || (region.Role != "content" && region.Role != "status") {
				return fmt.Errorf("portable manifest: region %q role must be content or status", id)
			}
		}
		if rawSwap, ok := fields["swap"]; ok {
			if err := json.Unmarshal(rawSwap, &region.Swap); err != nil || (region.Swap != "innerHTML" && region.Swap != "outerHTML") {
				return fmt.Errorf("portable manifest: region %q swap must be innerHTML or outerHTML", id)
			}
		}
		m.Regions[id] = region
	}
	if m.Status == "" {
		for id, region := range m.Regions {
			if region.Role == "status" {
				m.Status = id
			}
		}
	}
	return nil
}

func parseStandalone(raw json.RawMessage, m *Manifest) (*StandaloneSpec, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("portable manifest: standalone must be an object")
	}
	if err := rejectUnknown(obj, "dataImport", "label", "importAction"); err != nil {
		return nil, err
	}
	spec := &StandaloneSpec{}
	if rawImport, ok := obj["dataImport"]; ok {
		if err := json.Unmarshal(rawImport, &spec.DataImport); err != nil {
			return nil, fmt.Errorf("portable manifest: standalone.dataImport must be a boolean")
		}
	}
	if rawLabel, ok := obj["label"]; ok {
		if err := json.Unmarshal(rawLabel, &spec.Label); err != nil || len(spec.Label) > maxTitle {
			return nil, fmt.Errorf("portable manifest: standalone.label must be a string of at most %d characters", maxTitle)
		}
	}
	if rawAction, ok := obj["importAction"]; ok {
		if err := json.Unmarshal(rawAction, &spec.ImportAction); err != nil {
			return nil, fmt.Errorf("portable manifest: standalone.importAction must be an action id")
		}
		if _, declared := m.Actions[spec.ImportAction]; !declared {
			return nil, fmt.Errorf("portable manifest: standalone.importAction names an undeclared action %q", spec.ImportAction)
		}
	}
	return spec, nil
}

// ActionNames returns the manifest's action ids in sorted order, which is the
// order an agent listing should present them in.
func (m *Manifest) ActionNames() []string {
	names := make([]string, 0, len(m.Actions))
	for id := range m.Actions {
		names = append(names, id)
	}
	sort.Strings(names)
	return names
}

// ExposedActions returns the actions an agent surface may call, sorted by id.
func (m *Manifest) ExposedActions() []Action {
	out := make([]Action, 0, len(m.Actions))
	for _, id := range m.ActionNames() {
		if m.Actions[id].Exposed {
			out = append(out, m.Actions[id])
		}
	}
	return out
}

// ValidationError is an argument error: a user-facing message and the field it
// belongs to, mirroring what the runtime produces in the browser so both
// surfaces can render the same status region.
type ValidationError struct {
	Message string
	Field   string
}

func (e *ValidationError) Error() string { return e.Message }

// ValidateArgs checks args against one action's input schema. It returns a
// *ValidationError for a user-facing problem (what the artifact would show in
// its status region) and a plain error for a malformed manifest or unknown
// action.
//
// The browser runtime validates in the same subset and produces the same
// messages; the fixture suite runs both against one list so they cannot drift.
func (m *Manifest) ValidateArgs(actionID string, args json.RawMessage) error {
	action, ok := m.Actions[actionID]
	if !ok {
		return fmt.Errorf("portable manifest: no action %q", actionID)
	}
	var value any
	if len(args) == 0 {
		value = map[string]any{}
	} else if err := json.Unmarshal(args, &value); err != nil {
		return &ValidationError{Message: "The arguments are not valid JSON.", Field: ""}
	}
	value, err := applyDefaults(value, action.Input)
	if err != nil {
		return err
	}
	if verr := validateValue(value, action.Input, ""); verr != nil {
		return verr
	}
	return nil
}

func validateValue(value any, s *Schema, path string) *ValidationError {
	where := path
	if where == "" {
		where = "arguments"
	}
	if s.Type != "" && !matchesJSONType(value, s.Type) {
		return &ValidationError{Message: fmt.Sprintf("“%s” must be a %s.", where, s.Type), Field: path}
	}
	if len(s.Enum) > 0 && !enumContains(s.Enum, value) {
		names := make([]string, 0, len(s.Enum))
		for _, e := range s.Enum {
			names = append(names, jsonValueText(e))
		}
		return &ValidationError{Message: fmt.Sprintf("“%s” must be one of %s.", where, strings.Join(names, ", ")), Field: path}
	}
	if n, ok := numberValue(value); ok {
		if s.Minimum != nil && n < *s.Minimum {
			return &ValidationError{Message: fmt.Sprintf("“%s” must be at least %s.", where, formatNumber(*s.Minimum)), Field: path}
		}
		if s.Maximum != nil && n > *s.Maximum {
			return &ValidationError{Message: fmt.Sprintf("“%s” must be at most %s.", where, formatNumber(*s.Maximum)), Field: path}
		}
	}
	if str, ok := value.(string); ok {
		if s.MinLength != nil && len([]rune(str)) < *s.MinLength {
			return &ValidationError{Message: fmt.Sprintf("“%s” is too short.", where), Field: path}
		}
		if s.MaxLength != nil && len([]rune(str)) > *s.MaxLength {
			return &ValidationError{Message: fmt.Sprintf("“%s” is too long.", where), Field: path}
		}
		if s.Pattern != "" {
			re, err := regexp.Compile(s.Pattern)
			if err != nil || !re.MatchString(str) {
				return &ValidationError{Message: fmt.Sprintf("“%s” is not in the expected form.", where), Field: path}
			}
		}
	}
	if list, ok := value.([]any); ok && s.Items != nil {
		for i, item := range list {
			itemPath := strconv.Itoa(i)
			if path != "" {
				itemPath = path + "." + itemPath
			}
			if verr := validateValue(item, s.Items, itemPath); verr != nil {
				return verr
			}
		}
	}
	if obj, ok := value.(map[string]any); ok {
		for _, name := range s.Required {
			if _, present := obj[name]; !present {
				field := name
				if path != "" {
					field = path + "." + name
				}
				return &ValidationError{Message: fmt.Sprintf("“%s” is required.", name), Field: field}
			}
		}
		for name, member := range obj {
			sub, declared := s.Properties[name]
			if !declared {
				if s.AdditionalProperties {
					continue
				}
				field := name
				if path != "" {
					field = path + "." + name
				}
				return &ValidationError{Message: fmt.Sprintf("Unknown argument “%s”.", name), Field: field}
			}
			memberPath := name
			if path != "" {
				memberPath = path + "." + name
			}
			if verr := validateValue(member, sub, memberPath); verr != nil {
				return verr
			}
		}
	}
	return nil
}

// applyDefaults returns value with every declared default filled in, so
// `required` and the handler see the same complete object.
func applyDefaults(value any, s *Schema) (any, error) {
	obj, ok := value.(map[string]any)
	if !ok || s == nil || s.Type != "object" {
		return value, nil
	}
	for name, sub := range s.Properties {
		if sub == nil {
			continue
		}
		member, present := obj[name]
		if !present {
			if len(sub.Default) > 0 {
				decoded, err := decodeJSON(sub.Default)
				if err != nil {
					return nil, fmt.Errorf("portable manifest: default for %q is not valid JSON", name)
				}
				obj[name] = decoded
			}
			continue
		}
		filled, err := applyDefaults(member, sub)
		if err != nil {
			return nil, err
		}
		obj[name] = filled
	}
	return obj, nil
}

func decodeJSON(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	return normalizeNumbers(value), nil
}

// normalizeNumbers turns json.Number into float64/int64 so the validator and
// the defaults share one numeric representation with plain json.Unmarshal.
func normalizeNumbers(value any) any {
	switch v := value.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return float64(i)
		}
		f, _ := v.Float64()
		return f
	case map[string]any:
		for key, member := range v {
			v[key] = normalizeNumbers(member)
		}
		return v
	case []any:
		for i, member := range v {
			v[i] = normalizeNumbers(member)
		}
		return v
	default:
		return v
	}
}

func matchesJSONType(value any, want string) bool {
	switch want {
	case "object":
		_, ok := value.(map[string]any)
		return ok
	case "array":
		_, ok := value.([]any)
		return ok
	case "string":
		_, ok := value.(string)
		return ok
	case "boolean":
		_, ok := value.(bool)
		return ok
	case "number":
		_, ok := numberValue(value)
		return ok
	case "integer":
		n, ok := numberValue(value)
		return ok && n == float64(int64(n))
	default:
		return true
	}
}

func numberValue(value any) (float64, bool) {
	switch v := value.(type) {
	case float64:
		return v, true
	case float32:
		return float64(v), true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case json.Number:
		f, err := v.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}

func enumContains(enum []json.RawMessage, value any) bool {
	for _, candidate := range enum {
		decoded, err := decodeJSON(candidate)
		if err != nil {
			continue
		}
		if jsonEqual(decoded, value) {
			return true
		}
	}
	return false
}

func jsonEqual(a, b any) bool {
	left, errLeft := json.Marshal(a)
	right, errRight := json.Marshal(b)
	return errLeft == nil && errRight == nil && bytes.Equal(left, right)
}

func jsonValueText(raw json.RawMessage) string {
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return str
	}
	return string(raw)
}

func formatNumber(n float64) string { return strconv.FormatFloat(n, 'f', -1, 64) }

/* --------------------------------------------------------------------------
 * Schema parsing
 * ------------------------------------------------------------------------ */

var schemaTypes = map[string]bool{
	"object": true, "array": true, "string": true,
	"number": true, "integer": true, "boolean": true,
}

func parseSchema(raw json.RawMessage, depth int) (*Schema, error) {
	if raw == nil {
		return nil, nil
	}
	if depth > maxSchemaDepth {
		return nil, fmt.Errorf("portable manifest: schema nesting deeper than %d", maxSchemaDepth)
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return nil, fmt.Errorf("portable manifest: schema must be an object")
	}
	if err := rejectUnknown(obj, "type", "properties", "required", "additionalProperties", "items",
		"default", "enum", "minimum", "maximum", "minLength", "maxLength", "pattern", "description"); err != nil {
		return nil, err
	}
	s := &Schema{}
	if rawType, ok := obj["type"]; ok {
		if err := json.Unmarshal(rawType, &s.Type); err != nil || !schemaTypes[s.Type] {
			return nil, fmt.Errorf("portable manifest: schema type must be one of object, array, string, number, integer, boolean")
		}
	}
	if rawProps, ok := obj["properties"]; ok {
		if s.Type != "object" {
			return nil, fmt.Errorf("portable manifest: schema properties need type object")
		}
		var props map[string]json.RawMessage
		if err := json.Unmarshal(rawProps, &props); err != nil {
			return nil, fmt.Errorf("portable manifest: schema properties must be an object")
		}
		if len(props) > maxProperties {
			return nil, fmt.Errorf("portable manifest: more than %d schema properties", maxProperties)
		}
		s.Properties = make(map[string]*Schema, len(props))
		for name, propRaw := range props {
			sub, err := parseSchema(propRaw, depth+1)
			if err != nil {
				return nil, err
			}
			if sub == nil {
				return nil, fmt.Errorf("portable manifest: property %q has no schema", name)
			}
			s.Properties[name] = sub
		}
	}
	if rawRequired, ok := obj["required"]; ok {
		if s.Type != "object" {
			return nil, fmt.Errorf("portable manifest: schema required needs type object")
		}
		if err := json.Unmarshal(rawRequired, &s.Required); err != nil {
			return nil, fmt.Errorf("portable manifest: schema required must be an array of strings")
		}
		for _, name := range s.Required {
			if _, declared := s.Properties[name]; !declared {
				return nil, fmt.Errorf("portable manifest: required property %q is not declared", name)
			}
		}
	}
	if rawAdditional, ok := obj["additionalProperties"]; ok {
		if err := json.Unmarshal(rawAdditional, &s.AdditionalProperties); err != nil {
			return nil, fmt.Errorf("portable manifest: additionalProperties must be a boolean")
		}
	}
	if rawItems, ok := obj["items"]; ok {
		if s.Type != "array" {
			return nil, fmt.Errorf("portable manifest: schema items need type array")
		}
		items, err := parseSchema(rawItems, depth+1)
		if err != nil {
			return nil, err
		}
		s.Items = items
	}
	if rawEnum, ok := obj["enum"]; ok {
		if err := json.Unmarshal(rawEnum, &s.Enum); err != nil || len(s.Enum) == 0 {
			return nil, fmt.Errorf("portable manifest: schema enum must be a non-empty array")
		}
		for _, candidate := range s.Enum {
			decoded, err := decodeJSON(candidate)
			if err != nil {
				return nil, fmt.Errorf("portable manifest: schema enum entry is not valid JSON")
			}
			if s.Type != "" && !matchesJSONType(decoded, s.Type) {
				return nil, fmt.Errorf("portable manifest: schema enum entry does not match type %s", s.Type)
			}
		}
	}
	if rawMin, ok := obj["minimum"]; ok {
		var n float64
		if err := json.Unmarshal(rawMin, &n); err != nil {
			return nil, fmt.Errorf("portable manifest: schema minimum must be a number")
		}
		s.Minimum = &n
	}
	if rawMax, ok := obj["maximum"]; ok {
		var n float64
		if err := json.Unmarshal(rawMax, &n); err != nil {
			return nil, fmt.Errorf("portable manifest: schema maximum must be a number")
		}
		s.Maximum = &n
	}
	if s.Minimum != nil && s.Maximum != nil && *s.Minimum > *s.Maximum {
		return nil, fmt.Errorf("portable manifest: schema minimum is above its maximum")
	}
	if rawMin, ok := obj["minLength"]; ok {
		var n int
		if err := json.Unmarshal(rawMin, &n); err != nil || n < 0 {
			return nil, fmt.Errorf("portable manifest: schema minLength must be a non-negative integer")
		}
		s.MinLength = &n
	}
	if rawMax, ok := obj["maxLength"]; ok {
		var n int
		if err := json.Unmarshal(rawMax, &n); err != nil || n < 0 {
			return nil, fmt.Errorf("portable manifest: schema maxLength must be a non-negative integer")
		}
		s.MaxLength = &n
	}
	if s.MinLength != nil && s.MaxLength != nil && *s.MinLength > *s.MaxLength {
		return nil, fmt.Errorf("portable manifest: schema minLength is above its maxLength")
	}
	if rawPattern, ok := obj["pattern"]; ok {
		if err := json.Unmarshal(rawPattern, &s.Pattern); err != nil {
			return nil, fmt.Errorf("portable manifest: schema pattern must be a string")
		}
		if _, err := regexp.Compile(s.Pattern); err != nil {
			return nil, fmt.Errorf("portable manifest: schema pattern does not compile: %w", err)
		}
	}
	if rawDescription, ok := obj["description"]; ok {
		if err := json.Unmarshal(rawDescription, &s.Description); err != nil || len(s.Description) > maxDescription {
			return nil, fmt.Errorf("portable manifest: schema description must be a string of at most %d characters", maxDescription)
		}
	}
	// Checked last, so the default is measured against every keyword rather
	// than only the ones that happened to be parsed before it.
	if rawDefault, ok := obj["default"]; ok {
		decoded, err := decodeJSON(rawDefault)
		if err != nil {
			return nil, fmt.Errorf("portable manifest: schema default is not valid JSON")
		}
		if verr := validateValue(decoded, s, ""); verr != nil {
			return nil, fmt.Errorf("portable manifest: schema default does not fit its own schema: %s", verr.Message)
		}
		s.Default = rawDefault
	}
	return s, nil
}

/* --------------------------------------------------------------------------
 * Decoding helpers
 * ------------------------------------------------------------------------ */

func rejectUnknown(obj map[string]json.RawMessage, allowed ...string) error {
	known := make(map[string]bool, len(allowed))
	for _, name := range allowed {
		known[name] = true
	}
	for name := range obj {
		if !known[name] {
			return fmt.Errorf("portable manifest: unknown key %q", name)
		}
	}
	return nil
}

func required(obj map[string]json.RawMessage, name string, into any) error {
	raw, ok := obj[name]
	if !ok {
		return fmt.Errorf("portable manifest: %q is required", name)
	}
	if err := json.Unmarshal(raw, into); err != nil {
		return fmt.Errorf("portable manifest: %q has the wrong type", name)
	}
	return nil
}
