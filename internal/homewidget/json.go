// Package homewidget implements Jigsmith's data-only Home Screen language.
// Definitions have no access to a database, network, clock or identity.
package homewidget

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/momja/Jigsmith/internal/messages"
)

const (
	MaxDefinition = 64 << 10
	MaxProjection = 64 << 10
	MaxInput      = 256 << 10
	maxNodes      = 32000
)

// duplicateKeyError names a repeated object key and the path segments
// enclosing it. Segments are formatted only here, when an error is
// already being reported: decoding successful data builds no strings.
type duplicateKeyError struct {
	key      string
	segments []pathSegment
}

type pathSegment struct {
	key     string
	index   int
	isIndex bool
}

func (e duplicateKeyError) Error() string {
	quoted := fmt.Sprintf("%.64q", e.key)
	if len(e.segments) == 0 {
		return messages.Text(messages.EnglishUS, "server.homewidget.duplicateKey", "key", quoted)
	}
	var path strings.Builder
	path.WriteString("$")
	for _, segment := range e.segments {
		switch {
		case segment.isIndex:
			fmt.Fprintf(&path, "[%d]", segment.index)
		case simpleSegment(segment.key):
			path.WriteString("." + segment.key)
		default:
			fmt.Fprintf(&path, ".%q", segment.key)
		}
	}
	return messages.Text(messages.EnglishUS, "server.homewidget.duplicateKeyIn", "key", quoted, "path", path.String())
}

func simpleSegment(key string) bool {
	for _, r := range key {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '$':
		default:
			return false
		}
	}
	return key != ""
}

// decode reads one bounded JSON tree. encoding/json normally keeps the last
// value of a repeated key. That is unsafe when we are editing one leaf of
// somebody else's document. Keep numbers as their original decimal tokens in
// saved data so a change to one leaf cannot round an unrelated large integer.
func decode(data []byte, exact bool) (any, error) {
	if !utf8.Valid(data) {
		return nil, errors.New("expected UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if exact {
		dec.UseNumber()
	}
	nodes := 0
	var segments []pathSegment
	var read func(int) (any, error)
	read = func(depth int) (any, error) {
		nodes++
		if nodes > maxNodes || depth > 24 {
			return nil, errors.New("reduce JSON depth or item count")
		}
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		switch t {
		case json.Delim('{'):
			m := make(map[string]any)
			for dec.More() {
				token, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, ok := token.(string)
				if !ok {
					return nil, errors.New("expected object key")
				}
				if _, dup := m[k]; dup {
					return nil, duplicateKeyError{key: k, segments: slices.Clone(segments)}
				}
				segments = append(segments, pathSegment{key: k})
				v, err := read(depth + 1)
				segments = segments[:len(segments)-1]
				if err != nil {
					return nil, err
				}
				m[k] = v
			}
			_, err = dec.Token()
			return m, err
		case json.Delim('['):
			a := []any{}
			for i := 0; dec.More(); i++ {
				segments = append(segments, pathSegment{index: i, isIndex: true})
				v, err := read(depth + 1)
				segments = segments[:len(segments)-1]
				if err != nil {
					return nil, err
				}
				a = append(a, v)
			}
			_, err = dec.Token()
			return a, err
		}
		return t, nil
	}
	v, err := read(0)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("supply exactly one JSON value")
	}
	return v, nil
}

func canonical(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	} // only checked, finite JSON values
	return string(data)
}
