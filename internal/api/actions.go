package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/momja/Exhibit/internal/actionproc"
	"github.com/momja/Exhibit/internal/actionworker"
	"github.com/momja/Exhibit/internal/portableactions"
	"github.com/momja/Exhibit/internal/store"
)

// Artifact actions on the agent surface (mct-ioe4).
//
// A portable artifact declares the changes its saved data accepts. Each
// declaration carries a version, an argument schema and a handler that lives in
// the artifact's own script. A person's form and an agent both run that handler,
// so an agent changes saved data the way the tool does — through the tool's own
// rules — instead of matching its storage format by hand.
//
// These two routes are that surface. Discovery reads the manifest and executes
// nothing. A call first asks whether the command already committed, and only if
// it did not runs the handler in internal/actionworker, which has no browser, no
// DOM and no network, and commits only the state the handler returned, at the
// revision it read, through the same store transaction a browser commit uses.
// Everything the handler's outcome depends on — the state, the source pin, the
// operation receipt — is decided by that commit, so "it said it worked" and "it
// is saved" cannot come apart. The receipt is what a *retry* is answered from:
// the command that landed is reported with the revision and result it produced
// then, rather than re-run against whatever the artifact has become since.
//
// Raw state writes stay outside this interface on portable artifacts: the store
// refuses an unconditional write there (ErrPortableCommitRequired), which is why
// an agent cannot sidestep a declared action by writing its storage key.

// ActionRunner executes one portable action handler. *actionworker.Runner is
// the production implementation; the interface exists so route tests can drive
// every outcome without compiling a JavaScript engine. A nil error with
// Outcome.Failure set is a decision about the invocation; a non-nil error means
// the runner could not decide.
type ActionRunner interface {
	Run(ctx context.Context, request actionworker.Request) (actionworker.Outcome, error)
}

// actionNamePattern is the format's action id grammar (portable-format §2.2).
// Checking it here keeps a malformed name from reaching the worker at all.
var actionNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// actionOperationIDPattern is what the store and the worker accept as an
// operation id: a bounded, printable token. It is persisted and compared, never
// parsed, so the grammar is deliberately broad.
var actionOperationIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,200}$`)

// actionDateLayout is the only date shape the format accepts, and the shape
// ctx.today/ctx.date carry into a handler.
const actionDateLayout = "2006-01-02"

// actionRunner returns the process's action runner, which executes handlers in
// worker processes outside Core (internal/actionproc). Construction is cheap —
// the pool starts on the first Run and the engine compiles once per worker — so
// an instance that never invokes an action pays nothing.
func (ro *Router) actionRunner() ActionRunner {
	ro.actionRunnerOnce.Do(func() {
		if ro.cfg.ActionRunner != nil {
			ro.actionRunnerImpl = ro.cfg.ActionRunner
			return
		}
		ro.actionRunnerImpl = actionproc.NewRunner(actionproc.Config{})
	})
	return ro.actionRunnerImpl
}

// actionArtifact authorizes the caller and returns the artifact the routes act
// on. It is the state routes' rule, not a new one: an agent principal must own
// the artifact (a library grant does not spend incoming shares), and a person
// may act on any artifact they can read, because an action is a state write and
// grantees already write state. An artifact the caller cannot reach is 404, the
// same answer a missing id gets.
func (ro *Router) actionArtifact(w http.ResponseWriter, r *http.Request, op string) (*store.Artifact, bool) {
	artifactID := urlParamID(r, "artifactID")
	var a *store.Artifact
	var err error
	if agentGrantFromCtx(r.Context()) != nil {
		a, err = ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), artifactID)
	} else {
		a, err = ro.cfg.Store.GetArtifactReadableBy(r.Context(), stateViewer(r), artifactID)
	}
	if err != nil {
		serverError(w, r, op+" artifact lookup", err)
		return nil, false
	}
	if a == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return nil, false
	}
	return a, true
}

// actionDeclarationView is one action as a discovery caller needs it: what it
// does, which version this is, whether a repeat is safe, and the schema its
// arguments and result are checked against.
type actionDeclarationView struct {
	Name        string      `json:"name"`
	Title       string      `json:"title"`
	Description string      `json:"description"`
	Version     int         `json:"version"`
	Retry       string      `json:"retry"`
	Input       *schemaView `json:"input,omitempty"`
	Result      *schemaView `json:"result,omitempty"`
}

// schemaView is the format's schema subset in the JSON Schema spelling an agent
// already reads (portable-format §3.2). The parsed form is Go structs so the
// server can validate; this is its wire shape.
type schemaView struct {
	Type                 string                 `json:"type,omitempty"`
	Properties           map[string]*schemaView `json:"properties,omitempty"`
	Required             []string               `json:"required,omitempty"`
	AdditionalProperties bool                   `json:"additionalProperties"`
	Items                *schemaView            `json:"items,omitempty"`
	Default              json.RawMessage        `json:"default,omitempty"`
	Enum                 []json.RawMessage      `json:"enum,omitempty"`
	Minimum              *float64               `json:"minimum,omitempty"`
	Maximum              *float64               `json:"maximum,omitempty"`
	MinLength            *int                   `json:"minLength,omitempty"`
	MaxLength            *int                   `json:"maxLength,omitempty"`
	Pattern              string                 `json:"pattern,omitempty"`
	Description          string                 `json:"description,omitempty"`
}

func schemaViewOf(s *portableactions.Schema) *schemaView {
	if s == nil {
		return nil
	}
	view := &schemaView{
		Type:                 s.Type,
		Required:             s.Required,
		AdditionalProperties: s.AdditionalProperties,
		Items:                schemaViewOf(s.Items),
		Default:              s.Default,
		Enum:                 s.Enum,
		Minimum:              s.Minimum,
		Maximum:              s.Maximum,
		MinLength:            s.MinLength,
		MaxLength:            s.MaxLength,
		Pattern:              s.Pattern,
		Description:          s.Description,
	}
	if len(s.Properties) > 0 {
		view.Properties = make(map[string]*schemaView, len(s.Properties))
		for name, prop := range s.Properties {
			view.Properties[name] = schemaViewOf(prop)
		}
	}
	return view
}

// actionListView is the discovery answer. Actions are ordered by id and only
// exposed ones are listed: an action declared `exposed: false` is browser-only
// (an import, a maintenance action) and is not an agent surface.
type actionListView struct {
	ArtifactID     string                  `json:"artifact_id"`
	Protocol       int                     `json:"protocol"`
	SourceRevision string                  `json:"source_revision"`
	StateKey       string                  `json:"state_key,omitempty"`
	Actions        []actionDeclarationView `json:"actions"`
}

type actionCallRequest struct {
	Name string `json:"name"`
	// Args is the action's arguments. Omitted or null means none.
	Args json.RawMessage `json:"args"`
	// OperationID is the command's stable identity. A caller that omits it gets
	// a generated one back, and re-sending with that id makes a lost
	// acknowledgement a no-op instead of a second change.
	OperationID string `json:"operation_id"`
	// Date is the effective date for this command (YYYY-MM-DD). Empty falls back
	// to an explicit args.date, then Today.
	Date string `json:"date"`
	// Today is the caller's local date at admission. Empty uses the server's
	// local date. Resolved once, so a retry cannot move a run to another day.
	Today string `json:"today"`
	// Version pins the declaration version this command was built for. Zero
	// means "whatever this artifact declares now"; a caller that listed the
	// actions and chose one can name the version it read, and a declaration that
	// has moved on since is then refused instead of run under the new rules.
	// Either way the command's identity records what the caller sent, so a retry
	// is answered from the receipt rather than from today's manifest.
	Version int `json:"version"`
}

// actionCallView is the result of one invocation, reported only after the
// commit landed. Revision is the one to hold for the next read or commit;
// OperationID is the retry key a caller keeps if the outcome becomes uncertain;
// Result is the action's own answer — on a replay, the answer the original
// commit recorded.
type actionCallView struct {
	ArtifactID string `json:"artifact_id"`
	Action     string `json:"action"`
	// ActionVersion is the version this call ran or pinned. A replay answered
	// from a receipt alone cannot know which version the original ran — the
	// receipt keeps the command's identity, not the source it resolved — so it
	// is absent rather than naming today's declaration, which may be another.
	ActionVersion int             `json:"action_version,omitempty"`
	OperationID   string          `json:"operation_id"`
	Revision      string          `json:"revision"`
	Replayed      bool            `json:"replayed"`
	Retired       bool            `json:"retired"`
	Result        json.RawMessage `json:"result"`
}

// actionCommand is the immutable identity of one action command: what the caller
// asked for, before the state was read or a handler ran. Two sends of the same
// command share it, and a different argument, day or pinned version does not.
//
// Every field is the caller's own request and nothing resolved from the
// artifact, so a source edit, a version bump in the manifest, a state another
// command deleted and a later run by somebody else all leave the identity
// alone. That is what makes it usable as the thing a retry and a race are keyed
// by: the state a command produced is its effect, not what it asked for, and a
// command answered from the state it left behind is a different command
// (mct-ioe4).
//
// Date and Today are recorded only when the caller named them. An omitted Today
// is resolved by the server at admission and differs for a retry that arrives
// after midnight; including it would turn that retry into a reused id even
// though the command landed the day it was sent.
type actionCommand struct {
	Name    string          `json:"name"`
	Version int             `json:"version,omitempty"`
	Args    json.RawMessage `json:"args"`
	Date    string          `json:"date,omitempty"`
	Today   string          `json:"today,omitempty"`
}

// token is the command's identity: a hash of its canonical form, which is what
// the receipt stores and compares. It is opaque everywhere but here — recorded
// by the commit, compared by the receipt read, never parsed.
func (c actionCommand) token() string {
	payload, err := json.Marshal(c)
	if err != nil {
		// Every field is a string or an already-canonical JSON document, so
		// Marshal cannot fail. A token that matches nothing is the safe reading
		// of a bug here; one that matched everything would answer a command with
		// another command's result.
		return "sha256:unhashable-command"
	}
	sum := sha256.Sum256(append([]byte("exhibit-portable-command-v1\x00"), payload...))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// actionAnswer is what a caller is told about one command: where it sits, what
// it decided, and whether this request is the one that applied it. Both answers
// a call can reach — the commit it just made, and the receipt of a commit that
// happened earlier — are reported through this one shape.
type actionAnswer struct {
	artifactID  string
	actionName  string
	version     int // 0 when the answer comes from a receipt that did not pin one
	operationID string
	revision    string
	result      json.RawMessage
	replayed    bool
	retired     bool
}

// listArtifactActions answers what the artifact declares, without running any
// of it. A legacy artifact has no manifest and answers with an empty list,
// which is how an agent learns that this artifact offers no actions rather
// than being told the surface is broken.
func (ro *Router) listArtifactActions(w http.ResponseWriter, r *http.Request) {
	a, ok := ro.actionArtifact(w, r, "list artifact actions")
	if !ok {
		return
	}
	source, err := ro.readBlobString(r.Context(), a.SourceBlobID)
	if err != nil {
		serverError(w, r, "read action source", err)
		return
	}
	// A manifest that cannot be read is refused rather than reported as "no
	// actions": the two are different problems, and silently hiding a broken
	// declaration would let an agent conclude the artifact is stateless.
	manifest, found, err := portableactions.Parse(source)
	if err != nil {
		writeActionRefusal(w, http.StatusUnprocessableEntity, actionworker.CodeArtifactUnusable,
			"this artifact's portable manifest cannot be read, so it offers no actions", "")
		return
	}
	view := actionListView{
		ArtifactID:     a.ID,
		Protocol:       a.PortableProtocol,
		SourceRevision: store.ContentRevision(a.SourceBlobID),
		Actions:        []actionDeclarationView{},
	}
	if found {
		view.StateKey = manifest.State.Key
		view.Actions = exposedActionViews(manifest)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, view)
}

func exposedActionViews(m *portableactions.Manifest) []actionDeclarationView {
	ids := make([]string, 0, len(m.Actions))
	for id, action := range m.Actions {
		if action.Exposed {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	views := make([]actionDeclarationView, 0, len(ids))
	for _, id := range ids {
		action := m.Actions[id]
		views = append(views, actionDeclarationView{
			Name:        action.ID,
			Title:       action.Title,
			Description: action.Description,
			Version:     action.Version,
			Retry:       action.Retry,
			Input:       schemaViewOf(action.Input),
			Result:      schemaViewOf(action.Result),
		})
	}
	return views
}

// callArtifactAction runs one declared action and commits its effect, or answers
// it from the receipt its first attempt left behind.
//
// The order is the contract: authorize, ask whether this command already
// committed, and only if it did not, read the source and the state its handler
// applies to, invoke the handler outside this process, then commit the complete
// state it returned at the revision that was read, pinned to the source and
// identified by the command. Nothing is written before the handler succeeds, the
// response is written only after the commit returns — so a 200 means "saved",
// never "probably saved" — and a retry never runs the handler at all.
//
// The receipt comes first because a re-run cannot answer a retry: it reads the
// state as it is *now* (another command's, or none), resolves the handler out of
// the source as it is now (edited, or gone), and can refuse or decide something
// else entirely. The command landed once; the receipt says what it decided, and
// only the receipt can (mct-ioe4).
func (ro *Router) callArtifactAction(w http.ResponseWriter, r *http.Request) {
	var req actionCallRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if !actionNamePattern.MatchString(req.Name) {
		writeActionRefusal(w, http.StatusBadRequest, actionworker.CodeInvalidArgs,
			"name must be an action name from GET …/actions", "name")
		return
	}
	args, problem := canonicalActionArgs(req.Args)
	if problem != "" {
		writeActionRefusal(w, http.StatusBadRequest, actionworker.CodeInvalidArgs, problem, "args")
		return
	}
	if req.OperationID == "" {
		req.OperationID = "op-" + uuid.NewString()
	} else if !actionOperationIDPattern.MatchString(req.OperationID) {
		writeActionRefusal(w, http.StatusBadRequest, actionworker.CodeInvalidArgs,
			"operation_id must be at most 200 printable characters", "operation_id")
		return
	}
	if req.Today != "" {
		if _, err := time.Parse(actionDateLayout, req.Today); err != nil {
			writeActionRefusal(w, http.StatusBadRequest, actionworker.CodeInvalidArgs,
				"today must be a date (YYYY-MM-DD)", "today")
			return
		}
	}
	if req.Date != "" {
		if _, err := time.Parse(actionDateLayout, req.Date); err != nil {
			writeActionRefusal(w, http.StatusBadRequest, actionworker.CodeInvalidArgs,
				"date must be a date (YYYY-MM-DD)", "date")
			return
		}
	}
	if req.Version < 0 {
		writeActionRefusal(w, http.StatusBadRequest, actionworker.CodeInvalidArgs,
			"version must be the declaration version to pin (1 or more)", "version")
		return
	}

	a, ok := ro.actionArtifact(w, r, "call artifact action")
	if !ok {
		return
	}

	// The command's identity, fixed before anything is read: it names only what
	// the caller sent, so it survives every change the artifact can undergo after
	// the command lands. Everything below either answers it from a receipt or
	// commits under exactly this token.
	command := actionCommand{Name: req.Name, Version: req.Version, Args: args, Date: req.Date, Today: req.Today}
	if req.Today == "" {
		// Resolved after the identity is fixed, so a retry cannot become another
		// command by crossing midnight.
		req.Today = time.Now().Format(actionDateLayout)
	}

	// A command that already landed is answered here, before its source is read
	// or its handler resolved: neither can change what it decided.
	receipt, err := ro.stateStore.ReadPortableOperation(r.Context(), stateViewer(r), a.ID, req.OperationID)
	if err != nil {
		writePortableStateError(w, r, "read action receipt", err)
		return
	}
	if receipt != nil {
		writeActionReplay(w, r, a.ID, req, command, receipt)
		return
	}

	// The protocol gate is the store's rule, checked here first so a legacy
	// artifact is refused before its code is loaded. A legacy client still
	// rewrites state unconditionally, so there is nothing an action could be
	// safe against.
	if !store.PortableActionsEnabled(a.PortableProtocol) {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "this artifact does not accept portable actions; its saved data changes only " +
				"through its own UI, and an agent cannot write it",
			"code": "artifact_not_portable",
		})
		return
	}

	source, err := ro.readBlobString(r.Context(), a.SourceBlobID)
	if err != nil {
		serverError(w, r, "read action source", err)
		return
	}
	sourceRevision := store.ContentRevision(a.SourceBlobID)
	manifest, found, err := portableactions.Parse(source)
	if err != nil || !found {
		writeActionRefusal(w, http.StatusUnprocessableEntity, actionworker.CodeArtifactUnusable,
			"this artifact declares no readable portable actions, so none can be called", "")
		return
	}
	action, declared := manifest.Actions[req.Name]
	if !declared {
		writeActionRefusal(w, http.StatusUnprocessableEntity, actionworker.CodeUnknownAction,
			fmt.Sprintf("this artifact has no action named %q", req.Name), "name")
		return
	}
	if !action.Exposed {
		writeActionRefusal(w, http.StatusUnprocessableEntity, actionworker.CodeNotExposed,
			"that action is browser-only and is not available to agents", "name")
		return
	}
	if req.Version != 0 && req.Version != action.Version {
		// A caller that named the version it read is asking for *that* rule set.
		// Running the newer one would change what its arguments mean.
		writeJSON(w, http.StatusConflict, map[string]string{
			"code": "action_version_changed",
			"error": fmt.Sprintf("this artifact now declares version %d of %q, not the %d you pinned; "+
				"nothing was saved", action.Version, req.Name, req.Version),
		})
		return
	}

	// One read of the revision and the rows the handler applies to: the commit
	// below is conditional on exactly this revision, so a concurrent writer —
	// another agent, a browser tab, an import — makes it conflict instead of
	// disappearing under the newer state.
	state, err := ro.stateStore.ReadPortableState(r.Context(), stateViewer(r), a.ID)
	if err != nil {
		writePortableStateError(w, r, "read state for action", err)
		return
	}
	if state.SourceRevision != "" && state.SourceRevision != sourceRevision {
		// The body moved between resolving it and reading the state. The
		// commit's source pin would refuse it; refusing before running an
		// outdated handler is the same answer, reached without side effects.
		writeJSON(w, http.StatusConflict, map[string]string{
			"code": "source_conflict", "error": store.ErrSourceChanged.Error(), "resource": "source",
		})
		return
	}

	outcome, err := ro.actionRunner().Run(r.Context(), actionworker.Request{
		Source:        source,
		Action:        req.Name,
		ActionVersion: action.Version,
		Args:          args,
		State:         portableStateDocument(state.State[manifest.State.Key]),
		OperationID:   req.OperationID,
		Today:         req.Today,
		Date:          req.Date,
		ExposedOnly:   true,
	})
	if err != nil {
		// The runner could not decide — a cancelled request, a closed runner,
		// an engine bug. It is not the artifact's refusal, and nothing ran to
		// completion, so nothing is committed.
		serverError(w, r, "run artifact action", err)
		return
	}
	if outcome.Failure != nil {
		writeActionRefusal(w, http.StatusUnprocessableEntity, outcome.Failure.Code, outcome.Failure.Message, outcome.Failure.Field)
		return
	}
	// The store's own bounds, checked here so the refusal names the action's
	// output rather than a commit that was never valid. The worker already caps
	// what it returns; these are the smaller limits one saved value carries.
	if len(outcome.State) > store.MaxPortableStateValueBytes {
		writeActionRefusal(w, http.StatusUnprocessableEntity, actionworker.CodeResourceLimit,
			"the action returned more saved state than one artifact may hold; nothing was saved", "state")
		return
	}
	if len(outcome.Result) > store.MaxPortableOperationResultBytes {
		writeActionRefusal(w, http.StatusUnprocessableEntity, actionworker.CodeResourceLimit,
			"the action's result is too large to record; nothing was saved", "result")
		return
	}

	committed, err := ro.stateStore.CommitPortableState(r.Context(), stateViewer(r), a.ID, store.PortableStateCommit{
		ExpectedRevision: state.Revision,
		// The source the handler was resolved from, not whatever the row says
		// now: the store compares this inside the commit's transaction.
		ExpectedSourceRevision: sourceRevision,
		OperationID:            req.OperationID,
		ActionHash:             portableActionHash(source, action),
		// The command, not the state it produced: this is what a retry and a
		// racing duplicate are matched on, and it is the same token the receipt
		// read above compared.
		CommandFingerprint: command.token(),
		Set:                map[string]string{manifest.State.Key: string(outcome.State)},
		Result:             string(outcome.Result),
	})
	if err != nil {
		writePortableStateError(w, r, "commit artifact action", err)
		return
	}

	// Announced synchronously, inside the request: an open page refetches while
	// the agent is still composing its reply, which is the point of publishing
	// the committed revision rather than waiting for the turn to settle. A
	// duplicate delivery (the commit is also visible to the next snapshot) is
	// harmless — the page renders what it refetched.
	ro.publishStateCommit(r, a.ID, committed.Revision)

	// On a replay the handler did run to compute the commit — a duplicate of a
	// command that had not landed when this request asked — but the answer is the
	// one the original commit recorded: the caller lost that response once and
	// must not get a second, possibly different, decision. A replay whose receipt
	// has outlived the live window kept its identity but not its payload
	// (Retired), so there is no original left to report — null says so rather
	// than substituting a freshly computed one.
	result := json.RawMessage(committed.Result)
	if len(result) == 0 && !committed.Replayed {
		result = outcome.Result
	}
	writeActionAnswer(w, r, actionAnswer{
		artifactID:  a.ID,
		actionName:  req.Name,
		version:     actionVersionRan(req.Version, action.Version),
		operationID: req.OperationID,
		revision:    committed.Revision,
		result:      result,
		replayed:    committed.Replayed,
		retired:     committed.Retired,
	})
}

// writeActionReplay answers a command from the receipt its first attempt left
// behind, without reading the source, resolving the declaration, reading the
// state or running anything. What it reads instead is the only surviving record
// of what that command was and what it decided, which is why a retry answers the
// same way however the artifact has changed since. Nothing is published either:
// a replay writes no state, so there is no new revision for a page to fetch.
func writeActionReplay(w http.ResponseWriter, r *http.Request, artifactID string, req actionCallRequest, command actionCommand, receipt *store.PortableOperation) {
	if receipt.CommandFingerprint != command.token() {
		// The same id under a different command is a reused id, not a retry. The
		// message is the store's own text, so a commit reaching the same state
		// answers identically.
		writeJSON(w, http.StatusConflict, map[string]string{
			"code": "operation_reused", "error": store.ErrStateOperationReused.Error(),
		})
		return
	}
	writeActionAnswer(w, r, actionAnswer{
		artifactID: artifactID,
		actionName: req.Name,
		// Only a pinned version is known here; the receipt records the command's
		// identity, not the declaration it resolved against.
		version:     req.Version,
		operationID: req.OperationID,
		revision:    receipt.Revision,
		result:      json.RawMessage(receipt.Result),
		replayed:    true,
		retired:     receipt.Retired,
	})
}

// writeActionAnswer reports one command's outcome, and is the only place the
// answer's shape is assembled. A replay whose result is gone (Retired) answers
// null rather than inventing one.
func writeActionAnswer(w http.ResponseWriter, r *http.Request, answer actionAnswer) {
	result := answer.result
	if len(result) == 0 {
		result = json.RawMessage("null")
	}
	slog.InfoContext(r.Context(), "artifact action answered",
		slog.String("artifact_id", answer.artifactID),
		slog.String("action", answer.actionName),
		slog.Int("action_version", answer.version),
		slog.String("operation_id", answer.operationID),
		slog.String("revision", answer.revision),
		slog.Bool("replayed", answer.replayed),
		slog.Bool("retired", answer.retired),
	)
	writeJSON(w, http.StatusOK, actionCallView{
		ArtifactID:    answer.artifactID,
		Action:        answer.actionName,
		ActionVersion: answer.version,
		OperationID:   answer.operationID,
		Revision:      answer.revision,
		Replayed:      answer.replayed,
		Retired:       answer.retired,
		Result:        result,
	})
}

// actionVersionRan is the declaration version to report for a command this
// request ran: the one it pinned, since a pinned command only ran if the
// declaration matched it, or the one it executed.
func actionVersionRan(pinned, ran int) int {
	if pinned != 0 {
		return pinned
	}
	return ran
}

// canonicalActionArgs keeps the action's argument document an object, lets an
// omitted one mean "no arguments", and rewrites it in the one spelling a command
// identity can be computed from. The worker validates the fields themselves
// against the action's input schema; this only rejects a shape no schema could
// accept.
//
// Encoding/json emits object keys in sorted order, so two callers that wrote the
// same arguments in a different order produce one document — and therefore one
// command. Numbers keep the digits the caller wrote (json.Number): a large
// integer must reach neither the identity nor the handler rounded.
func canonicalActionArgs(raw json.RawMessage) (json.RawMessage, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || string(trimmed) == "null" {
		return json.RawMessage("{}"), ""
	}
	if trimmed[0] != '{' || !json.Valid(trimmed) {
		return nil, "args must be a JSON object"
	}
	decoder := json.NewDecoder(bytes.NewReader(trimmed))
	decoder.UseNumber()
	var args map[string]any
	if err := decoder.Decode(&args); err != nil {
		return nil, "args must be a JSON object"
	}
	canonical, err := json.Marshal(args)
	if err != nil {
		// A decoded JSON object re-marshals; only a bug could reach this.
		return nil, "args must be a JSON object"
	}
	return canonical, ""
}

// portableStateDocument turns the stored value of the manifest's state key into
// the document a handler receives. An absent or unparseable value is the empty
// object, exactly as the browser runtime treats it: a tool's first run must not
// depend on it having rendered once first.
func portableStateDocument(raw string) json.RawMessage {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed[0] != '{' || !json.Valid([]byte(trimmed)) {
		return json.RawMessage("{}")
	}
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(trimmed), &object) != nil {
		return json.RawMessage("{}")
	}
	return json.RawMessage(trimmed)
}

// portableActionHash identifies the action implementation a commit was computed
// from, binding the operation receipt to it. It covers the whole source, so an
// edit that forgets to bump the action's version still changes the identity; a
// reused operation id can never be answered as "already done" by different
// code.
func portableActionHash(source string, action portableactions.Action) string {
	sum := sha256.Sum256([]byte("exhibit-portable-action-v1\x00" + action.ID + "\x00" +
		strconv.Itoa(action.Version) + "\x00" + action.Handler + "\x00" + source))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// writeActionRefusal reports a decision about one invocation. 422 rather than
// 400 or 500: the artifact (or the arguments) refused the change, nothing was
// written, and the message is the artifact's own — an agent can act on it. The
// code is machine-readable so a caller can tell "fix your arguments" from "add
// the action to the source" without parsing prose.
func writeActionRefusal(w http.ResponseWriter, status int, code, message, field string) {
	body := map[string]string{"code": code, "error": message}
	if field != "" {
		body["field"] = field
	}
	writeJSON(w, status, body)
}
