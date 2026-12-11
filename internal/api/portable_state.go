package api

import (
	"errors"
	"net/http"

	"github.com/momja/Exhibit/internal/store"
)

// The portable (v2) state API: the authenticated read and the revision-checked
// commit the host page forwards to on an artifact frame's behalf
// (docs/designs/portable-store-contract.md, docs/designs/portable-format.md §5).
//
// Two routes, and the reason they exist beside the legacy state routes is that
// the two answer different questions. `GET /state` is "give me my rows", which a
// last-write-wins client has always asked. `GET .../portable-state` is "give me
// my rows *and the revision they are at*", because a commit computed from those
// rows is only safe if nothing moved in between. A client that never reads a
// revision cannot make that promise, which is why the legacy routes stay exactly
// as they were and keep their unconditional semantics (portable-store-contract
// §6) — an artifact whose host speaks only the legacy protocol keeps working,
// and simply is not offered agent writes.
//
// The commit route is deliberately the thinnest possible mapping of
// store.CommitPortableState: it validates nothing the store validates, so there
// is one rule about a valid commit rather than two that can disagree. Its whole
// job is authentication, HTTP status selection, and announcing the revision it
// committed.

// portableStateView is one snapshot: what the frame is told to render.
//
// State is the raw key/value map, not the parsed document, because that is what
// the store holds and what the frame's `stateKey` addresses. Parsing the
// document here would make the app origin the interpreter of artifact data; the
// host hands the frame the string and the frame parses it.
//
// SourceRevision travels with the revision so a caller that resolves actions out
// of this artifact's code can pin what it read. A commit that names it is refused
// if the source moved in between, which is the source race the state revision
// alone cannot see: editing a handler is not a state write.
type portableStateView struct {
	Revision       string            `json:"revision"`
	SourceRevision string            `json:"source_revision"`
	Protocol       int               `json:"protocol"`
	State          map[string]string `json:"state"`
}

type portableCommitRequest struct {
	ExpectedRevision string            `json:"expected_revision"`
	ExpectedSource   string            `json:"expected_source_revision"`
	OperationID      string            `json:"operation_id"`
	ActionHash       string            `json:"action_hash"`
	Set              map[string]string `json:"set"`
	Delete           []string          `json:"delete"`
	Result           string            `json:"result"`
}

type portableCommitView struct {
	Revision string `json:"revision"`
	// Replayed says this operation had already committed. The state is what the
	// first commit produced; nothing was applied now. It is how a lost
	// acknowledgement becomes a no-op instead of a second run.
	Replayed bool `json:"replayed"`
	// Result is the action's own answer: the one this commit recorded, or on a
	// replay the one the original commit recorded. A caller reports it instead of
	// recomputing a decision it already made.
	Result string `json:"result"`
	// Retired marks a replay whose receipt has outlived the live window: the
	// operation did land and was not applied again, but its result is no longer
	// retained. Without the distinction an expired receipt would look like a
	// fresh operation and could re-add state a later commit removed.
	Retired bool `json:"retired"`
}

// getPortableState answers the snapshot the host forwards to its frame on hello
// and after every reconnect.
//
// It carries the same frame-bridge guards as GET /state: a stale document that
// asks with the channel it was rendered under is refused once that channel
// changed, and a frame policy token is re-checked when the request presents one.
// The difference is the revision in the answer.
func (ro *Router) getPortableState(w http.ResponseWriter, r *http.Request) {
	artifactID := urlParamID(r, "artifactID")
	w.Header().Set("Cache-Control", "no-store")
	if !ro.stateReadGuard(w, r, artifactID) {
		return
	}
	state, err := ro.cfg.Store.ReadPortableState(r.Context(), stateViewer(r), artifactID)
	if err != nil {
		writePortableStateError(w, r, "read portable state", err)
		return
	}
	writeJSON(w, http.StatusOK, portableStateView{
		Revision:       state.Revision,
		SourceRevision: state.SourceRevision,
		Protocol:       state.Protocol,
		State:          state.State,
	})
}

// commitPortableState applies one action's effect at an expected revision.
//
// Success is the only case that announces a change, and it announces the
// revision the store committed — including a replay, where the recorded
// revision is already the current one. That duplicate notification is
// deliberately harmless: it tells open pages to refetch, and a page that
// refetches the snapshot it already has renders nothing new.
func (ro *Router) commitPortableState(w http.ResponseWriter, r *http.Request) {
	artifactID := urlParamID(r, "artifactID")
	if !ro.artifactExists(w, r, artifactID, "commit portable state") {
		return
	}
	var req portableCommitRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	// ExpectedSourceRevision is optional here on purpose. This route is reached
	// by an authenticated viewer's host page, which carries the artifact's own
	// code in the frame it is driving, so the revision is the only token it can
	// name; an agent never reaches this route (the agent scope allows actions,
	// not raw commits), and the action route pins the source it resolved before
	// it runs a handler. The store checks the pin in the commit's transaction
	// whichever caller sent it.
	result, err := ro.cfg.Store.CommitPortableState(r.Context(), stateViewer(r), artifactID, store.PortableStateCommit{
		ExpectedRevision:       req.ExpectedRevision,
		ExpectedSourceRevision: req.ExpectedSource,
		OperationID:            req.OperationID,
		ActionHash:             req.ActionHash,
		Set:                    req.Set,
		Delete:                 req.Delete,
		Result:                 req.Result,
	})
	if err != nil {
		writePortableStateError(w, r, "commit portable state", err)
		return
	}
	ro.publishStateCommit(r, artifactID, result.Revision)
	writeJSON(w, http.StatusOK, portableCommitView{
		Revision: result.Revision,
		Replayed: result.Replayed,
		Result:   result.Result,
		Retired:  result.Retired,
	})
}

// writePortableStateError maps the store's refusals onto the statuses the
// contract names, so every surface — this route, the headless worker, a future
// client — reads one set of outcomes. Each code is machine-readable because the
// host has to *do* something different for each: refetch and rebase on a
// conflict, drop the operation on a reused id, and refuse to offer actions on an
// artifact that is not portable.
func writePortableStateError(w http.ResponseWriter, r *http.Request, label string, err error) {
	var conflict *store.StateConflictError
	switch {
	case errors.As(err, &conflict):
		// Current is included so the client can skip a round trip when it wants
		// to; it refetches anyway, because a snapshot is what it renders.
		writeJSON(w, http.StatusConflict, map[string]string{
			"code":     "state_conflict",
			"error":    err.Error(),
			"expected": conflict.Expected,
			"current":  conflict.Current,
		})
	case errors.Is(err, store.ErrStateOperationReused):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code": "operation_reused", "error": err.Error(),
		})
	case errors.Is(err, store.ErrSourceChanged):
		// The action was resolved out of code that has since been replaced. The
		// right answer is to re-read the source and its actions, not to replay the
		// old handlers: a commit is the moment that has to be refused, because the
		// revision cannot see a body edit at all.
		writeJSON(w, http.StatusConflict, map[string]string{
			"code": "source_conflict", "error": err.Error(), "resource": "source",
		})
	case errors.Is(err, store.ErrPortableProtocolInactive):
		writeJSON(w, http.StatusConflict, map[string]string{
			"code": "artifact_not_portable", "error": err.Error(),
		})
	case errors.Is(err, store.ErrInvalidStateCommit):
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"code": "invalid_commit", "error": err.Error(),
		})
	case errors.Is(err, store.ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	default:
		serverError(w, r, label, err)
	}
}
