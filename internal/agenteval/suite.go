// Package agenteval measures how well the built-in artifact agent builds
// artifacts, so that system prompts, models and tool sets can be compared on
// the same work.
//
// A Suite names Cases (what a user asks for, and what a good answer must do)
// and Variants (which model, prompt and tools answer). The runner boots an
// isolated, in-process Exhibit for each variant — its own database, blob
// directory, real Pi sidecars and the production tools extension — drives every
// case through a real agent session, then scores the artifact three ways:
//
//   - deterministic checks of the guidance every artifact should follow
//     (checks.go) and of UI consistency (consistency.go);
//   - an optional render in headless Chromium (browser.go);
//   - an optional model acting as judge (judge.go).
//
// Results are written to a directory as JSON, a markdown summary and an HTML
// report (report.go). Nothing here is reachable from the production server.
package agenteval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Suite is one evaluation: the cases every variant answers, and who judges.
type Suite struct {
	Name        string    `yaml:"name" json:"name"`
	Description string    `yaml:"description" json:"description,omitempty"`
	Defaults    Defaults  `yaml:"defaults" json:"defaults"`
	Judge       *Judging  `yaml:"judge" json:"judge,omitempty"`
	Variants    []Variant `yaml:"variants" json:"variants"`
	Cases       []Case    `yaml:"cases" json:"cases"`

	// dir is where the suite file lives; relative paths resolve against it.
	dir string
}

// Defaults apply to every case unless the case overrides them.
type Defaults struct {
	// Timeout bounds one case's whole conversation, follow-ups included.
	Timeout Duration `yaml:"timeout" json:"timeout"`
	// Repetitions is how many times each (variant, case) pair runs. Model
	// output varies; more repetitions make a comparison less noisy.
	Repetitions int `yaml:"repetitions" json:"repetitions"`
	// QuestionReply answers any ask_user question the agent raises, since an
	// eval has nobody at the keyboard. A case may override it.
	QuestionReply string `yaml:"question_reply" json:"question_reply"`
}

// Variant is one configuration of the agent under test. Fields left empty
// fall back to the variant named in Extends, then to Exhibit's own defaults.
type Variant struct {
	Name    string `yaml:"name" json:"name"`
	Extends string `yaml:"extends" json:"extends,omitempty"`

	Provider string `yaml:"provider" json:"provider"`
	Model    string `yaml:"model" json:"model"`
	// APIKeyEnv names the environment variable holding the provider key.
	// Empty uses the provider's conventional variable (ANTHROPIC_API_KEY, …).
	APIKeyEnv string `yaml:"api_key_env" json:"api_key_env,omitempty"`
	// Thinking is Pi's thinking level: off, minimal, low, medium, high, …
	Thinking string `yaml:"thinking" json:"thinking,omitempty"`

	// SystemPromptFile replaces the role half of the system prompt
	// (internal/agent/prompts/role.tmpl). The capability, mode, question and
	// data-contract paragraphs Exhibit appends are kept, exactly as for the
	// SYSTEM_PROMPT override in production.
	SystemPromptFile string `yaml:"system_prompt_file" json:"system_prompt_file,omitempty"`
	// SystemPromptAppend is text added after the role prompt (the default one,
	// or SystemPromptFile's). Use it to test one extra instruction. A value
	// starting with "@" names a file, relative to the suite.
	SystemPromptAppend string `yaml:"system_prompt_append" json:"system_prompt_append,omitempty"`

	// ExcludeTools hides tools from the model (Pi --exclude-tools).
	ExcludeTools []string `yaml:"exclude_tools" json:"exclude_tools,omitempty"`
	// Extensions are extra Pi extension files, for trying new tools.
	Extensions []string `yaml:"extensions" json:"extensions,omitempty"`
}

// Case is one request a user might make, and what a good result looks like.
type Case struct {
	ID string `yaml:"id" json:"id"`
	// Prompt is the first user message. The session starts in create mode,
	// or on the seeded artifact when Seed is set.
	Prompt string `yaml:"prompt" json:"prompt"`
	// Seed, when set, is an existing artifact the conversation starts on, so
	// a case can ask for a change to a real tool rather than a new one.
	Seed *Seed `yaml:"seed" json:"seed,omitempty"`
	// Followups are later messages in the same conversation, each sent after
	// the previous turn settles. The final artifact is what gets scored.
	Followups []string `yaml:"followups" json:"followups,omitempty"`
	// Requirements are plain-language statements the judge checks one by one.
	Requirements []string `yaml:"requirements" json:"requirements,omitempty"`
	// Expect drives the deterministic checks that depend on the case.
	Expect Expect `yaml:"expect" json:"expect"`

	Timeout       Duration `yaml:"timeout" json:"timeout,omitempty"`
	QuestionReply string   `yaml:"question_reply" json:"question_reply,omitempty"`
	Tags          []string `yaml:"tags" json:"tags,omitempty"`
}

// Seed is an artifact a case starts from: a source document, optionally a
// widget and saved data. Paths resolve against the suite file; LoadSuite
// reads them, so a missing or malformed file fails before anything runs.
type Seed struct {
	Source string `yaml:"source" json:"source"`
	Widget string `yaml:"widget" json:"widget,omitempty"`
	// State is a JSON object of localStorage keys. A string value is stored
	// as is; any other value is stored as its JSON text, which is how an
	// artifact that calls JSON.stringify would have written it.
	State string `yaml:"state" json:"state,omitempty"`

	source, widget string
	state          map[string]string
}

// load reads the seed's files.
func (sd *Seed) load(s *Suite) error {
	if sd.Source == "" {
		return errors.New("seed needs a source")
	}
	b, err := os.ReadFile(s.Path(sd.Source))
	if err != nil {
		return fmt.Errorf("seed source: %w", err)
	}
	sd.source = string(b)
	if sd.Widget != "" {
		b, err := os.ReadFile(s.Path(sd.Widget))
		if err != nil {
			return fmt.Errorf("seed widget: %w", err)
		}
		sd.widget = string(b)
	}
	if sd.State != "" {
		b, err := os.ReadFile(s.Path(sd.State))
		if err != nil {
			return fmt.Errorf("seed state: %w", err)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(b, &raw); err != nil {
			return fmt.Errorf("seed state %s must be a JSON object: %w", sd.State, err)
		}
		sd.state = make(map[string]string, len(raw))
		for k, v := range raw {
			var str string
			if json.Unmarshal(v, &str) == nil {
				sd.state[k] = str
				continue
			}
			var compact bytes.Buffer
			if err := json.Compact(&compact, v); err != nil {
				return fmt.Errorf("seed state key %q: %w", k, err)
			}
			sd.state[k] = compact.String()
		}
	}
	return nil
}

// Expect states what a correct artifact for a case does, where that can be
// checked without judgement.
type Expect struct {
	// Bar is the artifact-bar mode the guidance calls for: "band" (the
	// default: the tool must not opt in), "overlay" (an edge-to-edge tool
	// that should opt in), or "any".
	Bar string `yaml:"bar" json:"bar,omitempty"`
	// Widget, when set, says whether the agent should have saved a widget.
	// Unset defaults to true: the role prompt asks for one on every artifact.
	Widget *bool `yaml:"widget" json:"widget,omitempty"`
	// Persistence, when true, requires the artifact to keep data in
	// localStorage; when false, requires it not to.
	Persistence *bool `yaml:"persistence" json:"persistence,omitempty"`
	// MustMatch and MustNotMatch are regular expressions over the source.
	MustMatch    []string `yaml:"must_match" json:"must_match,omitempty"`
	MustNotMatch []string `yaml:"must_not_match" json:"must_not_match,omitempty"`
	// NoNewOrigins, on a seeded case, requires the change to reach no
	// network origin the seed did not already name: for a fix the platform
	// already provides, a new origin means the agent built its own.
	NoNewOrigins bool `yaml:"no_new_origins" json:"no_new_origins,omitempty"`
	// WidgetMustMatch are regular expressions over the saved widget, for a
	// change that should reach the gallery tile too.
	WidgetMustMatch []string `yaml:"widget_must_match" json:"widget_must_match,omitempty"`
	// Tools the agent must, or must not, have called (e.g. edit_artifact on a
	// follow-up that asks for a small change).
	ToolsUsed    []string `yaml:"tools_used" json:"tools_used,omitempty"`
	ToolsNotUsed []string `yaml:"tools_not_used" json:"tools_not_used,omitempty"`
}

// Judging configures the model that grades artifacts. It is optional; with no
// judge the report carries only deterministic scores.
type Judging struct {
	Provider  string `yaml:"provider" json:"provider"`
	Model     string `yaml:"model" json:"model"`
	APIKeyEnv string `yaml:"api_key_env" json:"api_key_env,omitempty"`
	Thinking  string `yaml:"thinking" json:"thinking,omitempty"`
	// RubricFile replaces the built-in judging instructions.
	RubricFile string `yaml:"rubric_file" json:"rubric_file,omitempty"`
	// Screenshots sends the rendered screenshots to the judge when the browser
	// pass ran. Defaults to true; turn it off for a text-only judge model.
	Screenshots *bool `yaml:"screenshots" json:"screenshots,omitempty"`
}

// Duration is a time.Duration written as "10m" in YAML and JSON.
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalYAML(node *yaml.Node) error {
	if node.Value == "" {
		return nil
	}
	v, err := time.ParseDuration(node.Value)
	if err != nil {
		return fmt.Errorf("line %d: %w", node.Line, err)
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) { return []byte(`"` + d.String() + `"`), nil }

func (d *Duration) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	if s == "" || s == "0s" {
		d.Duration = 0
		return nil
	}
	v, err := time.ParseDuration(s)
	d.Duration = v
	return err
}

const (
	defaultTimeout       = 10 * time.Minute
	defaultQuestionReply = "I'm not available to answer questions right now. Use your best judgment and build it."
)

var caseIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// LoadSuite reads a suite file, resolves Extends between variants, applies the
// defaults and validates the result.
func LoadSuite(path string) (*Suite, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Suite
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	dec.KnownFields(true) // a misspelled key is a mistake, not a default
	if err := dec.Decode(&s); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	s.dir = filepath.Dir(path)
	if err := s.normalize(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &s, nil
}

func (s *Suite) normalize() error {
	if s.Name == "" {
		return errors.New("suite needs a name")
	}
	if s.Defaults.Timeout.Duration == 0 {
		s.Defaults.Timeout.Duration = defaultTimeout
	}
	if s.Defaults.Repetitions <= 0 {
		s.Defaults.Repetitions = 1
	}
	if s.Defaults.QuestionReply == "" {
		s.Defaults.QuestionReply = defaultQuestionReply
	}
	if len(s.Variants) == 0 || len(s.Cases) == 0 {
		return errors.New("suite needs at least one variant and one case")
	}

	byName := map[string]int{}
	for i, v := range s.Variants {
		if !caseIDPattern.MatchString(v.Name) {
			return fmt.Errorf("variant name %q must be lowercase letters, digits and dashes", v.Name)
		}
		if _, dup := byName[v.Name]; dup {
			return fmt.Errorf("variant %q is defined twice", v.Name)
		}
		byName[v.Name] = i
	}
	resolved := make([]Variant, len(s.Variants))
	for i := range s.Variants {
		v, err := s.resolveVariant(i, byName, map[string]bool{})
		if err != nil {
			return err
		}
		if v.Provider == "" {
			return fmt.Errorf("variant %q needs a provider", v.Name)
		}
		for j, ext := range v.Extensions {
			v.Extensions[j] = s.Path(ext)
		}
		resolved[i] = v
	}
	s.Variants = resolved

	seen := map[string]bool{}
	for i := range s.Cases {
		c := &s.Cases[i]
		if !caseIDPattern.MatchString(c.ID) {
			return fmt.Errorf("case id %q must be lowercase letters, digits and dashes", c.ID)
		}
		if seen[c.ID] {
			return fmt.Errorf("case %q is defined twice", c.ID)
		}
		seen[c.ID] = true
		if strings.TrimSpace(c.Prompt) == "" {
			return fmt.Errorf("case %q needs a prompt", c.ID)
		}
		switch c.Expect.Bar {
		case "":
			c.Expect.Bar = "band"
		case "band", "overlay", "any":
		default:
			return fmt.Errorf("case %q: expect.bar must be band, overlay or any", c.ID)
		}
		patterns := append(append(append([]string{}, c.Expect.MustMatch...), c.Expect.MustNotMatch...), c.Expect.WidgetMustMatch...)
		for _, re := range patterns {
			if _, err := regexp.Compile(re); err != nil {
				return fmt.Errorf("case %q: %w", c.ID, err)
			}
		}
		if c.Expect.NoNewOrigins && c.Seed == nil {
			return fmt.Errorf("case %q: expect.no_new_origins needs a seed to compare with", c.ID)
		}
		if c.Seed != nil {
			if err := c.Seed.load(s); err != nil {
				return fmt.Errorf("case %q: %w", c.ID, err)
			}
		}
		if c.Timeout.Duration == 0 {
			c.Timeout = s.Defaults.Timeout
		}
		if c.QuestionReply == "" {
			c.QuestionReply = s.Defaults.QuestionReply
		}
	}
	return nil
}

// resolveVariant folds a variant over the chain it extends. A field set on the
// child wins; lists replace rather than merge, so a child can clear a parent's
// exclusions with an explicit empty list only by not extending it.
func (s *Suite) resolveVariant(i int, byName map[string]int, visiting map[string]bool) (Variant, error) {
	v := s.Variants[i]
	if v.Extends == "" {
		return v, nil
	}
	if visiting[v.Name] {
		return Variant{}, fmt.Errorf("variant %q extends itself through a cycle", v.Name)
	}
	visiting[v.Name] = true
	pi, ok := byName[v.Extends]
	if !ok {
		return Variant{}, fmt.Errorf("variant %q extends unknown variant %q", v.Name, v.Extends)
	}
	parent, err := s.resolveVariant(pi, byName, visiting)
	if err != nil {
		return Variant{}, err
	}
	pick := func(child, parent string) string {
		if child != "" {
			return child
		}
		return parent
	}
	v.Provider = pick(v.Provider, parent.Provider)
	v.Model = pick(v.Model, parent.Model)
	v.APIKeyEnv = pick(v.APIKeyEnv, parent.APIKeyEnv)
	v.Thinking = pick(v.Thinking, parent.Thinking)
	v.SystemPromptFile = pick(v.SystemPromptFile, parent.SystemPromptFile)
	v.SystemPromptAppend = pick(v.SystemPromptAppend, parent.SystemPromptAppend)
	if v.ExcludeTools == nil {
		v.ExcludeTools = append([]string(nil), parent.ExcludeTools...)
	}
	if v.Extensions == nil {
		v.Extensions = append([]string(nil), parent.Extensions...)
	}
	return v, nil
}

// Path resolves a path written in the suite file against the suite's folder.
func (s *Suite) Path(p string) string {
	if p == "" || filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(s.dir, p)
}

// WantsWidget reports whether a case expects the agent to save a widget.
func (e Expect) WantsWidget() bool { return e.Widget == nil || *e.Widget }

// Filter keeps only the named variants and cases. Empty lists keep all.
func (s *Suite) Filter(variants, cases []string) error {
	if len(variants) > 0 {
		kept, err := keep(s.Variants, variants, func(v Variant) string { return v.Name })
		if err != nil {
			return fmt.Errorf("variant %w", err)
		}
		s.Variants = kept
	}
	if len(cases) > 0 {
		kept, err := keep(s.Cases, cases, func(c Case) string { return c.ID })
		if err != nil {
			return fmt.Errorf("case %w", err)
		}
		s.Cases = kept
	}
	return nil
}

func keep[T any](items []T, names []string, name func(T) string) ([]T, error) {
	want := map[string]bool{}
	for _, n := range names {
		want[n] = true
	}
	var out []T
	for _, it := range items {
		if want[name(it)] {
			out = append(out, it)
			delete(want, name(it))
		}
	}
	for n := range want {
		return nil, fmt.Errorf("%q is not in the suite", n)
	}
	return out, nil
}
