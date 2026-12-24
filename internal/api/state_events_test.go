package api

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/momja/Jigsmith/internal/store"
)

// Every test server in this package that renders an artifact page now has a
// page holding a state stream open, and httptest.Server.Close waits for open
// requests. A short lifetime ends those streams promptly; the pages reconnect,
// so nothing a test watches depends on one stream lasting. Set once, here,
// before any handler runs, so no test races a running stream on it.
func init() { stateEventsLifetime = 2 * time.Second }

// A stream ends on its own when its lifetime runs out, so a page that stays
// open cannot keep a stale credential's stream alive, or hold a server open.
func TestStateEventsEndAfterTheirLifetime(t *testing.T) {
	in := newGrantedInstance(t)
	srv := httptest.NewServer(in.ro)
	t.Cleanup(srv.Close)

	owner := openStateStream(t, srv, in.granted, in.cookieOne)
	deadline := time.After(stateEventsLifetime + 2*time.Second)
	for {
		select {
		case _, open := <-owner.events:
			if !open {
				return
			}
		case <-deadline:
			t.Fatal("the stream outlived its lifetime")
		}
	}
}

// Exh-1axc: an open artifact page learns that its saved data changed from an
// app-origin event stream, and only about the rows it reads.

// stateStream is one open GET of /state/events, read event by event.
type stateStream struct {
	events chan string
	cancel context.CancelFunc
}

// openStateStream connects as the session in cookie and waits for `ready`.
func openStateStream(t *testing.T, srv *httptest.Server, artifactID string, cookie *http.Cookie) *stateStream {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/artifacts/"+artifactID+"/state/events", nil)
	require.NoError(t, err)
	req.AddCookie(cookie)
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	assert.Empty(t, resp.Header.Get("Content-Encoding"), "a compressed stream would be buffered until it closed")

	s := &stateStream{events: make(chan string, 16), cancel: cancel}
	go func() {
		defer resp.Body.Close()
		defer close(s.events)
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if name, ok := strings.CutPrefix(sc.Text(), "event: "); ok {
				s.events <- name
			}
		}
	}()
	t.Cleanup(s.close)
	require.Equal(t, "ready", s.next(t), "the stream announces itself before anything else")
	return s
}

func (s *stateStream) close() { s.cancel() }

// next returns the next named event, failing after a second.
func (s *stateStream) next(t *testing.T) string {
	t.Helper()
	select {
	case name, ok := <-s.events:
		if !ok {
			return "<closed>"
		}
		return name
	case <-time.After(time.Second):
		t.Fatal("no event within a second")
		return ""
	}
}

// quiet asserts nothing arrives for a moment.
func (s *stateStream) quiet(t *testing.T, why string) {
	t.Helper()
	select {
	case name := <-s.events:
		t.Fatalf("unexpected %q event: %s", name, why)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestStateEventsReachTheViewersOwnRowsOnly(t *testing.T) {
	in := newGrantedInstance(t)
	srv := httptest.NewServer(in.ro)
	t.Cleanup(srv.Close) // registered first, so it runs after the streams close
	ctx := context.Background()

	owner := openStateStream(t, srv, in.granted, in.cookieOne)
	recipient := openStateStream(t, srv, in.granted, in.cookieTwo)

	// The owner's write, as Pi's set_state or another of the owner's devices
	// would make it.
	require.NoError(t, in.ro.cfg.Store.SetStateAsViewer(ctx, store.ViewerID(in.ownerOne), in.granted, "runs", "[1]"))
	assert.Equal(t, "state", owner.next(t))
	recipient.quiet(t, "in own-data mode the recipient's rows did not change")

	require.NoError(t, in.ro.cfg.Store.SetStateAsViewer(ctx, store.ViewerID(in.ownerTwo), in.granted, "note", "mine"))
	assert.Equal(t, "state", recipient.next(t))
	owner.quiet(t, "the owner never learns when a recipient saves their own data")
}

func TestStateEventsShareTheBoardInSharedMode(t *testing.T) {
	in := newGrantedInstance(t)
	ctx := context.Background()
	require.NoError(t, in.ro.cfg.Store.UpdateArtifact(ctx, in.ownerOne, in.granted,
		map[string]any{"share_state_mode": store.ShareStateShared}))
	srv := httptest.NewServer(in.ro)
	t.Cleanup(srv.Close) // registered first, so it runs after the streams close

	owner := openStateStream(t, srv, in.granted, in.cookieOne)
	recipient := openStateStream(t, srv, in.granted, in.cookieTwo)

	require.NoError(t, in.ro.cfg.Store.SetStateAsViewer(ctx, store.ViewerID(in.ownerTwo), in.granted, "move", "e4"))
	assert.Equal(t, "state", owner.next(t), "the other player's move reaches the owner's open board")
	assert.Equal(t, "state", recipient.next(t), "and the mover's own other tabs")
}

func TestStateEventsArriveForAWriteThroughTheRoute(t *testing.T) {
	ro := newTestRouter(t)
	id := createTestArtifact(t, ro, "Tracker")
	srv := httptest.NewServer(ro)
	t.Cleanup(srv.Close) // registered first, so it runs after the streams close

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/artifacts/"+id+"/state/events", nil)
	require.NoError(t, err)
	req.Header.Set("Authorization", authHeader())
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	sc := bufio.NewScanner(resp.Body)
	require.True(t, sc.Scan())
	assert.Equal(t, "event: ready", sc.Text(), "a static-token instance streams with the header, no ticket")

	putState(t, ro, id, "runs", "[]")
	for sc.Scan() {
		if sc.Text() == "event: state" {
			return
		}
	}
	t.Fatal("the PUT the host frame makes did not notify the stream")
}

// Delete as soon as ready is flushed, before any heartbeat. The number of pings
// before gone then tells us exactly how many database lookups were skipped.
type deleteOnReady struct {
	*httptest.ResponseRecorder
	remove func()
}

func (w *deleteOnReady) Flush() {
	w.ResponseRecorder.Flush()
	if w.remove != nil {
		w.remove()
		w.remove = nil
	}
}

func TestStateEventsSkipIdleLookupsOnlyForTheOwner(t *testing.T) {
	old := stateEventsRecheck
	stateEventsRecheck = time.Millisecond
	t.Cleanup(func() { stateEventsRecheck = old })

	for _, tc := range []struct {
		name      string
		owner     bool
		wantPings int
	}{
		{"owner", true, 2},
		{"own-data recipient", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := newGrantedInstance(t)
			req := httptest.NewRequest(http.MethodGet, "/api/artifacts/"+in.granted+"/state/events", nil)
			if tc.owner {
				req.AddCookie(in.cookieOne)
			} else {
				req.AddCookie(in.cookieTwo)
			}
			w := &deleteOnReady{httptest.NewRecorder(), func() {
				_, err := in.ro.cfg.Store.DeleteArtifact(t.Context(), in.ownerOne, in.granted)
				require.NoError(t, err)
			}}
			in.ro.ServeHTTP(w, req)
			require.Equal(t, http.StatusOK, w.Code)
			pings := strings.Repeat(": ping\n\n", tc.wantPings)
			assert.Equal(t, "event: ready\ndata: {}\n\n"+pings+"event: gone\ndata: {}\n\n", w.Body.String())
		})
	}
}

func TestStateEventsEndWhenAccessIsRevoked(t *testing.T) {
	old := stateEventsRecheck
	stateEventsRecheck = 20 * time.Millisecond
	t.Cleanup(func() { stateEventsRecheck = old })

	in := newGrantedInstance(t)
	srv := httptest.NewServer(in.ro)
	t.Cleanup(srv.Close) // registered first, so it runs after the streams close
	recipient := openStateStream(t, srv, in.granted, in.cookieTwo)

	require.NoError(t, in.ro.cfg.Store.DeleteGrant(context.Background(), in.ownerOne, in.granted, in.ownerTwo))
	assert.Equal(t, "gone", recipient.next(t))
	assert.Equal(t, "<closed>", recipient.next(t), "the server closes a stream the viewer may no longer read")
}

func TestStateEventsFollowASwitchToSharedData(t *testing.T) {
	old := stateEventsRecheck
	stateEventsRecheck = 20 * time.Millisecond
	t.Cleanup(func() { stateEventsRecheck = old })

	in := newGrantedInstance(t)
	srv := httptest.NewServer(in.ro)
	t.Cleanup(srv.Close) // registered first, so it runs after the streams close
	ctx := context.Background()
	recipient := openStateStream(t, srv, in.granted, in.cookieTwo)

	require.NoError(t, in.ro.cfg.Store.UpdateArtifact(ctx, in.ownerOne, in.granted,
		map[string]any{"share_state_mode": store.ShareStateShared}))
	assert.Equal(t, "state", recipient.next(t), "the recipient now reads the owner's board and must re-read")

	require.NoError(t, in.ro.cfg.Store.SetStateAsViewer(ctx, store.ViewerID(in.ownerOne), in.granted, "board", "x"))
	assert.Equal(t, "state", recipient.next(t), "and follows it from then on")
}

func TestStateEventsRefuseStrangersAndDetachOnDisconnect(t *testing.T) {
	in := newTwoOwnerInstance(t) // no grant: artifactOne is a stranger's to ownerTwo
	srv := httptest.NewServer(in.ro)
	t.Cleanup(srv.Close) // registered first, so it runs after the streams close

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/artifacts/"+in.artifactOne+"/state/events", nil)
	require.NoError(t, err)
	req.AddCookie(in.cookieTwo)
	resp, err := srv.Client().Do(req)
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "404 like a missing artifact, never 403")

	own := openStateStream(t, srv, in.artifactTwo, in.cookieTwo)
	require.Equal(t, 1, in.ro.stateFeed.Subscribers(in.artifactTwo))
	own.close()
	require.Eventually(t, func() bool { return in.ro.stateFeed.Subscribers(in.artifactTwo) == 0 },
		time.Second, 10*time.Millisecond, "a closed page must not leave a subscription behind")
}
