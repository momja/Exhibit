package agenteval

import (
	"bufio"
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/momja/Exhibit/internal/agent"
)

// Judgement is a model's grading of one artifact.
type Judgement struct {
	Model        string               `json:"model"`
	Dimensions   []Dimension          `json:"dimensions,omitempty"`
	Requirements []RequirementVerdict `json:"requirements,omitempty"`
	Summary      string               `json:"summary,omitempty"`
	// Overall is the mean dimension score mapped onto 0..1.
	Overall float64 `json:"overall"`
	// RequirementsMet is the share of requirements met, or -1 with none.
	RequirementsMet float64 `json:"requirements_met"`
	CostUSD         float64 `json:"cost_usd"`
	Error           string  `json:"error,omitempty"`
	// Raw keeps the judge's reply when it could not be parsed.
	Raw string `json:"raw,omitempty"`
}

// Dimension is one 1–5 score with the judge's reason.
type Dimension struct {
	Name   string `json:"name"`
	Score  int    `json:"score"`
	Reason string `json:"reason"`
}

// RequirementVerdict is the judge's call on one case requirement.
type RequirementVerdict struct {
	Requirement string `json:"requirement"`
	Met         bool   `json:"met"`
	Reason      string `json:"reason"`
}

// Dimensions the judge grades, in report order.
var judgeDimensions = []string{"prompt_adherence", "functionality", "ui_consistency", "visual_quality"}

//go:embed prompts/judge_rubric.md
var promptFS embed.FS

// judge grades one run. The runner holds an interface so tests can supply a
// judge that needs no model.
type judge interface {
	Judge(ctx context.Context, in judgeInput) *Judgement
}

// judgeInput is everything a judge sees about one run. Files are absolute.
type judgeInput struct {
	Case        Case
	Reply       string
	SourceFile  string
	WidgetFile  string // empty when the artifact has no widget
	Screenshots []string
}

// piJudge grades by running Pi once in JSON mode with no tools, so any
// provider Pi supports can judge, with the same key handling as the agent.
type piJudge struct{ piCall }

type piCall struct {
	piBin  string
	cfg    Judging
	apiKey string
	keyEnv string
	system string
}

func newPiJudge(piBin string, s *Suite, env func(string) string) (*piJudge, error) {
	cfg := *s.Judge
	keyEnv := cfg.APIKeyEnv
	if keyEnv == "" {
		var ok bool
		if keyEnv, ok = agent.ProviderKeyEnv(cfg.Provider); !ok {
			return nil, fmt.Errorf("judge: unknown provider %q", cfg.Provider)
		}
	}
	key := env(keyEnv)
	if key == "" {
		return nil, fmt.Errorf("judge: %s is not set", keyEnv)
	}
	rubric, err := promptFS.ReadFile("prompts/judge_rubric.md")
	if err != nil {
		return nil, err
	}
	if cfg.RubricFile != "" {
		if rubric, err = os.ReadFile(s.Path(cfg.RubricFile)); err != nil {
			return nil, fmt.Errorf("judge rubric: %w", err)
		}
	}
	return &piJudge{piCall{piBin: piBin, cfg: cfg, apiKey: key, keyEnv: keyEnv, system: string(rubric)}}, nil
}

func (j *piJudge) Judge(ctx context.Context, in judgeInput) *Judgement {
	out := &Judgement{Model: j.cfg.Provider + "/" + j.cfg.Model}
	files := []string{in.SourceFile}
	if in.WidgetFile != "" {
		files = append(files, in.WidgetFile)
	}
	text, cost, err := j.text(ctx, judgeMessage(in), append(files, in.Screenshots...))
	out.CostUSD = cost
	if err != nil {
		out.Error = "judge failed: " + err.Error()
		return out
	}
	if err := parseJudgement(text, in.Case.Requirements, out); err != nil {
		out.Error = err.Error()
		out.Raw = text
	}
	return out
}

// text runs a single isolated, tool-free model call for grading or mutation.
func (p piCall) text(ctx context.Context, message string, files []string) (string, float64, error) {
	cfg := p.cfg
	home, err := os.MkdirTemp("", "exhibit-eval-pi-*")
	if err != nil {
		return "", 0, err
	}
	defer os.RemoveAll(home)

	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	args := []string{
		"--mode", "json", "--no-session", "--no-tools", "--no-extensions", "--no-skills",
		"--no-prompt-templates", "--no-themes", "--no-context-files", "--no-mcp",
		"--provider", cfg.Provider, "--model", cfg.Model,
		"--system-prompt", p.system,
	}
	if cfg.Thinking != "" {
		args = append(args, "--thinking", cfg.Thinking)
	}
	// Files go by path rather than in argv, so a large artifact is not
	// limited by the kernel's per-argument size.
	for _, file := range files {
		args = append(args, "@"+file)
	}
	args = append(args, "--", message)
	cmd := exec.CommandContext(ctx, p.piBin, args...) //nolint:gosec // arguments are built here
	cmd.Dir = home
	// Pi gets only its own key, as the agent does: nothing else from
	// this process's environment reaches the model provider.
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "LANG=" + os.Getenv("LANG"), "TMPDIR=" + os.TempDir(),
		p.keyEnv + "=" + p.apiKey,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()

	text, cost, providerErr := lastAssistantText(stdout.Bytes())
	if providerErr != "" {
		return "", cost, fmt.Errorf("provider error: %s", providerErr)
	}
	if runErr != nil && text == "" {
		return "", cost, fmt.Errorf("%w: %s", runErr, firstLine(stderr.String()))
	}
	return text, cost, nil
}

func judgeMessage(in judgeInput) string {
	var b strings.Builder
	if in.Case.Seed != nil {
		b.WriteString("The person already had this tool and asked the agent to change it. Judge whether the change " +
			"they asked for was made well and whether everything the tool did before still works; do not mark it " +
			"down for design choices it already had and nobody asked to change.\n\n")
	}
	b.WriteString("What the person asked for:\n\n")
	b.WriteString(strings.TrimSpace(in.Case.Prompt))
	for i, f := range in.Case.Followups {
		fmt.Fprintf(&b, "\n\nFollow-up message %d:\n\n%s", i+1, strings.TrimSpace(f))
	}
	b.WriteString("\n\nRequirements:\n")
	if len(in.Case.Requirements) == 0 {
		b.WriteString("(none listed; requirements array should be empty)\n")
	}
	for _, r := range in.Case.Requirements {
		b.WriteString("- " + r + "\n")
	}
	fmt.Fprintf(&b, "\nThe tool's source is the attached file %s.", filepath.Base(in.SourceFile))
	if in.WidgetFile != "" {
		fmt.Fprintf(&b, " Its gallery widget, a separate document shown on the tool's card in the library, is the attached file %s.", filepath.Base(in.WidgetFile))
	} else {
		b.WriteString(" It has no gallery widget.")
	}
	if len(in.Screenshots) > 0 {
		names := make([]string, len(in.Screenshots))
		for i, s := range in.Screenshots {
			names[i] = strings.TrimSuffix(filepath.Base(s), ".png")
		}
		fmt.Fprintf(&b, " Screenshots attached, in order: %s.", strings.Join(names, ", "))
	} else {
		b.WriteString(" No screenshots are available.")
	}
	b.WriteString("\n\nThe agent's final reply to the person:\n\n")
	if strings.TrimSpace(in.Reply) == "" {
		b.WriteString("(no reply)")
	} else {
		b.WriteString(strings.TrimSpace(in.Reply))
	}
	return b.String()
}

// lastAssistantText reads Pi's JSON event stream for the final assistant
// message's text, the total cost, and a provider error if the call failed.
func lastAssistantText(stream []byte) (text string, cost float64, providerErr string) {
	sc := bufio.NewScanner(bytes.NewReader(stream))
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var ev struct {
			Type    string `json:"type"`
			Message struct {
				Role         string          `json:"role"`
				StopReason   string          `json:"stopReason"`
				ErrorMessage string          `json:"errorMessage"`
				Content      json.RawMessage `json:"content"`
				Usage        struct {
					Cost struct {
						Total float64 `json:"total"`
					} `json:"cost"`
				} `json:"usage"`
			} `json:"message"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil || ev.Type != "message_end" || ev.Message.Role != "assistant" {
			continue
		}
		cost += ev.Message.Usage.Cost.Total
		if ev.Message.StopReason == "error" {
			providerErr = ev.Message.ErrorMessage
			continue
		}
		if t := contentText(ev.Message.Content); strings.TrimSpace(t) != "" {
			text, providerErr = t, ""
		}
	}
	return text, cost, providerErr
}

// parseJudgement reads the judge's JSON reply into out. The object is taken
// from the first "{" to the last "}", so a reply wrapped in a code fence or a
// sentence still parses.
func parseJudgement(text string, requirements []string, out *Judgement) error {
	start, end := strings.Index(text, "{"), strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return errors.New("the judge did not reply with a JSON object")
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text[start:end+1]), &raw); err != nil {
		return fmt.Errorf("the judge's JSON did not parse: %w", err)
	}
	total := 0
	for _, name := range judgeDimensions {
		var d struct {
			Score  float64 `json:"score"`
			Reason string  `json:"reason"`
		}
		if err := json.Unmarshal(raw[name], &d); err != nil || d.Score < 1 || d.Score > 5 {
			return fmt.Errorf("the judge gave no valid 1-5 score for %s", name)
		}
		score := int(math.Round(d.Score))
		out.Dimensions = append(out.Dimensions, Dimension{Name: name, Score: score, Reason: d.Reason})
		total += score
	}
	out.Overall = math.Round(float64(total-len(judgeDimensions))/float64(4*len(judgeDimensions))*1000) / 1000
	_ = json.Unmarshal(raw["requirements"], &out.Requirements)
	_ = json.Unmarshal(raw["summary"], &out.Summary)

	out.RequirementsMet = -1
	if len(requirements) > 0 {
		// Count against the case's own list, so a judge that skips or invents
		// a requirement cannot raise the score.
		// A verdict is matched by its text, or by position when the judge
		// returned exactly one verdict per requirement but reworded them.
		met := 0
		for i, want := range requirements {
			found := false
			for _, got := range out.Requirements {
				if normalizeRequirement(got.Requirement) == normalizeRequirement(want) {
					found = true
					if got.Met {
						met++
					}
					break
				}
			}
			if !found && len(out.Requirements) == len(requirements) && out.Requirements[i].Met {
				met++
			}
		}
		out.RequirementsMet = math.Round(float64(met)/float64(len(requirements))*1000) / 1000
	}
	return nil
}

func normalizeRequirement(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(strings.Trim(s, " .\"'")), " "))
}

// mean dimension score for a name, for the report.
func (j *Judgement) score(name string) (int, bool) {
	if j == nil {
		return 0, false
	}
	for _, d := range j.Dimensions {
		if d.Name == name {
			return d.Score, true
		}
	}
	return 0, false
}
