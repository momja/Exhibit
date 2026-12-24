// Package actions reads portable declarations and applies a single authorized
// record change. Only the isolated worker evaluates artifact JavaScript.
package actions

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"unicode/utf8"

	jsonv2 "github.com/go-json-experiment/json"
	"golang.org/x/net/html"

	"github.com/momja/Jigsmith/internal/actionworker"
	"github.com/momja/Jigsmith/internal/exhibitcompat"
)

type Manifest struct {
	Key         string                `json:"key"`
	Collections map[string]Schema     `json:"collections"`
	Actions     map[string]Definition `json:"actions"`
	Program     string                `json:"-"`
}

// HasAgentActions is also the condition for offering Modify approval in Edit.
func (m *Manifest) HasAgentActions() bool {
	if m != nil {
		for _, action := range m.Actions {
			if action.Agents {
				return true
			}
		}
	}
	return false
}

type Definition struct {
	Description string `json:"description"`
	Parameters  Schema `json:"parameters"`
	Collection  string `json:"collection"`
	Effect      string `json:"effect"`
	Agents      bool   `json:"agents"`
}

// A closed, flat subset of JSON Schema. No resolvers, regexps, references
// or user-controlled recursion in the trusted service.
type Schema struct {
	Type                 string           `json:"type"`
	Properties           map[string]Field `json:"properties"`
	Required             []string         `json:"required,omitempty"`
	AdditionalProperties bool             `json:"additionalProperties"`
}

type Field struct {
	Type        string   `json:"type"`
	Description string   `json:"description,omitempty"`
	Minimum     *float64 `json:"minimum,omitempty"`
	Maximum     *float64 `json:"maximum,omitempty"`
	MaxLength   *int     `json:"maxLength,omitempty"`
}

var identifier = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// The ids of the two scripts that declare an artifact's actions.
const (
	declarationID = "jigsmith-actions"
	handlersID    = "jigsmith-handlers"
)

// Declared reports whether a document may declare actions, without parsing it.
func Declared(body string) bool {
	return strings.Contains(body, declarationID) || strings.Contains(body, exhibitcompat.ActionsID)
}

var ErrInvalid = errors.New("check the jigsmith-actions JSON and jigsmith-handlers script")

func validName(s string) bool {
	return identifier.MatchString(s) && s != "constructor" && s != "prototype"
}

// Read returns nil for legacy documents. Discovery never loads the UI, runs
// code, fetches a script src or grants permission to a new implementation.
func Read(r io.Reader) (*Manifest, error) {
	z := html.NewTokenizer(r)
	var m Manifest
	var declared, handlers bool
	for {
		switch z.Next() {
		case html.ErrorToken:
			if z.Err() != io.EOF {
				return nil, z.Err()
			}
			if !declared && !handlers {
				return nil, nil
			}
			if !m.valid() {
				return nil, ErrInvalid
			}
			return &m, nil
		case html.StartTagToken:
			name, more := z.TagName()
			if string(name) != "script" {
				continue
			}
			var id, typ string
			var external bool
			for more {
				k, v, next := z.TagAttr()
				more = next
				switch string(k) {
				case "id":
					id = string(v)
				case "type":
					typ = string(v)
				case "src":
					external = true
				}
			}
			switch id {
			case exhibitcompat.ActionsID:
				id = declarationID
			case exhibitcompat.HandlersID:
				id = handlersID
			}
			if id != declarationID && id != handlersID {
				continue
			}
			if external || z.Next() != html.TextToken {
				return nil, ErrInvalid
			}
			body := z.Text()
			if id == declarationID {
				if declared || !strings.EqualFold(typ, "application/json") || len(body) > 64<<10 || jsonv2.Unmarshal(body, &m, jsonv2.RejectUnknownMembers(true)) != nil {
					return nil, ErrInvalid
				}
				declared = true
			} else {
				if handlers || typ != "" || len(body) > 128<<10 || !utf8.Valid(body) {
					return nil, ErrInvalid
				}
				handlers = true
				m.Program = string(body)
			}
		}
	}
}

func (m Manifest) valid() bool {
	if m.Key == "" || m.Key == "__proto__" || strings.TrimSpace(m.Program) == "" || len(m.Actions) == 0 {
		return false
	}
	for name, s := range m.Collections {
		if !validName(name) || !s.valid() || s.Properties["id"].Type != "string" {
			return false
		}
	}
	for name, d := range m.Actions {
		if !validName(name) || strings.TrimSpace(d.Description) == "" || !d.Parameters.valid() {
			return false
		}
		if _, ok := m.Collections[d.Collection]; !ok {
			return false
		}
		switch d.Effect {
		case "append":
			if _, ok := d.Parameters.Properties["id"]; ok {
				return false
			}
		case "update", "remove":
			if d.Parameters.Properties["id"].Type != "string" {
				return false
			}
		default:
			return false
		}
	}
	return true
}

func (s Schema) valid() bool {
	if s.Type != "object" || s.Properties == nil || s.AdditionalProperties {
		return false
	}
	for key, f := range s.Properties {
		if !validName(key) {
			return false
		}
		switch f.Type {
		case "number":
			if f.MaxLength != nil || (f.Minimum != nil && f.Maximum != nil && *f.Minimum > *f.Maximum) {
				return false
			}
		case "string":
			if f.Minimum != nil || f.Maximum != nil || (f.MaxLength != nil && *f.MaxLength < 0) {
				return false
			}
		case "boolean":
			if f.Minimum != nil || f.Maximum != nil || f.MaxLength != nil {
				return false
			}
		default:
			return false
		}
	}
	for _, key := range s.Required {
		if _, ok := s.Properties[key]; !ok {
			return false
		}
	}
	return true
}

func (s Schema) validate(raw []byte) (map[string]any, error) {
	var fields map[string]any
	if jsonv2.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil, errors.New("expected a JSON object with unique fields")
	}
	for _, key := range s.Required {
		if _, ok := fields[key]; !ok {
			return nil, fmt.Errorf("missing field %q", key)
		}
	}
	for key, v := range fields {
		f, ok := s.Properties[key]
		if !ok {
			return nil, errors.New("unexpected field")
		}
		valid := false
		switch x := v.(type) {
		case string:
			valid = f.Type == "string" && (f.MaxLength == nil || utf8.RuneCountInString(x) <= *f.MaxLength)
		case float64:
			valid = f.Type == "number" && (f.Minimum == nil || x >= *f.Minimum) && (f.Maximum == nil || x <= *f.Maximum)
		case bool:
			valid = f.Type == "boolean"
		}
		if !valid {
			return nil, fmt.Errorf("invalid field %q", key)
		}
	}
	return fields, nil
}

// Change holds Core's private copy. The worker cannot identify a different
// target or rewrite any other field, record or storage key.
type Change struct {
	definition   Definition
	recordSchema Schema
	document     map[string]json.RawMessage
	records      []json.RawMessage
	index        int
	Input        actionworker.Invocation
}

const maxDocument = 4 << 20

var errData = errors.New("saved collection is malformed, too large or has duplicate record IDs")
var errEffect = errors.New("handler returned a change outside the approved action")

func (m *Manifest) Prepare(name string, args json.RawMessage, raw *string, newID string) (*Change, error) {
	d, ok := m.Actions[name]
	if !ok {
		return nil, errors.New("unknown action")
	}
	fields, err := d.Parameters.validate(args)
	if err != nil {
		return nil, err
	}
	id := newID
	if d.Effect != "append" {
		id, _ = fields["id"].(string)
		if id == "" || len(id) > 256 {
			return nil, errors.New("invalid record id")
		}
	}
	c := &Change{
		definition: d, recordSchema: m.Collections[d.Collection],
		document: make(map[string]json.RawMessage), index: -1,
		Input: actionworker.Invocation{Program: m.Program, Name: name, Arguments: args, Context: actionworker.RecordContext{ID: id}},
	}
	if raw != nil {
		if len(*raw) > maxDocument || jsonv2.Unmarshal([]byte(*raw), &c.document) != nil || c.document == nil {
			return nil, errData
		}
	}
	if list, ok := c.document[d.Collection]; ok {
		if err := c.readRecords(list, id); err != nil {
			return nil, err
		}
	}
	if d.Effect == "append" && c.index != -1 {
		return nil, errors.New("record already exists")
	}
	if d.Effect != "append" && c.index == -1 {
		return nil, errors.New("record not found")
	}
	return c, nil
}

// The enclosing document has already passed JSON syntax validation. Decode
// one row at a time so a malformed import cannot allocate a slice and an ID
// index for millions of tiny values before rejecting the first one.
func (c *Change) readRecords(list json.RawMessage, id string) error {
	dec := json.NewDecoder(bytes.NewReader(list))
	if token, err := dec.Token(); err != nil || token != json.Delim('[') {
		return errData
	}
	seen := make(map[string]bool)
	for dec.More() {
		var record json.RawMessage
		var row struct {
			ID string `json:"id"`
		}
		if dec.Decode(&record) != nil || jsonv2.Unmarshal(record, &row) != nil || row.ID == "" || seen[row.ID] {
			return errData
		}
		seen[row.ID] = true
		if row.ID == id {
			c.index = len(c.records)
			c.Input.Context.Record = record
		}
		c.records = append(c.records, record)
	}
	return nil
}

type effect struct {
	Collection string          `json:"collection"`
	ID         string          `json:"id,omitempty"`
	Record     json.RawMessage `json:"record,omitempty"`
}

func (c *Change) Apply(proposal json.RawMessage) (string, error) {
	var changes map[string]effect
	if jsonv2.Unmarshal(proposal, &changes, jsonv2.RejectUnknownMembers(true)) != nil || len(changes) != 1 {
		return "", errEffect
	}
	d := c.definition
	change := changes[d.Effect]
	if change.Collection != d.Collection {
		return "", errEffect
	}
	id := c.Input.Context.ID
	if d.Effect == "remove" {
		if change.ID != id || len(change.Record) != 0 {
			return "", errEffect
		}
		c.records = append(c.records[:c.index], c.records[c.index+1:]...)
	} else {
		fields, err := c.recordSchema.validate(change.Record)
		if err != nil || change.ID != "" || fields["id"] != id {
			return "", errEffect
		}
		if d.Effect == "append" {
			c.records = append(c.records, change.Record)
		} else {
			c.records[c.index] = change.Record
		}
	}
	list, err := json.Marshal(c.records)
	if err != nil {
		return "", err
	}
	c.document[d.Collection] = list
	doc, err := json.Marshal(c.document)
	if err != nil || len(doc) > maxDocument {
		return "", errData
	}
	return string(doc), nil
}
