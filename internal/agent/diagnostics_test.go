package agent

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPreviewPeriodExpiresOnDefaultChange(t *testing.T) {
	var m Manager
	period := m.PreviewPeriod("a")
	require.NotEmpty(t, period)
	m.ArtifactStatePrivateChanged(1, "b", nil)
	require.Equal(t, period, m.PreviewPeriod("a"))
	m.ArtifactStatePrivateChanged(1, "a", nil)
	require.NotEqual(t, period, m.PreviewPeriod("a"))
	var restarted Manager
	require.NotEqual(t, m.PreviewPeriod("a"), restarted.PreviewPeriod("a"))
}

func TestOverlappingPrivacyWritesPauseOnlyTheirArtifact(t *testing.T) {
	s := newDetachedSession(t, "a")
	s.mgr = &Manager{}
	s.streaming = true
	period := s.mgr.PreviewPeriod("a")
	first := s.mgr.PauseDiagnostics("a")
	second := s.mgr.PauseDiagnostics("a")
	require.Empty(t, s.mgr.PreviewPeriod("a"))
	require.NotEmpty(t, s.mgr.PreviewPeriod("b"))
	second()
	require.Empty(t, s.mgr.PreviewPeriod("a"))
	result, _ := s.RequestDiagnostics(t.Context())
	require.Nil(t, result)
	require.Empty(t, s.backlog, "no request went to the browser")
	first()
	require.Equal(t, period, s.mgr.PreviewPeriod("a"), "failed saves preserve continuity")
	require.Empty(t, s.mgr.privacyWrites)
}

// The gallery tests use the same fixture to check the browser's projection.
func TestPreviewDiagnosticsCategories(t *testing.T) {
	data, err := os.ReadFile("testdata/preview-diagnostics.json")
	require.NoError(t, err)
	var categories map[string][]string
	require.NoError(t, json.Unmarshal(data, &categories))
	for kind, details := range categories {
		for _, detail := range details {
			event := PreviewDiagnostic{Kind: kind, Detail: detail, Count: 1}
			require.True(t, event.validCategory(), "%s / %s", kind, detail)
		}
	}
}

func TestDiagnosticsReadLifetime(t *testing.T) {
	for _, how := range []string{"cancel", "stop", "default changed", "process exit"} {
		t.Run(how, func(t *testing.T) {
			s := newDetachedSession(t, "art")
			s.mgr = &Manager{}
			got, _ := s.RequestDiagnostics(t.Context())
			require.Nil(t, got, "no query before the turn")
			s.streaming = true
			events, unsubscribe, _ := s.Subscribe()
			defer unsubscribe()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan *PreviewDiagnostics, 1)
			go func() {
				snapshot, _ := s.RequestDiagnostics(ctx)
				done <- snapshot
			}()
			var request struct {
				ID string `json:"request_id"`
			}
			select {
			case ev := <-events:
				require.NoError(t, json.Unmarshal(ev.Data, &request))
				require.NotEmpty(t, request.ID)
			case <-time.After(time.Second):
				t.Fatal("missing query")
			}
			second, _ := s.RequestDiagnostics(t.Context())
			require.Nil(t, second, "a competing read does not replace a pending one")
			switch how {
			case "cancel":
				cancel()
			case "stop":
				s.markStopping()
			case "default changed":
				s.artifactStatePrivateChanged(func() (bool, error) { return true, nil })
			case "process exit":
				close(s.done)
			}
			select {
			case snapshot := <-done:
				require.Nil(t, snapshot)
			case <-time.After(time.Second):
				t.Fatal("read did not end with its turn")
			}
			require.False(t, s.AnswerDiagnostics(request.ID, &PreviewDiagnostics{}))
		})
	}
}

func TestPreviewDiagnosticsBounds(t *testing.T) {
	e := PreviewDiagnostic{Kind: "error", Detail: "TypeError", Count: 20}
	d := PreviewDiagnostics{Version: 1, Events: []PreviewDiagnostic{e}}
	require.True(t, d.Valid())
	d.Events = append(d.Events, PreviewDiagnostic{Kind: "resource", Detail: "script", Count: 1})
	require.False(t, d.Valid(), "collapsed groups cannot exceed the capture window")
	d.Events[0].Count = 1
	require.True(t, d.Valid())
	d.Events[0].Detail = "https://example.com"
	require.False(t, d.Valid())
	d.Events = []PreviewDiagnostic{{Kind: "policy", Detail: "connect-src", Count: 1}}
	require.False(t, d.Valid(), "network violation reports stay local")
	d.Events = []PreviewDiagnostic{}
	require.True(t, d.Valid(), "a clean preview is a valid report")
	d.Events = nil
	require.False(t, d.Valid(), "a missing list cannot claim success")
}
