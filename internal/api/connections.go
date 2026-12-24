package api

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

func (ro *Router) connectionService(w http.ResponseWriter, r *http.Request) *connectors.Service {
	if ro.cfg.Connections == nil {
		writeError(w, 404, messages.Text(requestLocale(r), "server.api.connections.experimentalConnectorsDisabled"))
		return nil
	}
	if !ro.relayHumanRequest(w, r) {
		return nil
	}
	w.Header().Set("Cache-Control", "no-store")
	return ro.cfg.Connections
}

// credentialMismatchMessage says which service a credential belongs to and
// where it would go instead, for the person deciding whether to send it.
func credentialMismatchMessage(loc messages.Locale, mismatch *connectors.CredentialOriginError) string {
	return messages.Text(loc, "server.api.connections.credentialMismatch",
		"credential", mismatch.Label, "expected", mismatch.Expected, "destination", mismatch.Origin)
}

func connectionError(w http.ResponseWriter, err error) {
	status := connectors.ErrorStatus(err)
	message := err.Error()
	var limit *connectors.ConnectionLimitError
	switch {
	case errors.As(err, &limit):
		message = limit.Error()
	case errors.Is(err, store.ErrConnectionLimit):
		message = messages.Text(messages.EnglishUS, "server.api.connections.limitReached")
	case errors.Is(err, store.ErrSetupConflict):
		message = messages.Text(messages.EnglishUS, "server.api.connections.reviewChanged")
	case errors.Is(err, store.ErrNotFound):
		message = messages.Text(messages.EnglishUS, "server.api.connections.connectionOrArtifactNotFound")
	}
	// A destination mismatch is answerable rather than fatal: the response
	// names the service the credential belongs to so the app can say what the
	// warning is about, and the same create request with
	// confirm_origin_mismatch succeeds.
	var mismatch *connectors.CredentialOriginError
	if errors.As(err, &mismatch) {
		writeJSON(w, status, map[string]string{
			"error":           credentialMismatchMessage(messages.EnglishUS, mismatch),
			"code":            "credential_origin_mismatch",
			"credential":      mismatch.Label,
			"expected_origin": mismatch.Expected,
			"origin":          mismatch.Origin,
		})
		return
	}
	if code := connectionErrorCode(err); code != "" {
		writeJSON(w, status, map[string]string{"error": connectionErrorMessage(code), "code": code})
		return
	}
	writeError(w, status, message)
}

func connectionErrorCode(err error) string {
	var vendorError *connectors.VendorError
	if errors.Is(err, connectors.ErrNeedsReconnect) || errors.As(err, &vendorError) {
		return connectors.ErrorCode(err)
	}
	return ""
}

func connectionErrorMessage(code string) string {
	switch code {
	case "needs_reconnect":
		return messages.Text(messages.EnglishUS, "server.api.connections.needsReconnect")
	case "rate_limited":
		return messages.Text(messages.EnglishUS, "server.api.connections.providerRateLimited")
	case "refused":
		return messages.Text(messages.EnglishUS, "server.api.connections.providerRefused")
	default:
		return messages.Text(messages.EnglishUS, "server.api.connections.providerUnavailable")
	}
}

func (ro *Router) listConnections(w http.ResponseWriter, r *http.Request) {
	s := ro.connectionService(w, r)
	if s == nil {
		return
	}
	owner := ownerIDFromCtx(r.Context())
	list, err := s.List(r.Context(), owner)
	if err != nil {
		connectionError(w, err)
		return
	}
	limits, err := ro.resolveAllowance(r.Context(), owner)
	if err != nil {
		writeError(w, 503, messages.Text(requestLocale(r), "server.api.status.connectionAllowanceUnresolved"))
		return
	}
	writeJSON(w, 200, map[string]any{"connections": list, "providers": s.Providers(), "vendor_providers": s.VendorProviders(), "limits": limits.Connections})
}
func (ro *Router) createConnection(w http.ResponseWriter, r *http.Request) {
	s := ro.connectionService(w, r)
	if s == nil {
		return
	}
	var in struct {
		connectors.CreateRequest
		ArtifactID string `json:"artifact_id,omitempty"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	owner := ownerIDFromCtx(r.Context())
	limits, err := ro.resolveAllowance(r.Context(), owner)
	if err != nil {
		writeError(w, 503, messages.Text(requestLocale(r), "server.api.status.connectionAllowanceUnresolved"))
		return
	}
	if !ro.validConnectionSetup(w, r, owner, in.ArtifactID) {
		return
	}
	c, err := s.Create(r.Context(), owner, in.CreateRequest, limits.Connections)
	if err != nil {
		connectionError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 201, c)
}

// A repair accepts either native credentials or an explicit decision on
// one browser-bound sign-in. Neither can change granted destinations.
func (ro *Router) reconnectConnection(w http.ResponseWriter, r *http.Request) {
	s := ro.connectionService(w, r)
	if s == nil {
		return
	}
	var in struct {
		connectors.ReconnectRequest
		Replacement string `json:"replacement"`
		Confirm     *bool  `json:"confirm"`
	}
	if !decodeStrictJSON(w, r, &in) {
		return
	}
	account := urlParamID(r, "connectionID")
	if in.Replacement != "" || in.Confirm != nil {
		if in.Replacement == "" || in.Confirm == nil || in.ReconnectRequest != (connectors.ReconnectRequest{}) {
			connectionError(w, connectors.ErrInvalid)
			return
		}
		ro.decideReplacement(w, r, account, in.Replacement, *in.Confirm)
		return
	}
	c, err := s.Reconnect(r.Context(), ownerIDFromCtx(r.Context()), account, in.ReconnectRequest)
	if err != nil {
		connectionError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

func (ro *Router) validConnectionSetup(w http.ResponseWriter, r *http.Request, owner int64, artifactID string) bool {
	if artifactID == "" {
		return true
	}
	a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), store.ViewerID(owner), artifactID)
	if err != nil {
		connectionError(w, err)
		return false
	}
	if a == nil {
		connectionError(w, store.ErrNotFound)
		return false
	}
	return true
}

// Sign-in can start from a page left open while the operator changed
// providers. Recheck the suggestion before contacting a provider.
func (ro *Router) validSetupRequest(w http.ResponseWriter, r *http.Request, setup connectors.SetupContext, kind, provider string) bool {
	if setup.Review != nil {
		if setup.RequestID != "" || setup.Handoff != "" || setup.Review.Provider != provider || ro.reviewServiceIdentity(provider) == "" {
			connectionError(w, store.ErrSetupConflict)
			return false
		}
		return true // The service checks the current declaration and sign-in method.
	}
	if setup.RequestID == "" {
		return true
	}
	requests := ro.connectionRequestStore(w, r)
	if requests == nil {
		return false
	}
	pending, err := requests.ListArtifactConnectionRequests(r.Context(), ownerIDFromCtx(r.Context()), setup.ArtifactID)
	if err != nil {
		serverError(w, r, "check connection suggestion", err)
		return false
	}
	app := ro.connectionDirectory().providers.find(provider)
	for _, req := range pending {
		if req.ID == setup.RequestID && req.Provider == provider && app.Enabled && app.kind == kind {
			return true
		}
	}
	writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.connections.suggestionExpired"))
	return false
}

// Only the verified setup context can carry an artifact and chat handoff
// back from the provider, including when the person decides to cancel.
func connectionSetupURL(setup connectors.SetupContext, q url.Values) string {
	if setup.ArtifactID != "" {
		q.Set("artifact", setup.ArtifactID)
		if setup.Review != nil {
			q.Set("setup", setup.Review.ID)
			q.Set("provider", setup.Review.Provider)
		}
		if setup.RequestID != "" {
			q.Set("request", setup.RequestID)
		}
		if setup.Handoff != "" {
			q.Set("handoff", setup.Handoff)
		}
	}
	return "/connections?" + q.Encode()
}

func setupConnectionURL(artifactID, setupID, provider string) string {
	return connectionSetupURL(connectors.SetupContext{
		ArtifactID: artifactID, Review: &connectors.SetupReview{ID: setupID, Provider: provider},
	}, url.Values{})
}

func (ro *Router) deleteConnection(w http.ResponseWriter, r *http.Request) {
	s := ro.connectionService(w, r)
	if s == nil {
		return
	}
	if err := s.Revoke(r.Context(), ownerIDFromCtx(r.Context()), urlParamID(r, "connectionID")); err != nil {
		connectionError(w, err)
		return
	}
	w.WriteHeader(204)
}

func (ro *Router) removeUnavailableConnection(w http.ResponseWriter, r *http.Request) {
	s := ro.connectionService(w, r)
	if s == nil {
		return
	}
	var in struct {
		ConfirmLocalRemoval bool `json:"confirm_local_removal"`
	}
	if !decodeStrictJSON(w, r, &in) {
		return
	}
	if !in.ConfirmLocalRemoval {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.connections.confirmRemoval"))
		return
	}
	err := s.RemoveUnavailable(r.Context(), ownerIDFromCtx(r.Context()), urlParamID(r, "connectionID"))
	if errors.Is(err, connectors.ErrInvalid) {
		writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.connections.useDisconnect"))
		return
	}
	if err != nil {
		connectionError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (ro *Router) connectionArtifact(w http.ResponseWriter, r *http.Request) (*connectors.Service, *store.Artifact) {
	s := ro.connectionService(w, r)
	if s == nil {
		return nil, nil
	}
	a, err := ro.cfg.Store.GetArtifactReadableBy(r.Context(), store.ViewerID(ownerIDFromCtx(r.Context())), urlParamID(r, "artifactID"))
	if err != nil {
		serverError(w, r, "connection artifact", err)
		return nil, nil
	}
	if a == nil {
		writeError(w, 404, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
		return nil, nil
	}
	return s, a
}
func (ro *Router) listArtifactConnections(w http.ResponseWriter, r *http.Request) {
	s, a := ro.connectionArtifact(w, r)
	if a == nil {
		return
	}
	if ro.cfg.Relay.Enabled && !ro.requireRelayPolicy(w, r, a) {
		return
	}
	grants, err := s.Grants(r.Context(), ownerIDFromCtx(r.Context()), a.ID)
	if err != nil {
		connectionError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"grants": grants})
}
func (ro *Router) grantArtifactConnection(w http.ResponseWriter, r *http.Request) {
	s, a := ro.connectionArtifact(w, r)
	if a == nil {
		return
	}
	var in connectors.GrantRequest
	if !decodeJSON(w, r, &in) {
		return
	}
	if in.Review != nil && ro.reviewServiceIdentity(in.Review.Provider) == "" {
		connectionError(w, store.ErrSetupConflict)
		return
	}
	g, err := s.Grant(r.Context(), ownerIDFromCtx(r.Context()), a.ID, in)
	if err != nil {
		connectionError(w, err)
		return
	}
	for _, site := range in.ApproveOrigins {
		logOriginDecision(r, a.ID, site, store.DecisionAllow, "connection-consent")
	}
	writeJSON(w, 201, g)
}
func (ro *Router) deleteArtifactConnection(w http.ResponseWriter, r *http.Request) {
	s, a := ro.connectionArtifact(w, r)
	if a == nil {
		return
	}
	if err := s.Ungrant(r.Context(), ownerIDFromCtx(r.Context()), a.ID, urlParamID(r, "connectionID")); err != nil {
		connectionError(w, err)
		return
	}
	w.WriteHeader(204)
}
func (ro *Router) connectionStandin(w http.ResponseWriter, r *http.Request) {
	s, a := ro.connectionArtifact(w, r)
	if a == nil {
		return
	}
	if ro.cfg.Relay.Enabled && !ro.requireRelayPolicy(w, r, a) {
		return
	}
	token, err := s.Standin(r.Context(), ownerIDFromCtx(r.Context()), a.ID, urlParamID(r, "connectionID"))
	if err != nil {
		connectionError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, token)
}

const connectionFlowCookie = "jigsmith_connection_oauth"
const connectionVendorFlowCookie = "jigsmith_connection_vendor"

func (ro *Router) connectionOAuthBinding(r *http.Request, flowCookie string) string {
	if ro.cfg.Clerk != nil {
		// Clerk rotates session-token bytes during the provider round trip.
		// Its verified subject plus the private flow cookie pins the account
		// and browser without depending on Jigsmith's self-hosted cookie.
		subject := ro.cfg.Clerk.Subject(r)
		if subject == "" {
			return ""
		}
		return subject + ":" + flowCookie
	}
	if ro.loginEnabled() {
		cookie, err := r.Cookie(sessionCookieName)
		if err != nil {
			return ""
		}
		return cookie.Value + ":" + flowCookie
	}
	return flowCookie
}
func (ro *Router) beginConnectionOAuth(w http.ResponseWriter, r *http.Request) {
	s := ro.connectionService(w, r)
	if s == nil {
		return
	}
	var in struct {
		Name string `json:"name"`
		connectors.SetupContext
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if !ro.validSetupRequest(w, r, in.SetupContext, "oauth", "github") {
		return
	}
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		writeError(w, 500, messages.Text(requestLocale(r), "server.api.connections.couldNotBeginOAuthConnection"))
		return
	}
	flow := base64.RawURLEncoding.EncodeToString(raw[:])
	binding := ro.connectionOAuthBinding(r, flow)
	destination, err := s.BeginOAuthFor(r.Context(), ownerIDFromCtx(r.Context()), binding, in.Name, strings.TrimSuffix(ro.cfg.AppOrigin, "/")+"/api/connections/oauth/github/callback", in.SetupContext)
	if err != nil {
		connectionError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: connectionFlowCookie, Value: flow, Path: "/api/connections/oauth/github", MaxAge: 600, HttpOnly: true, Secure: ro.cookieSecure(), SameSite: http.SameSiteLaxMode})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, map[string]string{"url": destination})
}

// This callback is intentionally outside the API bearer gate: navigations in
// a service-token instance carry no Authorization header. The unpredictable
// one-shot state and HttpOnly browser binding provide the round-trip authority;
// a login-enabled instance additionally requires the original live session.
func (ro *Router) connectionOAuthCallback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	// An unverified flow has no trusted return artifact. Browser navigations
	// can still recover in Connections without echoing any callback input.
	unverified := func(status int, message string) {
		if r.Header.Get("Sec-Fetch-Mode") == "navigate" || strings.Contains(r.Header.Get("Accept"), "text/html") {
			http.Redirect(w, r, "/connections?connection_error=interrupted", http.StatusSeeOther)
			return
		}
		writeError(w, status, message)
	}
	if ro.cfg.Connections == nil {
		unverified(404, messages.Text(requestLocale(r), "server.api.connections.experimentalConnectorsDisabled"))
		return
	}
	owner := defaultOwnerID
	if ro.loginEnabled() {
		var ok bool
		owner, ok = ro.sessionUser(r)
		if !ok {
			unverified(401, messages.Text(requestLocale(r), "server.api.connections.signAgainBeforeCompletingConnection"))
			return
		}
	}
	cookie, err := r.Cookie(connectionFlowCookie)
	if err != nil || cookie.Value == "" {
		unverified(400, messages.Text(requestLocale(r), "server.api.connections.oauthConnectionDidNotMatchBrowser"))
		return
	}
	limits, err := ro.resolveAllowance(r.Context(), owner)
	if err != nil {
		unverified(503, messages.Text(requestLocale(r), "server.api.status.connectionAllowanceUnresolved"))
		return
	}
	c, setup, err := ro.cfg.Connections.CompleteOAuthFor(r.Context(), owner, ro.connectionOAuthBinding(r, cookie.Value), r.URL.Query().Get("state"), r.URL.Query().Get("code"), limits.Connections)
	if setup != nil {
		http.SetCookie(w, &http.Cookie{Name: connectionFlowCookie, Value: "", Path: "/api/connections/oauth/github", MaxAge: -1, HttpOnly: true, Secure: ro.cookieSecure(), SameSite: http.SameSiteLaxMode})
	}
	var replacement *connectors.ReplacementRequired
	if errors.As(err, &replacement) {
		http.Redirect(w, r, ro.replacementURL(w, setup, cookie.Value, replacement.ID), http.StatusSeeOther)
		return
	}
	if err != nil {
		if setup == nil {
			unverified(connectors.ErrorStatus(err), messages.Text(requestLocale(r), "server.api.connections.oauthConnectionDidNotMatchBrowser"))
			return
		}
		outcome := "failed"
		if r.URL.Query().Get("error") == "access_denied" {
			outcome = "cancelled"
		}
		if errors.Is(err, store.ErrSetupConflict) {
			outcome = "stale"
		}
		// Keep the sign-in page as a fallback if another tab removed
		// the account while the person was at GitHub.
		retry := url.Values{"connection_error": {outcome}, "provider": {"github"}}
		if setup.ConnectionID != "" {
			retry.Set("reconnect", setup.ConnectionID)
		} else if setup.Review != nil {
			// Keep a failed "add another" attempt on sign-in, even if a
			// different saved account would otherwise be the only match.
			retry.Set("add", "1")
		}
		http.Redirect(w, r, connectionSetupURL(*setup, retry), http.StatusSeeOther)
		return
	}
	destination := connectionSetupURL(*setup, url.Values{"connection": {c.ID}, "connected": {"github"}})
	http.Redirect(w, r, destination, http.StatusSeeOther)
}
func (ro *Router) beginConnectionVendor(w http.ResponseWriter, r *http.Request) {
	s := ro.connectionService(w, r)
	if s == nil {
		return
	}
	var in struct {
		Provider string `json:"provider"`
		connectors.SetupContext
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	if !ro.validSetupRequest(w, r, in.SetupContext, "vendor", in.Provider) {
		return
	}
	limits, err := ro.resolveAllowance(r.Context(), ownerIDFromCtx(r.Context()))
	if err != nil {
		writeError(w, 503, messages.Text(requestLocale(r), "server.api.status.connectionAllowanceUnresolved"))
		return
	}
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		writeError(w, 500, messages.Text(requestLocale(r), "server.api.connections.couldNotBeginManagedConnection"))
		return
	}
	flow := base64.RawURLEncoding.EncodeToString(random[:])
	session, err := s.BeginVendorFor(r.Context(), ownerIDFromCtx(r.Context()), in.Provider, limits.Connections, ro.connectionOAuthBinding(r, flow), in.SetupContext)
	if err != nil {
		connectionError(w, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: connectionVendorFlowCookie, Value: flow, Path: "/api/connections/vendor", MaxAge: 1800, HttpOnly: true, Secure: ro.cookieSecure(), SameSite: http.SameSiteStrictMode})
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, 200, session)
}

func (ro *Router) completeConnectionVendor(w http.ResponseWriter, r *http.Request) {
	s := ro.connectionService(w, r)
	if s == nil {
		return
	}
	var in struct {
		SessionID string `json:"session_id"`
		Name      string `json:"name"`
	}
	if !decodeJSON(w, r, &in) {
		return
	}
	cookie, err := r.Cookie(connectionVendorFlowCookie)
	if err != nil || cookie.Value == "" {
		writeError(w, 400, messages.Text(requestLocale(r), "server.api.connections.managedOAuthSessionDidNotMatch"))
		return
	}
	allowance, err := ro.resolveAllowance(r.Context(), ownerIDFromCtx(r.Context()))
	if err != nil {
		writeError(w, 503, messages.Text(requestLocale(r), "server.api.status.connectionAllowanceUnresolved"))
		return
	}
	c, ready, setup, err := s.CompleteVendorFor(r.Context(), ownerIDFromCtx(r.Context()), ro.connectionOAuthBinding(r, cookie.Value), in.SessionID, in.Name, allowance.Connections)
	var replacement *connectors.ReplacementRequired
	if errors.As(err, &replacement) {
		writeJSON(w, http.StatusOK, map[string]string{
			"status": "review_replacement", "return_url": ro.replacementURL(w, setup, cookie.Value, replacement.ID),
		})
		return
	}
	if err != nil {
		connectionError(w, err)
		return
	}
	if !ready {
		writeJSON(w, 202, map[string]string{"status": "pending"})
		return
	}
	writeJSON(w, 201, map[string]any{"status": "connected", "connection": c, "return_url": connectionSetupURL(*setup, url.Values{"connection": {c.ID}})})
}
