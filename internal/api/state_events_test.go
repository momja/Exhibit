package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Live state notifications (portable-artifact-actions §"Declarative HTMX views
// and container transport").
//
// Two layers are held here and neither implies the other. The hub tests fix the
// broker's own contract — one scope's revision stream, coalesced, isolated from
// every other scope — because the failure mode they guard against is a page
// refetching somebody else's rows. The stream tests fix the route: that a
// committed write wakes exactly the pages entitled to it, that a ticket is
// spent once, and that access withdrawn mid-stream ends the subscription rather
// than quietly outliving it.
//
// Nothing here asserts what a notification contains beyond a revision. That is
// the design, not an omission: the snapshot is refetched over the ordinary
// authenticated route, so a notification that arrived late, twice or not at all
// costs a request, never correctness.

func stateScope(artifactID string, principal int64) stateEventScope {
	return stateEventScope{artifactID: artifactID, principal: store.ViewerID(principal)}
}

// --- the hub -----------------------------------------------------------

func TestStateEventHubPublishesTheNewestRevisionWhenABurstCoalesces(t *testing.T) {
	hub := newStateEventHub()
	scope := stateScope("art", 1)
	sub := hub.subscribe(scope)
	defer sub.close()

	hub.publish(scope, "1")
	hub.publish(scope, "2")
	hub.publish(scope, "3")

	assert.Equal(t, "3", <-sub.revisions(),
		"a page that was busy refetching while three writes landed refetches once, "+
			"against the newest state — the intermediate revisions are history it never needed")
	select {
	case extra := <-sub.revisions():
		t.Fatalf("a coalesced burst must leave one revision to read, got %q", extra)
	default:
	}
}

func TestStateEventHubKeepsArtifactsAndPrincipalsApart(t *testing.T) {
	hub := newStateEventHub()
	mine := hub.subscribe(stateScope("art", 1))
	defer mine.close()
	otherPrincipal := hub.subscribe(stateScope("art", 2))
	defer otherPrincipal.close()
	otherArtifact := hub.subscribe(stateScope("other", 1))
	defer otherArtifact.close()

	hub.publish(stateScope("art", 1), "1")

	assert.Equal(t, "1", <-mine.revisions())
	for name, ch := range map[string]<-chan string{
		"another viewer on the same artifact": otherPrincipal.revisions(),
		"the same viewer on another artifact": otherArtifact.revisions(),
	} {
		select {
		case revision := <-ch:
			t.Fatalf("%s must not be woken by this write, got revision %q", name, revision)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// A page that reloads reconnects immediately, and its last-applied cursor is a
// number it kept. The scope's counter therefore has to survive the
// subscription that produced it, or the reconnect would apply revisions it has
// already seen and call the newest one a duplicate.
func TestStateEventHubRevisionSurvivesAReconnect(t *testing.T) {
	hub := newStateEventHub()
	scope := stateScope("art", 1)

	first := hub.subscribe(scope)
	hub.publish(scope, "1")
	<-first.revisions()
	first.close()

	second := hub.subscribe(scope)
	defer second.close()
	hub.publish(scope, "2")
	assert.Equal(t, "2", <-second.revisions())
}

// A publisher must never block on a page that stopped reading: writes are the
// thing this broker exists to report, and a wedged EventSource is not a reason
// to hold a request open.
func TestStateEventHubPublishDoesNotBlockOnAStalledSubscriber(t *testing.T) {
	hub := newStateEventHub()
	scope := stateScope("art", 1)
	sub := hub.subscribe(scope)
	defer sub.close()

	done := make(chan struct{})
	go func() {
		for i := 0; i < 100; i++ {
			hub.publish(scope, strconv.Itoa(i+1))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("publishing blocked on a subscriber that was not reading")
	}
	assert.Equal(t, "100", <-sub.revisions())
}

// --- the stream --------------------------------------------------------

// stateStream is one open EventSource connection, read the way a browser reads
// it: named events, and comments for heartbeats.
type stateStream struct {
	resp  *http.Response
	lines *bufio.Reader
}

func (s *stateStream) close() { s.resp.Body.Close() }

// next reads until it finds a record of the given type and returns its data.
// A deadline makes a missing notification fail the test rather than hang it.
func (s *stateStream) next(t *testing.T, event string) string {
	t.Helper()
	type result struct {
		data string
		err  error
	}
	found := make(chan result, 1)
	go func() {
		current := ""
		for {
			line, err := s.lines.ReadString('\n')
			if err != nil {
				found <- result{err: err}
				return
			}
			line = strings.TrimRight(line, "\r\n")
			switch {
			case strings.HasPrefix(line, "event: "):
				current = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				if current == event {
					found <- result{data: strings.TrimPrefix(line, "data: ")}
					return
				}
			case line == "":
				current = ""
			}
		}
	}()
	select {
	case got := <-found:
		require.NoError(t, got.err, "reading the %q event", event)
		return got.data
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for the %q event", event)
		return ""
	}
}

// openStateStream mints a ticket and connects, exactly as detail.js does. The
// ticket is minted over an ordinary credentialed request; the stream carries
// only the ticket, because EventSource cannot send a header.
// newStateEventServer closes its listener after the streams opened against it
// have closed their bodies (t.Cleanup is LIFO and each stream registers its own
// close later). Doing it the other way round makes Close wait on a handler that
// is still streaming, which reads as a hang rather than the mistake it is.
func newStateEventServer(t *testing.T, r *Router) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return srv
}

func openStateStream(t *testing.T, srv *httptest.Server, r *Router, artifactID string) *stateStream {
	t.Helper()
	ticket := mintStateEventTicket(t, r, artifactID)
	req, err := http.NewRequest(http.MethodGet,
		srv.URL+"/api/artifacts/"+artifactID+"/state/events?ticket="+ticket, nil)
	require.NoError(t, err)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.Equal(t, "text/event-stream", resp.Header.Get("Content-Type"))
	return &stateStream{resp: resp, lines: bufio.NewReader(resp.Body)}
}

func mintStateEventTicket(t *testing.T, r *Router, artifactID string) string {
	t.Helper()
	w := doJSON(t, r, http.MethodPost, "/api/artifacts/"+artifactID+"/state/events/ticket", nil)
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var resp struct {
		Ticket       string `json:"ticket"`
		ExpiresInSec int    `json:"expires_in_sec"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &resp))
	require.NotEmpty(t, resp.Ticket)
	assert.Positive(t, resp.ExpiresInSec)
	return resp.Ticket
}

// openStateStreamAs opens a stream as a signed-in person. A hosted page holds
// no bearer token (av-5imk): EventSource sends its session cookie on a
// same-origin request, and that is the credential this route resolves.
func openStateStreamAs(t *testing.T, srv *httptest.Server, cookie *http.Cookie, artifactID string) *stateStream {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/artifacts/"+artifactID+"/state/events", nil)
	require.NoError(t, err)
	req.AddCookie(cookie)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	t.Cleanup(func() { resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)
	return &stateStream{resp: resp, lines: bufio.NewReader(resp.Body)}
}

func TestStateEventsReportACommittedWrite(t *testing.T) {
	r := newTestRouter(t)
	id := createTestArtifact(t, r, "Tracker")
	srv := newStateEventServer(t, r)
	stream := openStateStream(t, srv, r, id)

	putState(t, r, id, "runs", `[{"miles":5}]`)

	var payload stateEventPayload
	require.NoError(t, json.Unmarshal([]byte(stream.next(t, "state")), &payload))
	assert.Equal(t, "1", payload.Revision,
		"the notification carries the state revision the legacy write advanced through migration 059's trigger")
}

// The notification is about committed state, so it must not be sent for a write
// the store refused. A 409 here is a content-version mismatch — the frame is
// stale — and announcing it would make every open page refetch state that did
// not change.
func TestStateEventsStaySilentForARefusedWrite(t *testing.T) {
	r := newTestRouter(t)
	id := createTestArtifact(t, r, "Tracker")
	srv := newStateEventServer(t, r)
	stream := openStateStream(t, srv, r, id)

	req := httptest.NewRequest(http.MethodPut, "/api/artifacts/"+id+"/state",
		strings.NewReader(`{"key":"runs","value":"[]"}`))
	req.Header.Set("Authorization", authHeader())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Exhibit-Version", "999")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	// The stream opens with its reconnect hint and a blank line; after that it
	// speaks only when something happened. A timeout is how "no notification"
	// is asserted on a channel whose silence is the claim.
	retry, err := stream.lines.ReadString('\n')
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(retry, "retry: "), "the stream opens with its retry hint, got %q", retry)

	assertNoStateEvent(t, stream)
}

// A ticket is the credential in the URL, so it is worth exactly one connect
// (av-rgp1). This is the property that bounds a leak.
func TestStateEventsTicketIsSpentOnce(t *testing.T) {
	r := newTestRouter(t)
	id := createTestArtifact(t, r, "Tracker")
	srv := newStateEventServer(t, r)
	ticket := mintStateEventTicket(t, r, id)

	path := srv.URL + "/api/artifacts/" + id + "/state/events?ticket=" + ticket
	resp, err := http.Get(path)
	require.NoError(t, err)
	resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	replay, err := http.Get(path)
	require.NoError(t, err)
	defer replay.Body.Close()
	assert.Equal(t, http.StatusUnauthorized, replay.StatusCode)
}

// An artifact this viewer cannot reach mints no ticket, and the answer is the
// 404 every state route gives rather than a 403 that would confirm the id.
func TestStateEventsTicketNeedsAccess(t *testing.T) {
	r := newTestRouter(t)
	w := doJSON(t, r, http.MethodPost, "/api/artifacts/nope/state/events/ticket", nil)
	assert.Equal(t, http.StatusNotFound, w.Code)

	in := newTwoOwnerInstance(t)
	w = doAs(t, in.ro, http.MethodPost,
		"/api/artifacts/"+in.artifactOne+"/state/events/ticket", in.cookieTwo, nil)
	assert.Equal(t, http.StatusNotFound, w.Code,
		"owner two holds no grant on owner one's artifact")
	assert.NotContains(t, w.Body.String(), "ticket")
}

// Deleting the artifact revokes the stream on the next heartbeat. The page is
// told with a named event rather than a broken connection, because "your access
// changed" and "the network dropped" are different instructions: the first must
// not be retried automatically against a subscription that no longer exists.
func TestStateEventsRevokeWhenTheArtifactGoesAway(t *testing.T) {
	r := newTestRouter(t)
	r.stateEventHub.heartbeat = 20 * time.Millisecond
	id := createTestArtifact(t, r, "Tracker")
	srv := newStateEventServer(t, r)
	stream := openStateStream(t, srv, r, id)

	w := doJSON(t, r, http.MethodDelete, "/api/artifacts/"+id, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())

	assert.Equal(t, "{}", stream.next(t, "revoke"))
}

// A 'shared' artifact is one board: every viewer reads and writes the owner's
// rows, so one person's committed write is news to everyone watching — which is
// the whole point of the mode. The default mode is two private rows sets on one
// artifact, and the same write must be invisible to the other viewer.
func TestStateEventsScopeFollowsTheShareStatePrincipal(t *testing.T) {
	for _, tc := range []struct {
		name         string
		mode         string
		otherWakes   bool
		whyItMatters string
	}{
		{
			name:         "shared",
			mode:         store.ShareStateShared,
			otherWakes:   true,
			whyItMatters: "one board: a collaborator's write is what the other page is waiting to see",
		},
		{
			name:         "own",
			mode:         store.ShareStateOwn,
			otherWakes:   false,
			whyItMatters: "isolation: a recipient's private rows are not the owner's business",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := newTwoOwnerInstance(t)
			_, err := in.ro.cfg.Store.CreateGrant(context.Background(), in.ownerOne, in.artifactOne, in.ownerTwo)
			require.NoError(t, err)
			require.NoError(t, in.ro.cfg.Store.UpdateArtifact(context.Background(), in.ownerOne, in.artifactOne,
				map[string]any{"share_state_mode": tc.mode}))
			srv := newStateEventServer(t, in.ro)

			owner := openStateStreamAs(t, srv, sessionCookieFor(t, in.ro.cfg.Store, in.ownerOne, "stream-owner"), in.artifactOne)
			recipient := openStateStreamAs(t, srv, in.cookieTwo, in.artifactOne)

			w := doAs(t, in.ro, http.MethodPut, "/api/artifacts/"+in.artifactOne+"/state",
				sessionCookieFor(t, in.ro.cfg.Store, in.ownerOne, "writer-owner"),
				map[string]string{"key": "board", "value": `"e4"`})
			require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())

			require.NoError(t, json.Unmarshal([]byte(owner.next(t, "state")), &stateEventPayload{}),
				"the writer's own page always sees its write")

			exchange := make(chan string, 1)
			go func() {
				data := readEventWithin(recipient.lines, "state")
				exchange <- data
			}()
			select {
			case data := <-exchange:
				if !tc.otherWakes {
					t.Fatalf("a %q artifact must not wake another viewer: %s", tc.mode, tc.whyItMatters)
				}
				assert.NotEmpty(t, data)
			case <-time.After(300 * time.Millisecond):
				if tc.otherWakes {
					t.Fatalf("a %q artifact must wake the other viewer: %s", tc.mode, tc.whyItMatters)
				}
			}
		})
	}
}

// assertNoStateEvent asserts the stream stays silent. Nothing arriving is the
// only observable form of "nothing was published", so a short window is the
// whole assertion.
func assertNoStateEvent(t *testing.T, stream *stateStream) {
	t.Helper()
	exchange := make(chan string, 1)
	go func() {
		for {
			line, err := stream.lines.ReadString('\n')
			if err != nil {
				exchange <- err.Error()
				return
			}
			if trimmed := strings.TrimRight(line, "\r\n"); trimmed != "" {
				exchange <- trimmed
				return
			}
		}
	}()
	select {
	case line := <-exchange:
		t.Fatalf("expected the stream to stay silent, read %q", line)
	case <-time.After(200 * time.Millisecond):
	}
}

// readEventWithin reads one named event off a stream without failing on a
// timeout: it returns "" so the caller can decide what a missing event means.
func readEventWithin(lines *bufio.Reader, event string) string {
	current := ""
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			return ""
		}
		line = strings.TrimRight(line, "\r\n")
		switch {
		case strings.HasPrefix(line, "event: "):
			current = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			if current == event {
				return strings.TrimPrefix(line, "data: ")
			}
		case line == "":
			current = ""
		}
	}
}

// Revoking the grant that let a viewer in ends their stream. The heartbeat is
// the re-check's clock: the stream cannot ask on every notification alone,
// because a quiet artifact would otherwise keep an unauthorized subscription
// open indefinitely.
func TestStateEventsRevokeWhenTheGrantIsWithdrawn(t *testing.T) {
	in := newTwoOwnerInstance(t)
	in.ro.stateEventHub.heartbeat = 20 * time.Millisecond
	_, err := in.ro.cfg.Store.CreateGrant(context.Background(), in.ownerOne, in.artifactOne, in.ownerTwo)
	require.NoError(t, err)
	srv := newStateEventServer(t, in.ro)
	stream := openStateStreamAs(t, srv, in.cookieTwo, in.artifactOne)

	owner := sessionCookieFor(t, in.ro.cfg.Store, in.ownerOne, "revoker-owner")
	revoke := fmt.Sprintf("/api/artifacts/%s/grants?recipient=%d", in.artifactOne, in.ownerTwo)
	w := doAs(t, in.ro, http.MethodDelete, revoke, owner, nil)
	require.Equal(t, http.StatusNoContent, w.Code, w.Body.String())

	assert.Equal(t, "{}", stream.next(t, "revoke"))
}

// A reconnect after a missed notification converges because the page refetches
// on open; the server's part is to answer the new connection and keep the
// revision moving, which is what tells the page the snapshot it is about to
// read is newer than the one it had.
func TestStateEventsCatchUpAfterAReconnect(t *testing.T) {
	r := newTestRouter(t)
	id := createTestArtifact(t, r, "Tracker")
	srv := newStateEventServer(t, r)

	first := openStateStream(t, srv, r, id)
	putState(t, r, id, "runs", "1")
	var before stateEventPayload
	require.NoError(t, json.Unmarshal([]byte(first.next(t, "state")), &before))
	require.Equal(t, "1", before.Revision)
	first.close()

	// Two writes the page was not present for, as far as its own subscription
	// is concerned.
	putState(t, r, id, "runs", "2")
	putState(t, r, id, "runs", "3")

	second := openStateStream(t, srv, r, id)
	putState(t, r, id, "runs", "4")
	var after stateEventPayload
	require.NoError(t, json.Unmarshal([]byte(second.next(t, "state")), &after))
	assert.NotEqual(t, before.Revision, after.Revision,
		"a reconnected page must be able to tell the notification it now sees is not "+
			"the revision it already applied")
	assert.Equal(t, "4", after.Revision, "three missed-and-one-current writes moved the revision four times")
}
