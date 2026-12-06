// The Settings page's Agent section (Exh-mwgn): the provider, model, thinking
// level and API key one owner's agent sessions run on.
//
// Setup used to live in a dialog inside the agent window. It is an
// account-level choice rather than part of a conversation — the conversation
// surfaces (the /agent page, and Modify's panel on the artifact page) only
// report that a key is missing and point here — so it sits with the other
// account settings, and the routes behind it are unchanged.
package api

// agentSettingsView feeds the "agentSettingsPanel" partial. The current
// provider, model and masked key are not part of it: the controller loads them
// from GET /api/agent/key, the one place that knows what is stored, so the
// page does not carry a second copy that could disagree.
type agentSettingsView struct {
	// MockEnabled adds the testing provider to the select, exactly as the
	// agent page's dialog did: it is rendered only where the instance can run
	// it, so the picker never names a provider the server would refuse.
	MockEnabled bool
}

// agentSettings returns the panel's view model, or nil when this instance has
// nothing for an owner to configure.
//
// BYOK only. In platform mode (av-siqf) the instance supplies the credential,
// the key route 404s, and a key field would pose a question nobody can answer
// — the same reason the agent page renders no key control there. And with no
// agent at all there is no pi binary: a broken install, reported as a 503 by
// every agent route, not a setting an owner could fix by pasting a key.
func (ro *Router) agentSettings() *agentSettingsView {
	if ro.cfg.Agent == nil || ro.platformMode() {
		return nil
	}
	return &agentSettingsView{MockEnabled: ro.cfg.MockEnabled}
}
