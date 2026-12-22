package api

import (
	"github.com/momja/Exhibit/internal/messages"
)

// settingsNavView is the edit page's index: grouped links to the sections
// below it, each row carrying the one fact a person needs before opening it
// (a count, a status, a warning). The template renders a row's label from
// the vocabulary the section heading already uses; this view supplies the
// group titles and the values, computed once, here, so the markup stays
// dumb. Values the server cannot know yet (saved-data keys, stored files)
// stay blank until the page scripts fill them in — never a guess.
type settingsNavView struct {
	Groups        []settingsNavGroup
	ThemeControls themeControls
	WidgetSrc     string
	HasHome       bool
}

type settingsNavGroup struct {
	Title string
	Rows  []settingsNavRow
}

type settingsNavRow struct {
	Fragment  string
	Icon      string
	Value     string
	Attention bool
	// ValueID, when set, is the id of the row's value span, which page
	// script keeps current (the security and appearance summaries, the
	// saved-data count). Empty means the server value is final until a
	// refresh event replaces it.
	ValueID string
}

func newSettingsNav(loc messages.Locale, networkUnrestricted bool, allowlist, unapproved int, inferenceApproved bool, controls themeControls, tagNames []string, hasWidget, hasHome bool, versions int, showActions bool, actions *actionSettings) settingsNavView {
	appearance := messages.Text(loc, "server.api.settingsNav.notSupported")
	if controls.SupportsThemes {
		appearance = themeName(loc, controls.EffectiveLook)
	}

	tags := messages.Text(loc, "server.api.settingsNav.none")
	switch {
	case len(tagNames) == 1:
		tags = tagNames[0]
	case len(tagNames) == 2:
		tags = messages.List(loc, tagNames)
	case len(tagNames) > 2:
		tags = messages.Text(loc, "server.api.settingsNav.tagMore", "first", tagNames[0], "count", len(tagNames)-1)
	}

	permissions, attention := messages.Text(loc, "server.api.settingsNav.asksFirst"), false
	if unapproved > 0 {
		permissions, attention = messages.Text(loc, "server.api.settingsNav.sitesToReview", "count", unapproved), true
	} else if networkUnrestricted {
		permissions, attention = messages.Text(loc, "server.api.settingsNav.anySite"), true
	} else if allowlist > 0 && inferenceApproved {
		permissions = messages.Text(loc, "server.api.settingsNav.siteAI", "count", allowlist)
	} else if allowlist > 0 {
		permissions = messages.Text(loc, "server.api.settingsNav.site", "count", allowlist)
	}

	actionValue, actionAttention := "", false
	if actions != nil {
		switch {
		case !actions.Enabled:
			actionValue = messages.Text(loc, "server.api.settingsNav.actionsDisabled")
		case actions.Active:
			actionValue = messages.Text(loc, "server.api.settingsNav.actionsApproved")
		case actions.Protected:
			actionValue = messages.Text(loc, "server.api.settingsNav.actionsPaused")
		default:
			actionValue, actionAttention = messages.Text(loc, "server.api.settingsNav.actionsReview"), true
		}
	}

	home := messages.Text(loc, "server.api.settingsNav.homeNone")
	if hasHome {
		home = messages.Text(loc, "server.api.settingsNav.homeAvailable")
	}

	glance := messages.Text(loc, "server.api.settingsNav.glanceDefault")
	if hasWidget {
		glance = messages.Text(loc, "server.api.settingsNav.glanceCustom")
	}

	row := func(fragment, icon, value string, attention bool) settingsNavRow {
		return settingsNavRow{Fragment: fragment, Icon: icon, Value: value, Attention: attention}
	}
	withID := func(r settingsNavRow, id string) settingsNavRow { r.ValueID = id; return r }

	groups := []settingsNavGroup{
		{Title: messages.Text(loc, "server.api.settingsNav.groupGeneral"), Rows: []settingsNavRow{
			withID(row("presentation-panel", "ph-palette", appearance, false), "presentation-summary-text"),
			row("tags-panel", "ph-tag", tags, false),
		}},
		{Title: messages.Text(loc, "server.api.settingsNav.groupAccess"), Rows: []settingsNavRow{
			withID(row("security-panel", "ph-shield-check", permissions, attention), "security-summary-text"),
		}},
		{Title: messages.Text(loc, "server.api.settingsNav.groupData"), Rows: []settingsNavRow{
			withID(row("state-panel", "ph-database", "", false), "state-summary-text"),
			row("assets-panel", "ph-hard-drives", "", false),
		}},
		{Title: messages.Text(loc, "server.api.settingsNav.groupWidgets"), Rows: []settingsNavRow{
			row("widget-panel", "ph-frame-corners", glance, false),
			row("home-screen", "ph-squares-four", home, false),
		}},
		{Title: messages.Text(loc, "server.api.settingsNav.groupSourceHistory"), Rows: []settingsNavRow{
			row("source-panel", "ph-code", "", false),
			row("versions-panel", "ph-clock-counter-clockwise", messages.Text(loc, "server.api.settingsNav.versions", "count", versions), false),
		}},
	}
	if showActions {
		groups[1].Rows = append(groups[1].Rows, row("actions-panel", "ph-robot", actionValue, actionAttention))
	}
	return settingsNavView{Groups: groups, ThemeControls: controls, HasHome: hasHome}
}
