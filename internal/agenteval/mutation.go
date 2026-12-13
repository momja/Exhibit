package agenteval

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/momja/Exhibit/internal/agent"
)

//go:embed prompts/mutation.md
var mutationPrompt string

// Only the role and aggregate training metrics go to the proposer. No case
// prompts, artifact content, judge prose or held-out results are inputs.
func propose(ctx context.Context, opt Options, v Variant, role string, parent candidate) ([]string, float64, error) {
	key, err := variantKey(opt.Env, v)
	if err != nil {
		return nil, 0, err
	}
	// APIKeyEnv controls lookup. Pi expects the provider's standard name.
	keyEnv, _ := agent.ProviderKeyEnv(v.Provider)
	cfg := Judging{Provider: v.Provider, Model: v.Model, Thinking: v.Thinking}
	// Case-specific checks can include arbitrary regular expressions.
	failures := map[string]int{}
	for name, n := range parent.Failures {
		kind, _, _ := strings.Cut(name, ":")
		failures[kind] += n
	}
	parent.Failures = failures
	input, err := json.Marshal(struct {
		Role   string
		Parent candidate
	}{role, parent})
	if err != nil {
		return nil, 0, err
	}
	call := piCall{piBin: opt.PiBin, cfg: cfg, apiKey: key, keyEnv: keyEnv, system: mutationPrompt}
	reply, cost, err := call.text(ctx, string(input), nil)
	if err != nil {
		return nil, cost, fmt.Errorf("model mutation: %w", err)
	}
	clauses, err := parseProposal(reply)
	return clauses, cost, err
}

func parseProposal(reply string) ([]string, error) {
	var clauses []string
	if err := json.Unmarshal([]byte(reply), &clauses); err != nil || len(clauses) < 1 || len(clauses) > maxClauses {
		return nil, fmt.Errorf("model mutation needs a JSON array of 1-%d instructions", maxClauses)
	}
	seen := map[string]bool{}
	for i, s := range clauses {
		s = strings.TrimSpace(s)
		if s == "" || len(s) > 500 || strings.ContainsAny(s, "\r\n\x00") || seen[s] {
			return nil, fmt.Errorf("invalid or repeated instruction %d in model mutation", i+1)
		}
		clauses[i] = s
		seen[s] = true
	}
	return clauses, nil
}
