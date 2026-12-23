package api

import (
	"strings"
	"testing"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/messages"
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
		{"ai", "", false, "your Exhibit allowance"},
		{"sharing", "", false, "Make any changes in Share"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			card := &permissionCard{Shared: true, SharedData: true, AnySite: tc.anySite, Version: 7}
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
			before, hidden, found := strings.Cut(body, "<template ")
			require.True(t, found)
			tip, after, found := strings.Cut(hidden, "</template>")
			require.True(t, found)
			visible := before + after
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
			} else if tc.kind == "ai" || tc.kind == "relay" {
				require.Contains(t, visible, "your account")
				require.Contains(t, visible, "Others can see")
			} else {
				require.Contains(t, visible, "everyone who uses")
			}
		})
	}
}
