package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	jsonv2 "github.com/go-json-experiment/json"
	"github.com/google/uuid"
	"github.com/momja/Jigsmith/internal/actions"
	"github.com/momja/Jigsmith/internal/actionworker"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// ActionRunner is synchronous. Only Core has authority to persist a change.
type ActionRunner interface {
	Run(context.Context, actionworker.Invocation) (json.RawMessage, error)
}

type actionRequest struct {
	Name        string          `json:"name"`
	Arguments   json.RawMessage `json:"arguments"`
	OperationID string          `json:"operation_id"`
	Version     string          `json:"version"`
	Revision    *int64          `json:"revision"`
}

var operationIDPattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,96}$`)

func actionFailure(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]any{"code": code, "error": message, "committed": false})
}

func actionError(w http.ResponseWriter, r *http.Request, err error) {
	var conflict *store.ActionConflict
	var refusal actionworker.Refusal
	switch {
	case errors.As(err, &conflict):
		writeJSON(w, http.StatusConflict, map[string]any{"code": "state_conflict", "error": err.Error(), "committed": false, "expected_revision": conflict.Expected, "current_revision": conflict.Current})
	case errors.Is(err, store.ErrOperationReused):
		actionFailure(w, 409, "operation_reused", err.Error())
	case errors.Is(err, store.ErrVersionChanged), errors.Is(err, store.ErrSourceChanged), errors.Is(err, store.ErrApprovalChanged):
		actionFailure(w, 409, "version_changed", err.Error())
	case errors.Is(err, store.ErrNotFound):
		actionFailure(w, 404, "not_found", messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
	case errors.Is(err, store.ErrActionApproval):
		actionFailure(w, 403, "approval_required", err.Error())
	case errors.Is(err, actions.ErrInvalid):
		actionFailure(w, 422, "invalid_manifest", err.Error())
	case errors.As(err, &refusal):
		actionFailure(w, 422, "action_rejected", err.Error())
	default:
		slog.ErrorContext(r.Context(), "artifact action", slog.String("err", err.Error()))
		writeError(w, 500, messages.Text(requestLocale(r), "server.api.actions.unconfirmed"))
	}
}

// Resolve grants just as on the state routes. An incoming share authorizes
// the viewer's UI, never that viewer's agent.
func (ro *Router) actionDocument(w http.ResponseWriter, r *http.Request) (*actions.Manifest, store.ActionTarget, bool) {
	w.Header().Set("Cache-Control", "no-store")
	t := store.ActionTarget{ArtifactID: urlParamID(r, "artifactID"), Viewer: stateViewer(r)}
	var a *store.Artifact
	var err error
	if g := agentGrantFromCtx(r.Context()); g != nil {
		scope := g.Scope()
		switch {
		case scope.Document != "":
			actionFailure(w, http.StatusForbidden, "not_allowed", messages.Text(requestLocale(r), "server.api.actions.backgroundSession"))
			return nil, t, false
		case scope.Library:
			var ok bool
			t.GrantID, ok = strings.CutPrefix(g.SessionID(), "grant:")
			if !ok || t.GrantID == "" {
				actionError(w, r, store.ErrActionApproval)
				return nil, t, false
			}
		default:
			t.Modify = true
		}
		a, err = ro.cfg.Store.GetArtifact(r.Context(), int64(t.Viewer), t.ArtifactID)
	} else if r.Method == http.MethodPut {
		a, err = ro.cfg.Store.GetArtifact(r.Context(), int64(t.Viewer), t.ArtifactID)
	} else {
		a, err = ro.cfg.Store.GetArtifactReadableBy(r.Context(), t.Viewer, t.ArtifactID)
	}
	if err == nil && a == nil {
		err = store.ErrNotFound
	}
	if err != nil {
		actionError(w, r, err)
		return nil, t, false
	}
	if channel := r.Header.Get("X-Jigsmith-State-Channel"); channel != "" {
		if !ro.artifactChannelMatches(r, a.ID, channel) || r.Header.Get("X-Jigsmith-Version") != strconv.Itoa(a.VersionSeq) {
			actionError(w, r, store.ErrVersionChanged)
			return nil, t, false
		}
		if !ro.requireRelayPolicy(w, r, a) {
			return nil, t, false
		}
		// Keep the principal the open page was authorized for through
		// discovery, execution and the final transaction.
		t.FramePrincipal = a.StatePrincipal(t.Viewer)
	}
	t.Version = a.VersionSeq
	t.SourceRevision = a.SourceRevision
	blob, err := ro.cfg.Blob.Get(r.Context(), a.SourceBlobID)
	if err != nil {
		actionError(w, r, err)
		return nil, t, false
	}
	defer blob.Close()
	m, err := actions.Read(blob)
	if err != nil {
		actionError(w, r, err)
		return nil, t, false
	}
	if m != nil {
		t.Key = m.Key
	}
	return m, t, true
}

func (ro *Router) listActions(w http.ResponseWriter, r *http.Request) {
	m, t, ok := ro.actionDocument(w, r)
	if !ok {
		return
	}
	available := map[string]actions.Definition{}
	out := map[string]any{"actions": available, "status": "legacy", "hosted": ro.cfg.Actions != nil}
	if m != nil {
		for name, d := range m.Actions {
			if agentGrantFromCtx(r.Context()) == nil || d.Agents {
				available[name] = d
			}
		}
		snapshot, err := ro.stateStore.ReadAction(r.Context(), t, "")
		switch {
		case err != nil && !errors.Is(err, store.ErrActionApproval):
			actionError(w, r, err)
			return
		case ro.cfg.Actions == nil:
			out["status"] = "disabled"
		case err != nil:
			out["status"] = "approval_required"
		default:
			out["status"] = "ready"
			out["version"] = snapshot.Version
			out["revision"] = snapshot.Revision
			out["operation_id"] = uuid.NewString()
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// Only a person reviewing the saved HTML may approve new rules. A policy
// generation prevents an old edit page from overwriting a newer decision.
func (ro *Router) approveActions(w http.ResponseWriter, r *http.Request) {
	if ro.cfg.Actions == nil {
		http.NotFound(w, r)
		return
	}
	var req struct {
		SourceRevision string   `json:"source_revision"`
		Approval       string   `json:"approval"`
		Modify         bool     `json:"modify"`
		Grants         []string `json:"grants"`
		Suspend        bool     `json:"suspend"`
	}
	if !decodeStrictJSON(w, r, &req) {
		return
	}
	policy := store.ActionPolicy{Approval: req.Approval}
	if !req.Suspend {
		m, _, ok := ro.actionDocument(w, r)
		if !ok {
			return
		}
		if m == nil {
			actionError(w, r, actions.ErrInvalid)
			return
		}
		policy.SourceRevision = req.SourceRevision
		policy.Modify = req.Modify
		policy.Grants = req.Grants
	}
	err := ro.stateStore.SetActionPolicy(r.Context(), ownerIDFromCtx(r.Context()), urlParamID(r, "artifactID"), req.SourceRevision, policy)
	if err != nil {
		actionError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// There is one shared worker. Queue small request bodies before loading
// source or state, and keep only one document in flight through commit.
type actionQueue struct {
	admitted chan struct{}
	active   chan struct{}
}

func newActionQueue(limit int) actionQueue {
	return actionQueue{admitted: make(chan struct{}, limit), active: make(chan struct{}, 1)}
}

func (q actionQueue) enter(ctx context.Context) (release func(), ok bool) {
	select {
	case q.admitted <- struct{}{}:
	default:
		return nil, false
	}
	wait, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	select {
	case q.active <- struct{}{}:
		return func() {
			<-q.active
			<-q.admitted
		}, true
	case <-wait.Done():
		<-q.admitted
		return nil, false
	}
}

func (ro *Router) callAction(w http.ResponseWriter, r *http.Request) {
	if ro.cfg.Actions == nil {
		actionFailure(w, 503, "disabled", messages.Text(requestLocale(r), "server.api.actions.disabled"))
		return
	}
	payload, ok := readRequestBody(w, r)
	if !ok {
		return
	}
	release, ok := ro.actionQueue.enter(r.Context())
	if !ok {
		actionFailure(w, http.StatusServiceUnavailable, "busy", messages.Text(requestLocale(r), "server.api.actions.busy"))
		return
	}
	defer release()
	var req actionRequest
	if jsonv2.Unmarshal(payload, &req, jsonv2.RejectUnknownMembers(true)) != nil || req.Revision == nil || *req.Revision < 0 || req.Version == "" || !operationIDPattern.MatchString(req.OperationID) {
		actionFailure(w, 400, "invalid_request", messages.Text(requestLocale(r), "server.api.actions.invalidRequest"))
		return
	}
	m, t, ok := ro.actionDocument(w, r)
	if !ok {
		return
	}
	if m == nil {
		actionFailure(w, 400, "no_actions", messages.Text(requestLocale(r), "server.api.actions.noActions"))
		return
	}
	def, ok := m.Actions[req.Name]
	grant := agentGrantFromCtx(r.Context())
	if !ok || (grant != nil && !def.Agents) {
		actionFailure(w, 403, "not_allowed", messages.Text(requestLocale(r), "server.api.actions.notAllowed"))
		return
	}
	// Bind a retry to the same viewer, credential, action and inputs. Include
	// the expected revision so a new decision cannot reuse a stale operation.
	var args map[string]json.RawMessage
	if jsonv2.Unmarshal(req.Arguments, &args) != nil || args == nil {
		actionFailure(w, 400, "invalid_request", messages.Text(requestLocale(r), "server.api.actions.invalidArguments"))
		return
	}
	identity, _ := json.Marshal([]any{t.Viewer, t.Modify, t.GrantID, req.Version, *req.Revision, req.Name, args})
	c := store.ActionCommit{Version: req.Version, Revision: *req.Revision, OperationID: req.OperationID, Fingerprint: fmt.Sprintf("%x", sha256.Sum256(identity))}
	snapshot, err := ro.stateStore.ReadAction(r.Context(), t, req.OperationID)
	if err == nil {
		err = snapshot.Check(c)
	}
	if err != nil {
		actionError(w, r, err)
		return
	}
	if snapshot.Receipt != nil {
		writeActionReceipt(w, req.OperationID, *snapshot.Receipt)
		return
	}
	change, err := m.Prepare(req.Name, req.Arguments, snapshot.Value, uuid.NewString())
	if err != nil {
		actionFailure(w, 422, "invalid_input", err.Error())
		return
	}
	proposal, err := ro.cfg.Actions.Run(r.Context(), change.Input)
	if err != nil {
		actionError(w, r, err)
		return
	}
	c.RecordID = change.Input.Context.ID
	c.Value, err = change.Apply(proposal)
	if err != nil {
		actionFailure(w, 422, "invalid_effect", err.Error())
		return
	}
	if t.Modify && ro.resolveAgentGrant(grant.Token()) != grant {
		actionFailure(w, 403, "revoked", messages.Text(requestLocale(r), "server.api.actions.modifyEnded"))
		return
	}
	unlock, allowed := ro.lockStateFramePolicy(w, r, t.ArtifactID)
	if !allowed {
		return
	}
	defer unlock()
	result, err := ro.stateStore.CommitAction(r.Context(), t, c)
	if err != nil {
		actionError(w, r, err)
		return
	}
	writeActionReceipt(w, req.OperationID, result)
}

func writeActionReceipt(w http.ResponseWriter, id string, receipt store.ActionReceipt) {
	writeJSON(w, 200, map[string]any{"committed": true, "operation_id": id, "record_id": receipt.RecordID, "revision": receipt.Revision})
}

// A protected artifact must never fall back to local saves, including when
// an operator has temporarily turned the worker off.
func (ro *Router) useActions(ctx context.Context, owner int64, id string) bool {
	if ro.cfg.Actions != nil {
		return true
	}
	policy, err := ro.stateStore.GetActionPolicy(ctx, owner, id)
	return err != nil || policy.Approval != ""
}
