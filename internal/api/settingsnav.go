package api

import (
	"strings"

	"github.com/momja/Exhibit/internal/messages"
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
	networkUnrestricted := input.networkUnrestricted
	allowlist, unapproved, otherFeatures := input.allowlist, input.unapproved, input.otherFeatures
	inferenceApproved, agentStatePrivate := input.inferenceApproved, input.agentStatePrivate
	controls := input.controls
	tagNames := input.tagNames
	hasWidget, hasHome, homeCompatible := input.hasWidget, input.hasHome, input.homeCompatible
	versions := input.versions
	showActions := input.showActions
	actions := input.actions
	stateCount := input.stateCount
	stateKnown, stateProtected := input.stateKnown, input.stateProtected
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
	case len(tagNames) == 1:
		tags = tagNames[0]
	case len(tagNames) == 2:
		tags = messages.List(loc, tagNames)
	case len(tagNames) > 2:
		tags = messages.Text(loc, "server.api.settingsNav.tagMore", "first", tagNames[0], "count", len(tagNames)-1)
	}

	permissions, attention := permissionsValue(loc, networkUnrestricted, allowlist, unapproved, otherFeatures, inferenceApproved, agentStatePrivate)

	state := ""
	switch {
	case stateProtected:
		state = messages.Text(loc, "server.api.settingsNav.stateProtected")
	case stateKnown && stateCount > 0:
		state = messages.Text(loc, "server.api.settingsNav.keyCount", "count", stateCount)
	case stateKnown:
		state = messages.Text(loc, "server.api.settingsNav.empty")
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

	// The row is the server fact, rendered on first paint: a saved widget
	// the saved source no longer matches needs review, whatever this
	// page has or has not opened since.
	home := messages.Text(loc, "server.api.settingsNav.homeNone")
	homeAttention := false
	if hasHome && homeCompatible {
		home = messages.Text(loc, "server.api.settingsNav.homeAvailable")
	} else if hasHome {
		home, homeAttention = messages.Text(loc, "server.api.settingsNav.homeNeedsReview"), true
	}

	glance := messages.Text(loc, "server.api.settingsNav.glanceDefault")
	if hasWidget {
		glance = messages.Text(loc, "server.api.settingsNav.glanceCustom")
	}

	label := func(fragment string) string {
		switch fragment {
		case "presentation-panel":
			return messages.Text(loc, "templates.edit.appearance")
		case "tags-panel":
			return messages.Text(loc, "templates.edit.tags")
		case "security-panel":
			return messages.Text(loc, "templates.edit.permissions")
		case "actions-panel":
			return messages.Text(loc, "templates.actionSettings.title")
		case "state-panel":
			return messages.Text(loc, "templates.edit.savedData")
		case "assets-panel":
			return messages.Text(loc, "templates.edit.storedAssets")
		case "widget-panel":
			return messages.Text(loc, "templates.edit.cardGlance")
		case "home-screen":
			return messages.Text(loc, "templates.home.editorTitle")
		case "source-panel":
			return messages.Text(loc, "templates.edit.artifactSource")
		case "versions-panel":
			return messages.Text(loc, "templates.edit.versions")
		}
		return ""
	}
	row := func(fragment, icon, value string, attention bool) settingsNavRow {
		unsaved := messages.Text(loc, "templates.settingsNav.unsaved")
		if fragment == "actions-panel" {
			unsaved = messages.Text(loc, "templates.settingsNav.notApplied")
		}
		return settingsNavRow{
			Fragment: fragment, Label: label(fragment), Icon: icon,
			Value: value, Attention: attention, Unsaved: unsaved,
		}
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
			withID(row("state-panel", "ph-database", state, false), "state-summary-text"),
			row("assets-panel", "ph-hard-drives", "", false),
		}},
		{Title: messages.Text(loc, "server.api.settingsNav.groupWidgets"), Rows: []settingsNavRow{
			row("widget-panel", "ph-frame-corners", glance, false),
			row("home-screen", "ph-squares-four", home, homeAttention),
		}},
		{Title: messages.Text(loc, "server.api.settingsNav.groupSourceHistory"), Rows: []settingsNavRow{
			row("source-panel", "ph-code", "", false),
			row("versions-panel", "ph-clock-counter-clockwise", messages.Text(loc, "server.api.settingsNav.versions", "count", versions), false),
		}},
	}
	if showActions {
		groups[1].Rows = append(groups[1].Rows, row("actions-panel", "ph-robot", actionValue, actionAttention))
	}
	return settingsNavView{Groups: groups}
}
