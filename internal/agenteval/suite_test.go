package agenteval

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeSuite(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "suite.yaml")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
	return path
}

func TestVariantsExtendTheirParentAndDefaultsApply(t *testing.T) {
	s, err := LoadSuite(writeSuite(t, `
name: t
variants:
  - name: base
    provider: anthropic
    model: m1
    thinking: low
    exclude_tools: [ask_user]
  - name: child
    extends: base
    model: m2
    extensions: [tools.ts]
cases:
  - id: one
    prompt: build it
`))
	require.NoError(t, err)
	child := s.Variants[1]
	assert.Equal(t, "anthropic", child.Provider)
	assert.Equal(t, "m2", child.Model)
	assert.Equal(t, "low", child.Thinking)
	assert.Equal(t, []string{"ask_user"}, child.ExcludeTools)
	assert.Equal(t, filepath.Join(filepath.Dir(s.Path("x")), "tools.ts"), child.Extensions[0], "extensions resolve against the suite")

	c := s.Cases[0]
	assert.Equal(t, "band", c.Expect.Bar)
	assert.True(t, c.Expect.WantsWidget())
	assert.Equal(t, 10*time.Minute, c.Timeout.Duration)
	assert.Equal(t, defaultQuestionReply, c.QuestionReply)
	assert.Equal(t, 1, s.Defaults.Repetitions)
}

func TestSuiteMistakesAreRefused(t *testing.T) {
	for name, body := range map[string]string{
		"unknown key":    "name: t\nvariants: [{name: a, provider: anthropic, modle: x}]\ncases: [{id: c, prompt: p}]",
		"unknown parent": "name: t\nvariants: [{name: a, extends: b}]\ncases: [{id: c, prompt: p}]",
		"cycle":          "name: t\nvariants: [{name: a, extends: b}, {name: b, extends: a}]\ncases: [{id: c, prompt: p}]",
		"bad bar":        "name: t\nvariants: [{name: a, provider: anthropic}]\ncases: [{id: c, prompt: p, expect: {bar: float}}]",
		"bad regexp":     "name: t\nvariants: [{name: a, provider: anthropic}]\ncases: [{id: c, prompt: p, expect: {must_match: ['(']}}]",
		"empty prompt":   "name: t\nvariants: [{name: a, provider: anthropic}]\ncases: [{id: c, prompt: ' '}]",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := LoadSuite(writeSuite(t, body))
			assert.Error(t, err)
		})
	}
}

func TestFilterKeepsNamedItemsAndRefusesUnknownOnes(t *testing.T) {
	s, err := LoadSuite(writeSuite(t, "name: t\nvariants: [{name: a, provider: anthropic}, {name: b, provider: anthropic}]\ncases: [{id: c, prompt: p}, {id: d, prompt: p}]"))
	require.NoError(t, err)
	require.NoError(t, s.Filter([]string{"b"}, []string{"d"}))
	assert.Equal(t, "b", s.Variants[0].Name)
	assert.Equal(t, "d", s.Cases[0].ID)
	assert.Error(t, s.Filter([]string{"zzz"}, nil))
}

// The suites in the repository must keep loading.
func TestShippedSuitesLoad(t *testing.T) {
	for _, path := range []string{"../../evals/artifacts/suite.yaml", "../../evals/smoke/suite.yaml"} {
		s, err := LoadSuite(path)
		require.NoError(t, err, path)
		for _, v := range s.Variants {
			_, err := variantRolePrompt(s, v)
			assert.NoError(t, err, "%s: %s", path, v.Name)
		}
	}
}
