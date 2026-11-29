// The agent chat page is an html/template file, templates/agent.tmpl (its
// handler and view model live here, matching the rest of the gallery -
// gallery.go); this file just holds the handler and the view model the
// template consumes.
package api

import (
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"strconv"

	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/store"
)

// agentPageData feeds the "agent" template. ArtifactJSON is pre-marshaled
// JSON (or the literal "null"), injected verbatim into the bootstrap
// <script> as a template.JS value - json.Marshal HTML-escapes '<', '>' and
// '&' by default, which is what keeps this safe to embed in a <script>
// block despite the title coming from user-authored artifact data.
type agentPageData struct {
	Conversation *agentTranscriptData
	LiveSession  string
	Header       appHeaderView
	// Favicon is a data: URI (base64 SVG); typed template.URL because
	// html/template rejects the data: scheme in URL contexts by default.
	Favicon template.URL
	pageCredentials
	ArtifactJSON template.JS
	MockEnabled  bool
	AgentEnabled bool
	// BYOK renders the header's link to Settings → Agent, where the key,
	// provider, model and thinking level are set up (Exh-mwgn). False is
	// platform mode (av-siqf): the instance supplies the credential, so the
	// page carries no setup link at all — absent rather than disabled, since a
	// disabled link still poses a question the visitor cannot answer.
	//
	// It is deliberately not the same signal as AgentEnabled, which reports
	// whether pi exists at all: an instance can have the agent disabled in
	// either mode, and a platform instance with no pi binary must still show
	// the banner rather than a key prompt that would fix nothing.
	BYOK       bool
	Preview    agentPreviewData
	DirectOpen struct{ ID, ViewerPreference, OpenURL string }
}

// agentPreviewData feeds the "agentPreview" partial - the preview pane's
// contents, rendered both into the full page and, after every agent save, into
// the htmx fragment response (av-6m3e).
//
// FrameURL carries a per-render cache-busting stamp. The render document is
// served Cache-Control: no-store, but a *stable* src is never re-requested at
// all: the browser only reloads a frame whose src changed. The stamp is what
// turns "the agent saved a new body" into "the visitor sees it".
//
// Widget is the artifact's gallery tile (av-fafu), shown as a strip above the
// live preview so a set_widget call lands somewhere visible — and so the
// default tile is visible too, which is what "this artifact has no widget yet"
// looks like. It carries its own stamp for the same reason; widget-only swaps
// leave the artifact frame and its stamp untouched.
type agentPreviewData struct {
	ID                  string
	HasArtifact         bool
	Title               string
	FrameURL            string
	ArtifactChannel     string
	OpenURL             string
	DetailURL           string
	Widget              widgetView
	RelayEnabled        bool
	FramePolicyEnabled  bool
	ConnectionProtected bool
	RelayPolicy         string
	RelayFramePolicy    string
}

// newAgentPreviewData builds the pane's view model for one artifact; the zero
// value (no artifact) renders the empty state.
//
// FrameURL and the widget tile carry freshly minted render tokens (av-c5aq) —
// which costs nothing extra here, since both are re-minted on every htmx swap
// anyway for the cache-busting stamp. OpenURL stays an app-origin URL that
// mints on confirmation, because the agent pane is a surface someone leaves open
// for a long session.
func (ro *Router) newAgentPreviewData(r *http.Request, a *store.Artifact) agentPreviewData {
	if a == nil {
		return agentPreviewData{}
	}
	urls := ro.renderURLs(r)
	policy, _ := ro.relayPolicy(r.Context(), ownerIDFromCtx(r.Context()), a)
	protected, protectionErr := ro.hasConnectionDataPolicies(r.Context(), ownerIDFromCtx(r.Context()), a.ID)
	widget := newWidgetView(a, urls)
	if widget.URL != "" {
		widget.URL = cacheBust(widget.URL)
	}
	return agentPreviewData{
		RelayEnabled:        ro.cfg.Relay.Enabled,
		FramePolicyEnabled:  ro.cfg.Relay.Enabled || protected || protectionErr != nil,
		ConnectionProtected: protected || protectionErr != nil,
		RelayPolicy:         policy,
		RelayFramePolicy:    urls.framePolicy(a.ID),
		ID:                  a.ID,
		HasArtifact:         true,
		Title:               a.Title,
		FrameURL:            cacheBust(urls.artifact(a.ID)),
		ArtifactChannel:     urls.artifactChannel(a.ID),
		OpenURL:             openURL(a.ID),
		DetailURL:           "/artifacts/" + a.ID,
		Widget:              widget,
	}
}

// agentPreviewPartial serves the preview pane as a standalone fragment. The
// agent page's htmx wiring re-fetches it whenever the session reports a saved
// artifact, so a create_artifact/write_artifact tool call re-renders the pane
// from the same template the initial page render used - no second, JS-side
// definition of this markup, and no full page reload (which would drop the
// chat transcript and the SSE stream).
//
// Unauthenticated, like /agent itself: this is page chrome for a surface whose
// token lives in its own bootstrap script, and it exposes only a title the
// requester must already know the artifact id to ask for.
func (ro *Router) agentPreviewPartial(w http.ResponseWriter, r *http.Request) {
	var artifact *store.Artifact
	if id := r.URL.Query().Get("artifact"); id != "" {
		a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), id)
		if err != nil {
			fragmentServerError(w, r, "agent preview lookup", err)
			return
		}
		if a == nil {
			// The pane swaps this 404's user-facing fragment in place of the
			// preview it had, so the visitor learns the artifact is gone
			// instead of staring at its stale body.
			fragmentNotFound(w)
			return
		}
		artifact = a
	}
	fragment, err := renderPage("agentPreview", ro.newAgentPreviewData(r, artifact))
	if err != nil {
		fragmentServerError(w, r, "agent preview render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, fragment)
}

// agentPage serves the agent chat surface (Exh-jlbt): a build/modify-with-AI
// chat on the left, a live sandboxed preview of the session's artifact on the
// right. `?artifact=<id>` opens the page in modify mode bound to that
// artifact. Like the rest of the gallery it is one server-rendered document
// with vanilla-JS islands; streaming arrives over SSE from the session's Pi
// sidecar.
//
// The header return destination mirrors the two ways this page is reached rather than hardcoding
// the gallery: the detail page's "Modify with agent" link (?artifact=<id>)
// expects the back link to return to that artifact, and the add-artifact
// page's brief form (bare /agent) expects it back on /new - otherwise
// "add artifact -> agent -> back" strands the visitor on the gallery instead
// of where they came from. The brief itself is not in that URL: /new hands it
// over in sessionStorage, which agent.js reads on boot (nw-d1dd).
func (ro *Router) agentPage(w http.ResponseWriter, r *http.Request) {
	artifactJSON := "null"
	backURL := "/new"
	var artifact *store.Artifact
	if id := r.URL.Query().Get("artifact"); id != "" {
		if a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), id); err == nil && a != nil {
			j, _ := json.Marshal(map[string]string{"id": a.ID, "title": a.Title})
			artifactJSON = string(j)
			backURL = "/artifacts/" + a.ID
			artifact = a
		}
	}
	data := agentPageData{
		Header:          agentHeader(backURL, !ro.platformMode()),
		Favicon:         template.URL(exhibitLogoDataURI),
		pageCredentials: ro.pageCredentials(r),
		ArtifactJSON:    template.JS(artifactJSON),
		MockEnabled:     ro.cfg.MockEnabled,
		AgentEnabled:    ro.cfg.Agent != nil,
		BYOK:            !ro.platformMode(),
		Preview:         ro.newAgentPreviewData(r, artifact),
	}
	data.DirectOpen.ID = data.Preview.ID
	// A deep link selects a conversation for reading. Merely opening a
	// historical entry never resumes a process or rolls back the artifact.
	conversation := r.URL.Query().Get("conversation")
	optionalConversation := false
	if live := r.URL.Query().Get("live"); live != "" {
		if ro.cfg.Agent != nil {
			if session := ro.cfg.Agent.Get(ownerIDFromCtx(r.Context()), live); session != nil && session.ArtifactID() == r.URL.Query().Get("artifact") {
				data.LiveSession = session.ID
			}
		}
		if data.LiveSession == "" {
			conversation = live
		}
	} else if conversation == "" && artifact != nil {
		// A reload can land before the first turn has settled and its
		// transcript has been stored. The saved artifact is already available.
		conversation = r.URL.Query().Get("saved_session")
		optionalConversation = true
	}
	if conversation != "" {
		transcript, head, err := ro.transcript(r, ownerIDFromCtx(r.Context()), r.URL.Query().Get("artifact"), conversation)
		if err != nil {
			serverError(w, r, "activity conversation", err)
			return
		}
		if transcript == nil && !optionalConversation {
			ro.notFound(w, r)
			return
		}
		if transcript != nil {
			data.Conversation = &agentTranscriptData{conversationView: newConversationView(*transcript, head), HeadSeq: head, Messages: agent.Messages(transcript), AgentEnabled: ro.cfg.Agent != nil}
		}
	}
	data.DirectOpen.OpenURL = data.Preview.OpenURL
	data.DirectOpen.ViewerPreference = strconv.FormatInt(ownerIDFromCtx(r.Context()), 10)
	if ro.renderURLs(r).anonymous {
		data.DirectOpen.ViewerPreference = "anonymous"
	}
	page, err := renderPage("agent", data)
	if err != nil {
		serverError(w, r, "agent page render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if ro.cfg.Relay.Enabled || ro.connectionPolicy() != nil {
		w.Header().Set("Content-Security-Policy", ro.renderURLs(r).framePolicy(data.Preview.ID))
	}
	fmt.Fprint(w, page)
}
