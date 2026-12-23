package api

import (
	"testing"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/stretchr/testify/assert"
)

// Settings → Agent (Exh-mwgn). Setup used to live in a dialog on /agent; these
// cases pin the three things that decide whether the section exists at all, and
// that what it renders is the same setup surface the dialog carried.
//
// The section's script is not something this page loads for it: profile.js
// imports controllers.js, which registers the controller along with every other
// shared one. So the markup is the whole contract these tests read.
func TestSettingsAgentSectionIsForBYOKOwnersOnly(t *testing.T) {
	in := newProfileInstance(t, "sub-agent-settings", "agent@example.test")

	// No pi binary on this host: every agent route reports a broken install,
	// and a key would fix nothing.
	assert.NotContains(t, in.page(t), `id="agent"`,
		"an instance with no agent must not offer agent setup")

	in.ro.cfg.Agent = &agent.Manager{}
	in.ro.cfg.MockEnabled = true
	page := in.page(t)
	for _, present := range []string{
		`id="agent"`, `aria-labelledby="agent-heading"`,
		`id="agent-provider"`, `id="agent-model"`, `id="agent-thinking"`, `id="agent-secret"`,
		`id="agent-replace"`,
		`data-controller="agent-settings"`, `data-agent-settings-target="status"`, `role="status"`,
		"Jigsmith Mock (testing)",
	} {
		assert.Contains(t, page, present)
	}
	// The status region is rendered rather than inserted, so that what it says
	// when a save lands has a live region to be announced in.
	assert.Contains(t, page, `class="settings-status is-empty" id="agent-status"`)
	assert.NotContains(t, page, `id="agent-status"`+" hidden")
	// Every level the API accepts is offered, and the empty value stays the
	// server default rather than becoming a level of its own.
	for _, level := range []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"} {
		assert.Contains(t, page, `<option value="`+level+`">`)
	}
	assert.Contains(t, page, `<option value="">Use server default</option>`)

	// Platform mode: the instance holds the credential, the key route 404s, and
	// there is nothing for an owner to configure.
	enablePlatformMode(in.ro)
	page = in.page(t)
	assert.NotContains(t, page, `id="agent"`)
	assert.NotContains(t, page, "Jigsmith Mock")
	assert.NotContains(t, page, `data-controller="agent-settings"`)
}
