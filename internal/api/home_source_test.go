package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/egress"
	"github.com/momja/Jigsmith/internal/homewidget"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScheduledHomeSnapshot(t *testing.T) {
	ctx := t.Context()
	f := newHomeFixture(t)
	f.ro.cfg.Relay.GateFactory = egress.NewForTests
	s, ok := f.ro.relayStore()
	require.True(t, ok)
	var hits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "GET", r.Method)
		assert.Empty(t, r.Header.Get("Cookie"))
		assert.Empty(t, r.Header.Get("Authorization"))
		w.Header().Set("Cache-Control", "no-store")
		switch hits.Add(1) {
		case 1:
			fmt.Fprint(w, `{"open":42,"internal":"not projected"}`)
		case 2:
			w.WriteHeader(503)
			fmt.Fprint(w, "sensitive upstream failure")
		case 3:
			// Withdraw consent after the GET but before the response is consumed.
			assert.NoError(t, s.SetRelayGrant(ctx, f.ownerTwo, f.artifactTwo, store.RelayGrant{}))
			fmt.Fprint(w, `{"open":99}`)
		default:
			t.Error("unexpected provider call")
		}
	}))
	defer upstream.Close()
	require.NoError(t, f.ro.cfg.Store.SetOriginDecision(ctx, f.ownerTwo, f.artifactTwo, upstream.URL, store.DecisionAllow, "test"))
	definition := `{"schema":1,"title":"Open items","empty":"No saved report",
		"bindings":{"count":{"key":"report.v1","type":"integer","path":["open"]}},
		"actions":{},"components":{"count":{"kind":"metric","value":"count","unit":"items"}},
		"layouts":{"small":["count"],"medium":["count"],"large":["count"],"extraLarge":["count"]}}`
	f.save(definition)
	web := "/api/artifacts/" + f.artifactTwo
	input := map[string]any{"url": upstream.URL + "/report?private=query", "state_key": "report.v1", "interval_hours": 1}
	create := func() *httptest.ResponseRecorder {
		return doWithCookie(t, f.ro, "POST", web+"/relay-schedules", f.cookieTwo, input)
	}
	require.Equal(t, 403, create().Code)
	require.Equal(t, 200, doWithCookie(t, f.ro, "PUT", web+"/relay-grant", f.cookieTwo, store.RelayGrant{Allowed: true}).Code)
	job := homeJSON[store.RelaySchedule](t, create(), 201)
	owner := f.pair(f.ownerTwo)
	binding := f.install(owner)
	get := func() *homewidget.Projection {
		w := f.call(owner, "GET", binding+"/projection", nil)
		for _, text := range []string{"report.v1", "not projected", "query", upstream.URL, "sensitive", job.ID, "action_ref"} {
			require.NotContains(t, w.Body.String(), text)
		}
		return homeJSON[store.HomeResult](t, w, 200).Projection
	}
	before := get()
	require.Equal(t, "empty", before.Status)
	require.NotNil(t, before.Source)
	require.Zero(t, before.Source.LastSuccess)
	require.Zero(t, hits.Load(), "review, approval and projection have no relay authority")

	next := time.Unix(job.NextRunAt, 0)
	tick := func() {
		f.ro.runRelaySchedules(ctx, next)
		next = next.Add(time.Hour)
	}
	tick()
	saved := get()
	require.Greater(t, saved.DataGeneration, before.DataGeneration)
	require.Equal(t, 42.0, *saved.Layouts["large"][0].Number)
	require.Positive(t, saved.Source.LastSuccess)
	require.False(t, saved.Source.Failed)
	require.InDelta(t, saved.StateUpdated, saved.Source.LastSuccess, 1)
	require.EqualValues(t, 1, hits.Load())
	// Failed attempt, then in-flight revocation and then a denied refresh.
	for i, want := range []int{2, 3, 3} {
		tick()
		p := get()
		require.EqualValues(t, want, hits.Load(), "attempt %d", i)
		require.Equal(t, 42.0, *p.Layouts["small"][0].Number)
		require.Equal(t, saved.DataGeneration, p.DataGeneration)
		require.Equal(t, saved.StateUpdated, p.StateUpdated)
		require.Equal(t, saved.Source.LastSuccess, p.Source.LastSuccess)
		require.True(t, p.Source.Failed)
		require.NotEqual(t, saved.Freshness, p.Freshness)
	}
	// The shared iOS fixture freezes only the clock. Derive the render
	// from the actual scheduled snapshot and its denied final refresh.
	denied := get()
	state, err := f.ro.cfg.Store.GetStateAsViewer(ctx, store.ViewerID(f.ownerTwo), f.artifactTwo)
	require.NoError(t, err)
	d, err := homewidget.Parse([]byte(definition))
	require.NoError(t, err)
	instant := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	source := *denied.Source
	source.LastSuccess = instant.Add(-time.Hour).Unix()
	frozen, err := d.Project(state, homewidget.Options{
		Now: instant, StateUpdated: source.LastSuccess, Source: &source,
		HeadSeq: denied.HeadSeq, AccessGeneration: denied.AccessGeneration, DataGeneration: denied.DataGeneration,
	})
	require.NoError(t, err)
	require.Equal(t, denied.Layouts, frozen.Layouts)
	actual, err := json.MarshalIndent(frozen, "", "  ")
	require.NoError(t, err)
	const fixture = "../homewidget/testdata/scheduled-projection.json"
	if os.Getenv("UPDATE_HOME_GOLDENS") == "1" {
		require.NoError(t, os.WriteFile(fixture, append(actual, '\n'), 0644))
	}
	want, err := os.ReadFile(fixture)
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(actual))

	app := "/library/" + f.artifactTwo + "/schedules"
	response := f.call(owner, "GET", app, nil)
	jobs := homeJSON[struct{ Schedules []mobileSchedule }](t, response, 200)
	require.Len(t, jobs.Schedules, 1)
	require.True(t, jobs.Schedules[0].Failed)
	require.Equal(t, saved.Source.LastSuccess, jobs.Schedules[0].LastSuccess)
	require.NotContains(t, response.Body.String(), upstream.URL)

	// Shared state does not confer visibility into the owner's jobs.
	_, err = f.ro.cfg.Store.CreateGrant(ctx, f.ownerTwo, f.artifactTwo, f.ownerOne)
	require.NoError(t, err)
	require.NoError(t, f.ro.cfg.Store.UpdateArtifact(ctx, f.ownerTwo, f.artifactTwo, map[string]any{"share_state_mode": "shared"}))
	other := f.review(f.pair(f.ownerOne))
	require.Nil(t, other.Projection.Source)
	require.Equal(t, 42.0, *other.Projection.Layouts["small"][0].Number)
	// Removing a source must invalidate the warning on an installed widget
	// even when the owner keeps the same tool and saved data.
	beforeStop := f.review(owner).Projection
	require.NotNil(t, beforeStop.Source)
	require.True(t, beforeStop.Source.Failed)
	require.Equal(t, 204, f.call(owner, "DELETE", app+"/"+job.ID, nil).Code)
	tick()
	require.EqualValues(t, 3, hits.Load())
	remaining := f.review(owner).Projection
	require.Nil(t, remaining.Source)
	require.Equal(t, beforeStop.DataGeneration, remaining.DataGeneration)
	require.Equal(t, beforeStop.HeadSeq, remaining.HeadSeq)
	require.NotEqual(t, beforeStop.Freshness, remaining.Freshness)
	require.Equal(t, 42.0, *remaining.Layouts["small"][0].Number)
}
