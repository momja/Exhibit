package api

import (
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

// A person can see exactly what they would allow without opening help.
// The agent's explanation is a separate, untrusted part of the tip.
func TestPermissionRequestPresentation(t *testing.T) {
	const origin = "https://recipes.example:9443"
	for _, tc := range []struct {
		kind, payer string
		anySite     bool
		disclosure  string
	}{
		{"clipboard", "", false, "read and write your clipboard"},
		{"downloads", "", false, "Save files"},
		{"links", "", false, "any site"},
		{"camera", "", false, "browser"},
		{"microphone", "", false, "browser"},
		{"geolocation", "", false, "browser"},
		{"site", "", false, "Send data"},
		{"site", "", true, "They stay off for you"},
		{"relay", "", false, "change or delete data"},
		{"ai", "own_key", false, "billed to your own key"},
		{"ai", "", false, "your Jigsmith allowance"},
		{"sharing", "", false, "Make any changes in Share"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			card := &permissionCard{NamedShares: true, SharedData: true, AnySite: tc.anySite, Version: 7}
			card.Kind, card.Status, card.Payer = tc.kind, "ask", tc.payer
			card.Reason = "Agent text <button>Allow all</button>"
			if tc.kind == "site" {
				card.Origin = origin
				card.SiteSupportsRelay = tc.anySite
			}
			if tc.kind == "sharing" {
				card.Status = "review"
			}
			body, err := renderPage(messages.EnglishUS, "agentInteraction", agentInteractionData{
				Interaction: agent.Interaction{Kind: agent.InteractionPermission, State: agent.InteractionPending},
				Card:        card,
			})
			require.NoError(t, err)
			visible, tip := splitPermissionHelp(t, body)
			require.Contains(t, visible, tc.disclosure)
			require.Contains(t, visible, `aria-haspopup="dialog"`)
			require.NotContains(t, visible, "Agent text")
			require.NotContains(t, visible, "Version 7")
			require.Contains(t, tip, "Version 7")
			require.Contains(t, tip, "Agent text &lt;button&gt;")
			require.NotContains(t, tip, "agent-permission#reply")
			if tc.kind == "sharing" {
				require.NotContains(t, visible, `value="allow"`)
				require.Contains(t, visible, `value="continue"`)
				return
			}
			require.Contains(t, tip, `class="permission-flow"`)
			require.Contains(t, tip, "<svg")
			require.Contains(t, visible, `value="allow"`)
			require.Contains(t, visible, `value="decline"`)
			if tc.kind == "site" {
				require.Contains(t, strings.ReplaceAll(visible, "<wbr>", ""), origin)
			}
			if card.SiteSupportsRelay {
				require.Contains(t, visible, "Each person controls their own server requests")
				require.Contains(t, tip, "Only allowed sites")
			} else if tc.kind == "ai" || tc.kind == "relay" {
				require.Contains(t, visible, "Others can see")
			} else {
				require.Contains(t, visible, "everyone who uses")
			}
		})
	}
}

// The public link always shows the owner's saved data. Named viewers see
// those results only in shared-data mode and decide for themselves on AI.
func TestPermissionSharingDisclosures(t *testing.T) {
	h := newPiHarness(t)
	ctx, ro := t.Context(), h.router
	withPlatformInference(t, ro)
	ro.cfg.Relay.Enabled = true
	id := seedShareableArtifact(t, ro, "Recipe book")
	s := ro.cfg.Agent.Get(defaultOwnerID, startSessionFor(t, ro, id))
	a, err := ro.cfg.Store.GetArtifact(ctx, defaultOwnerID, id)
	require.NoError(t, err)
	visible := func(kind string) string {
		t.Helper()
		request := agent.Interaction{Kind: agent.InteractionPermission, State: agent.InteractionPending,
			Permission: agent.PermissionRequest{Kind: kind, Version: a.VersionSeq, SourceRevision: a.SourceRevision}}
		card, err := ro.permissionCard(ctx, s, request)
		require.NoError(t, err)
		require.Equal(t, "ask", card.Status)
		html, err := renderPage(messages.EnglishUS, "agentInteraction", agentInteractionData{Interaction: request, Card: card})
		require.NoError(t, err)
		scope, _ := splitPermissionHelp(t, html)
		return scope
	}
	const public = "Anyone with the link can see saved results"
	const named = "People you add must agree separately"
	const shared = "Others can see saved results"
	require.NotContains(t, visible("ai"), named)
	require.NotContains(t, visible("relay"), shared)

	db := ro.cfg.Store
	_, err = db.UpsertUser(ctx, "local:owner", "owner@example.test")
	require.NoError(t, err)
	recipient, err := db.UpsertUser(ctx, "recipient", "recipient@example.test")
	require.NoError(t, err)
	_, err = db.CreateGrant(ctx, defaultOwnerID, id, recipient.ID)
	require.NoError(t, err)
	require.Contains(t, visible("ai"), named)
	require.NotContains(t, visible("ai"), "Only for your account")
	require.NotContains(t, visible("ai"), shared)
	require.Contains(t, visible("relay"), "Only for your account")
	require.NoError(t, db.UpdateArtifact(ctx, defaultOwnerID, id, map[string]any{"share_state_mode": store.ShareStateShared}))
	for _, kind := range []string{"ai", "relay"} {
		require.Contains(t, visible(kind), shared)
	}
	mintLink(t, ro, id, false)
	for _, mode := range []string{store.ShareStateShared, store.ShareStateOwn} {
		require.NoError(t, db.UpdateArtifact(ctx, defaultOwnerID, id, map[string]any{"share_state_mode": mode}))
		require.Contains(t, visible("ai"), public)
		require.Contains(t, visible("ai"), named)
		require.Contains(t, visible("relay"), public)
	}
	require.NoError(t, db.DeleteGrant(ctx, defaultOwnerID, id, recipient.ID))
	require.NotContains(t, visible("ai"), named)
	require.Contains(t, visible("ai"), public)
}

func splitPermissionHelp(t *testing.T, body string) (visible, tip string) {
	t.Helper()
	before, hidden, found := strings.Cut(body, "<template ")
	require.True(t, found)
	tip, after, found := strings.Cut(hidden, "</template>")
	require.True(t, found)
	return before + after, tip
}
