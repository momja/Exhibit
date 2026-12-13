package agenteval

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

type history struct {
	Fingerprint    string       `json:"fingerprint"`
	Seed           uint64       `json:"seed"`
	Holdout        []string     `json:"holdout"`
	Training       []generation `json:"training"`
	Frozen         bool         `json:"frozen"`
	Validation     *generation  `json:"validation,omitempty"`
	Recommendation string       `json:"recommendation,omitempty"`
}

// Hash resolved inputs rather than credentials or dates. Changing the target
// generation or parallelism doesn't change the search.
func openHistory(s *Suite, role string, pool []string, opt Options, search Evolution) (*history, error) {
	h := sha256.New()
	inputs := []any{"v1", s, role, pool, mutationPrompt, search.Seed, search.Population, search.ModelMutation, search.Holdout, opt.PiBin, opt.Chromium, opt.Repetitions, opt.NoJudge}
	// Suite JSON includes seed paths but omits their resolved contents.
	for _, c := range s.Cases {
		if seed := c.Seed; seed != nil {
			inputs = append(inputs, seed.source, seed.widget, seed.state)
		}
	}
	paths := slices.Clone(s.Variants[0].Extensions)
	if s.Judge != nil && !opt.NoJudge {
		if s.Judge.RubricFile != "" {
			paths = append(paths, s.Path(s.Judge.RubricFile))
		} else {
			rubric, err := promptFS.ReadFile("prompts/judge_rubric.md")
			if err != nil {
				return nil, err
			}
			inputs = append(inputs, rubric)
		}
	}
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, b)
	}
	if err := json.NewEncoder(h).Encode(inputs); err != nil {
		return nil, err
	}
	fingerprint := fmt.Sprintf("%x", h.Sum(nil))
	state := &history{Fingerprint: fingerprint, Seed: search.Seed, Holdout: search.Holdout}
	if !search.Resume {
		if err := os.MkdirAll(opt.OutDir, 0700); err != nil {
			return nil, err
		}
		files, err := os.ReadDir(opt.OutDir)
		if err != nil {
			return nil, err
		}
		if len(files) > 0 {
			return nil, fmt.Errorf("use an empty output directory or -resume")
		}
		return state, state.save(opt.OutDir)
	}
	b, err := os.ReadFile(filepath.Join(opt.OutDir, "evolution.json"))
	if err != nil {
		return nil, err
	}
	state = nil
	if err := json.Unmarshal(b, &state); err != nil {
		return nil, err
	}
	if state == nil || state.Fingerprint != fingerprint {
		return nil, fmt.Errorf("checkpoint inputs differ from this search")
	}
	if len(state.Training) > search.Generations || (state.Frozen && (len(state.Training) != search.Generations || search.TrainOnly)) {
		return nil, fmt.Errorf("cannot rewind or extend a finalized search")
	}
	for _, g := range state.Training {
		if len(g.Ranked) != search.Population || !validPopulation(g.Ranked) {
			return nil, fmt.Errorf("invalid checkpoint population")
		}
	}
	if state.Validation != nil && (!state.Frozen || len(state.Validation.Ranked) != 2 || !validPopulation(state.Validation.Ranked)) {
		return nil, fmt.Errorf("invalid checkpoint validation")
	}
	return state, state.summary(opt.OutDir)
}

func validPopulation(ranked []candidate) bool {
	seen := map[string]bool{}
	for _, c := range ranked {
		if seen[c.ID] || c.ID != c.promptID() || len(c.Clauses) > maxClauses {
			return false
		}
		seen[c.ID] = true
	}
	return seen["control"]
}

func (h *history) save(dir string) error {
	path := filepath.Join(dir, "evolution.json")
	if err := writeJSON(path+".tmp", h); err != nil {
		return err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return err
	}
	return h.summary(dir)
}

func (h *history) summary(dir string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# Prompt evolution\n\nSeed %d. Held out %s.\n\n", h.Seed, strings.Join(h.Holdout, ", "))
	var cost float64
	write := func(label string, g generation) {
		cost += g.Cost
		fmt.Fprintf(&b, "## [%s](%s/report.html)\n\n| Role | Origin | Parents | Fitness | Checks | Completed |\n|---|---|---|---:|---:|---:|\n", label, g.Directory)
		for _, c := range g.Ranked {
			fmt.Fprintf(&b, "| [%s](%s/%s.md) | %s | %s | %.4f | %.1f%% | %d |\n", c.ID, g.Directory, c.ID, c.Origin, strings.Join(c.Parents, ", "), c.Fitness, 100*c.Checks, c.Completed)
		}
		b.WriteString("\n")
	}
	for i, g := range h.Training {
		write(fmt.Sprintf("Generation %d", i+1), g)
	}
	if h.Validation != nil {
		write("Held-out comparison", *h.Validation)
		fmt.Fprintf(&b, "Recommendation for review: **%s**. See [selected role](selected.md) and [challenger](challenger.md).\n\n", h.Recommendation)
	}
	fmt.Fprintf(&b, "Reported cost of completed rounds: $%.4f\n", cost)
	return os.WriteFile(filepath.Join(dir, "evolution.md"), []byte(b.String()), 0600)
}

func (h *history) export(dir, role string) error {
	best := challenger(h.Validation.Ranked)
	if err := os.WriteFile(filepath.Join(dir, "challenger.md"), []byte(best.role(role)+"\n"), 0600); err != nil {
		return err
	}
	if h.Recommendation == best.ID {
		role = best.role(role)
	}
	return os.WriteFile(filepath.Join(dir, "selected.md"), []byte(role+"\n"), 0600)
}
