package api

import (
	"testing"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/stretchr/testify/assert"
)

// Settings → Agent (Exh-mwgn). Setup used to live in a dialog on /agent; these
// cases pin the three things that decide whether the section exists at all, and
// that what it renders is the same setup surface the dialog carried.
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
		`data-controller="agent-settings"`, `data-agent-settings-target="status"`, `role="status"`,
		"Exhibit Mock (testing)",
		`src="` + assetURL("gallery/agent-settings-controller.js") + `"`,
	} {
		assert.Contains(t, page, present)
	}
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
	assert.NotContains(t, page, "Exhibit Mock")
	assert.NotContains(t, page, "agent-settings-controller.js")
}

// The agent window carries no setup of its own any more: every control that
// used to open the key dialog is gone, and the one affordance left is the way
// to Settings.
func TestAgentPageOffersNoSetupOfItsOwn(t *testing.T) {
	r := newTestRouter(t)
	r.cfg.Agent = &agent.Manager{}
	r.cfg.MockEnabled = true

	page := getPage(t, r, "/agent")
	for _, absent := range []string{
		`id="key-modal"`, `id="key-secret"`, `id="key-provider"`, `id="key-model"`, `id="key-thinking"`,
		`id="key-save"`, `id="key-delete"`, "openKeyModal",
	} {
		assert.NotContains(t, page, absent, "the agent window must not render %q", absent)
	}
	assert.Contains(t, page, `href="/settings#agent"`, "setup is one link away")
	assert.Contains(t, page, "Agent settings")
}
