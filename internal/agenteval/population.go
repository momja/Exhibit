package agenteval

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
)

//go:embed prompts/genes.md
var initialGuidance string

const maxClauses = 4

// Each paragraph is one independently useful instruction.
func guidancePool(text string) ([]string, error) {
	var pool []string
	seen := map[string]bool{}
	for _, paragraph := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n\n") {
		clause := strings.TrimSpace(paragraph)
		if clause == "" {
			continue
		}
		if seen[clause] || strings.ContainsRune(clause, 0) {
			return nil, fmt.Errorf("invalid or repeated guidance paragraph %d", len(pool)+1)
		}
		seen[clause] = true
		pool = append(pool, clause)
	}
	return pool, nil
}

type candidate struct {
	ID        string         `json:"id"`
	Clauses   []string       `json:"clauses,omitempty"`
	Parents   []string       `json:"parents,omitempty"`
	Origin    string         `json:"origin"`
	Fitness   float64        `json:"fitness"`
	Completed int            `json:"completed"`
	Checks    float64        `json:"checks"`
	Failures  map[string]int `json:"failed_checks,omitempty"`
}

func (c candidate) suffix() string { return strings.Join(c.Clauses, "\n\n") }

func (c candidate) promptID() string {
	if len(c.Clauses) == 0 {
		return "control"
	}
	digest := sha256.Sum256([]byte(c.suffix()))
	return fmt.Sprintf("p-%x", digest[:6])
}

func (c candidate) role(base string) string {
	if len(c.Clauses) == 0 {
		return base
	}
	return base + "\n\n" + c.suffix()
}

// Each generation has its own random stream so restarting after a checkpoint
// doesn't need to replay the earlier draws.
func breed(seed uint64, generation, size int, bank []string, ranked []candidate, proposal []string) ([]candidate, error) {
	rng := rand.New(rand.NewPCG(seed, uint64(generation)))
	population := []candidate{{ID: "control", Origin: "control"}}
	seen := map[string]bool{"": true}
	var parents []candidate
	for _, c := range ranked {
		if c.ID != "control" && c.Completed > 0 {
			parents = append(parents, c)
		}
		if len(parents) == 2 {
			break
		}
	}
	add := func(clauses []string, origin string, ancestors ...string) bool {
		c := candidate{Clauses: clauses, Origin: origin, Parents: ancestors}
		key := c.suffix()
		if seen[key] {
			return false
		}
		seen[key] = true
		c.ID = c.promptID()
		population = append(population, c)
		return true
	}
	if len(parents) == 0 {
		for _, idx := range rng.Perm(len(bank))[:size-1] {
			add([]string{bank[idx]}, "seed")
		}
		return population, nil
	}
	best := parents[0]
	add(best.Clauses, "elite", best.ID)
	if len(proposal) > 0 && !add(proposal, "model", best.ID) {
		return nil, fmt.Errorf("model repeated the elite prompt")
	}
	if len(parents) > 1 && len(population) < size {
		other := parents[1]
		// Preserve the elite's leading guidance and inherit a distinct clause.
		for _, gene := range other.Clauses {
			prefix := best.Clauses[:min(len(best.Clauses), maxClauses-1)]
			if !slices.Contains(prefix, gene) && add(append(slices.Clone(prefix), gene), "crossover", best.ID, other.ID) {
				break
			}
		}
	}
	for attempts := 0; len(population) < size; attempts++ {
		if attempts >= size*100 {
			return nil, fmt.Errorf("could not breed %d distinct prompts", size)
		}
		gene := bank[rng.IntN(len(bank))]
		parent := parents[rng.IntN(len(parents))]
		genes := slices.Clone(parent.Clauses)
		i := rng.IntN(len(genes))
		switch {
		case len(genes) > 1 && rng.IntN(4) == 0:
			genes = slices.Delete(genes, i, i+1)
		case slices.Contains(genes, gene):
			continue
		case len(genes) < maxClauses && rng.IntN(2) == 0:
			genes = append(genes, gene)
		default:
			genes[i] = gene
		}
		add(genes, "mutation", parent.ID)
	}
	return population, nil
}

// Every scheduled conversation has equal weight. An agent failure earns zero.
// A missing grader invalidates the comparison instead of changing its weights.
func rank(population []candidate, results *Results, cases []Case, repetitions int, judge, browser bool) error {
	byID := map[string]*candidate{}
	count := len(cases) * repetitions
	type trial struct {
		variant, id string
		rep         int
	}
	pending := map[trial]bool{}
	for i := range population {
		c := &population[i]
		byID[c.ID] = c
		for _, task := range cases {
			for rep := 1; rep <= repetitions; rep++ {
				pending[trial{c.ID, task.ID, rep}] = true
			}
		}
		c.Failures = map[string]int{}
	}
	for _, r := range results.Runs {
		c := byID[r.Variant]
		key := trial{r.Variant, r.Case, r.Repetition}
		if !pending[key] {
			return fmt.Errorf("duplicate or unexpected trial %v", key)
		}
		delete(pending, key)
		if r.Error != "" || r.SourceSize == 0 {
			continue
		}
		checks := r.CheckRate()
		if checks < 0 || r.Consistency == nil || (browser && r.Browser == nil) {
			return fmt.Errorf("%s/%s: missing evaluation metrics", c.ID, r.Case)
		}
		sum, weight := 2*checks+r.Consistency.Score, 3.0
		if judge {
			j := r.Judgement
			if j == nil || j.Error != "" {
				return fmt.Errorf("%s/%s: judge failed, inspect the comparison report", c.ID, r.Case)
			}
			sum += 2 * j.Overall
			weight += 2
			if j.RequirementsMet >= 0 {
				sum += 2 * j.RequirementsMet
				weight += 2
			}
		}
		for _, check := range r.Checks {
			if check.Status == statusFail {
				c.Failures[check.Name]++
			}
		}
		c.Completed++
		c.Checks += checks / float64(count)
		c.Fitness += (sum / weight) / float64(count)
	}
	if len(pending) > 0 {
		return fmt.Errorf("incomplete evaluation: missing %d runs", len(pending))
	}
	for _, c := range population {
		if c.ID == "control" && c.Completed == 0 {
			return fmt.Errorf("control failed every conversation, inspect the comparison report")
		}
	}
	slices.SortStableFunc(population, func(a, b candidate) int {
		if a.Fitness > b.Fitness {
			return -1
		}
		if a.Fitness < b.Fitness {
			return 1
		}
		return len(a.suffix()) - len(b.suffix())
	})
	return nil
}
