package api

import (
	"html/template"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// appHeaderView composes a static app bar. Pages decide which actions to offer;
// route authorization remains independent of the navigation they render.
type appHeaderView struct {
	Floating  *floatingHeaderView
	Title     string
	TitleIcon string
	HideTitle bool
	Logo      template.HTML
	Back      *appHeaderBack
	Search    *galleryGridData
	Actions   []appHeaderAction
	Account   bool
	Clerk     *clerkView
}

type appHeaderBack struct {
	URL, Label    string
	CollapseLabel bool
}

// An action is a link when Href is set, otherwise a native button. SaveEditor
// connects the editor's existing save handler without adding inline script.
type appHeaderAction struct {
	Label, Icon, Href, ID, LabelID string
	IconOnly, Primary              bool
	SaveEditor                     bool
	DesktopOnly                    bool // Phone users reach account administration through Settings.
}

func galleryHeader(grid galleryGridData, isAdmin bool, clerk *clerkView) appHeaderView {
	title := grid.Title
	if title == "" {
		title = messages.Text(messages.EnglishUS, "server.api.appheader.library")
	}
	header := appHeaderView{
		Title: title, HideTitle: true, Logo: template.HTML(jigsmithLogoSVG),
		Search: &grid, Account: true, Clerk: clerk,
	}
	if isAdmin {
		header.Actions = append(header.Actions, appHeaderAction{
			Label: messages.Text(messages.EnglishUS, "server.api.appheader.accounts"), Icon: "ph-users-three", Href: "/admin/users", DesktopOnly: true,
		})
	}
	header.Actions = append(header.Actions,
		appHeaderAction{Label: messages.Text(messages.EnglishUS, "server.api.appheader.addArtifact"), Icon: "ph-plus", Href: "/new", Primary: true},
	)
	return header
}

func subpageHeader(title string) appHeaderView {
	return appHeaderView{Title: title, HideTitle: true, Back: &appHeaderBack{URL: "/", Label: messages.Text(messages.EnglishUS, "server.api.appheader.library")}}
}

func editorHeader(id string, navigation editNavigation) appHeaderView {
	return appHeaderView{
		Back: &appHeaderBack{URL: navigation.URL, Label: navigation.Label},
		Actions: []appHeaderAction{
			{Label: messages.Text(messages.EnglishUS, "server.api.appheader.viewArtifact"), Icon: "ph-eye", Href: "/artifacts/" + id},
			{Label: messages.Text(messages.EnglishUS, "server.api.appheader.save"), Icon: "ph-floppy-disk", ID: "save-button", Primary: true, SaveEditor: true},
		},
	}
}

func profileHeader(clerk *clerkView) appHeaderView {
	header := subpageHeader(messages.Text(messages.EnglishUS, "server.api.appheader.settings"))
	header.Account = clerk != nil
	header.Clerk = clerk
	return header
}

func notFoundHeader() appHeaderView {
	return appHeaderView{
		Title: messages.Text(messages.EnglishUS, "server.api.appheader.jigsmith"), Logo: template.HTML(jigsmithLogoSVG),
		Actions: []appHeaderAction{{Label: messages.Text(messages.EnglishUS, "server.api.appheader.addArtifact"), Icon: "ph-plus", Href: "/new", Primary: true}},
	}
}

func authPageHeader(title string) appHeaderView {
	return appHeaderView{Title: title, Logo: template.HTML(jigsmithLogoSVG)}
}

// paintedAuthHeader is the sign-in pages' header (Exh-90b2): the flat mark with
// an messages.Text("server.api.appheader.jigsmith") wordmark over the painting. The title stays as the page's h1 for
// assistive technology, since the visible headline is display copy.
func paintedAuthHeader(title string) appHeaderView {
	return appHeaderView{Title: title, HideTitle: true, Logo: template.HTML(jigsmithLogoSVG + `<span class="login-wordmark" aria-hidden="true">Jigsmith</span>`)}
}

// The viewer keeps its artifact bar (Exh-i8q4) as a header variant. Its facts and
// permissions are composed by the page, while the library owns the markup,
// styling and controller lifecycle for the entire floating header.
type floatingHeaderView struct {
	ID, Title, Created, SourceURL string
	ReadOnly, CanShare            bool
	// Modify offers the owner the conversation that changes the artifact
	// (Exh-64uv). False for a recipient — nothing behind the control is theirs
	// — and false on an instance with no agent, which has no conversation to
	// open and keeps the source editor's pencil instead.
	Modify              bool
	HasHome             bool
	RelayEnabled        bool
	ConnectionProtected bool
	CanReview           bool
	ReviewAccess        bool
	Capability          capabilityView
}

func artifactHeader(a *store.Artifact, readOnly, canShare, modify bool) appHeaderView {
	return appHeaderView{Floating: &floatingHeaderView{
		ID: a.ID, Title: a.Title, Created: messages.Date(messages.EnglishUS, a.CreatedAt, messages.DateTime), SourceURL: a.SourceURL,
		ReadOnly: readOnly, CanShare: canShare, Modify: modify, Capability: newCapabilityView(a, !readOnly),
	}}
}
