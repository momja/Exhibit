package agent

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDiagnosticsReadLifetime(t *testing.T) {
	for _, how := range []string{"cancel", "stop", "default changed", "process exit"} {
		t.Run(how, func(t *testing.T) {
			s := newDetachedSession(t, "art")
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
	e := PreviewDiagnostic{Kind: "policy", Detail: "connect-src", Count: 20}
	d := PreviewDiagnostics{Version: 1, Events: []PreviewDiagnostic{e}}
	require.True(t, d.Valid())
	d.Events = append(d.Events, PreviewDiagnostic{Kind: "resource", Detail: "script", Count: 1})
	require.False(t, d.Valid(), "collapsed groups cannot exceed the capture window")
	d.Events[0].Count = 1
	require.True(t, d.Valid())
	d.Events[0].Detail = "https://example.com"
	require.False(t, d.Valid())
	d.Events = []PreviewDiagnostic{}
	require.True(t, d.Valid(), "a clean preview is a valid report")
	d.Events = nil
	require.False(t, d.Valid(), "a missing list cannot claim success")
}
