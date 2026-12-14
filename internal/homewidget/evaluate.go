package homewidget

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

var (
	ErrData  = errors.New("the saved data does not match this widget")
	ErrLimit = errors.New("reduce widget data, layout or text size")
	ErrStale = errors.New("refresh the widget before trying again")
)

type row = map[string]any

// A value keeps write coordinates entirely on the server. A row is the
// selected record, never its array index. Missing is different from JSON null.
type value struct {
	scalar   any
	selected row
	rows     []row
	points   []float64
}

type evaluation struct {
	*Definition
	documents map[string]any
	values    map[string]value
	day       string
	civil     time.Time
	remaining int
}

func number(x any) (float64, bool) {
	var n float64
	switch v := x.(type) {
	case float64:
		n = v
	case json.Number:
		var err error
		n, err = v.Float64()
		if err != nil {
			return 0, false
		}
	default:
		return 0, false
	}
	return n, math.Abs(n) <= 1e12
}

func safeText(s string, limit int) bool {
	return utf8.RuneCountInString(s) <= limit && strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
	}) < 0
}

func validScalar(t string, x any) bool {
	switch t {
	case "number", "integer":
		n, ok := number(x)
		if t == "integer" {
			if v, exact := x.(json.Number); exact {
				_, err := v.Int64()
				return ok && err == nil
			}
			return ok && math.Trunc(n) == n
		}
		return ok
	case "boolean":
		_, ok := x.(bool)
		return ok
	case "string":
		s, ok := x.(string)
		return ok && safeText(s, 256)
	case "date":
		s, ok := x.(string)
		_, err := time.Parse(time.DateOnly, s)
		return ok && err == nil
	case "instant":
		s, ok := x.(string)
		_, err := time.Parse(time.RFC3339, s)
		return ok && err == nil && strings.HasSuffix(s, "Z") && len(s) <= 35
	}
	return false
}

func (d *Definition) evaluate(state map[string]string, now time.Time) (*evaluation, error) {
	e := &evaluation{Definition: d, values: make(map[string]value), documents: make(map[string]any), remaining: 8192, day: now.Format(time.DateOnly)}
	// A date is a calendar coordinate. UTC here gives consecutive civil dates
	// a uniform distance even when the viewer crossed a DST transition.
	e.civil, _ = time.Parse(time.DateOnly, e.day)
	budget := MaxInput
	for _, name := range d.order {
		b := d.Bindings[name]
		if b.Key != "" {
			_, loaded := e.documents[b.Key]
			if saved, exists := state[b.Key]; exists && !loaded {
				budget -= len(saved)
				if budget < 0 {
					return nil, ErrLimit
				}
				if b.Encoding == "text" {
					e.documents[b.Key] = saved
				} else {
					doc, err := decode([]byte(saved), true)
					if err != nil {
						return nil, fmt.Errorf("bindings.%s: %w", name, ErrData)
					}
					e.documents[b.Key] = doc
				}
			}
		}
		v, err := e.resolve(b)
		if err != nil {
			return nil, fmt.Errorf("bindings.%s: %w", name, err)
		}
		e.values[name] = v
	}
	return e, nil
}

func (e *evaluation) field(k string) string {
	if k == "$day" {
		return e.day
	}
	return k
}

func (e *evaluation) resolve(b Binding) (value, error) {
	if b.Derive != "" {
		return e.derive(b)
	}
	x, exists := e.documents[b.Key]
	for _, field := range b.Path {
		if !exists {
			break
		}
		obj, ok := x.(row)
		if !ok {
			return value{}, ErrData
		}
		x, exists = obj[e.field(field)]
	}
	if !exists {
		if b.Default == nil {
			return value{}, nil
		}
		x = b.Default
	}
	switch {
	case b.Aggregate == "days":
		days, ok := x.(row)
		if !ok {
			return value{}, ErrData
		}
		points := make([]float64, b.Points)
		for i := range points {
			day := e.civil.AddDate(0, 0, i+1-b.Points).Format(time.DateOnly)
			if v, has := days[day]; has {
				n, ok := number(v)
				if !ok {
					return value{}, ErrData
				}
				points[i] = n
			}
		}
		return value{points: points}, nil
	case b.Aggregate != "" || b.Select != "" || b.Type == "list":
		return e.collection(x, b)
	default:
		if !validScalar(b.Type, x) {
			return value{}, ErrData
		}
		return value{scalar: x}, nil
	}
}

func (e *evaluation) derive(b Binding) (value, error) {
	left, ok := number(e.values[b.Left].scalar)
	right, rhs := number(e.values[b.Right].scalar)
	if !ok || b.Right != "" && !rhs {
		return value{}, nil
	}
	var n float64
	switch b.Derive {
	case "less":
		return value{scalar: left < right}, nil
	case "equal":
		return value{scalar: left == right}, nil
	case "ratio":
		if right == 0 {
			return value{}, nil
		}
		n = left / right * float64(max(1, b.Scale))
	case "round":
		factor := math.Pow10(b.Digits)
		n = math.Round(left*factor) / factor
		if b.Cap != nil {
			n = min(n, float64(*b.Cap))
		}
	}
	if !validScalar("number", n) {
		return value{}, ErrData
	}
	return value{scalar: n}, nil
}

func match(r row, filter map[string]any) bool {
	for key, want := range filter {
		got := r[key]
		if n, ok := number(want); ok {
			v, ok := number(got)
			if !ok || v != n {
				return false
			}
		} else if got != want {
			return false
		}
	}
	return true
}

func (e *evaluation) collection(x any, b Binding) (value, error) {
	input, ok := x.([]any)
	if !ok {
		return value{}, ErrData
	}
	e.remaining -= len(input)
	if len(input) > 1024 || e.remaining < 0 {
		return value{}, ErrLimit
	}
	seen := map[string]bool{}
	rows := make([]row, 0, len(input))
	for _, item := range input {
		r, ok := item.(row)
		id, has := r["id"].(string)
		if !ok || !has || id == "" || !safeText(id, 80) || seen[id] {
			return value{}, ErrData
		}
		seen[id] = true
		if match(r, b.Where) {
			rows = append(rows, r)
		}
	}
	if b.Aggregate != "" {
		return e.aggregate(rows, b)
	}
	if len(rows) == 0 {
		return value{rows: rows}, nil
	}
	if b.Sort != "" {
		_, numeric := number(rows[0][b.Sort])
		for _, r := range rows {
			_, isNum := number(r[b.Sort])
			if numeric != isNum || !numeric && !validScalar("string", r[b.Sort]) {
				return value{}, ErrData
			}
		}
		slices.SortStableFunc(rows, func(l, r row) int {
			if b.Order == "desc" {
				l, r = r, l
			}
			if numeric {
				a, _ := number(l[b.Sort])
				z, _ := number(r[b.Sort])
				return cmp.Compare(a, z)
			}
			return strings.Compare(l[b.Sort].(string), r[b.Sort].(string))
		})
	}
	if b.Type == "list" {
		rows = rows[:min(b.Limit, len(rows))]
		for _, r := range rows {
			if !validScalar("string", r[b.Field]) || b.Checked != "" && !validScalar("boolean", r[b.Checked]) {
				return value{}, ErrData
			}
		}
		return value{rows: rows}, nil
	}
	if b.Select == "only" && len(rows) != 1 {
		return value{}, ErrData
	}
	r := rows[0]
	if b.Select == "last" {
		r = rows[len(rows)-1]
	}
	if !validScalar(b.Type, r[b.Field]) {
		return value{}, ErrData
	}
	return value{selected: r, scalar: r[b.Field]}, nil
}

func (e *evaluation) aggregate(rows []row, b Binding) (value, error) {
	var sum float64
	points := make([]float64, b.Points)
	for _, r := range rows {
		age := 0
		if b.Date != "" {
			s, _ := r[b.Date].(string)
			date, err := time.Parse(time.DateOnly, s)
			if err != nil {
				return value{}, ErrData
			}
			age = max(0, int((e.civil.Unix()-date.Unix())/86400))
			if b.Days > 0 && age >= b.Days {
				continue
			}
		}
		if b.Aggregate == "count" {
			sum++
			continue
		}
		n, ok := number(r[b.Field])
		if !ok {
			return value{}, ErrData
		}
		if b.Aggregate == "buckets" {
			if b.Period == "week" {
				age /= 7
			}
			if i := len(points) - 1 - age; i >= 0 {
				points[i] += n
				if !validScalar("number", points[i]) {
					return value{}, ErrData
				}
			}
		} else {
			sum += n
			if !validScalar("number", sum) {
				return value{}, ErrData
			}
		}
	}
	if b.Aggregate == "buckets" {
		return value{points: points}, nil
	}
	return value{scalar: sum}, nil
}
