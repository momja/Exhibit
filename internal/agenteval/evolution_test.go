package agenteval

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBreed(t *testing.T) {
	pool, err := guidancePool(initialGuidance)
	require.NoError(t, err)
	first, err := breed(1, 1, 11, pool, nil, nil)
	require.NoError(t, err)
	require.Len(t, first, 11)
	assert.Equal(t, "control", first[0].ID)
	for i := range first {
		first[i].Completed = 1
	}
	for seed := range uint64(50) {
		next, err := breed(seed, 2, 11, pool, first, []string{"A new instruction."})
		require.NoError(t, err)
		again, err := breed(seed, 2, 11, pool, first, []string{"A new instruction."})
		require.NoError(t, err)
		assert.Equal(t, next, again)
		assert.Equal(t, first[1].ID, next[1].ID)
		assert.Equal(t, "elite", next[1].Origin)
		assert.Equal(t, "model", next[2].Origin)
		assert.Equal(t, []string{first[1].ID, first[2].ID}, next[3].Parents)
		assert.Equal(t, []string{first[1].suffix(), first[2].suffix()}, next[3].Clauses)
		assert.Equal(t, "mutation", next[4].Origin)
		seen := map[string]bool{}
		for _, c := range next {
			assert.False(t, seen[c.suffix()])
			seen[c.suffix()] = true
			assert.LessOrEqual(t, len(c.Clauses), maxClauses)
		}
	}
}

func TestFitness(t *testing.T) {
	successful := &Run{
		Variant: "control", Case: "a", Repetition: 1, SourceSize: 100,
		Checks:      []Check{pass("a", ""), fail("b", ""), skip("c", "")},
		Consistency: &Consistency{Score: 1},
		Judgement:   &Judgement{Overall: 0.25, RequirementsMet: 1},
	}
	failed := *successful
	failed.Repetition = 2
	failed.Error = "timed out after saving"
	results := &Results{Runs: []*Run{successful, &failed}}
	pop := []candidate{{ID: "control"}}
	require.NoError(t, rank(pop, results, []Case{{ID: "a"}}, 2, true, false))
	assert.InDelta(t, (1.0+1+0.5+2)/7/2, pop[0].Fitness, 1e-9)
	assert.Equal(t, 1, pop[0].Completed)
	assert.Equal(t, map[string]int{"b": 1}, pop[0].Failures)
	assert.Equal(t, 0.25, pop[0].Checks)
	for _, tc := range []struct {
		judge, browser bool
		count          int
		want           string
	}{
		{true, false, 2, "judge failed"}, {false, true, 2, "missing evaluation metrics"}, {false, false, 3, "incomplete evaluation"},
	} {
		successful.Judgement = &Judgement{Error: "unavailable"}
		require.ErrorContains(t, rank([]candidate{{ID: "control"}}, results, []Case{{ID: "a"}}, tc.count, tc.judge, tc.browser), tc.want)
	}
}

func TestDuplicateTrialCannotStandInForMissingCase(t *testing.T) {
	r := &Run{Variant: "control", Case: "a", Repetition: 1, Error: "missing artifact"}
	err := rank([]candidate{{ID: "control"}}, &Results{Runs: []*Run{r, r}}, []Case{{ID: "a"}, {ID: "b"}}, 1, false, false)
	require.ErrorContains(t, err, "duplicate")
}

func TestSelectionRequiresCompleteWin(t *testing.T) {
	control := candidate{ID: "control", Fitness: 0.8, Checks: 0.9, Completed: 2}
	for _, tc := range []struct {
		score, checks float64
		complete      int
		want          bool
	}{
		{0.9, 0.9, 2, true}, {0.8, 1, 2, false}, {0.9, 0.8, 2, false}, {0.9, 1, 1, false},
	} {
		child := candidate{ID: "child", Fitness: tc.score, Checks: tc.checks, Completed: tc.complete}
		assert.Equal(t, tc.want, improved([]candidate{child, control}, 2))
	}
}

func testSearch(t *testing.T) (*Suite, Options, Evolution) {
	t.Helper()
	s, err := LoadSuite("../../evals/smoke/suite.yaml")
	require.NoError(t, err)
	require.NoError(t, s.Filter([]string{"mock-no-widget-tools"}, []string{"counter", "meal-plan-question", "water-seeded"}))
	s.Variants[0].SystemPromptAppend = "Keep this guidance."
	return s, Options{OutDir: t.TempDir(), Chromium: "off", Repetitions: 2}, Evolution{Population: 5, Generations: 1, Seed: 7, Holdout: []string{"meal-plan-question"}}
}

func loadHistory(t *testing.T, dir string) history {
	t.Helper()
	var h history
	b, err := os.ReadFile(filepath.Join(dir, "evolution.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(b, &h))
	return h
}

func TestEvolutionResumeAndValidation(t *testing.T) {
	for _, win := range []bool{true, false} {
		t.Run(map[bool]string{true: "wins", false: "regression"}[win], func(t *testing.T) {
			s, opt, search := testSearch(t)
			calls := 0
			run := func(_ context.Context, round *Suite, o Options) (*Results, error) {
				calls++
				validating := calls == 3
				if validating {
					require.Len(t, round.Cases, 1)
					assert.Equal(t, "meal-plan-question", round.Cases[0].ID)
					require.Len(t, round.Variants, 2)
				} else {
					require.Len(t, round.Cases, 2)
					require.Len(t, round.Variants, search.Population)
					for _, c := range round.Cases {
						assert.NotEqual(t, "meal-plan-question", c.ID)
					}
				}
				res := &Results{}
				for _, v := range round.Variants {
					assert.Equal(t, s.Variants[0].ExcludeTools, v.ExcludeTools)
					assert.Equal(t, s.Variants[0].Model, v.Model)
					role, err := variantRolePrompt(round, v)
					require.NoError(t, err)
					assert.Equal(t, 1, strings.Count(role, "Keep this guidance."))
					score := 0.5
					if v.Name != "control" {
						score = 1
						if validating && !win {
							score = 0
						}
					}
					for _, c := range round.Cases {
						for rep := 1; rep <= o.Repetitions; rep++ {
							res.Runs = append(res.Runs, &Run{Variant: v.Name, Case: c.ID, Repetition: rep, SourceSize: 1, Checks: []Check{pass("ok", "")}, Consistency: &Consistency{Score: score}, Process: Process{CostUSD: 0.01}})
						}
					}
				}
				return res, nil
			}
			ctx := t.Context()
			search.TrainOnly = true
			require.NoError(t, evolve(ctx, s, opt, search, run))
			first := loadHistory(t, opt.OutDir)
			require.Len(t, first.Training, 1)
			assert.InDelta(t, 0.2, first.Training[0].Cost, 1e-8)
			assert.Nil(t, first.Validation)
			require.ErrorContains(t, evolve(ctx, s, opt, search, run), "empty output")
			search.Resume = true
			search.Seed++
			require.ErrorContains(t, evolve(ctx, s, opt, search, run), "inputs differ")
			search.Seed--
			for _, c := range s.Cases {
				if c.Seed != nil {
					original := c.Seed.source
					c.Seed.source += "<!-- changed -->"
					require.ErrorContains(t, evolve(ctx, s, opt, search, run), "inputs differ")
					c.Seed.source = original
				}
			}
			search.Generations = 2
			search.TrainOnly = false
			require.NoError(t, evolve(ctx, s, opt, search, run))
			h := loadHistory(t, opt.OutDir)
			require.Len(t, h.Training, 2)
			assert.Equal(t, first.Training[0], h.Training[0])
			require.NotNil(t, h.Validation)
			assert.Equal(t, win, h.Recommendation != "control")
			chosen, err := os.ReadFile(filepath.Join(opt.OutDir, "selected.md"))
			require.NoError(t, err)
			base, err := variantRolePrompt(s, s.Variants[0])
			require.NoError(t, err)
			expected := base
			if win {
				expected = h.Training[1].Ranked[0].role(base)
			}
			assert.Equal(t, expected+"\n", string(chosen))
			require.NoError(t, evolve(ctx, s, opt, search, run))
			search.Generations++
			require.ErrorContains(t, evolve(ctx, s, opt, search, run), "finalized")
			assert.Equal(t, 3, calls)
			assert.Len(t, s.Cases, 3)
			assert.Equal(t, "mock-no-widget-tools", s.Variants[0].Name)
		})
	}
}

func TestEvolutionRejectsIncompleteGeneration(t *testing.T) {
	s, opt, search := testSearch(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := evolve(ctx, s, opt, search, func(context.Context, *Suite, Options) (*Results, error) {
		cancel()
		return &Results{}, nil
	})
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, loadHistory(t, opt.OutDir).Training)
	assert.NoFileExists(t, filepath.Join(opt.OutDir, "selected.md"))
	search.Resume = true
	err = evolve(t.Context(), s, opt, search, func(context.Context, *Suite, Options) (*Results, error) { return nil, errors.New("provider offline") })
	require.ErrorContains(t, err, "provider offline")
	assert.Empty(t, loadHistory(t, opt.OutDir).Training)
}

func TestEvolutionRequiresDisjointCases(t *testing.T) {
	s, opt, search := testSearch(t)
	for _, ids := range [][]string{nil, {"unknown"}, {"counter", "water-seeded", "meal-plan-question"}} {
		search.Holdout = ids
		require.Error(t, Evolve(t.Context(), s, opt, search))
	}
	assert.NoFileExists(t, filepath.Join(opt.OutDir, "evolution.json"))
}

func TestProposal(t *testing.T) {
	for _, bad := range []string{"", "[]", `["a","a "]`, `["a","b","c","d","e"]`, `["a\nb"]`, `["` + strings.Repeat("x", 501) + `"]`} {
		_, err := parseProposal(bad)
		require.Error(t, err)
	}
	// Fake the Pi transport to verify isolation and feedback without a provider.
	bin := filepath.Join(t.TempDir(), "pi")
	require.NoError(t, os.WriteFile(bin, []byte(`#!/bin/sh
set -eu
test "$OPENAI_API_KEY" = test-key
test -z "${UNRELATED_KEY:-}"
case "$*" in *private-regex*|*test-key*) exit 1;; esac
case "$*" in *--no-tools*storage_contract*) ;; *) exit 1;; esac
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[{"type":"text","text":"[\"Review saved data.\"]"}],"usage":{"cost":{"total":0.01}}}}'
`), 0700))
	t.Setenv("UNRELATED_KEY", "do not pass")
	parent := candidate{Failures: map[string]int{"matches: private-regex": 1, "storage_contract": 2}}
	clauses, cost, err := propose(t.Context(), Options{PiBin: bin, Env: func(k string) string { require.Equal(t, "CUSTOM_KEY", k); return "test-key" }}, Variant{Provider: "openai", Model: "test", APIKeyEnv: "CUSTOM_KEY"}, "role", parent)
	require.NoError(t, err)
	assert.Equal(t, []string{"Review saved data."}, clauses)
	assert.Equal(t, 0.01, cost)
}

func TestEvolutionSmoke(t *testing.T) {
	if testing.Short() {
		t.Skip("starts Pi sidecars")
	}
	s, opt, search := testSearch(t)
	opt.PiBin = os.Getenv("PI_BIN")
	if opt.PiBin == "" {
		opt.PiBin = "pi"
	}
	if _, err := exec.LookPath(opt.PiBin); err != nil {
		t.Skip("pi unavailable")
	}
	require.NoError(t, s.Filter(nil, []string{"water-seeded", "meal-plan-question"}))
	search.Population = 4
	opt.Repetitions = 1
	require.NoError(t, Evolve(t.Context(), s, opt, search))
	h := loadHistory(t, opt.OutDir)
	assert.Equal(t, "control", h.Recommendation)
	for _, g := range []generation{h.Training[0], *h.Validation} {
		dir := filepath.Join(opt.OutDir, g.Directory)
		res, err := LoadResults(dir, dir)
		require.NoError(t, err)
		require.Len(t, res.Variants, len(g.Ranked))
		for _, v := range res.Variants {
			role, err := os.ReadFile(v.SystemPromptFile)
			require.NoError(t, err)
			assert.True(t, strings.HasPrefix(v.SystemPrompt, strings.TrimSpace(string(role))))
		}
	}
}

func TestCustomPoolAndInterruptedValidation(t *testing.T) {
	s, opt, search := testSearch(t)
	search.PoolFile = filepath.Join(t.TempDir(), "pool.md")
	search.Population = 4
	opt.Repetitions = 1
	writePool := func(text string) { require.NoError(t, os.WriteFile(search.PoolFile, []byte(text), 0600)) }
	writePool("a\n\na\n\nb")
	require.ErrorContains(t, Evolve(t.Context(), s, opt, search), "repeated")
	writePool("a\n\nb")
	require.ErrorContains(t, Evolve(t.Context(), s, opt, search), "population")
	writePool("a\r\n\r\nb\r\n\r\nc\r\n")
	calls := 0
	run := func(_ context.Context, round *Suite, _ Options) (*Results, error) {
		calls++
		if calls == 2 {
			return nil, context.Canceled
		}
		res := &Results{}
		for _, v := range round.Variants {
			for _, c := range round.Cases {
				res.Runs = append(res.Runs, &Run{Variant: v.Name, Case: c.ID, Repetition: 1, SourceSize: 1, Checks: []Check{pass("ok", "")}, Consistency: &Consistency{Score: 1}})
			}
		}
		return res, nil
	}
	require.ErrorIs(t, evolve(t.Context(), s, opt, search, run), context.Canceled)
	state := loadHistory(t, opt.OutDir)
	assert.True(t, state.Frozen)
	assert.Nil(t, state.Validation)
	var suffixes []string
	for _, c := range state.Training[0].Ranked {
		suffixes = append(suffixes, c.suffix())
	}
	assert.ElementsMatch(t, []string{"", "a", "b", "c"}, suffixes)
	search.Resume = true
	search.Generations++
	require.ErrorContains(t, evolve(t.Context(), s, opt, search, run), "finalized")
	search.Generations--
	writePool("a\n\nb\n\nd")
	require.ErrorContains(t, evolve(t.Context(), s, opt, search, run), "inputs differ")
	writePool("a\n\nb\n\nc")
	require.NoError(t, evolve(t.Context(), s, opt, search, run))
	assert.Equal(t, 3, calls)
	assert.Equal(t, "control", loadHistory(t, opt.OutDir).Recommendation)
}
