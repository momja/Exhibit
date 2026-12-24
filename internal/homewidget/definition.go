package homewidget

import (
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/momja/Jigsmith/internal/messages"
)

//go:embed schema.json
var Schema []byte

var compiled = sync.OnceValue(func() *jsonschema.Resolved {
	var s jsonschema.Schema
	if err := json.Unmarshal(Schema, &s); err != nil {
		panic(err)
	}
	r, err := s.Resolve(nil)
	if err != nil {
		panic(err)
	}
	return r
})

// The schema checks required fields and closed unions. Go also checks the
// relationships between references, and the expanded cost of every layout.
type Definition struct {
	Schema       int
	Title, Empty string
	Bindings     map[string]Binding
	Actions      map[string]Action
	Components   map[string]Component
	Layouts      map[string][]string
	keys         []string
	order        []string
	daily        bool
	access       Access
	scope        string
}

type Binding struct {
	Key, Type, Encoding                 string
	Path                                []string
	Default                             any
	Field, Checked, Select, Sort, Order string
	Where                               map[string]any
	Aggregate, Period, Date             string
	Limit, Points, Days                 int
	Derive, Left, Right                 string
	Scale, Digits                       int
	Cap                                 *int
}
type Action struct {
	Op, Target, LimitBy string
	Min, Max, By, Limit int
	Entry               map[string]any
}
type Component struct {
	Kind, Value, Total, Label, Unit, Symbol, Style, Emphasis, If, Description, Axis, Action string
	Digits, Spacing                                                                         int
	Children                                                                                []string
}

// Access is computed from the validated data program, independently of titles,
// layout and labels. Review clients show these exact selectors and constants.
type Access struct {
	Reads  []string `json:"reads"`
	Writes []string `json:"writes"`
}

func (d *Definition) Access() Access { return d.access }
func (d *Definition) Scope() string  { return d.scope }
func (d *Definition) Keys() []string { return slices.Clone(d.keys) }
func (d *Definition) Daily() bool    { return d.daily }

func Parse(data []byte) (*Definition, error) {
	if len(data) > MaxDefinition {
		return nil, fmt.Errorf("$: %s", messages.Text(messages.EnglishUS, "server.homewidget.definitionTooLarge", "limit", messages.Number(messages.EnglishUS, MaxDefinition)))
	}
	raw, err := decode(data, false)
	if err != nil {
		var dup duplicateKeyError
		if errors.As(err, &dup) {
			return nil, dup
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, errors.New(messages.Text(messages.EnglishUS, "server.homewidget.truncatedJSON"))
		}
		return nil, fmt.Errorf("$: fix JSON: %w", err)
	}
	if err := compiled().Validate(raw); err != nil {
		return nil, explainSchema(raw, err)
	}
	var d Definition
	if err := json.Unmarshal(data, &d); err != nil {
		return nil, fmt.Errorf("$: use whole numbers for integer fields: %w", err)
	}
	if err := d.check(); err != nil {
		return nil, err
	}
	d.describeAccess(raw.(map[string]any))
	return &d, nil
}

func (d *Definition) describeAccess(obj map[string]any) {
	d.access = Access{Reads: []string{}, Writes: []string{}}
	for _, name := range slices.Sorted(maps.Keys(d.Bindings)) {
		d.access.Reads = append(d.access.Reads, d.exposure(name)+" "+name+" = "+canonical(obj["bindings"].(map[string]any)[name]))
	}
	// Schema 1 includes the original field label in its approval digest.
	// The review uses the same units as the rendered button. Both descriptions
	// include every selector, bound and constant from the validated program.
	scope := Access{Reads: d.access.Reads, Writes: []string{}}
	for _, name := range slices.Sorted(maps.Keys(d.Actions)) {
		spec := " · " + canonical(obj["actions"].(map[string]any)[name])
		scope.Writes = append(scope.Writes, d.fieldLabel(name)+spec)
		d.access.Writes = append(d.access.Writes, d.controlLabel(name)+spec)
	}
	d.scope = fmt.Sprintf("%x", sha256.Sum256([]byte(canonical(scope))))
}

// Moving an intermediate value onto the screen changes exposure even if
// the selectors and actions happen to be byte-for-byte identical.
func (d *Definition) exposure(name string) string {
	exposure := "Compute"
	for _, c := range d.Components {
		if c.Value == name || c.Total == name {
			return "Show"
		}
		if c.If == name {
			exposure = "Condition"
		}
		if a, ok := d.Actions[c.Action]; ok && a.Target == name && a.Op == "setBoolean" {
			return "Show"
		}
	}
	return exposure
}

// oneOf errors intentionally omit the failing alternative. Locate the bad
// entry only on author input failure, never on the projection hot path.
func explainSchema(raw any, err error) error {
	root, _ := raw.(map[string]any)
	for _, group := range []string{"bindings", "components", "actions"} {
		entries, _ := root[group].(map[string]any)
		for _, key := range slices.Sorted(maps.Keys(entries)) {
			test := maps.Clone(root)
			test["bindings"] = map[string]any{}
			test["actions"] = map[string]any{}
			test["components"] = map[string]any{"label": map[string]any{"kind": "text", "label": "Sample"}}
			test[group] = map[string]any{key: entries[key]}
			if compiled().Validate(test) != nil {
				return fmt.Errorf("$.%s.%.40s: check the required fields, types and limits in schema 1 and remove unsupported fields", group, key)
			}
		}
	}
	return fmt.Errorf("$: check schema 1 and supply all four layouts: %.220s", err)
}

func numeric(t string) bool      { return t == "integer" || t == "number" }
func (b Binding) writable() bool { return b.Derive == "" && b.Aggregate == "" && b.Encoding != "text" }

func (d *Definition) check() error {
	seen := map[string]bool{}
	encodings := map[string]bool{}
	var visit func(string) error
	visit = func(name string) error {
		if done, ok := seen[name]; ok {
			if !done {
				return fmt.Errorf("bindings.%s: break the reference cycle", name)
			}
			return nil
		}
		b, ok := d.Bindings[name]
		if !ok {
			return fmt.Errorf("bindings.%s: define this binding", name)
		}
		seen[name] = false
		for _, dep := range []string{b.Left, b.Right} {
			if dep != "" {
				if err := visit(dep); err != nil {
					return err
				}
			}
		}
		if b.Derive != "" {
			left, right := d.Bindings[b.Left].Type, d.Bindings[b.Right].Type
			if !numeric(left) || b.Right != "" && !numeric(right) {
				return fmt.Errorf("bindings.%s: use numeric inputs for %s", name, b.Derive)
			}
		} else {
			text := b.Encoding == "text"
			if old, exists := encodings[b.Key]; exists && text != old {
				return fmt.Errorf("bindings.%s: use one encoding per key", name)
			}
			encodings[b.Key] = text
			if text && (b.Type != "string" || len(b.Path) != 0) {
				return fmt.Errorf("bindings.%s: text encoding needs a root string", name)
			}
			if (b.Aggregate == "sum" || b.Aggregate == "count") && (b.Date == "") != (b.Days == 0) {
				return fmt.Errorf("bindings.%s: supply date and days together", name)
			}
			// The schema restricts a days fallback to an empty object.
			if b.Default != nil && b.Aggregate != "days" && !validScalar(b.Type, b.Default) {
				return fmt.Errorf("bindings.%s.default: use a %s", name, b.Type)
			}
			if b.Order != "" && b.Sort == "" {
				return fmt.Errorf("bindings.%s.sort: specify the sort field", name)
			}
			if slices.Contains(b.Path, "$day") || b.Date != "" || b.Aggregate == "days" {
				d.daily = true
			}
		}
		seen[name] = true
		d.order = append(d.order, name)
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(d.Bindings)) {
		if err := visit(name); err != nil {
			return err
		}
	}
	d.keys = slices.Sorted(maps.Keys(encodings))
	if len(d.keys) > 12 {
		return fmt.Errorf("bindings: use at most 12 saved keys")
	}
	for name, a := range d.Actions {
		b, ok := d.Bindings[a.Target]
		if !ok || !b.writable() {
			return fmt.Errorf("actions.%s.target: choose a stored leaf or list", name)
		}
		switch a.Op {
		case "increment":
			if b.Type != "integer" || a.By == 0 || a.Min >= a.Max {
				return fmt.Errorf("actions.%s: use an integer leaf, nonzero step and ordered bounds", name)
			}
			if a.LimitBy != "" && !numeric(d.Bindings[a.LimitBy].Type) {
				return fmt.Errorf("actions.%s.limitBy: specify a numeric binding", name)
			}
		case "setBoolean":
			if b.Type != "boolean" && (b.Type != "list" || b.Checked == "" || b.Checked == "id") {
				return fmt.Errorf("actions.%s: use a boolean or a list with a checked field", name)
			}
		case "append":
			if b.Type != "list" || a.Entry["id"] != nil || a.Entry["at"] != nil || a.Entry["date"] != nil {
				return fmt.Errorf("actions.%s: append to a list and leave id, date and at to Jigsmith", name)
			}
			if _, ok := a.Entry[b.Field].(string); !ok {
				return fmt.Errorf("actions.%s.entry: supply the list's text field", name)
			}
			if b.Checked != "" {
				if _, ok := a.Entry[b.Checked].(bool); !ok {
					return fmt.Errorf("actions.%s.entry: supply the checked boolean", name)
				}
			}
			d.daily = true
		}
		if b.Field == "id" && a.Op != "append" {
			return fmt.Errorf("actions.%s: never write a row id", name)
		}
	}
	return d.checkLayouts()
}

func (d *Definition) checkLayouts() error {
	used := map[string]bool{}
	actions := map[string]bool{}
	for family, roots := range d.Layouts {
		count := 0
		visiting := map[string]bool{}
		var walk func(string, int) error
		walk = func(id string, depth int) error {
			count++
			c, ok := d.Components[id]
			if !ok {
				return fmt.Errorf("layouts.%s: define component %s", family, id)
			}
			if visiting[id] || depth > 6 || count > 32 {
				return fmt.Errorf("components.%s: remove cycles, limit depth to 6 and expanded layout to 32 items", id)
			}
			visiting[id], used[id] = true, true
			defer delete(visiting, id)
			b := d.Bindings[c.Value]
			a := d.Actions[c.Action]
			if c.If != "" && d.Bindings[c.If].Type != "boolean" {
				return fmt.Errorf("components.%s.if: supply a boolean", id)
			}
			if c.Action != "" {
				actions[c.Action] = true
			}
			valid := true
			switch c.Kind {
			case "text":
				valid = c.Value == "" && c.Label != "" || b.Type == "string" && c.Label == ""
			case "metric":
				valid = numeric(b.Type) && (c.Total == "" || numeric(d.Bindings[c.Total].Type))
			case "progress":
				valid = numeric(b.Type) && numeric(d.Bindings[c.Total].Type)
			case "date":
				valid = b.Type == "date" || b.Type == "instant"
			case "countdown":
				valid = b.Type == "instant"
			case "list":
				valid = b.Type == "list" && (c.Action == "" || a.Op == "setBoolean" && a.Target == c.Value)
			case "chart":
				valid = b.Type == "series"
			case "button":
				valid = a.Op == "increment" || a.Op == "append"
			case "toggle":
				valid = a.Op == "setBoolean" && d.Bindings[a.Target].Type == "boolean"
			}
			if !valid {
				return fmt.Errorf("components.%s: check the %s binding and action types", id, c.Kind)
			}
			for _, child := range c.Children {
				if err := walk(child, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		for _, id := range roots {
			if err := walk(id, 1); err != nil {
				return err
			}
		}
	}
	for id := range d.Components {
		if !used[id] {
			return fmt.Errorf("components.%s: use this component in a layout or remove it", id)
		}
	}
	for id := range d.Actions {
		if !actions[id] {
			return fmt.Errorf("actions.%s: show the control or remove this action", id)
		}
	}
	return nil
}

// A supplied label cannot replace the verb, step, or target.
func (d *Definition) fieldLabel(id string) string {
	a := d.Actions[id]
	b := d.Bindings[a.Target]
	target := b.Key
	for _, s := range b.Path {
		if s != "$day" {
			target = s
		}
	}
	if b.Field != "" && b.Type != "list" {
		target = b.Field
	}
	if b.Type == "list" && a.Op == "setBoolean" {
		target = b.Checked
	}
	target = strings.ReplaceAll(target, "_", " ")
	switch a.Op {
	case "increment":
		return fmt.Sprintf("%+d %s", a.By, countedField(target, a.By))
	case "append":
		// Two fixed append buttons must be distinguishable without trusting
		// arbitrary labels. Name the amount from the actual record.
		if len(a.Entry) == 2 {
			for key, value := range a.Entry {
				if amount, ok := number(value); ok {
					return fmt.Sprintf("Log %g %s", amount, strings.ReplaceAll(key, "_", " "))
				}
			}
		}
		return "Log in " + target
	default:
		return "Set " + target
	}
}

func countedField(field string, step int) string {
	if step == 1 || step == -1 {
		if strings.HasSuffix(field, "sses") {
			return strings.TrimSuffix(field, "es")
		}
		if !strings.HasSuffix(field, "ss") && len(field) > 2 {
			return strings.TrimSuffix(field, "s")
		}
	}
	return field
}

// A limit on the very same record can supply a unit ("+1 page read").
// A different selector, derived limit or free-form label cannot.
func (d *Definition) controlLabel(id string) string {
	a := d.Actions[id]
	b, limit := d.Bindings[a.Target], d.Bindings[a.LimitBy]
	if a.Op == "increment" && b.Select != "" && b.Select == limit.Select &&
		b.Key == limit.Key && slices.Equal(b.Path, limit.Path) && maps.Equal(b.Where, limit.Where) &&
		b.Sort == limit.Sort && b.Order == limit.Order && b.Field != limit.Field &&
		strings.HasSuffix(limit.Field, "s") && len(limit.Field)+len(b.Field) <= 22 {
		unit := strings.ReplaceAll(countedField(limit.Field, a.By), "_", " ")
		return fmt.Sprintf("%+d %s %s", a.By, unit, strings.ReplaceAll(b.Field, "_", " "))
	}
	return d.fieldLabel(id)
}
