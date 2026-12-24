package api

import (
	"strings"

	"github.com/momja/Jigsmith/internal/messages"
)

// settingsNavView is the edit page's index: grouped links to the sections
// below it, each row carrying the one fact a person needs before opening it
// (a count, a status, a warning). The template renders a row's label from
// the vocabulary the section heading already uses; this view supplies the
// group titles and the values, computed once, here, so the markup stays
// dumb. Values the server cannot know yet (stored files) stay blank until
// the page scripts fill them in — never a guess. The permissions value is
// composed by permissionsValue below; edit.js mirrors that one rule when
// it recomputes the same row live, so server and script cannot drift
// into different answers.
type settingsNavView struct {
	Groups []settingsNavGroup
}

// settingsNavInput carries every fact the index rows need, named at the
// one call site instead of nineteen positional arguments.
type settingsNavInput struct {
	locale                               messages.Locale
	networkUnrestricted                  bool
	allowlist, unapproved, otherFeatures int
	inferenceApproved, agentStatePrivate bool
	controls                             themeControls
	tagNames                             []string
	hasWidget, hasHome, homeCompatible   bool
	versions                             int
	showActions                          bool
	actions                              *actionSettings
	stateCount                           int
	stateKnown, stateProtected           bool
}

type settingsNavGroup struct {
	Title string
	Rows  []settingsNavRow
}

type settingsNavRow struct {
	Fragment  string
	Label     string
	Icon      string
	Value     string
	Attention bool
	Unsaved   string
	// ValueID, when set, is the id of the row's value span, which page
	// script keeps current (the security and appearance summaries, the
	// saved-data count). Empty means the server value is final until a
	// refresh event replaces it.
	ValueID string
}

// permissionsValue is the one rule for the Permissions row, most
// important first: open network access, then sites awaiting a decision
// (both attention), then whatever is actually allowed — sites, AI, and
// the count of other allowed features — and only when nothing at all is
// allowed, that it asks first. otherFeatures counts downloads, clipboard,
// external links, camera, microphone and location (AI names itself).
func permissionsValue(loc messages.Locale, networkUnrestricted bool, allowlist, unapproved, otherFeatures int, inferenceApproved, agentStatePrivate bool) (string, bool) {
	// Unrestricted beats awaiting sites: with Any site on there is no
	// review left to do, so counting one would be a false value.
	switch {
	case networkUnrestricted:
		return agentPrivatePrefix(loc, messages.Text(loc, "server.api.settingsNav.anySite"), agentStatePrivate), true
	case unapproved > 0:
		return agentPrivatePrefix(loc, messages.Text(loc, "server.api.settingsNav.sitesToReview", "count", unapproved), agentStatePrivate), true
	}
	parts := []string{}
	// Privacy first, so it survives the row's truncation at phone width.
	if agentStatePrivate {
		parts = append(parts, messages.Text(loc, "server.api.settingsNav.agentDataPrivate"))
	}
	if allowlist > 0 {
		parts = append(parts, messages.Text(loc, "server.api.settingsNav.site", "count", allowlist))
	}
	if inferenceApproved {
		parts = append(parts, messages.Text(loc, "server.api.settingsNav.aiToken"))
	}
	if otherFeatures > 0 {
		parts = append(parts, messages.Text(loc, "server.api.settingsNav.featureCount", "count", otherFeatures))
	}
	if len(parts) == 0 {
		return messages.Text(loc, "server.api.settingsNav.asksFirst"), false
	}
	return strings.Join(parts, " · "), false
}

// agentPrivatePrefix keeps the Permissions value truthful when saved data
// is private from agents even while an attention value (open access, sites
// awaiting review) leads it — privacy first, so it survives truncation.
func agentPrivatePrefix(loc messages.Locale, value string, agentStatePrivate bool) string {
	if !agentStatePrivate {
		return value
	}
	return messages.Text(loc, "server.api.settingsNav.agentDataPrivate") + " · " + value
}

func newSettingsNav(input settingsNavInput) settingsNavView {
	loc := input.locale
	controls := input.controls
	appearance := messages.Text(loc, "server.api.settingsNav.notSupported")
	if controls.Job != nil {
		// A running theme update outlives the page; the index row names it
		// whichever section the owner is looking at.
		appearance = messages.Text(loc, "server.api.settingsNav.addingThemes")
	} else if controls.SupportsThemes {
		if controls.Look == "" {
			appearance = messages.Text(loc, "server.api.settingsNav.libraryLook", "theme", themeName(loc, controls.LibraryLook))
		} else {
			appearance = themeName(loc, controls.Look)
		}
	}

	tags := messages.Text(loc, "server.api.settingsNav.none")
	switch {
	case len(input.tagNames) == 1:
		tags = input.tagNames[0]
	case len(input.tagNames) == 2:
		tags = messages.List(loc, input.tagNames)
	case len(input.tagNames) > 2:
		tags = messages.Text(loc, "server.api.settingsNav.tagMore", "first", input.tagNames[0], "count", len(input.tagNames)-1)
	}

	permissions, attention := permissionsValue(loc, input.networkUnrestricted, input.allowlist, input.unapproved, input.otherFeatures, input.inferenceApproved, input.agentStatePrivate)

	state := ""
	switch {
	case input.stateProtected:
		state = messages.Text(loc, "server.api.settingsNav.stateProtected")
	case input.stateKnown && input.stateCount > 0:
		state = messages.Text(loc, "server.api.settingsNav.keyCount", "count", input.stateCount)
	case input.stateKnown:
		state = messages.Text(loc, "server.api.settingsNav.empty")
	}

	actionValue, actionAttention := "", false
	if actions := input.actions; actions != nil {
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

	// The row is the server fact, rendered on first paint: a saved widget
	// the saved source no longer matches needs review, whatever this
	// page has or has not opened since.
	home := messages.Text(loc, "server.api.settingsNav.homeNone")
	homeAttention := false
	if input.hasHome && input.homeCompatible {
		home = messages.Text(loc, "server.api.settingsNav.homeAvailable")
	} else if input.hasHome {
		home, homeAttention = messages.Text(loc, "server.api.settingsNav.homeNeedsReview"), true
	}

	glance := messages.Text(loc, "server.api.settingsNav.glanceDefault")
	if input.hasWidget {
		glance = messages.Text(loc, "server.api.settingsNav.glanceCustom")
	}

	row := func(fragment, label, icon, value string, attention bool) settingsNavRow {
		unsaved := messages.Text(loc, "templates.settingsNav.unsaved")
		if fragment == "actions-panel" {
			unsaved = messages.Text(loc, "templates.settingsNav.notApplied")
		}
		return settingsNavRow{
			Fragment: fragment, Label: label, Icon: icon,
			Value: value, Attention: attention, Unsaved: unsaved,
		}
	}
	withID := func(r settingsNavRow, id string) settingsNavRow { r.ValueID = id; return r }

	groups := []settingsNavGroup{
		{Title: messages.Text(loc, "server.api.settingsNav.groupGeneral"), Rows: []settingsNavRow{
			withID(row("presentation-panel", messages.Text(loc, "templates.edit.appearance"), "ph-palette", appearance, false), "presentation-summary-text"),
			row("tags-panel", messages.Text(loc, "templates.edit.tags"), "ph-tag", tags, false),
		}},
		{Title: messages.Text(loc, "server.api.settingsNav.groupAccess"), Rows: []settingsNavRow{
			withID(row("security-panel", messages.Text(loc, "templates.edit.permissions"), "ph-shield-check", permissions, attention), "security-summary-text"),
		}},
		{Title: messages.Text(loc, "server.api.settingsNav.groupData"), Rows: []settingsNavRow{
			withID(row("state-panel", messages.Text(loc, "templates.edit.savedData"), "ph-database", state, false), "state-summary-text"),
			row("assets-panel", messages.Text(loc, "templates.edit.storedAssets"), "ph-hard-drives", "", false),
		}},
		{Title: messages.Text(loc, "server.api.settingsNav.groupWidgets"), Rows: []settingsNavRow{
			row("widget-panel", messages.Text(loc, "templates.edit.cardGlance"), "ph-frame-corners", glance, false),
			row("home-screen", messages.Text(loc, "templates.home.editorTitle"), "ph-squares-four", home, homeAttention),
		}},
		{Title: messages.Text(loc, "server.api.settingsNav.groupSourceHistory"), Rows: []settingsNavRow{
			row("source-panel", messages.Text(loc, "templates.edit.artifactSource"), "ph-code", "", false),
			row("versions-panel", messages.Text(loc, "templates.edit.versions"), "ph-clock-counter-clockwise", messages.Text(loc, "server.api.settingsNav.versions", "count", input.versions), false),
		}},
	}
	if input.showActions {
		groups[1].Rows = append(groups[1].Rows, row("actions-panel", messages.Text(loc, "templates.actionSettings.title"), "ph-robot", actionValue, actionAttention))
	}
	return settingsNavView{Groups: groups}
}
