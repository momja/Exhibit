package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/url"
	"strings"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/portableui"
	"github.com/momja/Jigsmith/internal/store"
)

func (ro *Router) connectionPolicy() *connectors.Service {
	if ro.cfg.Connections != nil {
		return ro.cfg.Connections
	}
	return ro.cfg.ConnectionPolicy
}

// Retained provenance keeps saved-data sharing and private-frame controls
// available after a credential is removed. It does not restrict network access.
func (ro *Router) hasConnectionDataPolicies(ctx context.Context, viewer int64, artifact string) (bool, error) {
	policy := ro.connectionPolicy()
	if policy == nil {
		return false, nil
	}
	policies, err := policy.DataPolicies(ctx, viewer, artifact)
	return len(policies) > 0, err
}

func (ro *Router) renderDocumentPolicy(ctx context.Context, viewer int64, artifact string) (string, bool, error) {
	protected, err := ro.hasConnectionDataPolicies(ctx, viewer, artifact)
	if err != nil || !protected {
		return "", protected, err
	}
	a, err := ro.cfg.Store.GetArtifactReadableBy(ctx, store.ViewerID(viewer), artifact)
	if err != nil {
		return "", true, err
	}
	if a == nil {
		return "", true, store.ErrNotFound
	}
	// Code edits retain the same data boundary. Keep their path stable so an
	// agent preview can update under its already-enforced exact frame policy.
	// The app's separate API authority still includes the actual source blob.
	dataBoundary := *a
	dataBoundary.SourceBlobID = ""
	policy, err := ro.relayPolicy(ctx, viewer, &dataBoundary)
	if err != nil {
		return "", true, err
	}
	// This one-way fingerprint can reach the frame; the app's authority
	// accepted by relay, navigation and state endpoints must never do so.
	digest := sha256.Sum256([]byte("exhibit/render-policy/" + policy))
	return hex.EncodeToString(digest[:]), true, nil
}

func trustedFrameRefresh(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Sec-Fetch-Dest") == "iframe" && r.Header.Get("Sec-Fetch-Site") != "same-origin" {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, messages.Text(requestLocale(r), "server.api.navigation.reopenArtifactThroughJigsmithRefreshAccess"), http.StatusForbidden)
		return false
	}
	return true
}

// artifactPreview renews the two credentials the detail page received on
// first render. Only the URL goes to the sandbox. Its parent keeps the policy
// for API calls on behalf of the new document.
func (ro *Router) artifactPreview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := urlParamID(r, "artifactID")
	urls := ro.renderURLs(r)
	// A tab may outlive the viewer's login. Never switch its state principal
	// or issue host credentials to a render-origin document or an agent.
	site, origin := r.Header.Get("Sec-Fetch-Site"), r.Header.Get("Origin")
	if urls.anonymous || principalFromCtx(r.Context()).Kind == PrincipalAgentGrant ||
		(site != "" && site != "same-origin") || (origin != "" && origin != ro.cfg.AppOrigin) ||
		!ro.artifactChannelMatches(r, id, r.Header.Get("X-Jigsmith-State-Channel")) {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.navigation.reopenAsViewer"))
		return
	}
	a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), store.ViewerID(urls.viewerID), id)
	if err != nil {
		serverError(w, r, "artifact preview lookup", err)
		return
	}
	if a == nil {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
		return
	}
	path, err := urls.policyPath(id)
	if err != nil {
		serverError(w, r, "preview document policy", err)
		return
	}
	policy, err := ro.relayPolicy(r.Context(), urls.viewerID, a)
	if err != nil {
		serverError(w, r, "preview API policy", err)
		return
	}
	theme := ro.sourceThemes.Look(r.Context(), ro.cfg.Store, ro.cfg.Blob, a)
	chrome := portableui.Chrome(theme)
	preview := map[string]any{
		"theme":           theme,
		"chrome_light":    chrome.Light,
		"chrome_dark":     chrome.Dark,
		"url":             urls.ownedBy(a.OwnerID).artifactWithPolicy(id, path),
		"policy":          policy,
		"source_revision": store.ContentRevision(a.SourceBlobID),
		"version_seq":     a.VersionSeq,
	}
	// The app owns the review UI. A new or retired declaration needs a
	// fresh owner page. Neither the sandbox nor recipients receive its ID.
	if urls.viewerID == a.OwnerID {
		// An owner can approve a capability after saving new source but
		// before that source replaces the preview. Renew the host's flags
		// from the same artifact snapshot as the document revision.
		preview["approvals"] = map[string]bool{
			"downloads_approved":   a.DownloadsApproved,
			"clipboard_approved":   a.ClipboardApproved,
			"links_approved":       a.LinksApproved,
			"camera_approved":      a.CameraApproved,
			"microphone_approved":  a.MicrophoneApproved,
			"geolocation_approved": a.GeolocationApproved,
		}
		setup, err := ro.cfg.Store.GetArtifactSetup(r.Context(), a.OwnerID, id)
		if err != nil {
			serverError(w, r, "preview setup", err)
			return
		}
		if setup != nil {
			preview["setup_id"] = setup.ID
		}
	}
	writeJSON(w, http.StatusOK, preview)
}

func (ro *Router) connectionDocumentProtected(ctx context.Context, viewer int64, artifact string, publicShare bool) (bool, error) {
	if publicShare {
		// A public link deliberately publishes saved results, never credentials.

		return false, nil
	}
	return ro.hasConnectionDataPolicies(ctx, viewer, artifact)
}

// Link capability consent is independent of connection grants. Check the
// current host authority and validate the destination before each activation.
func (ro *Router) checkArtifactNavigation(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !ro.relayHumanRequest(w, r) {
		return
	}
	viewer := ownerIDFromCtx(r.Context())
	a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), store.ViewerID(viewer), urlParamID(r, "artifactID"))
	if err != nil {
		serverError(w, r, "navigation artifact", err)
		return
	}
	if a == nil {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
		return
	}
	if !ro.requireRelayPolicy(w, r, a) {
		return
	}
	var input struct {
		URL string `json:"url"`
	}
	if !decodeJSON(w, r, &input) {
		return
	}
	target, err := url.Parse(input.URL)
	if err != nil || len(input.URL) > 8192 || strings.TrimSpace(input.URL) != input.URL ||
		target.User != nil || target.Host == "" || (target.Scheme != "https" && target.Scheme != "http") {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.navigation.chooseHTTPHTTPSLinkWithoutCredentials"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"url": target.String()})
}
