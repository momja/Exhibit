package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/momja/Exhibit/internal/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The portable state routes (mct-ioe4): the snapshot a host forwards to its
// frame, and the revision-checked commit it sends back.
//
// The store's own tests fix the transaction — one atomic revision check,
// receipt and write. These fix the route: that the revision survives the trip
// through HTTP, that the protocol gate holds at this boundary too, and that a
// successful commit is the thing that announces a change to open pages. The
// distinction matters because the two failures look identical from a browser:
// a commit that landed with no notification leaves every other view stale, and
// a notification with no commit makes them refetch nothing.

const portableBody = `<!doctype html><html><body>` +
	`<script type="application/exhibit-actions+json" data-exhibit-protocol="2">{"protocol":2}</script>` +
	`</body></html>`

// createPortableArtifact ingests a v2 document through the ordinary route, so
// detection is exercised where it actually happens rather than planted.
func createPortableArtifact(t *testing.T, r *Router, title string) string {
	t.Helper()
	w := doJSON(t, r, http.MethodPost, "/api/artifacts", map[string]any{
		"title": title, "body": portableBody, "network_allowlist": []string{},
	})
	require.Equal(t, http.StatusCreated, w.Code, w.Body.String())
	var resp map[string]any
	require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
	id := resp["artifact"].(map[string]any)["id"].(string)

	a, err := r.cfg.Store.GetArtifact(t.Context(), defaultOwnerID, id)
	require.NoError(t, err)
	require.NotNil(t, a)
	require.Equal(t, store.PortableProtocolV2, a.PortableProtocol,
		"the protocol a document declares is recorded at ingest")
	return id
}

func portableCommitBody(expected, operationID, actionHash string, set map[string]string) map[string]any {
	return map[string]any{
		"expected_revision": expected,
		"operation_id":      operationID,
		"action_hash":       actionHash,
		"set":               set,
	}
}

func readPortableView(t *testing.T, r *Router, artifactID string) portableStateView {
	t.Helper()
	w := doJSON(t, r, http.MethodGet, "/api/artifacts/"+artifactID+"/portable-state", nil)
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var view portableStateView
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &view))
	return view
}

func TestPortableStateReadsTheRevisionWithTheRows(t *testing.T) {
	r := newTestRouter(t)
	id := createPortableArtifact(t, r, "Tracker")

	view := readPortableView(t, r, id)
	assert.Equal(t, store.StateRevisionInitial, view.Revision,
		"state nobody has written reads as revision 0, which is a legal expectation to commit against")
	assert.Equal(t, store.PortableProtocolV2, view.Protocol)
	assert.Empty(t, view.State)

	w := doJSON(t, r, http.MethodPut, "/api/artifacts/"+id+"/state",
		map[string]string{"key": "legacy", "value": "x"})
	require.Equal(t, http.StatusNoContent, w.Code)

	view = readPortableView(t, r, id)
	assert.NotEqual(t, store.StateRevisionInitial, view.Revision,
		"a legacy write advances the revision through the migration trigger, which is what "+
			"keeps a stale portable commit from silently overwriting it")
	assert.Equal(t, map[string]string{"legacy": "x"}, view.State)
}

func TestPortableCommitAdvancesTheRevisionAndEchoesIt(t *testing.T) {
	r := newTestRouter(t)
	id := createPortableArtifact(t, r, "Tracker")

	w := doJSON(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit",
		portableCommitBody(store.StateRevisionInitial, "op-1", "hash-v1", map[string]string{"runs": `[{"id":"op-1"}]`}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var committed portableCommitView
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &committed))
	assert.NotEqual(t, store.StateRevisionInitial, committed.Revision)
	assert.False(t, committed.Replayed)

	view := readPortableView(t, r, id)
	assert.Equal(t, committed.Revision, view.Revision, "the committed revision is the one the next read reports")
	assert.Equal(t, `[{"id":"op-1"}]`, view.State["runs"])
}

// A lost acknowledgement is the case receipts exist for: the client re-sends
// the same operation, and the answer has to be the outcome it never received
// rather than a second run.
func TestPortableCommitReplaysALostAcknowledgement(t *testing.T) {
	r := newTestRouter(t)
	id := createPortableArtifact(t, r, "Tracker")

	first := doJSON(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit",
		portableCommitBody(store.StateRevisionInitial, "op-1", "hash-v1", map[string]string{"runs": "[]"}))
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())

	// The same operation again, still expecting the revision it was computed
	// from: the receipt lookup happens before the revision comparison, so this
	// is a replay and not a conflict.
	replay := doJSON(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit",
		portableCommitBody(store.StateRevisionInitial, "op-1", "hash-v1", map[string]string{"runs": "[]"}))
	require.Equal(t, http.StatusOK, replay.Code, replay.Body.String())

	var committed portableCommitView
	require.NoError(t, json.Unmarshal(replay.Body.Bytes(), &committed))
	assert.True(t, committed.Replayed)
	assert.Equal(t, readPortableView(t, r, id).Revision, committed.Revision)
}

// A stale expectation is a conflict the host can act on: it refetches, rebases
// and re-sends under the same operation id. Both revisions travel so the client
// can log or display the race without guessing.
func TestPortableCommitConflictsOnAStaleRevision(t *testing.T) {
	r := newTestRouter(t)
	id := createPortableArtifact(t, r, "Tracker")

	first := doJSON(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit",
		portableCommitBody(store.StateRevisionInitial, "op-1", "hash-v1", map[string]string{"runs": "[]"}))
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	var committed portableCommitView
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &committed))

	w := doJSON(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit",
		portableCommitBody(store.StateRevisionInitial, "op-2", "hash-v1", map[string]string{"runs": "[2]"}))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	var conflict map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &conflict))
	assert.Equal(t, "state_conflict", conflict["code"])
	assert.Equal(t, store.StateRevisionInitial, conflict["expected"])
	assert.Equal(t, committed.Revision, conflict["current"])
	assert.Equal(t, `[]`, readPortableView(t, r, id).State["runs"],
		"a refused commit leaves the committed state exactly as it was")
}

// Re-using an operation id for a different action would let a fresh commit be
// answered as "already done" and silently dropped.
func TestPortableCommitRefusesAReusedOperationForAnotherAction(t *testing.T) {
	r := newTestRouter(t)
	id := createPortableArtifact(t, r, "Tracker")

	first := doJSON(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit",
		portableCommitBody(store.StateRevisionInitial, "op-1", "hash-v1", map[string]string{"runs": "[]"}))
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())

	w := doJSON(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit",
		portableCommitBody(store.StateRevisionInitial, "op-1", "hash-v2", map[string]string{"runs": "[]"}))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	var refusal map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &refusal))
	assert.Equal(t, "operation_reused", refusal["code"])
}

// The gate that keeps agent writes off an artifact whose browser client can
// still overwrite state unconditionally. It is a 409 with a code the host can
// recognise, not a 400: the request is well-formed, the artifact is the wrong
// kind.
func TestPortableCommitRefusesALegacyArtifact(t *testing.T) {
	r := newTestRouter(t)
	id := createTestArtifact(t, r, "Legacy")

	w := doJSON(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit",
		portableCommitBody(store.StateRevisionInitial, "op-1", "hash-v1", map[string]string{"runs": "[]"}))
	require.Equal(t, http.StatusConflict, w.Code, w.Body.String())

	var refusal map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &refusal))
	assert.Equal(t, "artifact_not_portable", refusal["code"])

	assert.Contains(t, readPortableView(t, r, id).Revision, "0")
}

// An empty expected revision is a malformed commit, not an unconditional write:
// the portable spelling of "just write it" does not exist.
func TestPortableCommitRefusesAnUnconditionalWrite(t *testing.T) {
	r := newTestRouter(t)
	id := createPortableArtifact(t, r, "Tracker")

	w := doJSON(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit",
		portableCommitBody("", "op-1", "hash-v1", map[string]string{"runs": "[]"}))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	var refusal map[string]string
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &refusal))
	assert.Equal(t, "invalid_commit", refusal["code"])
}

// The commit is what other open pages are told about, and it is told with the
// revision the store returned — the same number a refetch reports, so a page can
// tell the notification it just received from the snapshot it already rendered.
func TestPortableCommitNotifiesOpenPages(t *testing.T) {
	r := newTestRouter(t)
	id := createPortableArtifact(t, r, "Tracker")
	srv := newStateEventServer(t, r)
	stream := openStateStream(t, srv, r, id)

	w := doJSON(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit",
		portableCommitBody(store.StateRevisionInitial, "op-1", "hash-v1", map[string]string{"runs": "[]"}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	var committed portableCommitView
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &committed))

	var notified stateEventPayload
	require.NoError(t, json.Unmarshal([]byte(stream.next(t, "state")), &notified))
	assert.Equal(t, committed.Revision, notified.Revision)
}

// A refused commit announces nothing. A page that refetched on it would learn
// only what it already knew, and the notification would imply a write happened.
func TestRefusedPortableCommitDoesNotNotify(t *testing.T) {
	r := newTestRouter(t)
	id := createPortableArtifact(t, r, "Tracker")
	srv := newStateEventServer(t, r)
	stream := openStateStream(t, srv, r, id)

	w := doJSON(t, r, http.MethodPost, "/api/artifacts/"+id+"/portable-state/commit",
		portableCommitBody("", "op-1", "hash-v1", map[string]string{"runs": "[]"}))
	require.Equal(t, http.StatusBadRequest, w.Code, w.Body.String())

	retry, err := stream.lines.ReadString('\n')
	require.NoError(t, err)
	require.Contains(t, retry, "retry: ")
	assertNoStateEvent(t, stream)
}

// A portable artifact's state is per viewer unless the artifact shares one
// board: one viewer's commit must never show up in another's snapshot. This is
// the assertion the whole notification scope rests on — the store scopes the
// rows, and the route must not add a way around that.
func TestPortableStateIsPerViewerUnlessShared(t *testing.T) {
	in := newTwoOwnerInstance(t)
	ownerCookie := sessionCookieFor(t, in.ro.cfg.Store, in.ownerOne, "portable-owner")
	created := doAs(t, in.ro, http.MethodPost, "/api/artifacts", ownerCookie, map[string]any{
		"title": "Owner one's tracker", "body": portableBody, "network_allowlist": []string{},
	})
	require.Equal(t, http.StatusCreated, created.Code, created.Body.String())
	var payload map[string]any
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &payload))
	artifactID := payload["artifact"].(map[string]any)["id"].(string)
	_, err := in.ro.cfg.Store.CreateGrant(t.Context(), in.ownerOne, artifactID, in.ownerTwo)
	require.NoError(t, err)

	w := doAs(t, in.ro, http.MethodPost, "/api/artifacts/"+artifactID+"/portable-state/commit",
		ownerCookie, portableCommitBody(store.StateRevisionInitial, "op-owner", "h", map[string]string{"runs": `[1]`}))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())

	recipient := doAs(t, in.ro, http.MethodGet,
		"/api/artifacts/"+artifactID+"/portable-state", in.cookieTwo, nil)
	require.Equal(t, http.StatusOK, recipient.Code, recipient.Body.String())
	var view portableStateView
	require.NoError(t, json.Unmarshal(recipient.Body.Bytes(), &view))
	assert.Empty(t, view.State, "an 'own' artifact gives the recipient their own rows, not the owner's")
	assert.Equal(t, store.StateRevisionInitial, view.Revision,
		"and their own revision, which the owner's commit did not advance")
}
