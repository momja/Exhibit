package artifactactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/momja/Exhibit/internal/chromium"
)

// Action is one action an artifact defines, as an agent sees it.
type Action struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Params      json.RawMessage `json:"params"`
}

// Result is what one run did: the handler's return value and the state it
// changed. A nil value in Changes means the handler removed that key.
type Result struct {
	Result  json.RawMessage    `json:"result"`
	Changes map[string]*string `json:"changes"`
}

// Error is an action's own refusal: an unknown name, arguments its schema
// rejects, or a handler that threw. Message is the artifact's text, which the
// caller hands on as data.
type Error struct {
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

// ErrNoRuntime is a page that never installed the actions runtime: not an
// artifact document, or one the render surface refused to serve top-level.
var ErrNoRuntime = errors.New("the artifact did not load in the action runner")

const (
	// timeout bounds one run end to end, page load included.
	timeout = 20 * time.Second
	// settle is how long a page may take, after its load event, to define the
	// action asked for. Most define theirs while their script first runs; this
	// covers a tool that defines them after an await.
	settle = 2 * time.Second
	// MaxResultBytes bounds what one run may hand back. An agent reads it, and
	// state the handler wrote is reported by key, not by value.
	MaxResultBytes = 1 << 20
)

// Runner runs artifacts' actions in the operator's headless Chromium.
//
// Every run gets a browser context of its own, disposed with it, that may
// reach the render origin and nothing else. That is the same confinement link
// previews use (internal/ogsnap, security.md §1.10), and for the same reason:
// this browser sits inside the operator's network, and an artifact's network
// allowlist is a decision about the visitor's browser, not this one. So an
// action runs offline, against the state inlined into its document, and a
// handler that needs the network fails rather than reaching it from here.
type Runner struct {
	browser    *chromium.Browser
	pagePrefix string
	confine    chromium.ContextOption
}

// NewRunner returns a Runner that loads pages from renderOrigin only.
func NewRunner(browser *chromium.Browser, renderOrigin string) (*Runner, error) {
	renderOrigin = strings.TrimSuffix(renderOrigin, "/")
	confine, err := chromium.ReachOnly(renderOrigin)
	if err != nil {
		return nil, fmt.Errorf("artifactactions: %w", err)
	}
	return &Runner{browser: browser, pagePrefix: renderOrigin + "/", confine: confine}, nil
}

// List loads pageURL, a top-level render of the artifact, and returns the
// actions it defines. It waits up to settle for the first definition, so an
// artifact that defines none costs that much longer to answer.
func (r *Runner) List(ctx context.Context, pageURL string) ([]Action, error) {
	var raw string
	expr := `(async () => {
  const h = window.__exhibitActions;
  if (!h) return null;
  const deadline = Date.now() + ` + fmt.Sprint(settle.Milliseconds()) + `;
  while (JSON.parse(h.list()).length === 0 && Date.now() < deadline) await new Promise(r => setTimeout(r, 50));
  return h.list();
})()`
	if err := r.evaluate(ctx, pageURL, expr, &raw); err != nil {
		return nil, err
	}
	actions := []Action{}
	if err := json.Unmarshal([]byte(raw), &actions); err != nil {
		return nil, fmt.Errorf("artifactactions: read the action list: %w", err)
	}
	return actions, nil
}

// Call loads pageURL and runs the action name with args, which must be a JSON
// object. An *Error is the artifact's own refusal and is worth showing to
// whoever called; any other error is the runner's.
func (r *Runner) Call(ctx context.Context, pageURL, name string, args json.RawMessage) (*Result, error) {
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	nameJSON, _ := json.Marshal(name)
	argsJSON, err := json.Marshal(string(args))
	if err != nil {
		return nil, err
	}
	expr := `(async () => {
  const h = window.__exhibitActions;
  if (!h) return null;
  const name = ` + string(nameJSON) + `;
  const deadline = Date.now() + ` + fmt.Sprint(settle.Milliseconds()) + `;
  while (!h.has(name) && Date.now() < deadline) await new Promise(r => setTimeout(r, 50));
  return await h.run(name, ` + string(argsJSON) + `);
})()`
	var raw string
	if err := r.evaluate(ctx, pageURL, expr, &raw); err != nil {
		return nil, err
	}
	if len(raw) > MaxResultBytes {
		return nil, &Error{Code: "result_too_large", Message: fmt.Sprintf("the action's result and changes exceed %d bytes", MaxResultBytes)}
	}
	var out struct {
		OK      bool               `json:"ok"`
		Code    string             `json:"code"`
		Message string             `json:"message"`
		Result  json.RawMessage    `json:"result"`
		Changes map[string]*string `json:"changes"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return nil, fmt.Errorf("artifactactions: read the run: %w", err)
	}
	if !out.OK {
		return nil, &Error{Code: out.Code, Message: out.Message}
	}
	if out.Changes == nil {
		out.Changes = map[string]*string{}
	}
	return &Result{Result: out.Result, Changes: out.Changes}, nil
}

// evaluate loads pageURL in a fresh confined context and evaluates expr, an
// async expression resolving to a string, or to null when the runtime is
// absent.
func (r *Runner) evaluate(ctx context.Context, pageURL, expr string, out *string) error {
	if !strings.HasPrefix(pageURL, r.pagePrefix) {
		return fmt.Errorf("artifactactions: %q is outside the render origin", pageURL)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	tab, closeTab, err := r.browser.Tab(ctx, r.confine)
	if err != nil {
		return fmt.Errorf("artifactactions: %w", err)
	}
	defer closeTab()

	if _, err := chromedp.Run(tab, chromedp.Navigate(pageURL)); err != nil {
		return fmt.Errorf("artifactactions: load the artifact: %w", err)
	}
	value, err := chromedp.Run(tab, chromedp.Evaluate[*string](expr, chromedp.EvalAwaitPromise))
	if err != nil {
		return fmt.Errorf("artifactactions: run in the browser: %w", err)
	}
	if value == nil {
		return ErrNoRuntime
	}
	*out = *value
	return nil
}
