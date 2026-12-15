package homewidget

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"maps"
	"time"
)

// Signer binds an opaque, expiring reference to a trusted context. Neither a
// target nor an action program ever crosses the wire. The holder still needs
// an authorized device credential. Review and action use separate domains.
type Signer struct {
	Key     []byte
	Subject string
}

func (s Signer) Seal(domain string, deadline int64, payload any) string {
	if len(s.Key) == 0 {
		return ""
	}
	data := binary.BigEndian.AppendUint64(nil, uint64(deadline))
	hash := hmac.New(sha256.New, s.Key)
	hash.Write(data)
	hash.Write([]byte(canonical([]any{"exhibit-home-1", domain, s.Subject, payload})))
	return base64.RawURLEncoding.EncodeToString(hash.Sum(data))
}
func Deadline(ref string) (int64, bool) {
	if len(ref) != 54 {
		return 0, false
	}
	data, err := base64.RawURLEncoding.DecodeString(ref)
	if err != nil || len(data) != 40 {
		return 0, false
	}
	return int64(binary.BigEndian.Uint64(data)), true
}
func sameRef(a, b string) bool { return a != "" && hmac.Equal([]byte(a), []byte(b)) }
func (s Signer) Verify(domain, ref string, now time.Time, payload any) bool {
	until, ok := Deadline(ref)
	return ok && until > now.Unix() && sameRef(ref, s.Seal(domain, until, payload))
}

type permit struct {
	ref    string
	action Action
	row    row
	next   any
}

func (e *builder) control(name string, record row, checked *bool) *Control {
	a := e.Actions[name]
	target := e.values[a.Target]
	p := permit{action: a, row: record}
	c := &Control{Op: a.Op, Label: e.controlLabel(name), Checked: checked}
	// A selected increment follows a stable identity and is commutative.
	// A toggle also pins the complete record revision and the absolute result.
	context := []any{e.options.HeadSeq, e.options.AccessGeneration, name, record["id"]}
	if e.daily {
		context = append(context, e.day, e.options.Now.Location().String())
	}
	switch a.Op {
	case "increment":
		n, ok := number(target.scalar)
		upper := float64(a.Max)
		if a.LimitBy != "" {
			limit, found := number(e.values[a.LimitBy].scalar)
			if !found {
				return nil
			}
			upper = min(upper, limit)
		}
		next := n + float64(a.By)
		if !ok || n < float64(a.Min) || n > upper || next < float64(a.Min) || next > upper {
			return nil
		}
		p.next = next
	case "setBoolean":
		if checked == nil {
			return nil
		}
		p.next = !*checked
		var original any = record
		if record == nil {
			original = e.documents[e.Bindings[a.Target].Key]
		}
		revision := sha256.Sum256([]byte(canonical(original)))
		context = append(context, revision, *checked, p.next)
		if *checked {
			c.Label += " off"
		} else {
			c.Label += " on"
		}
	case "append":
		if target.rows == nil {
			return nil
		}
		list, ok := e.raw(e.Bindings[a.Target]).([]any)
		if !ok || len(list) >= a.Limit {
			return nil
		}
	}
	if e.preview {
		e.permits = append(e.permits, p)
		c.Preview = len(e.permits)
	} else if len(e.options.Signer.Key) > 0 {
		p.ref = e.options.Signer.Seal("action", e.expires, context)
		c.ActionRef = p.ref
		c.Expires = e.expires
		e.permits = append(e.permits, p)
	}
	return c
}

func (e *evaluation) raw(b Binding) any {
	x := e.documents[b.Key]
	for _, k := range b.Path {
		v, _ := x.(row)
		x = v[e.field(k)]
	}
	return x
}

func (e *evaluation) write(p permit, now time.Time, operation string) (string, string, error) {
	a := p.action
	b := e.Bindings[a.Target]
	if a.Op == "append" {
		entry := maps.Clone(a.Entry)
		entry["id"], entry["date"], entry["at"] = operation, e.day, now.UTC().Format(time.RFC3339)
		p.next = append(e.raw(b).([]any), entry)
	}
	switch {
	case p.row != nil:
		field := b.Field
		if b.Type == "list" {
			field = b.Checked
		}
		p.row[field] = p.next
	case len(b.Path) == 0:
		e.documents[b.Key] = p.next
	default:
		obj := e.documents
		key := b.Key
		for _, k := range b.Path {
			if _, ok := obj[key]; !ok && b.Default != nil {
				obj[key] = row{}
			}
			next, ok := obj[key].(row)
			if !ok {
				return "", "", ErrData
			}
			obj, key = next, e.field(k)
		}
		obj[key] = p.next
	}
	raw, err := json.Marshal(e.documents[b.Key])
	if err != nil || len(raw) > MaxInput {
		return "", "", fmt.Errorf("%w: saved value", ErrLimit)
	}
	return b.Key, string(raw), nil
}
