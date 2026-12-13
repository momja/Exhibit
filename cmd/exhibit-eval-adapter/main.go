// Command exhibit-eval-adapter gives a local evaluation client an isolated
// Exhibit instance. See https://github.com/momja/exhibit-eval for the client.
// Only the parent process gets the temporary bearer token, over stdout.
package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/api"
	"github.com/momja/Exhibit/internal/blob"
	"github.com/momja/Exhibit/internal/mockllm"
	"github.com/momja/Exhibit/internal/secrets"
	"github.com/momja/Exhibit/internal/store"
)

const protocol = 1

type config struct {
	Protocol     int      `json:"protocol"`
	WorkDir      string   `json:"work_dir"`
	PiBin        string   `json:"pi_bin"`
	Provider     string   `json:"provider"`
	Model        string   `json:"model"`
	APIKey       string   `json:"api_key"`
	Role         string   `json:"role"`
	Thinking     string   `json:"thinking"`
	ExcludeTools []string `json:"exclude_tools"`
	Extensions   []string `json:"extensions"`
}

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "exhibit-eval-adapter:", err)
		os.Exit(1)
	}
}

func run(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 1 {
		return errors.New("expected describe or serve")
	}
	switch args[0] {
	case "describe":
		var revision string
		if build, ok := debug.ReadBuildInfo(); ok {
			for _, setting := range build.Settings {
				if setting.Key == "vcs.revision" {
					revision = setting.Value
				}
			}
		}
		return json.NewEncoder(out).Encode(map[string]any{
			"protocol": protocol, "revision": revision, "role": agent.RolePrompt(), "provider_env": agent.ProviderKeyEnvs(),
		})
	case "serve":
		var cfg config
		dec := json.NewDecoder(in)
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			return errors.New("invalid configuration on stdin")
		}
		if cfg.Protocol != protocol || cfg.PiBin == "" || cfg.WorkDir == "" || !agent.KnownProvider(cfg.Provider) || cfg.APIKey == "" {
			return errors.New("unsupported protocol or incomplete configuration")
		}
		return serve(cfg, in, out)
	default:
		return errors.New("expected describe or serve")
	}
}

func serve(cfg config, in io.Reader, out io.Writer) error {
	// Refuse to reuse another variant's files or an existing user database.
	if err := os.Mkdir(cfg.WorkDir, 0700); err != nil {
		return err
	}
	st, err := store.OpenSQLite(filepath.Join(cfg.WorkDir, "exhibit.db"))
	if err != nil {
		return err
	}
	defer func() { _ = st.Close() }()
	bl, err := blob.NewFSStore(filepath.Join(cfg.WorkDir, "blobs"))
	if err != nil {
		return err
	}
	box, err := secrets.Load(rand.Text(), "")
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer func() { _ = ln.Close() }()
	origin := "http://" + ln.Addr().String()
	var mockURL string
	if cfg.Provider == "exhibit-mock" {
		llm := httptest.NewServer(mockllm.Handler())
		defer llm.Close()
		mockURL = llm.URL
	}
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{
		PiBin: cfg.PiBin, WorkRoot: filepath.Join(cfg.WorkDir, "agent"), APIBaseURL: origin, Credentials: creds,
		MockLLMURL: mockURL, IdleTimeout: time.Hour, SystemPrompt: cfg.Role, ThinkingLevel: cfg.Thinking,
		ExcludeTools: cfg.ExcludeTools, ExtraExtensions: cfg.Extensions,
	}, st)
	if err != nil {
		return err
	}
	token := rand.Text()
	router := api.NewRouter(api.Config{
		Store: st, Blob: bl, AppOrigin: origin, RenderOrigin: "http://render.invalid", AuthToken: token,
		Secrets: box, Agent: mgr, AgentCredentials: creds, MockEnabled: mockURL != "",
		PlatformAgentKey: &api.PlatformKey{Provider: cfg.Provider, Model: cfg.Model, APIKey: cfg.APIKey},
	})
	srv := &http.Server{Handler: router, ReadHeaderTimeout: 10 * time.Second}
	defer func() { _ = srv.Close() }()
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(ln) }()
	if err := json.NewEncoder(out).Encode(map[string]any{
		"protocol": protocol, "url": origin, "token": token, "system_prompt": mgr.SystemPrompt(agent.CreateOpts{PlatformPaid: true}),
	}); err != nil {
		return err
	}
	// EOF also shuts down the adapter if the parent crashes.
	go func() { _, err := io.Copy(io.Discard, in); stopped <- err }()
	return <-stopped
}
