package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// The account panel lists only the current owner's durable connections.
// Newly issued grant tokens are never part of a page or fragment response.
type agentGrantsPanelView struct {
	MCPURLField    copyFieldView
	CommandField   copyFieldView
	MCPURL         string
	ClaudeCommand  string
	RefreshHeaders string
	Grants         []agentGrantRowView
}

type agentGrantRowView struct {
	ID       string
	ShortID  string
	Label    string
	Client   string
	Created  string
	LastUsed string
}

// Use the same public ID and timestamp in Connected agents and the app's
// approval panel. User-supplied labels and client names can both repeat.
func newAgentGrantRow(loc messages.Locale, grant store.AgentGrant) agentGrantRowView {
	row := agentGrantRowView{
		ID: grant.ID, ShortID: grant.ID[:min(8, len(grant.ID))],
		Label: grant.Label, Client: grant.Client,
		Created:  messages.Date(loc, grant.CreatedAt.UTC(), messages.DateTimeUTC),
		LastUsed: messages.Text(loc, "server.api.agentgrants.panel.neverUsed"),
	}
	if row.Client == "" {
		row.Client = messages.Text(loc, "server.api.agentgrants.panel.pastedToken")
	}
	if grant.LastUsedAt != nil {
		row.LastUsed = messages.Date(loc, grant.LastUsedAt.UTC(), messages.DateTimeUTC)
	}
	return row
}

func (ro *Router) agentGrantsPanel(r *http.Request) (*agentGrantsPanelView, error) {
	if !ro.mayManageAgentGrants(r) {
		return nil, nil
	}
	grants, err := ro.cfg.Store.ListAgentGrants(r.Context(), ownerIDFromCtx(r.Context()))
	if err != nil {
		return nil, err
	}
	if ro.cfg.MCPURL == "" && len(grants) == 0 {
		return nil, nil
	}
	// The htmx fragment needs the same request-derived authority as apiFetch.
	// Sessions use their cookie; only a no-login operator page gets the static
	// token. Scope the header to this region rather than all htmx requests.
	headers := map[string]string{}
	if token := ro.pageCredentials(r).Token; token != "" {
		headers["Authorization"] = "Bearer " + token
	}
	encodedHeaders, err := json.Marshal(headers)
	if err != nil {
		return nil, err
	}
	view := &agentGrantsPanelView{MCPURL: ro.cfg.MCPURL, RefreshHeaders: string(encodedHeaders)}
	if view.MCPURL != "" {
		// Keep operator-configured URLs literal even with shell metacharacters.
		view.ClaudeCommand = "claude mcp add --transport http jigsmith '" + strings.ReplaceAll(view.MCPURL, "'", "'\\''") + "'"
	}
	view.MCPURLField = copyFieldView{ID: "agent-mcp-url", Label: messages.Text(requestLocale(r), "server.api.agentgrants.panel.mcpEndpoint"), CopyLabel: messages.Text(requestLocale(r), "server.api.agentgrants.panel.copyUrl"), Value: view.MCPURL}
	view.CommandField = copyFieldView{ID: "agent-mcp-command", Label: messages.Text(requestLocale(r), "server.api.agentgrants.panel.claudeCode"), CopyLabel: messages.Text(requestLocale(r), "server.api.agentgrants.panel.copyCommand"), Value: view.ClaudeCommand}
	for _, grant := range grants {
		view.Grants = append(view.Grants, newAgentGrantRow(requestLocale(r), grant))
	}
	return view, nil
}

func (ro *Router) agentGrantsPanelPartial(w http.ResponseWriter, r *http.Request) {
	view, err := ro.agentGrantsPanel(r)
	if err != nil {
		fragmentServerError(w, r, "agent grants partial list", err)
		return
	}
	if view == nil {
		if !ro.mayManageAgentGrants(r) {
			fragmentNotFound(w, r)
			return
		}
		// Removing the last grant on a disabled instance removes the entire
		// section, rather than leaving a stale row after a failed list refresh.
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("HX-Retarget", "#agent-grants-panel")
		w.Header().Set("HX-Reswap", "outerHTML")
		w.WriteHeader(http.StatusOK)
		return
	}
	fragment, err := renderPage(requestLocale(r), "agentGrantsPanelBody", view)
	if err != nil {
		fragmentServerError(w, r, "agent grants partial render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, fragment)
}

func (view agentGrantsPanelView) TokenField() copyFieldView {
	return copyFieldView{ID: "agent-grant-token", Label: messages.Text(messages.EnglishUS, "server.api.agentgrants.panel.token"), CopyLabel: messages.Text(messages.EnglishUS, "server.api.agentgrants.panel.copyToken")}
}
