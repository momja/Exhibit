package api

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/momja/Exhibit/internal/store"
)

// Live state notifications: the app origin tells an open artifact page that the
// snapshots it is holding have moved, so it can refetch once and hand the new
// map to the frame through the port handshake detail.js already uses.
//
// Three decisions shape this file.
//
// **Notifications carry no state.** An event is the revision the store returned
// and nothing else (portable-store-contract §5). The snapshot itself is durable
// in artifact_state, and a page that receives an event refetches it over the
// ordinary authenticated route. That is what makes a dropped, duplicated,
// reordered or missed notification harmless: the worst case is one redundant
// GET, never a stale or partial map. It is also why nothing here has to be
// persisted — a reconnect reconciles against durable state, so the broker only
// has to be right within one process, which the deployment already is (one
// binary, one SQLite file: architecture §7).
//
// **Scope is the effective state principal, not the viewer.** Two viewers of a
// 'shared' artifact read and write one set of rows (store.Artifact.
// StatePrincipal), so a write by either belongs in both pages. Two viewers on
// the default 'own' mode have disjoint rows and must never see each other's
// events. Deriving the scope from the same StatePrincipal the store derives the
// rows from is what keeps read, write and notify in one decision rather than
// three that could disagree.
//
// **Authorization is rechecked, not just checked once.** EventSource cannot
// send headers (av-rgp1), so the stream authenticates with a session cookie or
// the single-use ticket that route mints, exactly as the agent event stream
// does. A stream outlives its request, though, and access can be withdrawn
// while it is open — a grant revoked, an artifact deleted, share_state_mode
// switched to a different principal. Every heartbeat and every notification
// therefore re-resolves the artifact and closes the stream with a `revoke`
// event when the answer changed, so a page cannot keep a subscription past the
// authority that justified it.
const (
	// stateEventHeartbeat is how often an idle stream proves it is alive and
	// re-checks the viewer's access. The event stream is otherwise silent, and
	// a proxy that sees no bytes for a minute may decide the connection is
	// dead.
	stateEventHeartbeat = 15 * time.Second
	// stateEventRetryHint is the reconnect delay sent to EventSource, in
	// milliseconds' worth of time. Three seconds is deliberately short: the
	// page will re-mint a ticket and reconnect itself, so this only covers a
	// browser that auto-retried a stream that ended without an error.
	stateEventRetryHint = 3 * time.Second
)

// stateEventScope names one stream of changes: the artifact, and the principal
// whose rows are changing. stateViewer is deliberately absent — a viewer is a
// way of resolving a principal, never a scope of its own.
type stateEventScope struct {
	artifactID string
	principal  store.ViewerID
}

// stateEventHub is the in-process broker. Every subscriber gets a buffered
// channel of size one: revisions arriving while a stream is busy coalesce into
// one wake-up, which is the right answer because the page refetches the whole
// snapshot on any of them.
//
// It keeps no revision of its own. The revision in a notification is the one the
// store returned for the commit that caused it (portable-store-contract §5), so
// two writers, a restore and an import all speak the same numbering the client
// compares against a snapshot.
type stateEventHub struct {
	mu     sync.Mutex
	scopes map[stateEventScope]map[chan string]struct{}
	// heartbeat is how often an idle stream pings and re-checks access. A
	// field rather than the constant alone so tests can shrink it.
	heartbeat time.Duration
}

func newStateEventHub() *stateEventHub {
	return &stateEventHub{scopes: map[stateEventScope]map[chan string]struct{}{}, heartbeat: stateEventHeartbeat}
}

// stateEventSubscription is one open stream's view of its scope. It is closed
// by the handler that opened it, and close is safe to call twice because the hub
// mutex serialises it against publish.
type stateEventSubscription struct {
	hub   *stateEventHub
	scope stateEventScope
	ch    chan string
}

// subscribe registers a stream. The channel is buffered and never blocks a
// publisher, so a page that stops reading cannot stall a write.
func (h *stateEventHub) subscribe(scope stateEventScope) *stateEventSubscription {
	ch := make(chan string, 1)
	h.mu.Lock()
	defer h.mu.Unlock()
	subs := h.scopes[scope]
	if subs == nil {
		subs = map[chan string]struct{}{}
		h.scopes[scope] = subs
	}
	subs[ch] = struct{}{}
	return &stateEventSubscription{hub: h, scope: scope, ch: ch}
}

// publish wakes every stream watching the scope with the revision the commit
// produced.
func (h *stateEventHub) publish(scope stateEventScope, revision string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.scopes[scope] {
		select {
		case ch <- revision:
		default:
			// A revision is already waiting to be read. Replace it: the page
			// refetches current state either way, and the newest number is the
			// one that keeps its cursor moving forward.
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- revision:
			default:
			}
		}
	}
}

func (s *stateEventSubscription) revisions() <-chan string { return s.ch }

// close removes the subscription. Closing the channel under the hub mutex is
// what makes it impossible for publish (which holds the same mutex while it
// sends) to write to a closed channel.
func (s *stateEventSubscription) close() {
	s.hub.mu.Lock()
	defer s.hub.mu.Unlock()
	subs := s.hub.scopes[s.scope]
	if _, ok := subs[s.ch]; !ok {
		return
	}
	delete(subs, s.ch)
	close(s.ch)
	if len(subs) == 0 {
		delete(s.hub.scopes, s.scope)
	}
}

func (h *stateEventHub) subscribers(scope stateEventScope) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.scopes[scope])
}

// stateEventTicketScope namespaces the SSE ticket store by artifact. The agent
// stream keys tickets by session id; a state stream has no session, so the
// artifact it was minted for is the binding. A ticket for one artifact's state
// is therefore useless on another's — the same reason the session key exists
// on the agent stream.
func stateEventTicketScope(artifactID string) string {
	return "state-events:" + artifactID
}

type stateEventPayload struct {
	Revision string `json:"revision"`
}

// stateEventsTicket mints the single-use credential an EventSource connection
// presents. It is an ordinary authenticated request, so it runs inside the API
// group and inherits the same authorization every other state route has: an
// artifact this viewer cannot reach mints nothing.
func (ro *Router) stateEventsTicket(w http.ResponseWriter, r *http.Request) {
	artifactID := urlParamID(r, "artifactID")
	if !ro.artifactExists(w, r, artifactID, "state events ticket") {
		return
	}
	ticket, err := ro.sseTickets.Issue(stateEventTicketScope(artifactID), ownerIDFromCtx(r.Context()))
	if err != nil {
		serverError(w, r, "mint state events ticket", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"ticket":         ticket,
		"expires_in_sec": int(sseTicketTTL / time.Second),
	})
}

// stateEvents is the artifact's state notification stream.
//
// It sits outside the API's auth group because EventSource cannot set headers,
// and authenticates itself the way the agent stream does: the browser's session
// cookie when this instance has a login, and otherwise a single-use ticket
// minted by the route above, so the static token never travels in a URL
// (av-rgp1). An instance with auth off admits the default owner without either,
// matching authMiddleware.
func (ro *Router) stateEvents(w http.ResponseWriter, r *http.Request) {
	artifactID := urlParamID(r, "artifactID")
	viewer, artifact, ok := ro.authorizeStateEvents(w, r, artifactID)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}

	scope := stateEventScope{artifactID: artifactID, principal: artifact.StatePrincipal(viewer)}
	sub := ro.stateEventHub.subscribe(scope)
	defer sub.close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	// Tell a buffering proxy not to hold the stream: nginx's default read
	// timeout would otherwise end an idle notification stream every minute.
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	writeStateEventRetry(w)
	flusher.Flush()

	heartbeat := time.NewTicker(ro.stateEventHub.heartbeat)
	defer heartbeat.Stop()
	for {
		select {
		case revision, open := <-sub.revisions():
			if !open {
				return
			}
			if !ro.stateEventAllowed(r, artifactID, viewer, scope) {
				writeStateEventRevoke(w)
				flusher.Flush()
				return
			}
			payload, err := json.Marshal(stateEventPayload{Revision: revision})
			if err != nil {
				// A revision is an int64; encoding it cannot fail. Ending the
				// stream is still the honest answer rather than sending a
				// notification the page cannot parse.
				return
			}
			if _, err := w.Write([]byte("event: state\ndata: " + string(payload) + "\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case <-heartbeat.C:
			if !ro.stateEventAllowed(r, artifactID, viewer, scope) {
				writeStateEventRevoke(w)
				flusher.Flush()
				return
			}
			if _, err := w.Write([]byte(": ping\n\n")); err != nil {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

func writeStateEventRetry(w http.ResponseWriter) {
	_, _ = w.Write([]byte("retry: " + strconv.Itoa(int(stateEventRetryHint/time.Millisecond)) + "\n\n"))
}

// writeStateEventRevoke tells the page its subscription is no longer authorized.
// It is a named event rather than a close, so the page can tell "your access
// changed, refetch and resubscribe" from "the network dropped, reconnect".
func writeStateEventRevoke(w http.ResponseWriter) {
	_, _ = w.Write([]byte("event: revoke\ndata: {}\n\n"))
}

// authorizeStateEvents resolves the viewer and artifact a stream is for, or
// writes the refusal. It mirrors authorizeEventStream: session cookie first —
// a same-origin EventSource sends it and a hosted page holds no bearer token by
// design — then the ticket, and finally the no-login instance, which mints no
// tickets and admits its owner as authMiddleware would.
//
// The ticket is redeemed under the artifact's scope key, so a ticket minted for
// one artifact's state cannot open another's.
func (ro *Router) authorizeStateEvents(w http.ResponseWriter, r *http.Request, artifactID string) (store.ViewerID, *store.Artifact, bool) {
	if ownerID, ok := ro.sessionUser(r); ok {
		r = r.WithContext(withPrincipal(r.Context(), Principal{OwnerID: ownerID, Kind: PrincipalSession}))
		return ro.resolveStateEventArtifact(w, r, artifactID)
	}
	if ro.cfg.AuthToken == "" && !ro.loginEnabled() {
		r = r.WithContext(withPrincipal(r.Context(), Principal{OwnerID: defaultOwnerID, Kind: PrincipalNone}))
		return ro.resolveStateEventArtifact(w, r, artifactID)
	}
	ownerID, ok := ro.sseTickets.Redeem(stateEventTicketScope(artifactID), r.URL.Query().Get("ticket"))
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return 0, nil, false
	}
	r = r.WithContext(withPrincipal(r.Context(), Principal{OwnerID: ownerID, Kind: PrincipalServiceToken}))
	return ro.resolveStateEventArtifact(w, r, artifactID)
}

// resolveStateEventArtifact is the authorization both the ticket mint and the
// stream share: the viewer must be able to reach the artifact, and the answer
// is a 404 otherwise — the same shape every state route uses, so a stream
// cannot be used to confirm that an artifact exists.
func (ro *Router) resolveStateEventArtifact(w http.ResponseWriter, r *http.Request, artifactID string) (store.ViewerID, *store.Artifact, bool) {
	viewer := stateViewer(r)
	a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), viewer, artifactID)
	if err != nil {
		serverError(w, r, "state events artifact lookup", err)
		return 0, nil, false
	}
	if a == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return 0, nil, false
	}
	return viewer, a, true
}

// stateEventAllowed re-asks the authorization question a long-lived stream must
// keep answering. A revoked grant, a deleted artifact, or a share_state_mode
// change all show up here as "the scope is no longer what it was", and the
// stream ends rather than delivering a notification the page is no longer
// entitled to act on.
func (ro *Router) stateEventAllowed(r *http.Request, artifactID string, viewer store.ViewerID, scope stateEventScope) bool {
	a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), viewer, artifactID)
	if err != nil {
		// A store error is not a revocation, and ending the stream would make
		// a transient failure look like a permission change. Keep the stream
		// and let the page's next reconnect reconcile.
		slog.WarnContext(r.Context(), "state event access check failed",
			slog.String("artifact_id", artifactID), slog.String("err", err.Error()))
		return true
	}
	return a != nil && a.StatePrincipal(viewer) == scope.principal
}

// publishStateChange announces a committed legacy state mutation.
//
// It runs after the write returns, never before: a notification that arrives
// ahead of its commit would make every open page refetch the state it already
// had, and a write that then failed would have announced a change that never
// happened. Callers that fail to commit do not call it.
//
// The revision is read back rather than returned because the legacy routes
// (portable-store-contract §6: unchanged) do not return one; the migration 059
// triggers advance it for them. The scope is resolved here rather than taken
// from the request because the question is "whose rows changed", which only the
// artifact can answer.
func (ro *Router) publishStateChange(r *http.Request, artifactID string) {
	if !ro.publishStateRevision(r, artifactID, "") {
		return
	}
}

// publishStateCommit announces a portable commit, whose new revision the store
// already returned. Passing it avoids a second read just to learn a number the
// caller holds.
func (ro *Router) publishStateCommit(r *http.Request, artifactID, revision string) {
	ro.publishStateRevision(r, artifactID, revision)
}

// publishStateRevision sends the notification, resolving the revision first when
// the caller did not supply one. It reports whether anything was published, which
// is what keeps a failed lookup from being logged as a delivered event.
func (ro *Router) publishStateRevision(r *http.Request, artifactID, revision string) bool {
	scope, viewer, ok := ro.stateEventScope(r, artifactID)
	if !ok {
		return false
	}
	if revision == "" {
		state, err := ro.cfg.Store.ReadPortableState(r.Context(), viewer, artifactID)
		if err != nil || state == nil {
			return false
		}
		revision = state.Revision
	}
	ro.stateEventHub.publish(scope, revision)
	slog.DebugContext(r.Context(), "state change published",
		slog.String("artifact_id", artifactID),
		slog.Int64("principal", int64(scope.principal)),
		slog.String("revision", revision),
		slog.Int("subscribers", ro.stateEventHub.subscribers(scope)))
	return true
}

// stateEventScope resolves the effective state principal a write touched.
func (ro *Router) stateEventScope(r *http.Request, artifactID string) (stateEventScope, store.ViewerID, bool) {
	viewer := stateViewer(r)
	a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), viewer, artifactID)
	if err != nil {
		return stateEventScope{}, 0, false
	}
	if a == nil {
		// An agent session's scoped grant is not a share grant, so the
		// viewer-scoped read refuses it even though the write it just made was
		// authorized. The owner-scoped read is the one that answers for it.
		a, err = ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), artifactID)
		if err != nil || a == nil {
			return stateEventScope{}, 0, false
		}
	}
	return stateEventScope{artifactID: artifactID, principal: a.StatePrincipal(viewer)}, viewer, true
}
