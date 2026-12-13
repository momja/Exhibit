package agenteval

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeJudge grades without a model and records what it was shown.
type fakeJudge struct {
	mu   sync.Mutex
	seen []judgeInput
}

func (f *fakeJudge) Judge(_ context.Context, in judgeInput) *Judgement {
	f.mu.Lock()
	f.seen = append(f.seen, in)
	f.mu.Unlock()
	return &Judgement{Model: "fake", Overall: 0.5, RequirementsMet: 1,
		Dimensions: []Dimension{{Name: "prompt_adherence", Score: 3}, {Name: "functionality", Score: 3}, {Name: "ui_consistency", Score: 3}, {Name: "visual_quality", Score: 3}}}
}

// The whole pipeline against the mock LLM: an in-process instance per variant,
// a real Pi running the production tools extension, follow-ups, a tool
// excluded from one variant, checks, the judge, and the written report.
func TestSmokeSuiteRunsEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("starts Pi sidecars")
	}
	piBin := os.Getenv("PI_BIN")
	if piBin == "" {
		piBin = "pi"
	}
	if _, err := exec.LookPath(piBin); err != nil {
		t.Skip("pi binary not installed; skipping the eval pipeline test")
	}
	s, err := LoadSuite("../../evals/smoke/suite.yaml")
	require.NoError(t, err)

	out := t.TempDir()
	judge := &fakeJudge{}
	res, err := RunSuite(context.Background(), s, Options{OutDir: out, PiBin: piBin, Parallel: 2, Chromium: "off", judge: judge})
	require.NoError(t, err)

	require.Len(t, res.Runs, 8)
	for _, r := range res.Runs {
		assert.Empty(t, r.Error, "%s/%s", r.Variant, r.Case)
		assert.NotEmpty(t, r.ArtifactID)
		assert.Positive(t, r.SourceSize)
		assert.NotNil(t, r.Consistency)
		assert.NotEmpty(t, r.Checks)
		assert.FileExists(t, filepath.Join(out, r.Dir, "artifact.html"))
		assert.FileExists(t, filepath.Join(out, r.Dir, "export.html"))
		assert.FileExists(t, filepath.Join(out, r.Dir, "run.json"))
		if r.Case == "water-seeded" {
			// Started on the seed, so nothing is created; the seed's widget and
			// saved data were stored, and the change kept the data's key.
			assert.Zero(t, r.Process.ToolCalls["create_artifact"])
			for _, name := range []string{"seed_changed", "keeps_saved_data", "widget", "uses: write_artifact"} {
				assert.Equal(t, statusPass, checkByName(t, r.Checks, name).Status, "%s/%s: %s", r.Variant, r.Case, name)
			}
			continue
		}
		assert.Equal(t, 1, r.Process.ToolCalls["create_artifact"], "%s/%s", r.Variant, r.Case)
		if r.Case == "meal-plan-question" {
			assert.Equal(t, 1, r.Process.Questions, "the agent asked and was answered")
			assert.Equal(t, 1, r.Process.ToolCalls["ask_user"])
		}
		if r.Case == "counter-recolor" {
			assert.Equal(t, statusPass, checkByName(t, r.Checks, "uses: write_artifact").Status, "the follow-up ran")
		}
	}
	assert.Len(t, judge.seen, 8)
	assert.FileExists(t, judge.seen[0].SourceFile)

	// Each variant records the system prompt it ran under, and the excluded
	// tools are on the record too.
	require.Len(t, res.Variants, 2)
	assert.Contains(t, res.Variants[0].SystemPrompt, "artifact builder inside Exhibit")
	assert.Equal(t, []string{"set_widget", "edit_widget"}, res.Variants[1].ExcludeTools)

	for _, name := range []string{"results.json", "summary.md", "report.html", "server.log"} {
		assert.FileExists(t, filepath.Join(out, name))
	}
	summary, err := os.ReadFile(filepath.Join(out, "summary.md"))
	require.NoError(t, err)
	assert.Contains(t, string(summary), "| mock-no-widget-tools |")
	assert.NoDirExists(t, filepath.Join(out, ".work"), "instances are removed unless kept")
}

// Two runs merge into one report whose paths still point at each run's files.
func TestReportsMergeAcrossRuns(t *testing.T) {
	root := t.TempDir()
	write := func(dir, variant string) {
		res := &Results{Suite: "s", Variants: []VariantRecord{{Variant: Variant{Name: variant, Provider: "p"}}},
			Cases: []Case{{ID: "c", Prompt: "p", Expect: Expect{Bar: "band"}}},
			Runs: []*Run{{Variant: variant, Case: "c", Repetition: 1, Dir: "runs/" + variant + "/c/r1", SourceSize: 1,
				Checks:  []Check{{Name: "dark_mode", Status: statusPass}},
				Browser: &BrowserPass{Shots: []Shot{{Name: "desktop-light", File: "runs/" + variant + "/c/r1/desktop-light.png"}}}}}}
		require.NoError(t, os.MkdirAll(filepath.Join(root, dir), 0o755))
		require.NoError(t, WriteResults(filepath.Join(root, dir), res))
	}
	write("monday", "baseline")
	write("tuesday", "baseline")

	merged := filepath.Join(root, "merged")
	require.NoError(t, os.MkdirAll(merged, 0o755))
	res, err := LoadResults(merged, filepath.Join(root, "monday"), filepath.Join(root, "tuesday"))
	require.NoError(t, err)
	require.NoError(t, WriteResults(merged, res))

	require.Len(t, res.Variants, 2)
	assert.Equal(t, "baseline@monday", res.Variants[0].Name)
	assert.Equal(t, "baseline@tuesday", res.Runs[1].Variant)
	assert.Equal(t, "../tuesday/runs/baseline/c/r1", res.Runs[1].Dir)
	assert.Equal(t, "../tuesday/runs/baseline/c/r1/desktop-light.png", res.Runs[1].Browser.Shots[0].File)
	assert.Len(t, res.Cases, 1, "a case in both runs appears once")

	html, err := os.ReadFile(filepath.Join(merged, "report.html"))
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(html), "baseline@tuesday"))
}
