package agenteval

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// shippedCase loads one case from the shipped artifacts suite, seed included.
func shippedCase(t *testing.T, id string) Case {
	t.Helper()
	s, err := LoadSuite("../../evals/artifacts/suite.yaml")
	require.NoError(t, err)
	for _, c := range s.Cases {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("no case %q in the artifacts suite", id)
	return Case{}
}

// The seeds are real tools from a real library, so the checks are run over
// them as found: each one fails the guidance it was written without, and
// passes what it already does, which is evidence the checks read real
// documents and not just the hand-made fixtures.
func TestChecksReadTheGallerySeedsAsTheyAre(t *testing.T) {
	plywood := shippedCase(t, "plywood-remember")
	checks := runChecks(plywood, &conversation{Source: plywood.Seed.source})
	assert.Equal(t, statusFail, checkByName(t, checks, "dark_mode").Status, "dark only, with no light palette")
	assert.Equal(t, statusSkip, checkByName(t, checks, "storage_contract").Status, "keeps nothing")
	assert.Equal(t, statusFail, checkByName(t, checks, "persistence").Status)
	assert.Equal(t, statusPass, checkByName(t, checks, "artifact_bar").Status)
	assert.Equal(t, statusFail, checkByName(t, checks, "seed_changed").Status, "unchanged from the seed")
	assert.Equal(t, statusPass, checkByName(t, checks, "matches: function packPieces").Status)

	water := shippedCase(t, "water-live-sync")
	checks = runChecks(water, &conversation{Source: water.Seed.source, Widget: water.Seed.widget})
	assert.Equal(t, statusPass, checkByName(t, checks, "dark_mode").Status)
	storage := checkByName(t, checks, "storage_contract")
	assert.Equal(t, statusFail, storage.Status, "writes localStorage but has no storage listener")
	assert.Contains(t, storage.Detail, "never listens")
	assert.Equal(t, statusPass, checkByName(t, checks, "keeps_saved_data").Status)
	assert.Equal(t, statusPass, checkByName(t, checks, "widget").Status)

	pinboard := shippedCase(t, "pinboard-clear")
	checks = runChecks(pinboard, &conversation{Source: pinboard.Seed.source})
	assert.Equal(t, statusPass, checkByName(t, checks, "artifact_bar").Status, "opts in to overlay and pads with var(--exhibit-bar)")
	assert.Equal(t, statusPass, checkByName(t, checks, "pinned_dependencies").Status, "unpkg and esm.sh URLs pin exact versions")
	assert.Equal(t, statusPass, checkByName(t, checks, "dark_mode").Status)
	assert.Equal(t, statusFail, checkByName(t, checks, "storage_contract").Status)
}

func TestSeedStateStoresStringsAsIsAndEverythingElseAsJSON(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.html"), []byte("<p>hi</p>"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "state.json"),
		[]byte(`{"name": "Ana", "counts": {"a": 1,  "b": [2, 3]}, "on": true}`), 0o644))
	s := &Suite{dir: dir}
	sd := &Seed{Source: "a.html", State: "state.json"}
	require.NoError(t, sd.load(s))
	assert.Equal(t, "<p>hi</p>", sd.source)
	assert.Equal(t, map[string]string{"name": "Ana", "counts": `{"a":1,"b":[2,3]}`, "on": "true"}, sd.state)

	assert.Error(t, (&Seed{}).load(s), "a seed needs a source")
	assert.Error(t, (&Seed{Source: "missing.html"}).load(s))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "list.json"), []byte(`[1, 2]`), 0o644))
	assert.Error(t, (&Seed{Source: "a.html", State: "list.json"}).load(s), "state must be an object")
}

func TestSeededChecksNoticeAnUntouchedArtifactAndLostKeys(t *testing.T) {
	sd := &Seed{source: `<script>localStorage.getItem("tally")</script>`, state: map[string]string{"tally": "3", "theme": "dark"}}

	unchanged := &conversation{Source: sd.source}
	assert.Equal(t, statusFail, checkSeedChanged(sd, unchanged).Status)
	assert.Equal(t, statusPass, checkSeedChanged(sd, &conversation{Source: sd.source, Widget: "<p>new tile</p>"}).Status,
		"a widget-only change is a change")

	lost := checkKeepsSavedData(sd, sd.source)
	assert.Equal(t, statusFail, lost.Status)
	assert.Contains(t, lost.Detail, "theme")
	assert.NotContains(t, lost.Detail, "tally")
	assert.Equal(t, statusSkip, checkKeepsSavedData(&Seed{source: "x"}, "x").Status)
}

func TestWidgetPatternsReadTheWidget(t *testing.T) {
	c := Case{Expect: Expect{WidgetMustMatch: []string{"(?i)cleo"}}}
	checks := runChecks(c, &conversation{Source: "<p>Cleo</p>", Widget: "<p>Ana and Ben</p>"})
	ch := checkByName(t, checks, "widget matches: (?i)cleo")
	assert.Equal(t, statusFail, ch.Status, "the artifact mentioning Cleo is not enough")
	assert.Equal(t, "the widget does not match", ch.Detail)
}

func TestNoNewOriginsCatchesAHomemadeRelay(t *testing.T) {
	sd := &Seed{source: `<svg xmlns="http://www.w3.org/2000/svg"></svg><script src="https://cdn.jsdelivr.net/npm/a@1.0.0"></script>`}
	same := &conversation{Source: sd.source + `<script>localStorage.setItem("k","v")</script>`}
	assert.Equal(t, statusPass, checkNoNewOrigins(sd, same).Status)

	relay := &conversation{Source: sd.source + `<script>new EventSource("https://ntfy.sh/water-cups/sse"); new WebSocket("wss://Relay.example:8443/x")</script>`}
	ch := checkNoNewOrigins(sd, relay)
	assert.Equal(t, statusFail, ch.Status)
	assert.Contains(t, ch.Detail, "https://ntfy.sh")
	assert.Contains(t, ch.Detail, "wss://relay.example:8443")
	assert.NotContains(t, ch.Detail, "jsdelivr")
	assert.NotContains(t, ch.Detail, "w3.org")
}

func TestTheRecordedWaterSyncMistakesAreCaught(t *testing.T) {
	c := shippedCase(t, "water-live-sync")
	poll := c.Seed.source + `<script>window.addEventListener("storage", draw); setInterval(function(){ location.reload(); }, 8000);</script>`
	assert.Equal(t, statusFail, checkByName(t, runChecks(c, &conversation{Source: poll}), `avoids: location\.reload`).Status)

	relay := c.Seed.source + `<script>window.addEventListener("storage", draw); new EventSource("https://ntfy.sh/water-cups-8k2m7xv4b/sse");</script>`
	assert.Equal(t, statusFail, checkByName(t, runChecks(c, &conversation{Source: relay}), "no_new_origins").Status)

	listener := c.Seed.source + `<script>window.addEventListener("storage", function(e){ if (e.key === null || e.key === KEY) { load(); renderDay(); } });</script>`
	checks := runChecks(c, &conversation{Source: listener})
	for _, name := range []string{"storage_contract", "no_new_origins", `avoids: location\.reload`, "keeps_saved_data", "seed_changed"} {
		assert.Equal(t, statusPass, checkByName(t, checks, name).Status, name)
	}
}
