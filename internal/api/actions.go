package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"sync"

	"github.com/momja/Exhibit/internal/artifactactions"
	"github.com/momja/Exhibit/internal/rendertoken"
	"github.com/momja/Exhibit/internal/store"
)

// Artifact actions (Exh-vgx4): the changes an artifact's own code defines for
// its data, run on request so an agent changes saved data the way the tool's
// buttons do rather than by writing keys. The artifact runs in the operator's
// headless browser (artifactactions.Runner); these handlers decide who may
// ask, whose state the run sees, and write back what it changed through the
// same store calls as PUT/DELETE …/state.

// ActionRunner runs artifacts' actions. *artifactactions.Runner is the real
// one; a test supplies its own.
type ActionRunner interface {
	List(ctx context.Context, pageURL string) ([]artifactactions.Action, error)
	Call(ctx context.Context, pageURL, name string, args json.RawMessage) (*artifactactions.Result, error)
}

// actionNamePattern matches the runtime's own rule, so a malformed name is
// refused before a browser is opened for it.
var actionNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// maxActionChanges bounds how many keys one run may write. A tool's change to
// its data touches a handful of keys; a run touching hundreds is a bug in it.
const maxActionChanges = 256

// actionsState is the Router's process-local bookkeeping for actions.
type actionsState struct {
	once   sync.Once
	runner ActionRunner
	// locks serialize runs on one artifact. Each run reads the state inlined
	// into its document and writes back what changed, so two concurrent runs
	// would each start from the same snapshot and the second would undo the
	// first (two "add a run" calls, one run logged).
	locks [64]sync.Mutex
	// lists caches each source's action list, keyed by artifact and body
	// blob: what an artifact defines depends on its code, and loading a page
	// to ask costs a browser round trip.
	mu    sync.Mutex
	lists map[string][]artifactactions.Action
}

const maxCachedActionLists = 256

func (ro *Router) actionRunner() ActionRunner {
	ro.actions.once.Do(func() {
		if ro.cfg.ActionRunner != nil {
			ro.actions.runner = ro.cfg.ActionRunner
			return
		}
		if ro.cfg.Chromium == nil {
			return
		}
		runner, err := artifactactions.NewRunner(ro.cfg.Chromium, ro.cfg.RenderOrigin)
		if err != nil {
			slog.Error("artifact actions are unavailable", slog.String("err", err.Error()))
			return
		}
		ro.actions.runner = runner
	})
	return ro.actions.runner
}

func (ro *Router) lockActions(artifactID string) func() {
	h := fnv.New32a()
	_, _ = h.Write([]byte(artifactID))
	l := &ro.actions.locks[h.Sum32()%uint32(len(ro.actions.locks))]
	l.Lock()
	return l.Unlock
}

// actionArtifact resolves the artifact the way the state routes do
// (artifactExists): an agent only on its owner's artifacts, a person on any
// they may read, since an action is a state write and grantees write state.
func (ro *Router) actionArtifact(w http.ResponseWriter, r *http.Request, artifactID string) *store.Artifact {
	var a *store.Artifact
	var err error
	if agentGrantFromCtx(r.Context()) != nil {
		a, err = ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), artifactID)
	} else {
		a, err = ro.cfg.Store.GetArtifactReadableBy(r.Context(), stateViewer(r), artifactID)
	}
	if err != nil {
		serverError(w, r, "action artifact lookup", err)
		return nil
	}
	if a == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return nil
	}
	return a
}

// actionPageURL is a top-level render of the artifact for the caller: the
// owner's authority to read it, the caller's rows inlined. Top-level matters:
// there the storage shim keeps writes in the page (no host frame to post
// them to), so nothing the run does is persisted except what the handler
// below writes back.
func (ro *Router) actionPageURL(r *http.Request, a *store.Artifact) string {
	viewer := ownerIDFromCtx(r.Context())
	return ro.cfg.RenderOrigin + "/a/" + url.PathEscape(a.ID) + "?" + rendertoken.Param + "=" +
		url.QueryEscape(ro.tokens.MintViewer(a.ID, a.OwnerID, viewer))
}

func actionsUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusServiceUnavailable, map[string]string{
		"error": "this Exhibit instance cannot run artifact actions: it has no headless browser (CHROMIUM_CDP_URL)",
		"code":  "actions_unavailable",
	})
}

func (ro *Router) listActions(w http.ResponseWriter, r *http.Request) {
	artifactID := urlParamID(r, "artifactID")
	a := ro.actionArtifact(w, r, artifactID)
	if a == nil {
		return
	}
	runner := ro.actionRunner()
	if runner == nil {
		actionsUnavailable(w)
		return
	}
	cacheKey := a.ID + "\x00" + a.SourceBlobID
	ro.actions.mu.Lock()
	actions, cached := ro.actions.lists[cacheKey]
	ro.actions.mu.Unlock()
	if !cached {
		var err error
		actions, err = runner.List(r.Context(), ro.actionPageURL(r, a))
		if err != nil {
			actionRunFailed(w, r, "list actions", err)
			return
		}
		ro.actions.mu.Lock()
		if ro.actions.lists == nil || len(ro.actions.lists) >= maxCachedActionLists {
			ro.actions.lists = map[string][]artifactactions.Action{}
		}
		ro.actions.lists[cacheKey] = actions
		ro.actions.mu.Unlock()
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"actions": actions})
}

type callActionRequest struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type callActionResponse struct {
	Result      json.RawMessage `json:"result"`
	ChangedKeys []string        `json:"changed_keys"`
}

func (ro *Router) callAction(w http.ResponseWriter, r *http.Request) {
	artifactID := urlParamID(r, "artifactID")
	var req callActionRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !actionNamePattern.MatchString(req.Name) {
		writeError(w, http.StatusBadRequest, "name must be an action name from GET …/actions")
		return
	}
	if len(req.Args) > 0 && string(req.Args) != "null" {
		var probe map[string]json.RawMessage
		if json.Unmarshal(req.Args, &probe) != nil {
			writeError(w, http.StatusBadRequest, "args must be a JSON object")
			return
		}
	} else {
		req.Args = json.RawMessage("{}")
	}
	a := ro.actionArtifact(w, r, artifactID)
	if a == nil {
		return
	}
	runner := ro.actionRunner()
	if runner == nil {
		actionsUnavailable(w)
		return
	}

	defer ro.lockActions(a.ID)()
	res, err := runner.Call(r.Context(), ro.actionPageURL(r, a), req.Name, req.Args)
	if err != nil {
		actionRunFailed(w, r, "call action", err)
		return
	}
	if len(res.Changes) > maxActionChanges {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": fmt.Sprintf("the action changed %d keys, more than the %d one call may write; nothing was saved", len(res.Changes), maxActionChanges),
			"code":  "too_many_changes",
		})
		return
	}
	keys := make([]string, 0, len(res.Changes))
	for k := range res.Changes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	viewer := stateViewer(r)
	for i, k := range keys {
		var err error
		if v := res.Changes[k]; v == nil {
			err = ro.stateStore.DeleteStateAsViewer(r.Context(), viewer, a.ID, k)
		} else {
			err = ro.stateStore.SetStateAsViewer(r.Context(), viewer, a.ID, k, *v)
		}
		if err != nil {
			slog.ErrorContext(r.Context(), "action state write failed",
				slog.String("artifact_id", a.ID), slog.String("action", req.Name),
				slog.Int("written", i), slog.Int("changes", len(keys)), slog.String("err", err.Error()))
			writeArtifactError(w, r, "call action", err)
			return
		}
	}
	slog.InfoContext(r.Context(), "artifact action run",
		slog.String("artifact_id", a.ID), slog.String("action", req.Name), slog.Int("changed_keys", len(keys)))
	result := res.Result
	if len(result) == 0 {
		result = json.RawMessage("null")
	}
	writeJSON(w, http.StatusOK, callActionResponse{Result: result, ChangedKeys: keys})
}

// actionRunFailed reports a run that did not complete. The artifact's own
// refusal is a 422 carrying its message, which the caller passes on to whoever
// asked; anything else is the runner's failure and is logged, not echoed.
func actionRunFailed(w http.ResponseWriter, r *http.Request, op string, err error) {
	var refusal *artifactactions.Error
	switch {
	case errors.As(err, &refusal):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": refusal.Message, "code": refusal.Code})
	case errors.Is(err, artifactactions.ErrNoRuntime):
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": "the artifact could not be loaded to run its actions; artifacts using connected accounts run only in Exhibit's preview",
			"code":  "artifact_unavailable",
		})
	default:
		slog.ErrorContext(r.Context(), op, slog.String("err", err.Error()))
		writeJSON(w, http.StatusBadGateway, map[string]string{
			"error": "the artifact could not be run; nothing was saved",
			"code":  "runner_failed",
		})
	}
}
