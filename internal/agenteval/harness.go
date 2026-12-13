package agenteval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/api"
	"github.com/momja/Exhibit/internal/blob"
	"github.com/momja/Exhibit/internal/mockllm"
	"github.com/momja/Exhibit/internal/secrets"
	"github.com/momja/Exhibit/internal/store"
)

// ownerID is the single owner of an eval instance: it runs with no login, as a
// single-user self-hosted instance does, so every request is owner 1.
const ownerID int64 = 1

// harness is one isolated Exhibit instance configured as a variant: its own
// database, blob directory, API server and agent manager. It is the same code
// the production server runs, assembled in process, so what an eval measures
// is what a user gets — the real tools extension calling the real API.
type harness struct {
	variant      Variant
	systemPrompt string
	token        string
	baseURL      string
	client       *http.Client
	mgr          *agent.Manager
	close        func()
}

// harnessConfig is what every variant's instance shares.
type harnessConfig struct {
	PiBin   string
	WorkDir string
	// Env looks up API keys. It is os.Getenv unless an env file was loaded.
	Env func(string) string
}

// newHarness boots an instance for one variant under cfg.WorkDir/<variant>.
func newHarness(cfg harnessConfig, s *Suite, v Variant) (*harness, error) {
	root := filepath.Join(cfg.WorkDir, v.Name)
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, err
	}
	var cleanups []func()
	cleanup := func() {
		for i := len(cleanups) - 1; i >= 0; i-- {
			cleanups[i]()
		}
	}
	fail := func(err error) (*harness, error) { cleanup(); return nil, err }

	apiKey, err := variantKey(cfg.Env, v)
	if err != nil {
		return nil, err
	}
	rolePrompt, err := variantRolePrompt(s, v)
	if err != nil {
		return nil, err
	}

	st, err := store.OpenSQLite(filepath.Join(root, "exhibit.db"))
	if err != nil {
		return nil, fmt.Errorf("open store: %w", err)
	}
	cleanups = append(cleanups, func() { st.Close() })
	bl, err := blob.NewFSStore(filepath.Join(root, "blobs"))
	if err != nil {
		return fail(fmt.Errorf("open blob store: %w", err))
	}
	box, err := secrets.Load("agent-eval", "")
	if err != nil {
		return fail(err)
	}

	// The listener comes first because the router needs its own origin, and
	// the agent's tools call back into it.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return fail(err)
	}
	appOrigin := "http://" + ln.Addr().String()

	var mockURL string
	if v.Provider == "exhibit-mock" {
		llm := httptest.NewServer(mockllm.Handler())
		cleanups = append(cleanups, llm.Close)
		mockURL = llm.URL
	}

	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{
		PiBin:           cfg.PiBin,
		WorkRoot:        filepath.Join(root, "agent"),
		APIBaseURL:      appOrigin,
		Credentials:     creds,
		MockLLMURL:      mockURL,
		IdleTimeout:     time.Hour,
		SystemPrompt:    rolePrompt,
		ThinkingLevel:   v.Thinking,
		ExcludeTools:    v.ExcludeTools,
		ExtraExtensions: v.Extensions,
	}, st)
	if err != nil {
		return fail(fmt.Errorf("start agent manager: %w", err))
	}

	token := "eval-" + v.Name
	router := api.NewRouter(api.Config{
		Store:            st,
		Blob:             bl,
		AppOrigin:        appOrigin,
		RenderOrigin:     "http://render.invalid",
		AuthToken:        token,
		Secrets:          box,
		Agent:            mgr,
		AgentCredentials: creds,
		MockEnabled:      mockURL != "",
		// The instance's own key, so no per-owner key row is needed. The
		// manager is not told to hide model identity, so usage and errors keep
		// their provider detail for the report.
		PlatformAgentKey: &api.PlatformKey{Provider: v.Provider, Model: v.Model, APIKey: apiKey},
	})
	srv := &http.Server{Handler: router, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	cleanups = append(cleanups, func() { _ = srv.Close() })

	return &harness{
		variant:      v,
		systemPrompt: mgr.SystemPrompt(agent.CreateOpts{PlatformPaid: true}),
		token:        token,
		baseURL:      appOrigin,
		client:       &http.Client{Timeout: 2 * time.Minute},
		mgr:          mgr,
		close:        cleanup,
	}, nil
}

// variantKey finds the provider key for a variant without ever printing it.
func variantKey(env func(string) string, v Variant) (string, error) {
	if v.Provider == "exhibit-mock" {
		return "mock-key", nil
	}
	name := v.APIKeyEnv
	if name == "" {
		var ok bool
		if name, ok = agent.ProviderKeyEnv(v.Provider); !ok {
			return "", fmt.Errorf("variant %q: unknown provider %q", v.Name, v.Provider)
		}
	} else if !agent.KnownProvider(v.Provider) {
		return "", fmt.Errorf("variant %q: unknown provider %q", v.Name, v.Provider)
	}
	key := env(name)
	if key == "" {
		return "", fmt.Errorf("variant %q: %s is not set (load it with -env-file or export it)", v.Name, name)
	}
	return key, nil
}

// variantRolePrompt is the role prompt override a variant asks for, or "" for
// Exhibit's default.
func variantRolePrompt(s *Suite, v Variant) (string, error) {
	role := ""
	if v.SystemPromptFile != "" {
		b, err := os.ReadFile(s.Path(v.SystemPromptFile))
		if err != nil {
			return "", fmt.Errorf("variant %q: %w", v.Name, err)
		}
		role = strings.TrimRight(string(b), "\n")
	}
	if extra := v.SystemPromptAppend; extra != "" {
		if path, ok := strings.CutPrefix(extra, "@"); ok {
			b, err := os.ReadFile(s.Path(path))
			if err != nil {
				return "", fmt.Errorf("variant %q: %w", v.Name, err)
			}
			extra = string(b)
		}
		if role == "" {
			role = agent.RolePrompt()
		}
		role += "\n\n" + strings.TrimSpace(extra)
	}
	return role, nil
}

// conversation is what one case's session produced, before any scoring.
type conversation struct {
	ArtifactID string
	Title      string
	Source     string
	Widget     string
	Export     []byte
	Reply      string
	Process    Process
	Events     [][]byte
}

// converse runs one case: a session in create mode (or on the seeded
// artifact), the prompt, each follow-up after the previous turn settles, then
// the saved artifact read back through the API.
func (h *harness) converse(ctx context.Context, c Case) (*conversation, error) {
	ctx, cancel := context.WithTimeout(ctx, c.Timeout.Duration)
	defer cancel()

	sessionReq := map[string]any{}
	if c.Seed != nil {
		id, err := h.seedArtifact(ctx, c.Seed)
		if err != nil {
			return nil, fmt.Errorf("seed artifact: %w", err)
		}
		sessionReq["artifact_id"] = id
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := h.call(ctx, "POST", "/api/agent/sessions", sessionReq, &created); err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}
	session := h.mgr.Get(ownerID, created.ID)
	if session == nil {
		return nil, errors.New("session vanished right after it was created")
	}
	defer h.mgr.Close(ownerID, created.ID)
	events, unsubscribe := session.Subscribe()
	defer unsubscribe()

	conv := &conversation{Process: Process{ToolCalls: map[string]int{}}}
	tracker := newEventTracker(&conv.Process)
	var convErr error
	for i, message := range append([]string{c.Prompt}, c.Followups...) {
		if err := h.call(ctx, "POST", "/api/agent/sessions/"+created.ID+"/prompt",
			map[string]any{"message": message}, nil); err != nil {
			convErr = fmt.Errorf("send message %d: %w", i+1, err)
			break
		}
		if err := h.awaitSettle(ctx, session, events, c, conv, tracker); err != nil {
			convErr = fmt.Errorf("message %d: %w", i+1, err)
			break
		}
	}
	conv.Reply = tracker.lastReply

	conv.ArtifactID = session.ArtifactID()
	if conv.ArtifactID == "" {
		if convErr == nil {
			convErr = errors.New("the agent never saved an artifact")
		}
		return conv, convErr
	}
	// Whatever was saved is read back even when the conversation failed part
	// way, so a timed-out run still shows what it got to; its error stays on
	// the record. The read gets its own deadline, since ctx may be spent.
	readCtx, cancelRead := context.WithTimeout(context.Background(), time.Minute)
	defer cancelRead()
	if err := h.readArtifact(readCtx, conv); err != nil && convErr == nil {
		convErr = err
	}
	return conv, convErr
}

// seedArtifact stores a case's starting artifact through the same API a
// person's upload, widget save and storage writes go through, and returns its
// id. Each run gets a fresh copy, so one run's edits never reach another's.
func (h *harness) seedArtifact(ctx context.Context, sd *Seed) (string, error) {
	var created struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := h.call(ctx, "POST", "/api/artifacts", map[string]any{"body": sd.source}, &created); err != nil {
		return "", fmt.Errorf("create: %w", err)
	}
	id := created.Artifact.ID
	if id == "" {
		return "", errors.New("create returned no id")
	}
	if sd.widget != "" {
		if err := h.call(ctx, "PUT", "/api/artifacts/"+id+"/widget", map[string]any{"body": sd.widget}, nil); err != nil {
			return "", fmt.Errorf("widget: %w", err)
		}
	}
	for key, value := range sd.state {
		if err := h.call(ctx, "PUT", "/api/artifacts/"+id+"/state", map[string]any{"key": key, "value": value}, nil); err != nil {
			return "", fmt.Errorf("state %q: %w", key, err)
		}
	}
	return id, nil
}

// awaitSettle consumes events until the turn settles, answering any questions
// the agent asks along the way.
func (h *harness) awaitSettle(ctx context.Context, session *agent.Session, events <-chan []byte, c Case, conv *conversation, tracker *eventTracker) error {
	for {
		select {
		case <-ctx.Done():
			_ = session.Abort(context.Background())
			return fmt.Errorf("timed out after %s", c.Timeout.Duration)
		case <-session.Done():
			return errors.New("the agent process exited before the turn settled")
		case raw, ok := <-events:
			if !ok {
				return errors.New("the event stream closed before the turn settled")
			}
			if keepEvent(raw) {
				conv.Events = append(conv.Events, raw)
			}
			ev := tracker.observe(raw)
			switch ev.Type {
			case "agent_settled":
				if tracker.providerError != "" {
					return fmt.Errorf("provider error: %s", tracker.providerError)
				}
				return nil
			case "exhibit_questions":
				if !ev.Pending {
					continue
				}
				if _, ok := session.Questions(ev.RequestID); !ok {
					continue
				}
				conv.Process.Questions++
				if err := session.AnswerQuestions(ev.RequestID, agent.QuestionResponse{Message: c.QuestionReply}); err != nil &&
					!errors.Is(err, agent.ErrQuestionExpired) {
					return fmt.Errorf("answer questions: %w", err)
				}
			}
		}
	}
}

// readArtifact reads what was saved through the same API a browser uses.
func (h *harness) readArtifact(ctx context.Context, conv *conversation) error {
	var art struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}
	if err := h.call(ctx, "GET", "/api/artifacts/"+conv.ArtifactID+"?body=true", nil, &art); err != nil {
		return fmt.Errorf("read artifact: %w", err)
	}
	conv.Title, conv.Source = art.Title, art.Body

	var widget struct {
		Body string `json:"body"`
	}
	if err := h.call(ctx, "GET", "/api/artifacts/"+conv.ArtifactID+"/widget", nil, &widget); err != nil &&
		!strings.Contains(err.Error(), "404") {
		return fmt.Errorf("read widget: %w", err)
	}
	conv.Widget = widget.Body

	export, err := h.raw(ctx, "GET", "/api/artifacts/"+conv.ArtifactID+"/export")
	if err != nil {
		return fmt.Errorf("export artifact: %w", err)
	}
	conv.Export = export
	return nil
}

func (h *harness) call(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.baseURL+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, strings.TrimSpace(string(data)))
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (h *harness) raw(ctx context.Context, method, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, h.baseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+h.token)
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("%s %s: %d", method, path, resp.StatusCode)
	}
	return data, err
}
