// Package agent manages Pi sidecar processes (Exh-m4ym, av-q3wo). Each chat
// session spawns one `pi --mode rpc` subprocess — Mario Zechner's agent
// harness speaking strict JSONL over stdin/stdout — loaded with only the
// exhibit tools extension, so everything the model saves flows through the
// exhibit HTTP API (the single write path). The user's decrypted provider key
// is handed to the subprocess through its environment and never appears in
// argv, page JS, or the datastore.
//
// A session is a mixture of two kinds of text and keeps them apart on purpose
// (av-e0yj). Instructions — the system prompt and the user's own messages —
// are authored by Exhibit and by the person at the keyboard. Everything else
// (artifact sources, artifact titles, stored state, picked page elements) is
// untrusted: URL ingest stores remote pages verbatim, so a hostile page can end
// up writing it. Untrusted text never occupies the system or user role and
// never gets spliced into a sentence; it reaches the model only as the result
// of a tool the model calls, which the conversation's own structure marks as
// data. Containment, not that marking, is the actual wall: the session
// authenticates with an agentscope credential that reaches exactly one
// artifact.
package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/store"
)

//go:embed ext/exhibit.ts ext/codemode.ts ext/edit.ts ext/guard.ts ext/source-context.ts ext/attachments.ts ext/questions.ts ext/api-connectors.ts ext/permissions.ts ext/theme.ts ext/clock.ts ext/prompts/*.tmpl
var extFS embed.FS

// Config for the Manager.
type Config struct {
	PiBin      string // pi executable, e.g. "pi"
	WorkRoot   string // scratch root; per-session cwd + the materialized extension
	APIBaseURL string // exhibit app origin the extension calls back into
	// Credentials mints each session's scoped API token. Required: the
	// sidecar authenticates with a per-session grant, never the operator's
	// service token (av-e0yj).
	Credentials  *agentscope.Registry
	MockLLMURL   string // when set, sessions may use the "exhibit-mock" provider
	IdleTimeout  time.Duration
	SystemPrompt string // optional override of the role prompt; empty uses the default
	// ThinkingLevel is the instance baseline for new and resumed sessions.
	// Empty defaults to medium. BYOK owners may override it in CreateOpts.
	ThinkingLevel string
	// HideModelIdentity strips the provider/model identifiers out of Pi's
	// event stream and persisted transcripts (av-siqf). It is set when the
	// instance supplies the credential itself, where the model is not the
	// user's to know; a BYOK instance leaves it off, because there the
	// identifiers describe a key the caller typed. See redact.go.
	HideModelIdentity bool
	// Guardrail, when set, loads ext/guard.ts into every session to screen
	// each user message for usage-policy violations on its own model (av-gust).
	Guardrail *Guardrail
	// Caps are the operator's spend ceilings (av-99f4), enforced for
	// platform-paid sessions only. The zero value enforces nothing.
	Caps SpendCaps
	// MaxRequestBodyBytes is the largest request body the exhibit API
	// accepts (av-ombn), handed to the extension as EXHIBIT_MAX_BODY_BYTES so
	// a tool refuses an oversized write before sending it, with a message the
	// model can act on. The API's 413 stays the enforcement; this only makes
	// the failure legible. Zero passes nothing, and the extension then learns
	// of the limit from the 413 alone.
	MaxRequestBodyBytes int64
	// InferenceKinds names the window.exhibit.ai kinds this instance offers
	// artifacts ("complete", "decide"; agentguidance.KindComplete/KindDecide),
	// so the system prompt teaches exactly those (Exh-15tf). Empty says nothing
	// about AI. Any other value is a programming error and panics at session
	// creation.
	InferenceKinds []string
}

// providerEnv maps a provider name to the env var pi reads its key from.
var providerEnv = map[string]string{
	"anthropic":    "ANTHROPIC_API_KEY",
	"openai":       "OPENAI_API_KEY",
	"google":       "GEMINI_API_KEY",
	"openrouter":   "OPENROUTER_API_KEY",
	"opencode-go":  "OPENCODE_API_KEY",
	"exhibit-mock": "EXHIBIT_MOCK_API_KEY",
}

// KnownProvider reports whether the manager can route a key to provider.
func KnownProvider(p string) bool { _, ok := providerEnv[p]; return ok }

// MaxOwnerSessions is how many sessions one owner may hold open at once
// (av-99f4). It is what makes the spend-cap overshoot bound finite: at most
// one full run per open session, so at most MaxOwnerSessions runs past the
// budget. Widget-generate sessions count like any other.
const MaxOwnerSessions = 10

// MaxInstanceSessions bounds subprocesses across every owner, including startup.
const MaxInstanceSessions = 32

var ErrInstanceSessionLimit = errors.New("this instance has reached its agent process limit — close a conversation or try again shortly")

// ErrSessionLimit is Create refusing: the owner is at MaxOwnerSessions and
// every one of them is mid-run. Its message is what the user sees, so it says
// what to do — close one, or wait for a running one to finish.
var ErrSessionLimit = fmt.Errorf("this instance keeps at most %d agent conversations open per account, and all of yours are busy — close one or wait for a running one to finish", MaxOwnerSessions)

// agentStore is the persistence surface used by the manager.
type agentStore interface {
	SaveTranscript(ctx context.Context, ownerID int64, t store.Transcript) error
	GetTranscript(ctx context.Context, ownerID int64, artifactID, sessionID string) (*store.Transcript, error)
	SetTranscriptStatePrivate(ctx context.Context, ownerID int64, artifactID, sessionID string, private bool) error
	SetTranscriptThemeChoices(ctx context.Context, ownerID int64, artifactID, sessionID, title, choices string) error
	SetLibraryLookAndThemeChoices(ctx context.Context, ownerID store.OwnerID, artifactID, sessionID, title, look, choices string) error
	RecordAgentUsage(ctx context.Context, u store.AgentUsage) error
	OwnerAgentSpend(ctx context.Context, ownerID int64, since time.Time) (store.UsageTotals, error)
	SessionAgentSpend(ctx context.Context, ownerID int64, sessionID string) (store.UsageTotals, error)
	InstanceAgentSpend(ctx context.Context, since time.Time) (store.UsageTotals, error)
}

// Manager owns all live sessions.
type Manager struct {
	cfg          Config
	st           agentStore
	extPath      string
	guardPath    string
	codemodePath string

	mu             sync.Mutex
	sessions       map[string]*Session
	processOwners  map[int64]int
	processCount   int
	starting       map[string]bool   // conversation identities reserved before loading history
	startingThemes map[string]bool   // artifacts whose theme update is starting
	previewPeriods map[string]string // continuity of the artifact's privacy default
	privacyWrites  map[string]int    // saves awaiting commit or notification, by artifact
}

// New materializes the extension and its relative imports
// under cfg.WorkRoot and starts the idle reaper.
func New(cfg Config, st agentStore) (*Manager, error) {
	if cfg.Credentials == nil {
		return nil, fmt.Errorf("agent manager needs a credential registry")
	}
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = 30 * time.Minute
	}
	if cfg.ThinkingLevel == "" {
		cfg.ThinkingLevel = DefaultThinkingLevel
	}
	if err := os.MkdirAll(cfg.WorkRoot, 0o755); err != nil {
		return nil, fmt.Errorf("create agent work root: %w", err)
	}
	// Reclaim scratch directories left behind by a crashed server process or
	// an older binary. Directories owned by a still-live process are kept.
	reclaimAbandonedWorkDirs(cfg.WorkRoot)
	src, err := extFS.ReadFile("ext/exhibit.ts")
	if err != nil {
		return nil, err
	}
	extPath := filepath.Join(cfg.WorkRoot, "exhibit.ts")
	if err := os.WriteFile(extPath, src, 0o644); err != nil {
		return nil, fmt.Errorf("materialize exhibit extension: %w", err)
	}
	// Relative imports must sit beside the extension for Pi's loader.
	for _, name := range []string{"edit.ts", "questions.ts", "api-connectors.ts", "permissions.ts", "theme.ts", "clock.ts"} {
		source, err := extFS.ReadFile("ext/" + name)
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(cfg.WorkRoot, name), source, 0o644); err != nil {
			return nil, fmt.Errorf("materialize exhibit %s: %w", name, err)
		}
	}
	sourceContext, err := extFS.ReadFile("ext/source-context.ts")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(cfg.WorkRoot, "source-context.ts"), sourceContext, 0o644); err != nil {
		return nil, fmt.Errorf("materialize source context: %w", err)
	}
	attachmentsSrc, err := extFS.ReadFile("ext/attachments.ts")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(cfg.WorkRoot, "attachments.ts"), attachmentsSrc, 0o644); err != nil {
		return nil, fmt.Errorf("materialize attachments: %w", err)
	}
	// The question tool imports the shared screen from guard.ts. Pi registers
	// its direct-input hook only when a guardrail is configured (av-gust).
	guardSrc, err := extFS.ReadFile("ext/guard.ts")
	if err != nil {
		return nil, err
	}
	guardPath := filepath.Join(cfg.WorkRoot, "guard.ts")
	if err := os.WriteFile(guardPath, guardSrc, 0o644); err != nil {
		return nil, fmt.Errorf("materialize guard extension: %w", err)
	}
	// guard.ts reads its prompts from prompts/ beside itself.
	if err := materializeExtPrompts(filepath.Join(cfg.WorkRoot, "prompts")); err != nil {
		return nil, err
	}
	// codemode is Pi's tool registered with its model bridge off (Exh-9sy8): the
	// sandbox may compute, and may not call a provider. It replaces
	// `builtin:codemode`, which always exposes `models`.
	codemodeSrc, err := extFS.ReadFile("ext/codemode.ts")
	if err != nil {
		return nil, err
	}
	codemodePath := filepath.Join(cfg.WorkRoot, "codemode.ts")
	if err := os.WriteFile(codemodePath, codemodeSrc, 0o644); err != nil {
		return nil, fmt.Errorf("materialize codemode extension: %w", err)
	}
	m := &Manager{cfg: cfg, st: st, extPath: extPath, guardPath: guardPath, codemodePath: codemodePath, sessions: map[string]*Session{}}
	go m.reap()
	return m, nil
}

// materializeExtPrompts writes the extension's prompt templates to dir.
func materializeExtPrompts(dir string) error {
	entries, err := extFS.ReadDir("ext/prompts")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create extension prompts dir: %w", err)
	}
	for _, e := range entries {
		src, err := extFS.ReadFile("ext/prompts/" + e.Name())
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, e.Name()), src, 0o644); err != nil {
			return fmt.Errorf("materialize extension prompt %s: %w", e.Name(), err)
		}
	}
	return nil
}

// ImageContent is one inline image attached to a prompt, in Pi's RPC shape.
type ImageContent struct {
	Type     string `json:"type"` // always "image"
	Data     string `json:"data"` // base64, no data: prefix
	MimeType string `json:"mimeType"`
}

// CreateOpts describes a new session.
type CreateOpts struct {
	// MobileDeviceID is set by the foreground authorization layer only.
	MobileDeviceID string
	OwnerID        int64
	Provider       string
	Model          string
	APIKey         string // decrypted, handed to the subprocess env only
	// ThinkingLevel is the BYOK owner's preference; empty uses the instance
	// baseline. Platform-paid sessions always use the instance baseline.
	ThinkingLevel string
	// Platform facts are opt-in; a zero-value session must not promise a relay
	// or register tools for connector support the operator has not enabled.
	HostedActions       bool
	NetworkRelayEnabled bool
	ConnectionsEnabled  bool
	// ArtifactID non-empty means modify mode: the session is scoped to that
	// artifact, and the agent reads its source with get_artifact — nothing about
	// the artifact is put in the prompt, because a URL-ingested artifact carries
	// the remote page's title and markup verbatim and untrusted text reaches the
	// model only as a tool result. Empty means create mode — the session binds
	// to whatever its first create returns.
	ArtifactID string
	// WidgetOnly scopes the session to building this artifact's gallery
	// widget and nothing else (av-fafu) — the one-shot sessions behind the
	// edit page's "Generate widget" button. It exists because the ordinary
	// edit-an-artifact instruction tells the model to save with
	// write_artifact, which is exactly the wrong thing here: the artifact's
	// own source must not change.
	WidgetOnly bool
	// HomeOnly narrows a one-shot job to the native Home Screen definition.
	HomeOnly bool
	// ThemeUpdate runs a background source edit without interactive tools.
	ThemeUpdate bool
	// PlatformPaid marks a session running on the instance's own credential
	// (av-siqf) rather than a BYO key: it is who the provider bills, and so
	// the one question av-99f4's enforcement keys off (a BYO-key session
	// spends its owner's money and is never limited here). Recorded on the
	// usage rows as paid_by either way (av-2yws).
	PlatformPaid bool
	// ResumeSessionID continues a conversation kept earlier instead of starting one
	// (av-b4yh). The session takes the conversation's identity — same id, so the
	// same stored record keeps growing, the same label on the versions it
	// writes, and the same usage ledger entry its spend ceiling counts — and Pi
	// starts from the stored session file, so the model has the conversation as
	// it was. The prompt is the current one, not the stored one: an instruction
	// improved since is in force, and the file's copy is not replayed.
	// Everything else about the session is as for any other: a fresh
	// credential, the owner's current key, the artifact as it is now.
	ResumeSessionID string
}

// ErrSessionLive means a resume named a conversation that already has a live
// session. The API answers a request for a live conversation with that session,
// so this is only what losing a race for the same conversation looks like.
var ErrSessionLive = errors.New("that conversation is already running")

// Create decrypted-key session: spawns the pi subprocess and starts its reader.
func (m *Manager) Create(ctx context.Context, opts CreateOpts) (*Session, error) {
	widget := opts.WidgetOnly || opts.HomeOnly
	if (opts.WidgetOnly && opts.HomeOnly) || (widget && opts.ThemeUpdate) {
		return nil, fmt.Errorf("a one-shot session can only target one document")
	}
	if (widget || opts.ThemeUpdate) && (opts.ArtifactID == "" || opts.ResumeSessionID != "") {
		return nil, fmt.Errorf("one-shot generation needs a single existing document and a new session")
	}
	envKey, ok := providerEnv[opts.Provider]
	if !ok {
		return nil, fmt.Errorf("unsupported provider %q", opts.Provider)
	}
	if opts.Provider == "exhibit-mock" && m.cfg.MockLLMURL == "" {
		return nil, fmt.Errorf("mock provider is not enabled on this server")
	}
	var resume *store.Transcript
	if opts.ResumeSessionID != "" {
		// Claim the identity before reading either history or its usage seed.
		// A snapshot read by the caller can already be stale by the time the
		// preceding process finishes saving and releases this conversation.
		if !m.reserveConversation(opts.ResumeSessionID) {
			return nil, ErrSessionLive
		}
		defer m.releaseConversationStart(opts.ResumeSessionID)
		var err error
		resume, err = m.st.GetTranscript(ctx, opts.OwnerID, opts.ArtifactID, opts.ResumeSessionID)
		if err != nil {
			return nil, fmt.Errorf("read the conversation to resume: %w", err)
		}
		if resume == nil || !resume.Resumable {
			return nil, fmt.Errorf("conversation is no longer available to resume")
		}
	}
	if opts.ThemeUpdate {
		release, ok := m.reserveThemeUpdate(opts.OwnerID, opts.ArtifactID)
		if !ok {
			return nil, ErrThemeUpdateRunning
		}
		defer release()
	}
	releaseProcess, err := m.reserveProcess(ctx, opts.OwnerID)
	if err != nil {
		return nil, err
	}
	spawned := false
	defer func() {
		if !spawned {
			releaseProcess()
		}
	}()

	id := uuid.New().String()
	var baseline []TranscriptMessage
	title := ""
	var recorded store.UsageTotals
	if resume != nil {
		id, title = resume.SessionID, resume.Title
		baseline = Messages(resume)
		// Pi's own totals count the whole conversation, the turns before this
		// process included, and every settle reconciles the ledger against
		// them (usage.go). The ledger already holds those turns, so this
		// process's count of what is recorded starts from them — from zero the
		// first settle would record them a second time.
		var err error
		if recorded, err = m.st.SessionAgentSpend(ctx, opts.OwnerID, id); err != nil {
			return nil, fmt.Errorf("read the conversation's recorded usage: %w", err)
		}
	}
	// The scratch directory belongs to this process, not to the conversation.
	// Every resumed process starts with a fresh working copy of its saved file.
	streamID := uuid.New().String()
	workDir := filepath.Join(m.cfg.WorkRoot, sessionWorkDirName(streamID, currentProcessOwner()))
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		return nil, fmt.Errorf("create session dir: %w", err)
	}
	// Temp files belong to the session too (Exh-9sy8). Pi writes what does not fit
	// on the wire to os.tmpdir(): a codemode script's oversized output, and an
	// image a script produced. Those are conversation material, so they land in
	// the scratch directory and go when it goes, instead of surviving the account
	// that owned them in the server's shared temp directory.
	tmpDir := filepath.Join(workDir, tmpDirName)
	if err := os.MkdirAll(tmpDir, 0o755); err != nil {
		return nil, fmt.Errorf("create session temp dir: %w", err)
	}

	// The credential is what actually confines this session: it resolves to
	// (owner, artifact) and the API refuses everything else. The subprocess
	// never sees the operator's service token (av-e0yj).
	var document string
	if opts.WidgetOnly {
		document = agentscope.Gallery
	}
	if opts.HomeOnly {
		document = agentscope.Home
	}
	if opts.ThemeUpdate {
		document = agentscope.ThemeSource
	}
	grant, err := m.cfg.Credentials.IssueSession(opts.OwnerID, opts.ArtifactID, id, document, opts.MobileDeviceID)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !spawned {
			m.cfg.Credentials.Revoke(grant) // no live subprocess ⇒ no live token
			_ = os.RemoveAll(workDir)       // and nothing to keep the directory for
		}
	}()
	// A continued conversation is held to the choice it made about saved data
	// (Exh-uf6a), not to whatever the artifact's setting now is. The choice
	// belongs to Modify: continued from the native app, which has no toggle, the
	// conversation follows the setting, and its saves leave the choice kept.
	if resume != nil && resume.StatePrivate != nil && opts.MobileDeviceID == "" {
		grant.SetStatePrivate(*resume.StatePrivate)
	}
	sysPrompt := buildSystemPrompt(m.cfg.SystemPrompt, m.cfg.InferenceKinds, opts)
	sessionFile := filepath.Join(workDir, sessionFileName)
	resumeNotice := ""
	if resume != nil {
		// What the database holds is the conversation as of its last settled
		// turn, which is the right place to resume from: a turn that was still
		// running when the last session ended never finished, and is not
		// something to continue.
		if err := os.WriteFile(sessionFile, []byte(resume.SessionFile), 0o600); err != nil {
			return nil, fmt.Errorf("restore session file: %w", err)
		}
		resumeNotice = resumedNotice
	}

	args := []string{
		"--mode", "rpc",
		// Pi records the conversation in its own session file, which is what
		// the service keeps (persistTranscript) and what a resumed session
		// starts from.
		"--session", sessionFile,
		"--no-extensions", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-context-files",
		"--no-builtin-tools",
	}
	if document == "" {
		// Computation (Exh-9sy8): codemode runs a JavaScript script in a QuickJS
		// sandbox with no filesystem, network, or timers, so the agent can
		// convert, hash, sum and parse exactly instead of in its head. The
		// extension materialized above registers it with `models: false`, so a
		// script cannot call a provider; --tools activates a tool registered
		// inactive. Its scripts reach the artifact only through these same
		// tools, so the single write path and the scoped credential are
		// unchanged.
		args = append(args, "-e", m.codemodePath, "--tools", "+codemode")
	}
	args = append(args, "-e", m.extPath, "--system-prompt", sysPrompt)
	// Since Pi 1.0, --provider requires --model. Without a model, omit both:
	// Pi 0.99.1 ignored --provider in that case and selected its authenticated
	// default. The isolated environment below still supplies only this key.
	if opts.Model != "" {
		args = append(args, "--provider", opts.Provider, "--model", opts.Model)
	}
	thinkingLevel := m.cfg.ThinkingLevel
	if !opts.PlatformPaid && opts.ThinkingLevel != "" {
		thinkingLevel = opts.ThinkingLevel
	}
	args = append(args, "--thinking", thinkingLevel)
	if m.cfg.Guardrail != nil {
		args = append(args, "-e", m.guardPath)
	}

	cmd := exec.Command(m.cfg.PiBin, args...) //nolint:gosec // args are server-constructed
	// Every session runs from the same directory, and it is the root. A session
	// file records the directory it ran in, and Pi refuses to resume one whose
	// directory no longer exists — which a per-session directory never survives:
	// it is removed when the session ends (removeScratch), and a conversation is
	// resumed long after. The session has no use for a working directory of its
	// own anyway: it has no built-in tools and loads no context files.
	cmd.Dir = sessionCwd
	// Minimal environment: enough for node + jiti, the exhibit callback
	// contract, and exactly one provider key. Deliberately NOT os.Environ():
	// the server's own env must not leak other credentials into a session.
	// HOME is pinned to the session workdir so pi cannot read the operator's
	// ~/.pi/agent/auth.json — stored logins there would otherwise take
	// precedence over the BYO key and silently bill the operator's account.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + workDir,
		"LANG=" + os.Getenv("LANG"),
		"TMPDIR=" + tmpDir,
		"EXHIBIT_API_URL=" + m.cfg.APIBaseURL,
		// Scoped to this session's artifact, not the service token.
		"EXHIBIT_TOKEN=" + grant.Token(),
		// The tools' target, so none of them needs an id parameter.
		"EXHIBIT_ARTIFACT_ID=" + opts.ArtifactID,
		"EXHIBIT_SESSION_ID=" + id,
		// Where get_selection finds the elements the user picked (Prompt writes
		// it): one definition of the path, so the two sides cannot disagree.
		"EXHIBIT_SELECTION_FILE=" + filepath.Join(workDir, selectionFile),
		// Where get_current_time finds the person's time zone (Prompt writes it).
		"EXHIBIT_TIME_ZONE_FILE=" + filepath.Join(workDir, timeZoneFile),
		// Where the attachment extension finds the bounded one-use pending
		// manifest (agent.attachments.go).
		"EXHIBIT_ATTACHMENTS_FILE=" + filepath.Join(workDir, attachmentsDirName, attachmentManifest),
		// The fixed provider-failure sentence the attachment extension writes
		// before Pi persists an attachment turn's failed assistant message.
		"EXHIBIT_AGENT_FAILURE_MESSAGE=" + platformAgentFailureMessage,
		envKey + "=" + opts.APIKey,
	}
	if m.cfg.MockLLMURL != "" {
		cmd.Env = append(cmd.Env, "EXHIBIT_MOCK_LLM_URL="+m.cfg.MockLLMURL)
	}
	if grant.Scope().Modify {
		cmd.Env = append(cmd.Env, "EXHIBIT_MODIFY=1")
	}
	if opts.MobileDeviceID != "" {
		cmd.Env = append(cmd.Env, "EXHIBIT_MOBILE=1")
	}
	if widget {
		cmd.Env = append(cmd.Env, "EXHIBIT_WIDGET_ONLY=1", "EXHIBIT_WIDGET_DOCUMENT="+document)
	} else if opts.ThemeUpdate {
		cmd.Env = append(cmd.Env, "EXHIBIT_THEME_UPDATE=1")
	} else if opts.HostedActions {
		cmd.Env = append(cmd.Env, "EXHIBIT_HOSTED_ACTIONS=1")
	}
	if opts.ConnectionsEnabled && opts.NetworkRelayEnabled && document == "" {
		cmd.Env = append(cmd.Env, "EXHIBIT_CONNECTIONS_ENABLED=1")
	}
	if m.cfg.MaxRequestBodyBytes > 0 {
		cmd.Env = append(cmd.Env, "EXHIBIT_MAX_BODY_BYTES="+strconv.FormatInt(m.cfg.MaxRequestBodyBytes, 10))
	}
	if m.cfg.Guardrail != nil {
		cmd.Env = append(cmd.Env, m.cfg.Guardrail.env()...)
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start pi: %w", err)
	}
	spawned = true

	s := &Session{
		ID:                id,
		OwnerID:           opts.OwnerID,
		StreamID:          streamID,
		StartedAt:         time.Now(),
		provider:          opts.Provider,
		model:             opts.Model,
		paidBy:            paidByFor(opts.PlatformPaid),
		workDir:           workDir,
		sessionFile:       sessionFile,
		title:             title,
		resumeNotice:      resumeNotice,
		usageRecorded:     recorded,
		committedThemes:   initialCommittedThemes(resume),
		readDone:          make(chan struct{}),
		processExited:     make(chan struct{}),
		grant:             grant,
		hideModelIdentity: m.cfg.HideModelIdentity,
		mgr:               m,
		cmd:               cmd,
		stdin:             stdin,
		subs:              map[*eventSubscriber]struct{}{},
		pending:           map[string]chan rpcResponse{},
		done:              make(chan struct{}),
		lastActive:        time.Now(),
		prepared:          true,

		transcriptBaseline: baseline,
		mobile:             newMobileObserver(opts.MobileDeviceID, baseline),
	}
	s.preparationTimer = time.AfterFunc(PreparedSessionLifetime, s.expirePreparation)
	// Publish the session before its process-exit cleanup can retire it. That
	// cleanup takes the same mutex, including when Pi exits during startup.
	m.mu.Lock()
	go s.readLoop(stdout)
	go s.drainStderr(stderr)
	go func() {
		_ = cmd.Wait()
		releaseProcess()
		close(s.processExited)
		s.finish()
	}()

	if _, live := m.sessions[id]; live {
		m.mu.Unlock()
		s.kill()
		return nil, ErrSessionLive
	}
	m.sessions[id] = s
	m.mu.Unlock()
	slog.InfoContext(ctx, "agent session started",
		slog.String("session_id", id),
		slog.String("provider", opts.Provider),
		slog.String("model", opts.Model),
		slog.String("artifact_id", opts.ArtifactID),
		slog.Bool("resumed", resume != nil),
	)
	return s, nil
}

// reserveConversation excludes both a process draining its final writes and a
// competing startup. The global mutex protects only registry operations, never
// database reads, process startup, or waiting for persistence.
func (m *Manager) reserveConversation(id string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions[id] != nil || m.starting[id] {
		return false
	}
	if m.starting == nil {
		m.starting = make(map[string]bool)
	}
	m.starting[id] = true
	return true
}

func (m *Manager) releaseConversationStart(id string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.starting, id)
}

// Get returns one of ownerID's live sessions, or nil.
//
// The owner is a *parameter* rather than something the caller compares
// afterwards, for the reason av-ep8k made owner_id a predicate inside every
// Store query instead of a pre-check in every handler: a predicate a caller can
// forget is a predicate that gets forgotten. This registry is the one piece of
// per-owner state in the service that SQL never sees, so it was the one place
// av-ep8k's sweep could not reach — and it held a *live, credentialed* object,
// which is worse than a row. A stranger holding a session id could steer
// somebody else's agent, and the tool calls that followed ran on the victim's
// own scoped credential (§5.1), writing into the victim's artifact.
//
// A session belonging to another owner is therefore not "found and refused", it
// is simply not found: that is what lets the routes above answer a stranger
// exactly as they answer a session id that was never issued, rather than
// becoming an oracle over which ids are live.
//
// Owner 0 — a request nobody attributed (api.noOwner) — matches nothing here
// for the same reason it matches no row: owner ids start at 1.
func (m *Manager) Get(ownerID int64, id string) *Session {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.sessions[id]
	if s == nil || s.OwnerID != ownerID {
		return nil
	}
	s.mu.Lock()
	closed := s.closed || s.stopping
	s.mu.Unlock()
	if closed {
		return nil
	}
	return s
}

// ModifySession returns the live browser conversation that issued this
// credential. A resumed conversation can reuse its ID, never its grant.
func (m *Manager) ModifySession(grant *agentscope.Grant) *Session {
	if m == nil || grant == nil || !grant.Scope().Modify {
		return nil
	}
	s := m.Get(grant.Scope().OwnerID, grant.SessionID())
	if s == nil || s.grant != grant {
		return nil
	}
	return s
}

// Close terminates one of ownerID's sessions. Its identity stays reserved until
// the reader and final persistence finish. Scoped for the
// same reason Get is, and more sharply: closing kills a subprocess, so an
// unscoped Close is a one-request denial of service against anybody whose
// session id leaks. Another owner's id is a no-op.
func (m *Manager) Close(ownerID int64, id string) {
	m.closeMatching(ownerID, id, nil)
}

// CloseProcess ends only the session the request checked, even if its
// conversation has been reopened in another process in the meantime.
func (m *Manager) CloseProcess(session *Session) {
	m.closeMatching(session.OwnerID, session.ID, session)
}

func (m *Manager) closeMatching(ownerID int64, id string, expected *Session) {
	m.mu.Lock()
	s := m.sessions[id]
	if s != nil && s.OwnerID == ownerID && (expected == nil || expected == s) {
		s.markStopping()
	} else {
		s = nil
	}
	m.mu.Unlock()
	if s != nil {
		s.kill()
	}
}

// reserveProcess counts startup and live processes under one mutex. Capacity
// is returned only after Wait reaps the process, before final persistence.
func (m *Manager) reserveProcess(ctx context.Context, ownerID int64) (func(), error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		m.mu.Lock()
		if m.processOwners == nil {
			m.processOwners = make(map[int64]int)
		}
		if m.processOwners[ownerID] < MaxOwnerSessions && m.processCount < MaxInstanceSessions {
			m.processOwners[ownerID]++
			m.processCount++
			m.mu.Unlock()
			return func() {
				m.mu.Lock()
				m.processOwners[ownerID]--
				if m.processOwners[ownerID] == 0 {
					delete(m.processOwners, ownerID)
				}
				m.processCount--
				m.mu.Unlock()
			}, nil
		}
		refusal := ErrSessionLimit
		if m.processOwners[ownerID] < MaxOwnerSessions {
			refusal = ErrInstanceSessionLimit
		}
		_, oldest := m.ownerSessionsLocked(ownerID, "")
		if oldest == nil {
			m.mu.Unlock()
			return nil, refusal
		}
		oldest.mu.Lock()
		if oldest.streaming || oldest.closed || oldest.stopping {
			oldest.mu.Unlock()
			m.mu.Unlock()
			continue
		}
		oldest.stopping = true
		oldest.mu.Unlock()
		m.mu.Unlock()
		oldest.kill()
		select {
		case <-oldest.processExited:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// ArtifactStatePrivateChanged reaches the live conversations on an artifact
// whose owner just changed its saved-data default (Exh-uf6a).
func (m *Manager) ArtifactStatePrivateChanged(ownerID int64, artifactID string, artifactDefault func() (bool, error)) {
	m.mu.Lock()
	delete(m.previewPeriods, artifactID)
	var affected []*Session
	for _, s := range m.sessions {
		if s.OwnerID == ownerID && s.ArtifactID() == artifactID {
			affected = append(affected, s)
		}
	}
	m.mu.Unlock()
	for _, s := range affected {
		s.artifactStatePrivateChanged(artifactDefault)
	}
}

// ownerSessionsLocked counts ownerID's open sessions and finds the oldest
// idle one (not streaming) among them, excluding skipID. Caller holds m.mu.
func (m *Manager) ownerSessionsLocked(ownerID int64, skipID string) (count int, oldestIdle *Session) {
	var oldestAt time.Time
	for _, s := range m.sessions {
		if s.OwnerID != ownerID || s.ID == skipID {
			continue
		}
		s.mu.Lock()
		if s.closed || s.stopping {
			s.mu.Unlock()
			continue
		}
		count++
		idle := !s.streaming
		last := s.lastActive
		s.mu.Unlock()
		if !idle {
			continue
		}
		if oldestIdle == nil || last.Before(oldestAt) {
			oldestIdle, oldestAt = s, last
		}
	}
	return count, oldestIdle
}

// reap closes sessions idle longer than the configured timeout.
func (m *Manager) reap() {
	for range time.Tick(time.Minute) {
		m.reapIdle(time.Now().Add(-m.cfg.IdleTimeout))
	}
}

func (m *Manager) reapIdle(cutoff time.Time) {
	m.mu.Lock()
	var stale []*Session
	for _, s := range m.sessions {
		s.mu.Lock()
		// A model waiting on a person is not doing work. If the browser
		// disappears without delivering pagehide, this session must still
		// expire instead of holding a subprocess and an owner slot forever.
		idle := !s.closed && !s.stopping && s.lastActive.Before(cutoff) && (!s.streaming || s.hasPendingInteractions())
		if idle {
			s.stopping = true
		}
		s.mu.Unlock()
		if idle {
			stale = append(stale, s)
		}
	}
	m.mu.Unlock()
	for _, s := range stale {
		slog.Info("reaping idle agent session", slog.String("session_id", s.ID))
		s.kill()
	}
}

// PreparedSessionLifetime bounds unclaimed sidecars even when the browser
// disappears before it receives their startup response.
const PreparedSessionLifetime = 90 * time.Second

func (s *Session) expirePreparation() {
	s.mu.Lock()
	expired := s.prepared && !s.closed && !s.stopping
	if expired && s.promptInFlight {
		s.preparationExpired = true
		s.mu.Unlock()
		return
	}
	if expired {
		s.stopping = true
	}
	s.mu.Unlock()
	if expired {
		s.kill()
	}
}

// Finish admission after the input guard has answered. A prompt admitted near
// the preparation deadline gets to finish screening, but a refusal cannot
// extend that deadline or claim the normal idle lifetime.
func (s *Session) finishPromptAdmission() {
	s.mu.Lock()
	s.promptInFlight = false
	expired := s.prepared && s.preparationExpired
	s.mu.Unlock()
	if expired {
		s.expirePreparation()
	}
}

// Session is one live pi subprocess plus its event fanout.
type Session struct {
	ID      string
	OwnerID int64

	// StreamID identifies this process. A conversation ID can be reused when
	// History starts a new process, whose events begin again at sequence 1.
	StreamID           string
	StartedAt          time.Time
	mobile             *mobileObserver
	transcriptBaseline []TranscriptMessage

	// provider and model are the configured credential's, kept for the usage
	// ledger (av-2yws) — rows record what spent the money even though
	// platform mode strips it from everything a user sees. paidBy is who the
	// provider bills: PaidByPlatform for the instance's credential, PaidByUser
	// for a BYO key.
	provider string
	model    string
	paidBy   string

	// workDir is the session's private scratch directory — the subprocess's
	// HOME, its session file, and where the server hands it the one thing that
	// cannot travel in a prompt: the elements the user selected
	// (selection.json). It is removed when the session ends.
	workDir string
	// sessionFile is where Pi records the conversation, in workDir.
	sessionFile string
	// Persistence runs off the read loop. Its gate orders writes by
	// persistedSequence, and the scratch directory outlives all workers.
	persistGate       chan struct{} // persistence admission gate; guarded by mu
	persistedSequence uint64
	// privacyRevision counts this process's changes to the conversation's
	// saved-data choice (Exh-uf6a), under mu, so pages can order reports.
	privacyRevision uint64
	persisting      sync.WaitGroup
	// activeDecisions covers admitted ResolveInteraction work through its
	// persistence, so teardown never releases a conversation identity before
	// a committed decision is recorded. decisionsClosed is guarded by mu.
	activeDecisions sync.WaitGroup
	decisionsClosed bool
	// The read loop receives this file length just before Pi's settlement.
	settledFileSize int64
	// readDone closes when everything the subprocess printed has been handled.
	readDone chan struct{}
	// processExited closes after Wait returns and its admission slot is released.
	processExited chan struct{}
	// grant is the session's API credential and the single source of truth
	// for which artifact it may touch. In create mode it starts unbound and
	// the API's create handler binds it — the session never derives its
	// artifact from tool output, which the model's arguments shape.
	grant *agentscope.Grant
	// hideModelIdentity is the manager's platform-mode setting, copied at
	// construction so the two seams that publish Pi's protocol read it off
	// the session itself rather than reaching back through the manager
	// (av-siqf, redact.go).
	hideModelIdentity bool

	mgr   *Manager
	cmd   *exec.Cmd
	stdin io.WriteCloser

	writeMu sync.Mutex // serializes stdin writes; never held by kill/Close
	// attachmentMu guards the live active attachment set, its revision, the
	// one-use pending set, and the staged files under workDir/attachments.
	// It is never held across a broadcast or an RPC wait.
	attachmentMu              sync.Mutex
	activeAttachmentEntries   []attachmentManifestEntry
	activeAttachmentSummaries []AttachmentSummary
	pendingAttachment         *pendingAttachment
	acceptedAttachmentIDs     map[string]bool
	attachmentRevision        uint64
	// turnOutcomes and attachmentRefTurns are bounded maps used to reconcile a
	// replayed send against its exact accepted turn without trusting another
	// tab's running turn. currentTurnID tracks the active attachment turn for
	// privacy sanitization and settle/Stop transitions.
	turnOutcomes              map[string]string
	turnOutcomeOrder          []string
	attachmentRefTurns        map[string]string
	attachmentRefOrder        []string
	currentTurnID             string
	currentTurnRef            string
	currentSubmissionID       string
	currentTurnBound          bool
	currentTurnHasAttachments bool
	currentTurnProviderFailed bool
	// plainPromptRef names the ordinary prompt currently being screened and
	// written, so a guard refusal or error from a stale ordinary hook is
	// ignored instead of blocking the next prompt.
	plainPromptRef string
	// cancelledSubmissions tombstones scoped Stop identities for the whole
	// session lifetime, including Stops that arrive before multipart parsing.
	cancelledSubmissions map[string]bool
	abortMu              sync.Mutex // serializes Stop requests, not decision work or delivery
	// promptMu keeps one prompt in flight at a time, from send to response.
	// Pi runs a prompt's input hook (the guardrail screen) before answering
	// it, and the guard's signal names no prompt, so serializing is what ties
	// guardBlocked to the one prompt that set it (av-gust). A second send
	// waits at most one screen.
	promptMu sync.Mutex

	mu    sync.Mutex // guards everything below
	title string     // the conversation's first prompt, shortened
	// resumeNotice is the sentence the first prompt of a resumed conversation
	// carries (prompt.go); it is held until a prompt has actually landed.
	resumeNotice        string
	subs                map[*eventSubscriber]struct{}
	backlog             []StreamEvent
	eventSequence       uint64
	backlogBytes        int
	settledTranscript   TranscriptSnapshot
	pending             map[string]chan rpcResponse
	diagnostics         *diagnosticsRequest
	agentActionsSource  string
	hasAgentActions     bool
	permissionPages     permissionPages
	interactions        map[string]Interaction
	committedThemes     []committedTheme // chosen looks, persisted beside the transcript
	decisionGate        chan struct{}    // admission/commit gate; acquired with context
	aborting            bool
	interactionsStopped bool   // remains fenced after Stop until an explicit prompt
	interactionEpoch    uint64 // fences prompts prepared before a concurrent Stop
	streaming           bool
	settled             bool // the latest run has finished
	closed              bool
	stopping            bool // unavailable to callers, but still draining its final writes
	lastActive          time.Time
	prepared            bool
	promptInFlight      bool
	preparationExpired  bool
	preparationTimer    *time.Timer
	// guardBlocked records that the guard extension handled the prompt in
	// flight instead of running it (av-gust): the model never saw it. Pi emits
	// that signal before the prompt's response, so Prompt can read it once the
	// response arrives; promptMu guarantees there is only one prompt it can
	// belong to.
	guardBlocked bool
	// guardInputFailed records that the guard extension could not read the
	// prompt's attachment manifest or attached text, rather than refusing its
	// content. This is a pre-acceptance input failure, not a policy verdict.
	guardInputFailed bool

	// Usage accounting (av-2yws). usageCur is the cumulative usage of the
	// assistant response in flight (Pi reports it per response, streaming);
	// usageRecorded is the sum of durable ledger rows for this session's own
	// model/tool/compaction spend — guardrail rows excluded, since Pi's
	// totals never count them.
	usageCur       Usage
	usageCurActive bool
	usageRecorded  store.UsageTotals
	// reconcileMu keeps one settle reconciliation running at a time, so each
	// one's stats snapshot is taken after the previous one's gap row landed.
	reconcileMu sync.Mutex

	// Spend cap state (av-99f4). turnTimer is the per-turn wall-clock
	// ceiling, the one hard stop besides the instance ceiling.
	turnTimer *time.Timer

	done chan struct{}
}

// rpcResponse is one correlated Pi response plus the session's recorded usage
// at the moment the read loop reached it. Pi writes its stdout in order, so
// every usage event it emitted before answering has been recorded by then, and
// none it emitted after has: that snapshot is the baseline a get_session_stats
// answer can be compared against (av-2yws).
type rpcResponse struct {
	line     json.RawMessage
	recorded store.UsageTotals
}

// ArtifactID is the artifact this session is scoped to, or "" while a
// create-mode session has yet to save anything.
func (s *Session) ArtifactID() string { return s.grant.Scope().ArtifactID }

// Modify reports whether this is a browser Modify conversation on an existing
// artifact, as opposed to a create session, one-shot job or native app session.
func (s *Session) Modify() bool { return s.grant.Scope().Modify }

// ErrSessionEnded refuses a change to a conversation whose process has ended:
// what continues it is a new session, which reads the kept record afresh.
var ErrSessionEnded = errors.New("this conversation has ended")

// ErrNoPrivacyChoice is returned when a session that is not a Modify
// conversation — a background job, or one started from the native app — is
// asked to make its own privacy choice. Those follow the artifact's setting.
var ErrNoPrivacyChoice = errors.New("only a Modify conversation makes its own privacy choice")

// ErrPrivacyChanged is returned by [Session.PromptHeldTo] when the
// conversation is not held to the privacy the prompt was sent under, so the
// prompt was not sent.
var ErrPrivacyChanged = errors.New("the conversation's privacy changed before the prompt was sent")

// ErrPrivacyUnknown is returned by [Session.PromptHeldTo] when the privacy
// the conversation is held to could not be read, so the prompt was not sent.
var ErrPrivacyUnknown = errors.New("couldn't read the conversation's privacy")

// acquirePersist admits bounded stores and snapshots without letting a
// cancelled caller wait behind another writer forever.
func (s *Session) acquirePersist(ctx context.Context) (func(), error) {
	s.mu.Lock()
	if s.persistGate == nil {
		s.persistGate = make(chan struct{}, 1)
	}
	gate := s.persistGate
	s.mu.Unlock()
	select {
	case gate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-gate
			return nil, err
		}
		return func() { <-gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// SetStatePrivate records the owner's choice, in this conversation, about
// whether the agent may use the artifact's saved data (Exh-uf6a), and returns
// the choice's revision. It takes effect on the agent's next request,
// including in a turn already running, and every page watching the
// conversation is told.
//
// The kept record is written first, so a choice that could not be kept is not
// made either. The persistence gate orders it with persistTranscript, which saves
// the choice the grant holds, and with the end of the session: removeScratch
// waits for it before a resume can read the record, and a change that comes
// after the end is refused. Making a choice is using the conversation, so a
// session prepared ahead of its first prompt is kept like one that has had it.
func (s *Session) SetStatePrivate(ctx context.Context, private bool) (uint64, error) {
	if scope := s.grant.Scope(); scope.Document != "" || scope.DeviceID != "" {
		return 0, ErrNoPrivacyChoice
	}
	releasePersist, err := s.acquirePersist(ctx)
	if err != nil {
		return 0, err
	}
	defer releasePersist()
	s.mu.Lock()
	ended := s.closed
	s.mu.Unlock()
	if ended {
		return 0, ErrSessionEnded
	}
	if artifactID := s.ArtifactID(); artifactID != "" {
		if err := s.mgr.st.SetTranscriptStatePrivate(ctx, s.OwnerID, artifactID, s.ID, private); err != nil {
			return 0, fmt.Errorf("keep the conversation's privacy choice: %w", err)
		}
	}
	// writeMu orders the change with a prompt being written to the agent: a
	// prompt checked against the old choice is written before the new one
	// applies (PromptHeldTo).
	s.writeMu.Lock()
	s.mu.Lock()
	s.grant.SetStatePrivate(private)
	s.finishDiagnosticsLocked(nil)
	s.claimPreparationLocked()
	s.privacyRevision++
	revision := s.privacyRevision
	s.mu.Unlock()
	s.writeMu.Unlock()
	s.broadcastPrivacy(private, revision)
	return revision, nil
}

// artifactStatePrivateChanged tells a conversation that has made no choice of
// its own that the artifact's default it follows has changed, so every page
// watching it shows what it is now held to. One that has made a choice is
// unaffected. The default is read after the revision is taken, so when two
// changes race, the higher revision carries the one saved last.
func (s *Session) artifactStatePrivateChanged(artifactDefault func() (bool, error)) {
	s.mu.Lock()
	if s.closed || s.grant.StateChoice() != nil {
		s.mu.Unlock()
		return
	}
	s.finishDiagnosticsLocked(nil)
	s.privacyRevision++
	revision := s.privacyRevision
	s.mu.Unlock()
	private, err := artifactDefault()
	if err != nil {
		slog.Warn("read the artifact's saved-data default", slog.String("session_id", s.ID), slog.String("err", err.Error()))
		return
	}
	s.broadcastPrivacy(private, revision)
}

// PrivacyEvent is the stream line that tells a page what the conversation is
// held to; a page shows the one with the highest revision.
func PrivacyEvent(private bool, revision uint64) []byte {
	event, _ := json.Marshal(map[string]any{"type": "exhibit_privacy", "private_state": private, "privacy_revision": revision})
	return event
}

func (s *Session) broadcastPrivacy(private bool, revision uint64) {
	s.broadcast(PrivacyEvent(private, revision))
}

// StatePrivate reports whether the agent is kept from the artifact's saved
// data now — the conversation's choice, or artifactDefault when it has none —
// and the revision of the choice that answer reflects. A page shows a report
// only if it is no older than the one it shows, since replies and stream
// events can arrive in either order.
//
// As in [agentscope.Grant.StatePrivate], a choice made while the default was
// read wins. The revision is taken before the default, so the value reported
// is never older than its revision.
func (s *Session) StatePrivate(artifactDefault func() (bool, error)) (bool, uint64, error) {
	choice, revision := s.privacyChoice()
	if choice != nil {
		return *choice, revision, nil
	}
	private, err := artifactDefault()
	if choice, chosenAt := s.privacyChoice(); choice != nil {
		return *choice, chosenAt, nil
	}
	return private, revision, err
}

func (s *Session) privacyChoice() (*bool, uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grant.StateChoice(), s.privacyRevision
}

// Done is closed when the subprocess exits.
func (s *Session) Done() <-chan struct{} { return s.done }

// TranscriptSnapshot is a read-only transcript prefix. Replay starts after
// Since in this session's stream.
type TranscriptSnapshot struct {
	Messages []TranscriptMessage
	Since    uint64
}

// AttachmentState separates the transcript's replay cursor from the sequence
// through which Running is authoritative. The retained replay can include
// settles older than the turn that was running when the ticket was minted.
type AttachmentState struct {
	Transcript TranscriptSnapshot
	Sequence   uint64
	Running    bool
	// Prepared reports that the original preparation lease is still unclaimed.
	Prepared bool
}

func (s *Session) attachmentStateLocked() AttachmentState {
	return AttachmentState{
		Transcript: s.attachmentSnapshotLocked(),
		Sequence:   s.eventSequence,
		Running:    s.streaming,
		Prepared:   s.prepared && !s.promptInFlight && !s.stopping && !s.closed,
	}
}

func (s *Session) AttachmentState() AttachmentState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.attachmentStateLocked()
}

// StreamSnapshot is the session state one page's stream ticket describes:
// the replay cursor and transcript baseline, the running/prepared flags, the
// active attachment set and the exact outcome of one requested attachment
// turn. Every field is read under the session and attachment locks together,
// so a terminal outcome is never paired with a cursor that precedes the
// turn's broadcast effects.
type StreamSnapshot struct {
	State             AttachmentState
	ActiveAttachments ActiveAttachmentState
	TurnOutcome       string
	RunningTurnID     string
}

func (s *Session) StreamSnapshot(turnID string) StreamSnapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attachmentMu.Lock()
	defer s.attachmentMu.Unlock()
	outcome := attachmentOutcomeUnknown
	if turnID != "" {
		if known := s.turnOutcomes[turnID]; known != "" {
			outcome = known
		}
	}
	return StreamSnapshot{
		State: s.attachmentStateLocked(),
		ActiveAttachments: ActiveAttachmentState{
			Attachments:        cloneAttachmentSummaries(s.activeAttachmentSummaries),
			AttachmentRevision: s.attachmentRevision,
		},
		TurnOutcome:   outcome,
		RunningTurnID: s.currentTurnID,
	}
}

// attachmentSnapshotLocked prefers the starting transcript plus full replay,
// which includes live-only notes. Once replay is trimmed, use the latest
// durable transcript and skip its events even if some of them are still
// retained.
func (s *Session) attachmentSnapshotLocked() TranscriptSnapshot {
	if s.oldestEventLocked() > 1 && s.settledTranscript.Since != 0 {
		return s.settledTranscript
	}
	return TranscriptSnapshot{Messages: s.transcriptBaseline}
}

func (s *Session) oldestEventLocked() uint64 {
	if len(s.backlog) != 0 {
		return s.backlog[0].Sequence
	}
	return s.eventSequence + 1
}

// Subscribe replays retained events, then streams live events. oldest is the
// first sequence available when the subscription starts (or the next sequence
// if nothing has been published). Excess clients receive a closed channel and
// oldest=0. Unsubscribe releases its queue and worker.
func (s *Session) Subscribe() (events <-chan StreamEvent, unsubscribe func(), oldest uint64) {
	events, unsubscribe, oldest, _ = s.SubscribeFrom(0, false)
	return
}

// SubscribeFrom is Subscribe for a page that resumes from cursor since.
//
// attached marks a page that installed the prefix its ticket carried and has
// not yet been shown an event on this stream, so those rows describe the
// session as it was when the ticket was minted. That prefix can be stale: a
// turn may settle, and retention move past since, before this subscription
// runs. prefix is then the transcript the server can vouch for now, and the
// caller resumes after prefix.Since instead of since.
//
// prefix is zero when the replay still covers every event from since — the
// page's own prefix plus that replay is then complete, and replaying is what
// keeps live-only rows, such as artifact notes, that a durable transcript does
// not carry. It is never behind since, so a page can only move its cursor
// forward. When it is set, it is still only what the session could cover:
// retention may have run past prefix.Since too, which the caller reports as a
// gap after the prefix.
//
// The prefix, its cursor, the retained events and oldest are read under one
// lock, so they describe the same moment of the session — the boundary between
// what the page is handed as a transcript and what it is replayed.
func (s *Session) SubscribeFrom(since uint64, attached bool) (events <-chan StreamEvent, unsubscribe func(), oldest uint64, prefix TranscriptSnapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := newEventSubscriber()
	if len(s.subs) >= maxSubscribers {
		close(sub.events)
		return sub.events, func() {}, 0, TranscriptSnapshot{}
	}
	oldest = s.oldestEventLocked()
	if attached && since < oldest-1 {
		// Replay cannot bridge from the page's cursor. Only a settlement that
		// landed after the ticket was minted can cover what it lost; without
		// one the page keeps its prefix and the stream reports the gap.
		if authoritative := s.attachmentSnapshotLocked(); authoritative.Since > since {
			prefix = authoritative
		}
	}
	for _, ev := range s.backlog {
		sub.enqueue(ev)
	}
	s.subs[sub] = struct{}{}
	go sub.run(s.done)
	return sub.events, func() {
		s.mu.Lock()
		sub.stop()
		// Release retained bytes before making capacity available to a new tab.
		<-sub.finished
		delete(s.subs, sub)
		s.mu.Unlock()
	}, oldest, prefix
}

// selectionFile is the file, in the session's work directory, that carries the
// elements the user selected to the subprocess. The extension's get_selection
// tool is told its path through EXHIBIT_SELECTION_FILE.
const selectionFile = "selection.json"

// sessionFileName is Pi's session file in the work directory.
const sessionFileName = "session.jsonl"

// tmpDirName is the sidecar's TMPDIR, inside the work directory: whatever Pi
// spills there is the session's, and leaves with the rest of the scratch.
const tmpDirName = "tmp"

// sessionCwd is the working directory of every session's subprocess.
const sessionCwd = "/"

// Prompt sends a user prompt, optionally with images and the elements the user
// selected in the artifact preview. If the agent is mid-stream the message is
// queued as a steering message.
//
// message is the user's own words and travels as-is. A selection is untrusted —
// an element's markup is the artifact's own, which a URL ingest took verbatim
// from a remote page — so none of it goes into the prompt: it is handed to the
// subprocess through a file, the prompt says only that elements were selected
// (a fixed sentence), and the model reads them with get_selection, which
// returns them as a tool result.
//
// timeZone is the IANA zone the person's browser reported with this prompt, or
// "" when it sent none; get_current_time reads it (Exh-yv8y).
func (s *Session) Prompt(ctx context.Context, message string, images []ImageContent, selection []string, timeZone string) error {
	return s.promptWithAttachments(ctx, message, images, selection, timeZone, false, nil, nil)
}

var ErrPromptWhileRunning = errors.New("a change is already running in this conversation")

// PromptIdle is used by Modify, whose queue starts new turns and never steers.
func (s *Session) PromptIdle(ctx context.Context, message string, images []ImageContent, selection []string, timeZone string) error {
	return s.promptWithAttachments(ctx, message, images, selection, timeZone, true, nil, nil)
}

// PromptHeldTo sends a prompt only if the conversation is held to
// expectPrivate — its own choice, or artifactDefault when it has none — at the
// moment the prompt is written to the agent (Exh-uf6a). Otherwise it sends
// nothing and returns ErrPrivacyChanged, so a change the person did not see
// when sending — a press that failed, another tab's, a new default — never
// starts a turn under access they did not expect. A conversation's own choice
// cannot change between the check and the write (SetStatePrivate waits for
// the write); the artifact's setting is read just before the prompt's
// selection and time zone are written, and a change after that is a newer
// choice, which applies to the turn's next request. idleOnly is
// [Session.PromptIdle]'s rule.
func (s *Session) PromptHeldTo(ctx context.Context, expectPrivate bool, artifactDefault func() (bool, error), idleOnly bool, message string, images []ImageContent, selection []string, timeZone string) error {
	return s.promptWithAttachments(ctx, message, images, selection, timeZone, idleOnly, func() error {
		private, _, err := s.StatePrivate(artifactDefault)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrPrivacyUnknown, err)
		}
		if private != expectPrivate {
			return ErrPrivacyChanged
		}
		return nil
	}, nil)
}

// prompt sends one prompt. heldTo, when set, is checked as the prompt is
// written to the agent, and a prompt it refuses is neither sent nor
// published: a running turn goes on reading its own selection and labelling
// its saves with its own prompt.
func (s *Session) promptWithAttachments(ctx context.Context, message string, images []ImageContent, selection []string, timeZone string, idleOnly bool, heldTo func() error, admission ResolvedAttachmentSet) error {
	s.promptMu.Lock()
	defer s.promptMu.Unlock()
	if s.grant != nil && s.grant.Scope().Document != "" {
		expected := GenerateWidgetPrompt
		switch s.grant.Scope().Document {
		case agentscope.Home:
			expected = GenerateHomePrompt
		case agentscope.ThemeSource:
			expected = UpdateThemesPrompt
		}
		if message != expected || len(images) != 0 || len(selection) != 0 || s.grant.Prompt() != "" || admission != nil {
			return errors.New("this one-shot session only accepts its server-generated prompt")
		}
	}
	s.mu.Lock()
	if idleOnly && s.streaming {
		s.mu.Unlock()
		return ErrPromptWhileRunning
	}
	waiting := s.hasPendingInteractions()
	if s.aborting {
		s.mu.Unlock()
		return ErrInteractionStopping
	}
	connectorPending, permissionPending, themePending := false, false, false
	for _, interaction := range s.interactions {
		if !interaction.Pending() {
			continue
		}
		switch interaction.Kind {
		case InteractionAPIConnector:
			connectorPending = true
		case InteractionPermission:
			permissionPending = true
		case InteractionTheme:
			themePending = true
		}
	}
	epoch := s.interactionEpoch
	s.mu.Unlock()
	if waiting {
		if connectorPending {
			return fmt.Errorf("%w: review the private connection card to continue, or stop this request; never send a key in chat", ErrConnectorPending)
		}
		if permissionPending {
			return ErrPermissionPending
		}
		if themePending {
			return ErrThemePending
		}
		return ErrQuestionPending
	}

	s.mu.Lock()
	if s.closed || s.stopping {
		s.mu.Unlock()
		return fmt.Errorf("agent session closed")
	}
	s.promptInFlight = true
	s.mu.Unlock()
	defer s.finishPromptAdmission()

	if admission != nil && s.attachmentSubmissionCancelled(admission.AttachmentSubmissionID()) {
		s.noteAttachmentAdmissionStopped(admission)
		return ErrAttachmentStoppedBeforeAcceptance
	}
	// The between-turns gate (av-99f4), inside promptMu so two concurrent
	// prompts cannot both pass it. It runs before the send because a session
	// over budget must not pay for the guardrail screen either.
	if err := s.capBeforePrompt(); err != nil {
		return err
	}
	var staged *stagedAttachments
	if admission != nil {
		if err := s.checkAttachmentRevision(admission); err != nil {
			return err
		}
		var stageErr error
		staged, stageErr = s.stageAttachments(admission)
		if stageErr != nil {
			return stageErr
		}
	}
	cleanupStaged := true
	defer func() {
		if cleanupStaged && staged != nil {
			s.discardStagedAttachments(staged)
		}
	}()
	if staged != nil {
		// A scoped Stop that cancels this screened admission holds promptMu
		// until its exact Pi abort is written, so a racing fresh send cannot
		// overtake the cancellation.
		defer s.waitAttachmentCancelAck(staged)
	}
	s.mu.Lock()
	steer := s.streaming
	s.lastActive = time.Now()
	s.guardBlocked = false
	s.guardInputFailed = false
	s.mu.Unlock()
	// The artifact versions the agent writes while answering this are labelled
	// with it (api.versionProvenance reads it off the grant). Published as the
	// prompt is written, once heldTo has let it through.
	publish := func() error {
		s.grant.SetPrompt(withoutHostNotices(message))
		if err := s.writeSelection(selection); err != nil {
			return err
		}
		return s.writeTimeZone(timeZone)
	}
	text := message
	if len(selection) > 0 {
		text += "\n\n" + selectionNotice(len(selection))
	}
	s.mu.Lock()
	notice := s.resumeNotice
	s.mu.Unlock()
	if notice != "" {
		text += "\n\n" + notice
	}

	promptRef := uuid.NewString()
	if staged != nil {
		promptRef = staged.ref
	}
	digest := attachmentPromptDigest(text)
	if staged != nil {
		staged.promptDigest = digest
	}
	keepPlainManifest := false
	if admission == nil {
		defer func() {
			s.attachmentMu.Lock()
			if s.plainPromptRef == promptRef {
				s.plainPromptRef = ""
			}
			if !keepPlainManifest {
				s.removePromptManifestLocked(promptRef)
			}
			s.attachmentMu.Unlock()
		}()
	}
	cmd := map[string]any{"type": "prompt", "message": attachmentPromptMarker(promptRef) + text}
	if len(images) > 0 {
		cmd["images"] = images
	}
	// Pi also refuses a busy prompt without streamingBehavior. Leave it
	// unset for Modify even if Go has not read the sidecar's start yet.
	if steer && !idleOnly {
		cmd["streamingBehavior"] = "steer"
	}

	var stop <-chan struct{}
	if staged != nil {
		stop = staged.stop
	}
	response, delivered, err := s.callPromptWithAdmission(ctx, cmd, func() error {
		if heldTo != nil {
			if err := heldTo(); err != nil {
				return err
			}
		}
		if err := publish(); err != nil {
			return err
		}
		release, err := s.acquireDecision(ctx)
		if err != nil {
			return err
		}
		defer release()
		if staged != nil && staged.submissionID != "" && s.attachmentSubmissionCancelled(staged.submissionID) {
			return ErrAttachmentStoppedBeforeAcceptance
		}
		s.mu.Lock()
		fenceErr := ErrInteractionStopping
		if !s.closed && !s.stopping && !s.aborting && s.interactionEpoch == epoch {
			fenceErr = ErrPromptWhileRunning
			if !idleOnly || !s.streaming {
				fenceErr = nil
				s.interactionsStopped = false
			}
		}
		s.mu.Unlock()
		if fenceErr != nil {
			return fenceErr
		}
		if staged != nil {
			var expected *uint64
			if admission != nil {
				expected = admission.ExpectedAttachmentRevision()
			}
			if err := s.armPendingAttachments(staged, expected); err != nil {
				return err
			}
			s.attachmentMu.Lock()
			staged.screening = true
			s.attachmentMu.Unlock()
		} else {
			s.attachmentMu.Lock()
			s.plainPromptRef = promptRef
			s.attachmentMu.Unlock()
			if err := s.ensurePromptAttachmentManifest(promptRef, digest); err != nil {
				s.attachmentMu.Lock()
				if s.plainPromptRef == promptRef {
					s.plainPromptRef = ""
				}
				s.attachmentMu.Unlock()
				return err
			}
		}
		return nil
	}, admission != nil, stop)
	resp := response.line
	if err != nil {
		// Once the prompt reached Pi, a dropped HTTP connection no longer
		// owns the admission: the extension binds it, refuses it, or the
		// turn settles/process ends and cleans it up.
		if delivered && admission != nil && !s.closedOrStopping() {
			cleanupStaged = false
		}
		return err
	}
	var r struct {
		Success bool   `json:"success"`
		Error   string `json:"error"`
		Data    struct {
			Disposition string `json:"disposition"`
		} `json:"data"`
	}
	if err := json.Unmarshal(resp, &r); err != nil {
		if delivered && admission != nil && !s.closedOrStopping() {
			cleanupStaged = false
		}
		return err
	}
	if !r.Success {
		return fmt.Errorf("prompt rejected: %s", r.Error)
	}
	if admission != nil && s.attachmentAdmissionStopped(staged) {
		cleanupStaged = true
		return ErrAttachmentStoppedBeforeAcceptance
	}
	s.mu.Lock()
	blocked := s.guardBlocked
	inputFailed := s.guardInputFailed
	s.mu.Unlock()
	if blocked {
		s.promptLanded(message)
		if admission != nil {
			return ErrAttachmentGuardRefused
		}
		return nil
	}
	if inputFailed || r.Data.Disposition == "handled" {
		// Pi's input hook handled the prompt without starting a turn. The
		// pending manifest and staged files belong to nobody now; the deferred
		// cleanup releases them so the next submission is not blocked.
		cleanupStaged = true
		if admission != nil {
			return ErrAttachmentInputUnavailable
		}
		return ErrPromptInputUnavailable
	}
	// The extension now owns the one-use pending set: it binds the accepted
	// user entry or explicitly fails and cleans up.
	cleanupStaged = false
	if staged != nil {
		s.noteAttachmentPromptAccepted(staged)
	} else {
		keepPlainManifest = true
	}
	s.promptLanded(message)
	return nil
}

func attachmentPromptDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// promptLanded records what a prompt reaching the agent settles: the
// conversation takes its name from the first one, and a resumed conversation
// has now been told it was resumed. A prompt the guardrail refused never
// reached the agent, so it settles neither — its words are not in the stored
// conversation, and the sentence it carried was never read.
func (s *Session) promptLanded(message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.guardBlocked {
		return
	}
	s.claimPreparationLocked()
	if s.title == "" {
		// The person's words name the conversation. The notes the session and the
		// host page append for the model are not what they said, so they are
		// stripped here as they are from a transcript (Exh-xj41).
		s.title = ConversationTitle(withoutHostNotices(message))
	}
	s.resumeNotice = ""
}

// The caller holds s.mu. agent_start also claims the session: its accepted
// input must survive even if the HTTP caller disconnects before RPC replies.
func (s *Session) claimPreparationLocked() {
	s.prepared = false
	if s.preparationTimer != nil {
		s.preparationTimer.Stop()
		s.preparationTimer = nil
	}
}

// timeZoneFile is the file, in the session's work directory, holding the IANA
// time zone the person's browser last reported. get_current_time reads it
// (EXHIBIT_TIME_ZONE_FILE); the instant comes from the subprocess's own clock.
const timeZoneFile = "timezone"

// ianaTimeZone admits the shape of an IANA zone name and nothing else, so the
// value that reaches the model through get_current_time cannot carry text.
var ianaTimeZone = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_+\-]{0,31}(/[A-Za-z0-9_+\-]{1,32}){0,2}$`)

// ValidTimeZone reports whether zone is empty or shaped like an IANA name.
// Whether the name exists is the tool's question: it falls back to UTC, and
// says so, for one its runtime does not know.
func ValidTimeZone(zone string) bool {
	return zone == "" || ianaTimeZone.MatchString(zone)
}

// writeTimeZone records the zone a prompt reported. A prompt without one
// leaves the last zone in place: an older tab or an API caller sends none, and
// the person has not moved because of it.
func (s *Session) writeTimeZone(zone string) error {
	if zone == "" {
		return nil
	}
	if !ValidTimeZone(zone) {
		return fmt.Errorf("invalid time zone")
	}
	path := filepath.Join(s.workDir, timeZoneFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(zone), 0o600); err != nil {
		return fmt.Errorf("write time zone: %w", err)
	}
	return os.Rename(tmp, path)
}

// writeSelection makes selection.json say exactly what the user selected with
// this prompt: the file is replaced, or removed when nothing was selected, so
// get_selection can never return the previous prompt's elements for a prompt
// that selected none. Written to a temporary name and renamed, so the
// subprocess never reads half a file.
func (s *Session) writeSelection(selection []string) error {
	path := filepath.Join(s.workDir, selectionFile)
	if len(selection) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("clear selection: %w", err)
		}
		return nil
	}
	b, err := json.Marshal(selection)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("write selection: %w", err)
	}
	return os.Rename(tmp, path)
}

// Abort asks pi to stop the current run.
func (s *Session) Abort(ctx context.Context) error {
	// A blocked pipe or unresponsive Pi must not strand Stop. kill does not
	// acquire the decision gate or writer lock, so the deadline can interrupt it.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	stopKill := context.AfterFunc(ctx, s.kill)
	defer stopKill()
	s.abortMu.Lock()
	defer s.abortMu.Unlock()
	release, err := s.acquireDecision(ctx)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.aborting = true
	s.finishDiagnosticsLocked(nil)
	s.interactionsStopped = true
	s.interactionEpoch++
	s.mu.Unlock()
	s.stopUnboundPendingAttachments()
	s.stopCurrentAttachmentTurn()
	// Retire actions before sending Stop, never after its acknowledgement.
	s.expireInteractions("")
	release()
	defer func() { s.mu.Lock(); s.aborting = false; s.mu.Unlock() }()
	_, err = s.roundTrip(ctx, map[string]any{"type": "abort"})
	return err
}

// roundTrip sends one RPC command and waits for its correlated response.
func (s *Session) roundTrip(ctx context.Context, cmd map[string]any) (json.RawMessage, error) {
	resp, err := s.call(ctx, cmd)
	return resp.line, err
}

// call is roundTrip keeping the recorded-usage snapshot beside the response.
func (s *Session) call(ctx context.Context, cmd map[string]any) (rpcResponse, error) {
	return s.callWithAdmission(ctx, cmd, nil)
}

// The optional admission check runs under the writer lock, immediately before
// a prompt reaches Pi. A prompt prepared before Stop cannot reopen its epoch.
func (s *Session) callWithAdmission(ctx context.Context, cmd map[string]any, admit func() error) (rpcResponse, error) {
	resp, _, err := s.rpcWithAdmission(ctx, cmd, admit, false, nil)
	return resp, err
}

// callPromptWithAdmission sends a prompt and reports whether the write reached
// Pi. waitAfterDelivery keeps an attachment admission alive across a dropped
// HTTP request once delivery is certain; Pi's response, guard refusal, the
// extension's bind/fail signal, settlement or process exit end it. stop wakes
// the exact pending admission when Stop cancels it before acceptance.
func (s *Session) callPromptWithAdmission(ctx context.Context, cmd map[string]any, admit func() error, waitAfterDelivery bool, stop <-chan struct{}) (rpcResponse, bool, error) {
	return s.rpcWithAdmission(ctx, cmd, admit, waitAfterDelivery, stop)
}

func (s *Session) rpcWithAdmission(ctx context.Context, cmd map[string]any, admit func() error, waitAfterDelivery bool, stop <-chan struct{}) (rpcResponse, bool, error) {
	id := uuid.New().String()
	cmd["id"] = id
	ch := make(chan rpcResponse, 1)

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return rpcResponse{}, false, fmt.Errorf("session closed")
	}
	s.pending[id] = ch
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.pending, id)
		s.mu.Unlock()
	}()

	line, err := json.Marshal(cmd)
	if err != nil {
		return rpcResponse{}, false, err
	}
	err = s.writePi(ctx, append(line, '\n'), admit)
	if err != nil {
		return rpcResponse{}, false, fmt.Errorf("write to pi: %w", err)
	}

	timeout := time.NewTimer(2 * time.Minute)
	defer timeout.Stop()
	ctxDone := ctx.Done()
	if waitAfterDelivery {
		ctxDone = nil
	}
	select {
	case resp := <-ch:
		return resp, true, nil
	case <-stop:
		return rpcResponse{}, false, ErrAttachmentStoppedBeforeAcceptance
	case <-s.done:
		return rpcResponse{}, true, fmt.Errorf("agent process exited")
	case <-timeout.C:
		return rpcResponse{}, true, fmt.Errorf("timed out waiting for pi response")
	case <-ctxDone:
		return rpcResponse{}, true, ctx.Err()
	}
}

// readLoop consumes pi's stdout: correlates responses, tracks streaming
// state, detects artifact saves, and broadcasts every event to subscribers.
func (s *Session) readLoop(stdout io.Reader) {
	defer close(s.readDone)
	reader := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, oversized, err := readEventLine(reader)
		if oversized {
			slog.Warn("discarded oversized pi event", slog.String("session_id", s.ID), slog.Int("limit_bytes", maxEventLineBytes))
		} else if len(line) > 0 {
			s.handleLine(bytes.TrimRight(line, "\r\n"))
		}
		if err != nil {
			return
		}
	}
}

func (s *Session) handleLine(line []byte) {
	var probe struct {
		Type       string `json:"type"`
		ID         string `json:"id"`
		ToolName   string `json:"toolName"`
		ToolCallID string `json:"toolCallId"`
		IsError    bool   `json:"isError"`
		// Usage, Message and Result are raw, and that is load-bearing. This
		// one probe parses every line Pi emits, and shapes collide across
		// event types: "message" is a *string* on an extension_ui_request
		// notification and an *object* on message_end, and a tool's result
		// can carry anything at all. A typed field here made json.Unmarshal
		// fail on the whole line, which silently dropped guard signals
		// before guardSignalOf ever saw them. Whatever is not understood
		// must cost the extraction, never the line.
		Usage   json.RawMessage `json:"usage"`
		Message json.RawMessage `json:"message"`
		Result  json.RawMessage `json:"result"`
	}
	sanitizeAttachmentDiagnostics := s.attachmentTurnCarriesPrivateFiles()
	attachmentSettledTurnID := ""
	attachmentSettledOutcome := ""
	if err := json.Unmarshal(line, &probe); err != nil {
		if sanitizeAttachmentDiagnostics {
			slog.Debug("unparseable pi output", slog.String("session_id", s.ID), slog.Bool("suppressed", true))
		} else {
			slog.Debug("unparseable pi output", slog.String("session_id", s.ID), slog.String("line", truncate(string(line), 200)))
		}
		return
	}

	if probe.Type == "extension_ui_request" {
		var message string
		if json.Unmarshal(probe.Message, &message) == nil {
			if size, ok := strings.CutPrefix(message, "exhibit_transcript_size:"); ok {
				s.settledFileSize = 0
				if n, err := strconv.ParseInt(size, 10, 64); err == nil && n > 0 {
					s.settledFileSize = n
				}
				return
			}
			if message == "exhibit_source:prepared" {
				s.broadcast([]byte(`{"type":"exhibit_source_prepared"}`))
				return
			}
			if detail, ok := strings.CutPrefix(message, "exhibit_attachments:"); ok {
				s.handleAttachmentSignal(detail)
				return
			}
		}
	}
	if verb, detail, ok := guardSignalOf(line); ok {
		s.handleGuardSignal(verb, detail)
		return
	}
	if probe.Type == "extension_ui_request" && (s.receiveQuestions(line) || s.receiveAPIConnector(line) || s.receivePermission(line) || s.receiveTheme(line)) {
		return
	}

	if probe.Type == "response" && probe.ID != "" {
		s.mu.Lock()
		ch := s.pending[probe.ID]
		recorded := s.usageRecorded
		s.mu.Unlock()
		if ch != nil {
			// copy: line's backing array is reused by the reader
			ch <- rpcResponse{line: json.RawMessage(bytes.Clone(line)), recorded: recorded}
		}
		return
	}

	switch probe.Type {
	case "agent_start":
		s.mu.Lock()
		s.claimPreparationLocked()
		s.streaming = true
		s.settled = false
		s.lastActive = time.Now()
		s.mu.Unlock()
	case "message_update":
		if u, ok := decodeUsage(probe.Usage); ok {
			s.noteStreamingUsage(u)
		}
	case "message_end":
		// The authoritative final message: role decides the row's source,
		// provider/model name the spend, usage is the meter.
		var msg struct {
			Role         string          `json:"role"`
			Provider     string          `json:"provider"`
			Model        string          `json:"model"`
			StopReason   string          `json:"stopReason"`
			ErrorMessage string          `json:"errorMessage"`
			Usage        json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(probe.Message, &msg) == nil {
			if msg.Role == "assistant" && msg.StopReason == "error" {
				errorDetail := msg.ErrorMessage
				if sanitizeAttachmentDiagnostics {
					errorDetail = platformAgentFailureMessage
				}
				// Keep provider diagnostics server-side before hosted events are
				// redacted. Log only the error, never the conversation payload.
				slog.Error("agent provider request failed", slog.String("session_id", s.ID),
					slog.String("provider", msg.Provider), slog.String("model", msg.Model),
					slog.String("err", errorDetail))
				s.noteAttachmentTurnProviderError(true)
			} else if msg.Role == "assistant" && msg.StopReason != "aborted" {
				s.noteAttachmentTurnProviderError(false)
			}
			if u, ok := decodeUsage(msg.Usage); ok {
				s.noteMessageUsage(msg.Role, msg.Provider, msg.Model, u)
			}
		}
	case "compaction_end":
		var res struct {
			Usage json.RawMessage `json:"usage"`
		}
		if json.Unmarshal(probe.Result, &res) == nil {
			if u, ok := decodeUsage(res.Usage); ok {
				s.noteCompactionUsage(u)
			}
		}
	case "turn_start":
		s.armTurnClock()
	case "turn_end":
		s.clearTurnClock()
	case "agent_settled":
		s.expireInteractions("")
		s.mu.Lock()
		s.finishDiagnosticsLocked(nil)
		s.streaming = false
		s.settled = true
		s.lastActive = time.Now()
		s.mu.Unlock()
		s.cleanupPendingAttachmentsOnSettle()
		attachmentSettledTurnID, attachmentSettledOutcome = s.finishAttachmentTurnOnSettleWithOutcome()
		s.clearTurnClock()
		// The settle is where the ledger is squared with Pi's own totals —
		// usage sources that emit no event (tool-reported usage, cache
		// warming) are recorded here as the difference (av-2yws). The
		// response in flight is flushed here, on the read loop, so the flush
		// can only ever see this turn's response and never a later one's.
		s.flushInFlightUsage()
		go s.reconcileUsage()
	case "tool_execution_end":
		if probe.ToolCallID != "" {
			s.expireInteractions(probe.ToolCallID)
		}
		var res struct {
			Details map[string]any `json:"details"`
		}
		if !probe.IsError && json.Unmarshal(probe.Result, &res) == nil {
			switch res.Details["exhibit"] {
			case "questions_answered":
				if res.Details["blocked"] == true {
					requestID, _ := res.Details["requestId"].(string)
					s.blockQuestionReply(requestID, probe.ToolCallID)
				}
			case "artifact_saved":
				s.noteArtifactSaved(res.Details)
			case "state_changed":
				s.noteStateChanged(res.Details)
			case "widget_saved":
				s.noteWidgetSaved(res.Details)
			case "home_widget_saved":
				if id := s.ArtifactID(); id != "" && res.Details["artifactId"] == id {
					fields := map[string]any{
						"type": "exhibit_home_widget_saved", "artifactId": id,
						"versionCreated": detailsVersionCreated(res.Details),
					}
					s.addAttachmentEffectTurnID(fields)
					event, _ := json.Marshal(fields)
					s.broadcast(event)
				}
			case "connection_requested":
				s.noteConnectionRequested(res.Details)
			}
		}
	}

	line = s.attachmentEchoMetadata(line, probe.Type, probe.Message)
	line = s.attachmentEventMetadata(line, probe.Type, attachmentSettledTurnID, attachmentSettledOutcome)
	if sanitizeAttachmentDiagnostics {
		line = redactAttachmentProviderDiagnostics(line)
	}
	sequence := s.broadcast(s.redact(line))
	if probe.Type == "agent_settled" {
		size := s.settledFileSize
		s.settledFileSize = 0
		if artifactID := s.ArtifactID(); artifactID != "" {
			s.persisting.Add(1)
			go func() {
				defer s.persisting.Done()
				s.persistTranscript(artifactID, sequence, size)
			}()
		}
	}
}

// redact applies the platform-mode filter to one event line on its way out of
// this process. It is the one place the manager's HideModelIdentity setting is
// consulted.
func (s *Session) redact(doc []byte) []byte {
	if !s.hideModelIdentity {
		return doc
	}
	return redactModelIdentity(doc)
}

// detailsVersionCreated reports whether a successful save tool recorded an
// artifact version. Older tool results omit the flag; their saves keep the
// previous meaning and count as version-creating.
func detailsVersionCreated(details map[string]any) bool {
	created, ok := details["versionCreated"].(bool)
	return !ok || created
}

// noteArtifactSaved emits the synthetic event the chat UI uses to re-render
// the live preview, after a create/update tool call lands.
//
// The id comes from the session's grant, which the API's create handler bound
// from the row it wrote — not from the tool result, whose contents are shaped
// by model-supplied arguments. A session therefore cannot be talked into
// pointing its own preview, transcript, or scope at somebody else's artifact
// (av-e0yj). The same is true of the two note* functions below: all three read
// s.ArtifactID(), so the session has exactly one notion of what it is working
// on and nothing the model emits can move it.
func (s *Session) noteArtifactSaved(details map[string]any) {
	artifactID := s.ArtifactID()
	if artifactID == "" {
		slog.Warn("agent reported a save with no artifact bound to the session",
			slog.String("session_id", s.ID))
		return
	}
	fields := map[string]any{
		"type":           "exhibit_artifact_saved",
		"artifactId":     artifactID,
		"action":         details["action"],
		"title":          details["title"],
		"renderUrl":      details["renderUrl"],
		"footprint":      details["footprint"],
		"warnings":       details["warnings"],
		"versionCreated": detailsVersionCreated(details),
	}
	s.addAttachmentEffectTurnID(fields)
	ev, _ := json.Marshal(fields)
	s.broadcast(ev)
}

// noteStateChanged asks the live preview to refresh after a committed
// action or legacy state edit. A refusal never carries this event.
func (s *Session) noteStateChanged(details map[string]any) {
	artifactID := s.ArtifactID()
	if artifactID == "" {
		return
	}
	fields := map[string]any{
		"type":       "exhibit_state_changed",
		"artifactId": artifactID,
		"action":     details["action"],
		"key":        details["key"],
	}
	s.addAttachmentEffectTurnID(fields)
	ev, _ := json.Marshal(fields)
	s.broadcast(ev)
}

// noteWidgetSaved is the set_widget counterpart (av-fafu). It stays a distinct
// event rather than reusing exhibit_artifact_saved because the two mean
// different things to the chat UI — the artifact's live preview did not change,
// only the tile beside it — and because a widget save carries its own warning:
// origins the artifact's allowlist does not cover, which the browser will block.
func (s *Session) noteWidgetSaved(details map[string]any) {
	artifactID := s.ArtifactID()
	if artifactID == "" {
		return
	}
	fields := map[string]any{
		"type":           "exhibit_widget_saved",
		"artifactId":     artifactID,
		"widgetUrl":      details["widgetUrl"],
		"unapproved":     details["unapproved"],
		"versionCreated": detailsVersionCreated(details),
	}
	s.addAttachmentEffectTurnID(fields)
	ev, _ := json.Marshal(fields)
	s.broadcast(ev)
}

func (s *Session) noteConnectionRequested(details map[string]any) {
	artifactID := s.ArtifactID()
	if artifactID == "" {
		return
	}
	ev, _ := json.Marshal(map[string]any{
		"type": "exhibit_connection_requested", "artifactId": artifactID,
		"provider": details["provider"], "requestId": details["requestId"],
	})
	s.broadcast(ev)
}

// persistTranscript stores the conversation with the artifact, tied to the
// version the artifact is at (av-y7td). Runs after each settled turn, so what is
// kept tracks the conversation as it grows, and is exactly what Pi would start
// from if the conversation were resumed: its own session file, read back.
func (s *Session) persistTranscript(artifactID string, sequence uint64, size int64) {
	releasePersist, _ := s.acquirePersist(context.Background())
	defer releasePersist()
	if sequence != 0 && sequence <= s.persistedSequence {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	file, err := readSessionFile(s.sessionFile, size)
	if err != nil {
		slog.Warn("transcript read failed", slog.String("session_id", s.ID), slog.String("err", err.Error()))
		s.broadcastTranscriptUnsaved()
		return
	}
	if file == "" {
		return // Pi has written nothing yet
	}
	file = sanitizeAttachmentSessionDiagnostics(file)
	s.mu.Lock()
	title := s.title
	committedThemes := append([]committedTheme(nil), s.committedThemes...)
	s.mu.Unlock()
	var statePrivate *bool
	if s.grant != nil {
		statePrivate = s.grant.StateChoice()
	}
	// Older sidecars can still save their file, but only a Pi-provided
	// boundary can be paired with an SSE cursor.
	var snapshot TranscriptSnapshot
	if sequence > 0 && size > 0 {
		snapshot = TranscriptSnapshot{Messages: projectSessionFile(file, committedThemes), Since: sequence}
	}
	// The session's owner, not the artifact's: a transcript can only attach to
	// an artifact this session's owner actually holds, so an artifact id the
	// model invented (or lifted from another library) fails with ErrNotFound
	// instead of writing across the tenant boundary.
	err = s.mgr.st.SaveTranscript(ctx, s.OwnerID, store.Transcript{
		ArtifactID: artifactID, SessionID: s.ID, Title: title, SessionFile: file,
		StatePrivate: statePrivate,
	})
	if err == nil && len(committedThemes) > 0 {
		err = s.mgr.st.SetTranscriptThemeChoices(ctx, s.OwnerID, artifactID, s.ID, title, encodeCommittedThemes(committedThemes))
	}
	if err != nil {
		slog.Warn("transcript save failed", slog.String("session_id", s.ID), slog.String("err", err.Error()))
		s.broadcastTranscriptUnsaved()
		return
	}
	s.markAttachmentsPersisted(file)
	if sequence > 0 {
		s.persistedSequence = sequence
	}
	if snapshot.Since > 0 {
		s.mu.Lock()
		s.settledTranscript = snapshot
		s.mu.Unlock()
	}
}

// maxSessionFileBytes bounds what is kept of one conversation. A session file
// holds every tool result in full — each read of the artifact is a copy of it —
// so it grows with the artifact as well as with the talk, and a conversation
// that outgrows this stops being kept rather than growing the database without
// limit. The live session is unaffected.
const maxSessionFileBytes = 64 << 20

// readSessionFile reads the exact settled prefix when Pi supplied its size.
// Without a boundary it still saves whole lines, ignoring a partial append.
func readSessionFile(path string, size int64) (string, error) {
	if size > maxSessionFileBytes {
		return "", fmt.Errorf("session file exceeds the %d bytes kept", maxSessionFileBytes)
	}
	file, err := os.Open(path)
	if size == 0 && errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer file.Close()
	if size == 0 {
		return readSessionContents(file, maxSessionFileBytes)
	}
	prefix, err := readSessionContents(io.LimitReader(file, size), size)
	if err == nil && int64(len(prefix)) != size {
		return "", errors.New("session file does not contain the full settled prefix")
	}
	return prefix, err
}

// Read one overflow byte before inspecting complete lines: an oversized
// unfinished entry must not bypass the limit or allocate its full contents.
func readSessionContents(reader io.Reader, limit int64) (string, error) {
	b, err := io.ReadAll(io.LimitReader(reader, limit+1))
	if err != nil {
		return "", err
	}
	if int64(len(b)) > limit {
		return "", fmt.Errorf("session file exceeds the %d bytes kept", limit)
	}
	end := bytes.LastIndexByte(b, '\n')
	if end < 0 {
		return "", nil
	}
	return string(b[:end+1]), nil
}

func (s *Session) broadcast(line []byte) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(line) > maxEventLineBytes {
		return 0
	}
	// Own the retained bytes: a trimmed record may otherwise keep a much
	// larger reader allocation alive than the byte budget accounts for.
	s.eventSequence++
	if s.mobile != nil {
		s.mobile.observe(line)
	}
	event := StreamEvent{Sequence: s.eventSequence, Data: bytes.Clone(line)}
	s.backlog = append(s.backlog, event)
	s.backlogBytes += len(line)
	for len(s.backlog) > maxBacklog || s.backlogBytes > maxEventQueueBytes {
		s.backlogBytes -= len(s.backlog[0].Data)
		s.backlog[0] = StreamEvent{}
		s.backlog = s.backlog[1:]
	}
	for sub := range s.subs {
		sub.enqueue(event)
	}
	return event.Sequence
}

// drainStderr surfaces pi's stderr in the server log.
func (s *Session) drainStderr(stderr io.Reader) {
	sc := bufio.NewScanner(stderr)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		if s.attachmentTurnCarriesPrivateFiles() {
			slog.Debug("pi stderr", slog.String("session_id", s.ID), slog.Bool("suppressed", true))
			continue
		}
		slog.Debug("pi stderr", slog.String("session_id", s.ID), slog.String("line", sc.Text()))
	}
}

// finish marks the session closed after subprocess exit and tells subscribers.
func (s *Session) finish() {
	s.mu.Lock()
	if s.preparationTimer != nil {
		s.preparationTimer.Stop()
		s.preparationTimer = nil
	}
	s.mu.Unlock()
	// Whatever the response in flight had reported is flushed first: a
	// subprocess killed mid-turn never sends message_end, and that spend is
	// exactly the spend this ticket exists to attribute (av-2yws).
	s.clearTurnClock()
	s.flushInFlightUsage()
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.decisionsClosed = true
	s.streaming = false
	s.mu.Unlock()
	s.finishAttachmentTurnOnExit()
	s.expireInteractions("")
	// The credential dies with the process that held it.
	s.mgr.cfg.Credentials.Revoke(s.grant)
	ev, _ := json.Marshal(map[string]string{"type": "exhibit_session_closed"})
	s.broadcast(ev)
	close(s.done)
	go s.removeScratch()
}

// removeScratch deletes the session's work directory once nothing can still
// need it: the process has exited, everything it printed has been read, and the
// last settled turn is stored. The conversation's home is the database; the
// directory held a working copy, and leaving it behind would keep a conversation
// on disk after the account that owned it was erased.
func (s *Session) removeScratch() {
	<-s.readDone
	s.mu.Lock()
	s.decisionsClosed = true
	s.mu.Unlock()
	s.activeDecisions.Wait()
	s.persisting.Wait()
	// A privacy change still being kept finishes before a resume can read the
	// record; any later one sees the session closed (SetStatePrivate).
	releasePersist, err := s.acquirePersist(context.Background())
	if err == nil {
		releasePersist()
	}
	// A dead process must not be offered as a resumable live session. Wait
	// until its final transcript is stored before freeing its identity.
	s.mgr.mu.Lock()
	if s.mgr.sessions[s.ID] == s {
		delete(s.mgr.sessions, s.ID)
	}
	s.mgr.mu.Unlock()
	if err := os.RemoveAll(s.workDir); err != nil {
		slog.Warn("remove session scratch directory", slog.String("session_id", s.ID), slog.String("err", err.Error()))
	}
}

func (s *Session) kill() {
	s.mu.Lock()
	if s.preparationTimer != nil {
		s.preparationTimer.Stop()
		s.preparationTimer = nil
	}
	s.mu.Unlock()
	s.markStopping()
	s.expireInteractions("")
	s.mgr.cfg.Credentials.Revoke(s.grant)
	_ = s.stdin.Close()
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
}

func (s *Session) markStopping() {
	s.mu.Lock()
	s.stopping = true
	s.finishDiagnosticsLocked(nil)
	s.interactionsStopped = true
	s.interactionEpoch++
	s.mu.Unlock()
	s.stopCurrentAttachmentTurn()
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// paidByFor names the provider-billing side of a session for the usage
// ledger.
func paidByFor(platformPaid bool) string {
	if platformPaid {
		return store.PaidByPlatform
	}
	return store.PaidByUser
}

// MaterializeGuard writes the usage-policy screen (ext/guard.ts) and the
// prompt templates it reads into dir, for another Pi extension that imports
// it. The artifact inference worker screens platform-paid calls with the same
// screen the agent uses (Exh-hwjg), so the two can never disagree about the
// policy or how a verdict is reached.
func MaterializeGuard(dir string) error {
	src, err := extFS.ReadFile("ext/guard.ts")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "guard.ts"), src, 0o644); err != nil {
		return fmt.Errorf("materialize guard: %w", err)
	}
	return materializeExtPrompts(filepath.Join(dir, "prompts"))
}
