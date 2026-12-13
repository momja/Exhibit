package agenteval

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"

	"github.com/momja/Exhibit/internal/agent"
)

// Evolution controls a bounded search over additions to a single variant's role.
type Evolution struct {
	Generations   int
	Population    int
	PoolFile      string
	Seed          uint64
	Holdout       []string
	ModelMutation bool
	Resume        bool
	TrainOnly     bool
}

type generation struct {
	Directory string      `json:"directory"`
	Ranked    []candidate `json:"ranked"`
	Cost      float64     `json:"cost_usd"`
}

// Evolve evaluates the same model and tools throughout. Only successful,
// complete generations become parents. Validation is terminal.
func Evolve(ctx context.Context, s *Suite, opt Options, search Evolution) error {
	return evolve(ctx, s, opt, search, RunSuite)
}

type evaluateSuite func(context.Context, *Suite, Options) (*Results, error)

func (search Evolution) pool() ([]string, error) {
	guidance := initialGuidance
	if search.PoolFile != "" {
		b, err := os.ReadFile(search.PoolFile)
		if err != nil {
			return nil, err
		}
		guidance = string(b)
	}
	pool, err := guidancePool(guidance)
	if err != nil {
		return nil, err
	}
	if search.Population < 4 || search.Population > len(pool)+1 {
		return nil, fmt.Errorf("population must be at least 4 and at most one more than the %d guidance paragraphs", len(pool))
	}
	return pool, nil
}

func (search Evolution) split(s *Suite) (Suite, Suite, error) {
	if len(search.Holdout) == 0 {
		return Suite{}, Suite{}, fmt.Errorf("reserve at least one case with -holdout")
	}
	held, train := *s, *s
	if err := held.Filter(nil, search.Holdout); err != nil {
		return Suite{}, Suite{}, err
	}
	train.Cases = nil
	for _, c := range s.Cases {
		if !slices.Contains(search.Holdout, c.ID) {
			train.Cases = append(train.Cases, c)
		}
	}
	if len(train.Cases) == 0 {
		return Suite{}, Suite{}, fmt.Errorf("no training cases remain after reserving holdout")
	}
	return train, held, nil
}

func evolve(ctx context.Context, s *Suite, opt Options, search Evolution, run evaluateSuite) error {
	if len(s.Variants) != 1 {
		return fmt.Errorf("choose exactly one -base variant")
	}
	pool, err := search.pool()
	if err != nil {
		return err
	}
	if search.Generations < 1 || opt.Repetitions < 0 {
		return fmt.Errorf("need positive generations and nonnegative repetitions")
	}
	train, held, err := search.split(s)
	if err != nil {
		return err
	}
	if opt.Env == nil {
		opt.Env = os.Getenv
	}
	if opt.OutDir == "" {
		return fmt.Errorf("evolution needs an output directory")
	}
	if opt.Log == nil {
		opt.Log = io.Discard
	}
	if opt.Repetitions == 0 {
		opt.Repetitions = max(1, s.Defaults.Repetitions)
	}
	if opt.Chromium == "" {
		opt.Chromium = FindChromium("")
		if opt.Chromium == "" {
			opt.Chromium = "off"
		}
	}
	base := s.Variants[0]
	if search.ModelMutation && (base.Provider == "exhibit-mock" || base.Model == "") {
		return fmt.Errorf("model mutation needs a real base model")
	}
	role, err := variantRolePrompt(s, base)
	if err != nil {
		return err
	}
	if role == "" {
		role = agent.RolePrompt()
	}
	state, err := openHistory(s, role, pool, opt, search)
	if err != nil {
		return err
	}
	remaining := (search.Generations - len(state.Training)) * search.Population * len(train.Cases)
	if !search.TrainOnly && state.Validation == nil {
		remaining += 2 * len(held.Cases)
	}
	fmt.Fprintf(opt.Log, "evolution in %s: %d training cases, %d held out, %d conversations remaining\n", opt.OutDir, len(train.Cases), len(held.Cases), remaining*opt.Repetitions)
	exp := experiment{opt: opt, role: role, pool: pool, run: run}
	return exp.evolve(ctx, state, search, train, held)
}

// All comparisons in one experiment share these inputs.
type experiment struct {
	opt  Options
	role string
	pool []string
	run  evaluateSuite
}

func (e experiment) evolve(ctx context.Context, state *history, search Evolution, train, held Suite) error {
	opt := e.opt
	var ranked []candidate
	if n := len(state.Training); n > 0 {
		ranked = state.Training[n-1].Ranked
	}
	for len(state.Training) < search.Generations {
		if err := ctx.Err(); err != nil {
			return err
		}
		number := len(state.Training) + 1
		var proposal []string
		var cost float64
		var err error
		if search.ModelMutation && len(ranked) > 0 {
			best := challenger(ranked)
			if best.Completed > 0 {
				proposal, cost, err = propose(ctx, opt, train.Variants[0], e.role, best)
				if err != nil {
					return err
				}
			}
		}
		pop, err := breed(search.Seed, number, search.Population, e.pool, ranked, proposal)
		if err != nil {
			return err
		}
		g, err := e.compare(ctx, train, fmt.Sprintf("generation-%03d", number), pop)
		if err != nil {
			return err
		}
		g.Cost += cost
		ranked = g.Ranked
		state.Training = append(state.Training, g)
		if err := state.save(opt.OutDir); err != nil {
			return err
		}
	}
	if search.TrainOnly {
		return nil
	}
	if state.Validation == nil {
		// Freeze before any held-out data is visible, even if the run is interrupted.
		if err := ctx.Err(); err != nil {
			return err
		}
		state.Frozen = true
		if err := state.save(opt.OutDir); err != nil {
			return err
		}
		best := challenger(ranked)
		pair := []candidate{{ID: "control", Origin: "control"}, {ID: best.ID, Clauses: best.Clauses, Origin: "finalist"}}
		validation, err := e.compare(ctx, held, "holdout", pair)
		if err != nil {
			return err
		}
		state.Validation = &validation
		state.Recommendation = "control"
		if improved(ranked, len(train.Cases)*opt.Repetitions) && improved(validation.Ranked, len(held.Cases)*opt.Repetitions) {
			state.Recommendation = best.ID
		}
		if err := state.save(opt.OutDir); err != nil {
			return err
		}
	}
	fmt.Fprintf(opt.Log, "recommendation: %s (see %s)\n", state.Recommendation, filepath.Join(opt.OutDir, "evolution.md"))
	return state.export(opt.OutDir, e.role)
}

func challenger(ranked []candidate) candidate {
	if ranked[0].ID == "control" {
		return ranked[1]
	}
	return ranked[0]
}

// Require both prompts to finish all conversations and a strict fitness win
// without sacrificing check pass rate, on training and held-out data.
func improved(ranked []candidate, count int) bool {
	best := ranked[0]
	for _, c := range ranked {
		if c.ID == "control" {
			return best.Completed == count && c.Completed == count && best.Fitness > c.Fitness && best.Checks >= c.Checks
		}
	}
	return false
}

func (e experiment) compare(ctx context.Context, s Suite, label string, pop []candidate) (generation, error) {
	opt := e.opt
	var g generation
	dir, err := os.MkdirTemp(opt.OutDir, label+"-")
	if err != nil {
		return g, err
	}
	opt.OutDir, err = filepath.Abs(dir)
	if err != nil {
		return g, err
	}
	fmt.Fprintf(opt.Log, "%s: %s\n", label, dir)
	base := s.Variants[0]
	s.Variants = nil
	for _, c := range pop {
		v := base
		v.Name, v.Extends, v.SystemPromptAppend = c.ID, "", ""
		v.SystemPromptFile = filepath.Join(opt.OutDir, c.ID+".md")
		if err := os.WriteFile(v.SystemPromptFile, []byte(c.role(e.role)+"\n"), 0600); err != nil {
			return g, err
		}
		s.Variants = append(s.Variants, v)
	}
	res, err := e.run(ctx, &s, opt)
	if err != nil {
		return g, err
	}
	if err := ctx.Err(); err != nil {
		return g, err
	}
	if err := rank(pop, res, s.Cases, opt.Repetitions, s.Judge != nil && !opt.NoJudge, opt.Chromium != "off"); err != nil {
		return g, err
	}
	g.Directory = filepath.Base(dir)
	g.Ranked = pop
	for _, r := range res.Runs {
		g.Cost += r.Process.CostUSD
		if r.Judgement != nil {
			g.Cost += r.Judgement.CostUSD
		}
	}
	fmt.Fprintf(opt.Log, "%s leads at %.4f, reported cost $%.4f\n", pop[0].ID, pop[0].Fitness, g.Cost)
	return g, nil
}
