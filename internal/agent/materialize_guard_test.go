package agent

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

// MaterializeGuard is what the inference worker uses to load the policy
// screen without the full agent extension. Every relative import guard.ts
// makes must be materialized beside it, or Pi cannot load the extension.
func TestMaterializeGuardIncludesRelativeImports(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, MaterializeGuard(dir))

	importPattern := regexp.MustCompile(`(?:from|import)\s+["'](\./[^"']+)["']`)
	pending := []string{"guard.ts"}
	seen := map[string]bool{}
	for len(pending) > 0 {
		name := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[name] {
			continue
		}
		seen[name] = true
		path := filepath.Join(dir, name)
		src, err := os.ReadFile(path)
		require.NoError(t, err, "materialized dependency %s", name)
		for _, match := range importPattern.FindAllStringSubmatch(string(src), -1) {
			target := filepath.Clean(filepath.Join(filepath.Dir(name), match[1]))
			require.FileExists(t, filepath.Join(dir, target), "%s imports %s", name, match[1])
			pending = append(pending, target)
		}
	}
	require.FileExists(t, filepath.Join(dir, "prompts", "guard_policy.tmpl"))
}
