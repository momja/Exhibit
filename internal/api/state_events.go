package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// Each heartbeat keeps idle proxies connected and rechecks recipients' grants
// and data mode. Keep its cadence independent of the owner lookup interval.
var stateEventsRecheck = 20 * time.Second

// Ownership is immutable and both data modes select the owner's own rows.
// Owners only need a periodic check for deletion, once a minute (Exh-3rtp).
const ownerRecheckHeartbeats = 3

// stateEventsLifetime is how long one stream stays open before the server ends
// it and the page reconnects, catching up on the new stream's `ready`. The
// recheck above asks whether this viewer may still read the artifact; it does
// not re-authenticate the request, so a stream opened before a sign-out would
// otherwise outlive the session that opened it. Ending streams also keeps a
// server's Close from waiting on pages that are simply still open.
var stateEventsLifetime = 5 * time.Minute

// stateEvents is an open artifact page's notice that its saved data changed
// (Exh-1axc). GET /api/artifacts/:id/state/events.
//
// Each `state` event means "re-read your state": it carries no data, and the
// page answers it with the ordinary GET of the state route through the
// existing frame resync. Keeping the data off this stream means it needs no
// authorization of its own beyond "may this viewer read this state at all",
// checked on subscription and periodically thereafter.
//
// The stream is on the app origin and authenticated like any API read. The
// render origin is untouched: the artifact document still has no network path
// to Jigsmith, and an exported file needs none.
//
// A viewer follows exactly the rows they read: their own in own-data mode, the
// owner's board in shared mode. A recipient on their own rows is never told
// when the owner (or another recipient) saved something.
func (ro *Router) stateEvents(w http.ResponseWriter, r *http.Request) {
	artifactID := urlParamID(r, "artifactID")
	viewer := stateViewer(r)
	principal, isOwner, err := ro.stateStore.StatePrincipalAsViewer(r.Context(), viewer, artifactID)
	if errors.Is(err, store.ErrNotFound) {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
		return
	}
	if err != nil {
		serverError(w, r, "state events", err)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		serverError(w, r, "state events", errors.New("response writer cannot stream"))
		return
	}

	sub := ro.stateFeed.Subscribe(artifactID, int64(principal))
	defer sub.Close()

	// Shared data does not imply shared setup. Even a recipient reading the
	// owner's state never subscribes to their access requests.
	var setupChanges <-chan struct{}
	if isOwner {
		reviews := ro.setupFeed.Subscribe(artifactID, int64(viewer))
		defer reviews.Close()
		setupChanges = reviews.C
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	// The first event says the subscription is live. A page catches up with a
	// resync when it sees it, so a write that landed between the page's last
	// read and this subscription is never missed.
	fmt.Fprint(w, "event: ready\ndata: {}\n\n")
	flusher.Flush()

	heartbeat := time.NewTicker(stateEventsRecheck)
	defer heartbeat.Stop()
	var ticks int
	lifetime := time.NewTimer(stateEventsLifetime)
	defer lifetime.Stop()
	for {
		select {
		case <-setupChanges:
			fmt.Fprint(w, "event: setup\ndata: {}\n\n")
		case <-sub.C:
			fmt.Fprint(w, "event: state\ndata: {}\n\n")
		case <-heartbeat.C:
			ticks++
			if isOwner && ticks%ownerRecheckHeartbeats != 0 {
				fmt.Fprint(w, ": ping\n\n")
				break
			}
			current, _, err := ro.stateStore.StatePrincipalAsViewer(r.Context(), viewer, artifactID)
			if errors.Is(err, store.ErrNotFound) {
				// Access was revoked or the artifact deleted. Say so, so the
				// page stops reconnecting to a stream that will only 404.
				fmt.Fprint(w, "event: gone\ndata: {}\n\n")
				flusher.Flush()
				return
			}
			if err != nil {
				return
			}
			if current != principal {
				// The owner switched the data mode: this viewer now reads
				// other rows, so they have something new to read right away.
				principal = current
				sub.SetPrincipal(int64(principal))
				fmt.Fprint(w, "event: state\ndata: {}\n\n")
			} else {
				fmt.Fprint(w, ": ping\n\n")
			}
		case <-lifetime.C:
			return
		case <-r.Context().Done():
			return
		}
		flusher.Flush()
	}
}
