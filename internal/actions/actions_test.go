package actions

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

const source = `<script id="jigsmith-actions" type="application/json">{
"key":"inventory","collections":{"items":{"type":"object","required":["id","count"],"properties":{"id":{"type":"string"},"count":{"type":"number","minimum":0}}}},
"actions":{
"add":{"description":"Add","effect":"append","collection":"items","parameters":{"type":"object","properties":{}}},
"edit":{"description":"Edit","effect":"update","collection":"items","parameters":{"type":"object","properties":{"id":{"type":"string"}}}},
"drop":{"description":"Drop","effect":"remove","collection":"items","parameters":{"type":"object","properties":{"id":{"type":"string"}}}}
}}</script><script id="jigsmith-handlers">throw new Error('not executed at discovery')</script>`

func TestEffectBoundary(t *testing.T) {
	m, err := Read(strings.NewReader(source))
	require.NoError(t, err)
	raw := `{"items":[{"id":"a","count":1}],"unrelated":9007199254740993}`
	c, err := m.Prepare("add", json.RawMessage("{}"), &raw, "new")
	require.NoError(t, err)
	require.Empty(t, c.Input.Context.Record)
	for _, invalid := range []string{
		`{"remove":{"collection":"items","id":"a"}}`,
		`{"append":{"collection":"other","record":{"id":"new","count":2}}}`,
		`{"append":{"collection":"items","record":{"id":"new","count":-2}}}`,
		`{"append":{"collection":"items","record":{"id":"a","count":2}}}`,
		`{"append":{"collection":"items","record":{"id":"new","count":2}},"reset":{}}`,
		`{"append":{"collection":"items","record":{"id":"new","count":2,"count":3}}}`,
	} {
		_, err := c.Apply(json.RawMessage(invalid))
		require.Error(t, err, invalid)
	}
	doc, err := c.Apply(json.RawMessage(`{"append":{"collection":"items","record":{"id":"new","count":2}}}`))
	require.NoError(t, err)
	require.Contains(t, doc, `"unrelated":9007199254740993`)
	c, err = m.Prepare("edit", json.RawMessage(`{"id":"a"}`), &doc, "")
	require.NoError(t, err)
	require.JSONEq(t, `{"id":"a","count":1}`, string(c.Input.Context.Record))
	doc, err = c.Apply(json.RawMessage(`{"update":{"collection":"items","record":{"id":"a","count":6}}}`))
	require.NoError(t, err)
	c, err = m.Prepare("drop", json.RawMessage(`{"id":"new"}`), &doc, "")
	require.NoError(t, err)
	_, err = c.Apply(json.RawMessage(`{"remove":{"collection":"items","id":"a"}}`))
	require.Error(t, err)
	doc, err = c.Apply(json.RawMessage(`{"remove":{"collection":"items","id":"new"}}`))
	require.NoError(t, err)
	require.JSONEq(t, `{"items":[{"id":"a","count":6}],"unrelated":9007199254740993}`, doc)
}

func TestDiscovery(t *testing.T) {
	m, err := Read(strings.NewReader("<p>legacy</p>"))
	require.NoError(t, err)
	require.Nil(t, m)
	for _, invalid := range []string{source + source, strings.Replace(source, "append", "reset", 1), strings.Replace(source, "<script id=\"jigsmith-handlers\"", "<script src='x' id=\"jigsmith-handlers\"", 1), strings.Replace(source, `"key"`, `"key":"duplicate","key"`, 1)} {
		_, err = Read(strings.NewReader(invalid))
		require.ErrorIs(t, err, ErrInvalid)
	}
}

func TestMalformedCollectionStopsAtFirstRecord(t *testing.T) {
	m, err := Read(strings.NewReader(source))
	require.NoError(t, err)
	// An invalid first element must not make Core build an entry for
	// every remaining element in an imported collection.
	measure := func(n int) float64 {
		raw := `{"items":[` + strings.Repeat("0,", n) + `0]}`
		return testing.AllocsPerRun(3, func() {
			if _, err := m.Prepare("add", json.RawMessage("{}"), &raw, "new"); err != errData {
				t.Fatalf("malformed collection returned %v", err)
			}
		})
	}
	small := measure(4)
	require.Less(t, measure(32768), small+100, "allocations should not scale with the count of unexamined records")
}

// Artifacts from before the rename declare actions with the old ids (Exh-i55c).
func TestReadAcceptsTheOldIDs(t *testing.T) {
	old := strings.NewReplacer("jigsmith-actions", "exhibit-actions", "jigsmith-handlers", "exhibit-handlers").Replace(source)
	require.True(t, Declared(old))
	want, err := Read(strings.NewReader(source))
	require.NoError(t, err)
	got, err := Read(strings.NewReader(old))
	require.NoError(t, err)
	require.Equal(t, want, got)
}
