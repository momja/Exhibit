package agenteval

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	return string(b)
}

func checkByName(t *testing.T, checks []Check, name string) Check {
	t.Helper()
	for _, c := range checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("no check named %q in %v", name, checks)
	return Check{}
}

func yes() *bool { v := true; return &v }
func no() *bool  { v := false; return &v }

// An artifact that follows every piece of guidance passes every check.
func TestATidyArtifactPassesTheGuidanceChecks(t *testing.T) {
	conv := &conversation{Source: fixture(t, "tidy.html"), Widget: "<p>tile</p>", Process: Process{ToolCalls: map[string]int{"create_artifact": 1}}}
	checks := runChecks(Case{Expect: Expect{Bar: "band", Persistence: yes(), ToolsUsed: []string{"create_artifact"}}}, conv)
	for _, c := range checks {
		assert.Equal(t, statusPass, c.Status, "%s: %s", c.Name, c.Detail)
	}
}

// The messy fixture breaks each rule once, and each check names what it saw.
func TestAMessyArtifactFailsEachGuidanceCheckForTheRightReason(t *testing.T) {
	conv := &conversation{Source: fixture(t, "messy.html"), Process: Process{ToolCalls: map[string]int{"write_artifact": 1}}}
	checks := runChecks(Case{Expect: Expect{Bar: "band", Persistence: no(), ToolsNotUsed: []string{"write_artifact"}}}, conv)

	assert.Contains(t, checkByName(t, checks, "document_basics").Detail, "<!doctype html>")
	assert.Contains(t, checkByName(t, checks, "dark_mode").Detail, "no color-scheme")
	assert.Equal(t, statusFail, checkByName(t, checks, "colors_in_custom_properties").Status)

	bar := checkByName(t, checks, "artifact_bar")
	assert.Equal(t, statusFail, bar.Status)
	assert.Contains(t, bar.Detail, "never uses var(--exhibit-bar)")

	assert.Contains(t, checkByName(t, checks, "storage_contract").Detail, "storageArea")
	pinned := checkByName(t, checks, "pinned_dependencies")
	assert.Contains(t, pinned.Detail, "leaflet@latest")
	assert.Contains(t, pinned.Detail, "canvas-confetti@1", "a major-only version is a range")
	assert.Equal(t, statusFail, checkByName(t, checks, "widget").Status)
	assert.Equal(t, statusFail, checkByName(t, checks, "persistence").Status)
	assert.Equal(t, statusFail, checkByName(t, checks, "avoids: write_artifact").Status)
}

// The bar advice has three cases, and an overlay tool with its own bottom
// composer is the one the guidance warns about most directly.
func TestArtifactBarFollowsTheCaseExpectation(t *testing.T) {
	overlay := `<meta name="exhibit-bar" content="overlay"><style>.map{inset:0} .fab{position:fixed;bottom:calc(var(--exhibit-bar, 0px) + 8px)}</style>`
	composer := `<meta name="exhibit-bar" content="overlay"><style>.c{position:fixed;bottom:var(--exhibit-bar,0px)}</style>`
	band := `<style>.c{position:fixed;bottom:0}</style>`

	assert.Equal(t, statusPass, checkArtifactBar(Expect{Bar: "overlay"}, parseDocument(overlay)).Status)
	assert.Equal(t, statusFail, checkArtifactBar(Expect{Bar: "overlay"}, parseDocument(band)).Status)
	assert.Equal(t, statusPass, checkArtifactBar(Expect{Bar: "band"}, parseDocument(band)).Status)
	assert.Equal(t, statusPass, checkArtifactBar(Expect{Bar: "any"}, parseDocument(band)).Status)

	c := checkArtifactBar(Expect{Bar: "band"}, parseDocument(composer))
	assert.Equal(t, statusFail, c.Status)
	assert.Contains(t, c.Detail, "own bottom controls (.c)")
}

func TestStorageContractSkipsArtifactsWithoutSavedData(t *testing.T) {
	c := checkStorageContract(parseDocument(`<script>sessionStorage.setItem("a","b")</script>`))
	assert.Equal(t, statusSkip, c.Status)
}

func TestPinnedDependenciesAcceptsCommonCDNShapes(t *testing.T) {
	for _, src := range []string{
		"https://cdn.jsdelivr.net/npm/chart.js@4.4.1/dist/chart.umd.min.js",
		"https://cdnjs.cloudflare.com/ajax/libs/leaflet/1.9.4/leaflet.js",
		"https://unpkg.com/three@0.160.0/build/three.module.js",
		"https://esm.sh/react@18.2.0",
		"https://fonts.googleapis.com/css2?family=Inter",
	} {
		c := checkPinnedDependencies(parseDocument(`<script src="` + src + `"></script>`))
		assert.Equal(t, statusPass, c.Status, "%s: %s", src, c.Detail)
	}
	for _, src := range []string{
		"https://cdn.jsdelivr.net/npm/chart.js",
		"https://unpkg.com/leaflet@1.9/dist/leaflet.js",
		"https://esm.sh/react@^18.2.0",
	} {
		c := checkPinnedDependencies(parseDocument(`<script src="` + src + `"></script>`))
		assert.Equal(t, statusFail, c.Status, src)
	}
}

func TestConsistencySeparatesTidyFromMessy(t *testing.T) {
	tidy := measureConsistency(parseDocument(fixture(t, "tidy.html")))
	messy := measureConsistency(parseDocument(fixture(t, "messy.html")))

	assert.Zero(t, tidy.StrayColors)
	assert.Equal(t, 1.0, tidy.Score)
	assert.Greater(t, messy.StrayColors, 8)
	assert.Equal(t, 3, messy.FontFamilies)
	assert.Equal(t, 3, messy.Radii)
	assert.Equal(t, 2, messy.InlineStyles)
	assert.Equal(t, 1, messy.ScriptStyleWrites)
	assert.Less(t, messy.Score, tidy.Score)
}

// Nested at-rules record where a rule sits, and a selector with a colon is
// never read as a declaration.
func TestParseCSSKeepsSelectorsAndDeclarationsApart(t *testing.T) {
	rules := parseCSS(`@import url(x.css); a:hover { color: var(--a); } @media (prefers-color-scheme: dark) { :root { --a: #fff; } }`)
	require.Len(t, rules, 2)
	assert.Equal(t, "a:hover", rules[0].Selector)
	assert.Equal(t, []cssDecl{{"color", "var(--a)"}}, rules[0].Decls)
	assert.Equal(t, []string{"@media (prefers-color-scheme: dark)"}, rules[1].AtRules)
	assert.Equal(t, []cssDecl{{"--a", "#fff"}}, rules[1].Decls)
}
