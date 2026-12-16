package homewidget

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/google/uuid"
)

// Options is trusted server context. The same projection function serves
// preview, review, read and post-commit responses. A zero Signer is inert.
type Options struct {
	Now                              time.Time // in the viewer's requested IANA zone
	HeadSeq                          int
	AccessGeneration, DataGeneration int64
	StateUpdated                     int64
	Source                           *SourceStatus
	Expires                          int64
	Signer                           Signer
}

// SourceStatus describes only the viewer's enabled schedules feeding
// approved keys. Never include an origin, key, job ID or upstream error.
type SourceStatus struct {
	LastSuccess int64 `json:"last_success"`
	Failed      bool  `json:"failed"`
	Multiple    bool  `json:"multiple"`
}

type Projection struct {
	Schema           int                  `json:"schema"`
	Title            string               `json:"title"`
	Empty            string               `json:"empty"`
	Status           string               `json:"status"`
	HeadSeq          int                  `json:"head_seq"`
	AccessGeneration int64                `json:"access_generation"`
	DataGeneration   int64                `json:"data_generation"`
	StateUpdated     int64                `json:"state_updated"`
	Source           *SourceStatus        `json:"source,omitempty"`
	IssuedAt         int64                `json:"issued_at"`
	RefreshAfter     int64                `json:"refresh_after"`
	StaleAfter       int64                `json:"stale_after"`
	ValidUntil       int64                `json:"valid_until"`
	Zone             string               `json:"zone"`
	Day              string               `json:"day,omitempty"`
	Freshness        string               `json:"freshness"`
	Layouts          map[string][]Display `json:"layouts"`
}

// Display deliberately has no paths, expressions, storage keys, URLs, query
// definitions, raw records or caller-controlled action and accessibility labels.
type Display struct {
	Kind        string    `json:"kind"`
	Text        string    `json:"text,omitempty"`
	Unit        string    `json:"unit,omitempty"`
	Style       string    `json:"style,omitempty"`
	Emphasis    string    `json:"emphasis,omitempty"`
	Description string    `json:"description,omitempty"`
	Symbol      string    `json:"symbol,omitempty"`
	Number      *float64  `json:"number,omitempty"`
	Total       *float64  `json:"total,omitempty"`
	Digits      int       `json:"digits,omitempty"`
	Points      []float64 `json:"points,omitempty"`
	Rows        []ListRow `json:"rows,omitempty"`
	Control     *Control  `json:"control,omitempty"`
	Children    []Display `json:"children,omitempty"`
	Axis        string    `json:"axis,omitempty"`
	Spacing     int       `json:"spacing,omitempty"`
}
type ListRow struct {
	ID      string   `json:"id"`
	Text    string   `json:"text"`
	Checked *bool    `json:"checked,omitempty"`
	Control *Control `json:"control,omitempty"`
}
type Control struct {
	Op        string `json:"op"`
	Preview   int    `json:"preview,omitempty"`
	Label     string `json:"label"`
	Checked   *bool  `json:"checked,omitempty"`
	ActionRef string `json:"action_ref,omitempty"`
	Expires   int64  `json:"expires,omitempty"`
}

// dayCutoff finds the first change of civil date within the existing lifetime.
// In some zones constructing tomorrow at 00:00 yields an instant on *today*.
// Advance through offset transitions until the date or the deadline wins.
func dayCutoff(now time.Time, until int64) int64 {
	y, m, d := now.Date()
	midnight := time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC).Unix()
	for {
		_, offset := now.Zone()
		end := min(until, midnight-int64(offset))
		_, transition := now.ZoneBounds()
		if !transition.After(now) || transition.Unix() > end {
			return end
		}
		if year, month, day := transition.Date(); year != y || month != m || day != d {
			return transition.Unix()
		}
		now = transition
	}
}

func (d *Definition) base(o Options) Projection {
	now := o.Now
	until := now.Add(24 * time.Hour).Unix()
	if o.Expires > 0 {
		until = min(until, o.Expires)
	}
	day := ""
	if d.daily {
		day = now.Format(time.DateOnly)
		until = dayCutoff(now, until)
	}
	p := Projection{Schema: 1, Title: d.Title, Empty: d.Empty, Status: "ready", HeadSeq: o.HeadSeq,
		AccessGeneration: o.AccessGeneration, DataGeneration: o.DataGeneration, StateUpdated: o.StateUpdated,
		IssuedAt: now.Unix(), RefreshAfter: min(until, now.Add(30*time.Minute).Unix()),
		StaleAfter: min(until, now.Add(time.Hour).Unix()), ValidUntil: until,
		Zone: now.Location().String(), Day: day, Layouts: map[string][]Display{}}
	facts := []any{p.HeadSeq, p.AccessGeneration, p.DataGeneration, p.Zone, p.Day}
	if o.Source != nil {
		p.Source = o.Source
		facts = append(facts, p.Source)
	}
	p.Freshness = fmt.Sprintf("%x", sha256.Sum256([]byte(canonical(facts))))
	return p
}

// Project never returns a partially evaluated widget. A data error yields a
// bounded, inert recovery state as well as an error for authoring diagnostics.
func (d *Definition) Project(state map[string]string, o Options) (Projection, error) {
	p, _, err := d.project(state, o, false)
	return p, err
}

// Simulation selects a control in one specific preview. The number is local
// to the evaluated layout and is never accepted by the action endpoint.
type Simulation struct {
	Control   int
	Freshness string
}

// Preview never signs a command. A simulated tap applies the same operation
// to a newly parsed document and returns an inert, single-step result.
func (d *Definition) Preview(state map[string]string, o Options, tap *Simulation) (Projection, error) {
	o.Signer = Signer{}
	p, b, err := d.project(state, o, true)
	if err != nil || tap == nil {
		return p, err
	}
	if tap.Freshness != p.Freshness || tap.Control <= 0 || tap.Control > len(b.permits) {
		return Projection{}, ErrStale
	}
	key, raw, err := b.write(b.permits[tap.Control-1], o.Now, uuid.NewString())
	if err != nil {
		return Projection{}, err
	}
	after := make(map[string]string, len(state)+1)
	maps.Copy(after, state)
	after[key] = raw
	return d.Project(after, o)
}

func (d *Definition) project(state map[string]string, o Options, preview bool) (Projection, *builder, error) {
	p := d.base(o)
	e, err := d.evaluate(state, o.Now)
	var b *builder
	if err == nil {
		b = &builder{preview: preview, evaluation: e, options: o, expires: min(p.ValidUntil, o.Now.Add(time.Hour).Unix()), cache: map[string]Display{}}
		visible := false
		// Stable order gives each preview control the same number on replay.
		for _, family := range slices.Sorted(maps.Keys(d.Layouts)) {
			items := b.layout(d.Layouts[family])
			p.Layouts[family] = items
			visible = visible || len(items) > 0
		}
		if !visible {
			p.Status = "empty"
		}
		if raw, marshalErr := json.Marshal(p); marshalErr != nil || len(raw) > MaxProjection {
			err = ErrLimit
		}
	}
	if err != nil {
		p.Status = "repair"
		p.Layouts = map[string][]Display{}
	}
	return p, b, err
}

type builder struct {
	preview bool
	*evaluation
	options Options
	expires int64
	cache   map[string]Display
	permits []permit
}

func (e *builder) layout(ids []string) []Display {
	items := make([]Display, 0, len(ids))
	for _, id := range ids {
		c := e.Components[id]
		if c.If != "" && e.values[c.If].scalar != true {
			continue
		}
		item, ok := e.cache[id]
		if !ok {
			item = e.component(c)
			e.cache[id] = item
		}
		if item.Kind != "" {
			items = append(items, item)
		}
	}
	return items
}

func (e *builder) component(c Component) Display {
	b := e.Bindings[c.Value]
	v := e.values[c.Value]
	item := Display{Kind: c.Kind, Unit: c.Unit, Style: c.Style, Emphasis: c.Emphasis, Description: c.Description, Symbol: c.Symbol, Digits: c.Digits, Axis: c.Axis, Spacing: c.Spacing}
	switch c.Kind {
	case "text", "date", "countdown":
		item.Text = c.Label
		if c.Value != "" {
			item.Text, _ = v.scalar.(string)
		}
		if item.Text == "" {
			return Display{}
		}
	case "metric", "progress":
		n, ok := number(v.scalar)
		if !ok {
			return Display{}
		}
		item.Number = &n
		if c.Total != "" {
			total, ok := number(e.values[c.Total].scalar)
			if !ok || total <= 0 {
				return Display{}
			}
			item.Total = &total
		}
	case "chart":
		if len(v.points) == 0 {
			return Display{}
		}
		item.Points = v.points
	case "stack":
		item.Children = e.layout(c.Children)
		if len(item.Children) == 0 {
			return Display{}
		}
	case "list":
		if len(v.rows) == 0 {
			return Display{}
		}
		for _, r := range v.rows {
			l := ListRow{ID: r["id"].(string), Text: r[b.Field].(string)}
			if b.Checked != "" {
				checked := r[b.Checked].(bool)
				l.Checked = &checked
			}
			if c.Action != "" {
				l.Control = e.control(c.Action, r, l.Checked)
			}
			item.Rows = append(item.Rows, l)
		}
	case "toggle", "button":
		item.Description = ""
		a := e.Actions[c.Action]
		target := e.values[a.Target]
		var checked *bool
		if c.Kind == "toggle" {
			v, ok := target.scalar.(bool)
			if !ok {
				return Display{}
			}
			checked = &v
		}
		item.Control = e.control(c.Action, target.selected, checked)
		if item.Control == nil {
			return Display{}
		}
	}
	return item
}

// Apply is the one mutation entry point. Rebuild visible controls with the
// original deadline against current, authorized state. Only a match can write.
// The caller persists the returned key/value and receipt in one transaction.
func (d *Definition) Apply(state map[string]string, o Options, ref, operation string) (string, string, error) {
	expires, ok := Deadline(ref)
	if !ok || expires <= o.Now.Unix() || expires > o.Now.Add(time.Hour).Unix() || len(o.Signer.Key) == 0 {
		return "", "", ErrStale
	}
	e, err := d.evaluate(state, o.Now)
	if err != nil {
		return "", "", err
	}
	b := builder{evaluation: e, options: o, expires: expires, cache: map[string]Display{}}
	for _, ids := range d.Layouts {
		b.layout(ids)
	}
	for _, p := range b.permits {
		if !sameRef(p.ref, ref) {
			continue
		}
		key, raw, err := e.write(p, o.Now, operation)
		if err != nil {
			return "", "", err
		}
		after := make(map[string]string, len(state)+1)
		maps.Copy(after, state)
		after[key] = raw
		if _, err := d.Project(after, o); err != nil {
			return "", "", err
		}
		return key, raw, nil
	}
	return "", "", ErrStale
}
