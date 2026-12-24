package api

import (
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

const mobileRoot = "/api/mobile/v1"

type MobileConfig struct {
	StopEnrollment bool
	StopWrites     bool
	LegacyPairing  bool
}

func MobileConfigFromEnv() MobileConfig {
	return MobileConfig{
		StopEnrollment: envBool("MOBILE_DISABLE_ENROLLMENT"),
		StopWrites:     envBool("MOBILE_DISABLE_WRITES"),
		LegacyPairing:  envBool("MOBILE_LEGACY_PAIRING"),
	}
}

type mobileAuthorization struct {
	codes    *oauthCodeStore
	formKey  [32]byte
	homeKey  [32]byte
	actions  *keyedLimiter
	attempts *keyedLimiter
}

func newMobileAuthorization() mobileAuthorization {
	auth := mobileAuthorization{codes: newOAuthCodeStore(), attempts: newKeyedLimiter(rateLimit{burst: 12, refill: 5 * time.Second}, limiterCapacity, time.Now)}
	_, _ = rand.Read(auth.formKey[:])
	_, _ = rand.Read(auth.homeKey[:])
	auth.actions = newKeyedLimiter(rateLimit{burst: 24, refill: time.Second}, limiterCapacity, time.Now)
	return auth
}

// Reject a mobile credential ahead of every cookie, agent, SSE and legacy
// fallback. The mobile router in turn resolves no ambient authority.
func mobileBoundary(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		onMobile := strings.HasPrefix(r.URL.Path, mobileRoot+"/")
		if len(r.Header.Values("Authorization")) > 1 ||
			(!onMobile && strings.HasPrefix(strings.TrimSpace(bearerToken(r)), store.MobileTokenPrefix)) {
			writeError(w, 403, messages.Text(requestLocale(r), "server.api.mobile.wrongRoute"))
			return
		}
		if onMobile || r.URL.Path == mobileConsentPath || strings.HasPrefix(r.URL.Path, "/api/devices") {
			w.Header().Set("Cache-Control", "private, no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
		}
		next.ServeHTTP(w, r)
	})
}

func (ro *Router) setupMobileRoutes() {
	ro.Get(mobileConsentPath, ro.mobileConsent)
	ro.Post(mobileConsentPath, ro.mobileConsent)
	ro.Route(mobileRoot, func(r chi.Router) {
		r.Get("/capabilities", ro.mobileCapabilities)
		r.Post("/token", ro.mobileToken)
		app := r.With(ro.mobileAccess(store.MobileApp))
		app.Get("/library", ro.mobileLibrary)
		ro.mobileAgentRoutes(app)
		ro.homeRoutes(app, r.With(ro.mobileAccess(store.MobileWidget)))
		app.Post("/logout", ro.mobileLogout)
	})
}

func (ro *Router) mobileOrigin() bool {
	u, err := url.Parse(ro.cfg.AppOrigin)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == "" && ro.cfg.AppOrigin != ro.cfg.RenderOrigin
}

func (ro *Router) mobileMode() string {
	if !ro.mobileOrigin() || ro.cfg.Mobile.StopEnrollment {
		return "disabled"
	}
	if ro.loginEnabled() {
		return "browser"
	}
	if ro.cfg.Mobile.LegacyPairing {
		return "pairing"
	}
	return "disabled"
}

func (ro *Router) mobileCapabilities(w http.ResponseWriter, r *http.Request) {
	if !ro.mobileOrigin() {
		writeError(w, 404, messages.Text(requestLocale(r), "server.api.mobile.needsOrigin"))
		return
	}
	writeJSON(w, 200, map[string]any{"protocol": 1, "issuer": ro.cfg.AppOrigin, "resource": ro.cfg.AppOrigin + mobileRoot,
		"mode": ro.mobileMode(), "writes": !ro.cfg.Mobile.StopWrites, "home_schema": 1})
}

func (ro *Router) mobileAccess(audience string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token := bearerToken(r)
			if !ro.mobileOrigin() || !strings.HasPrefix(token, store.MobileTokenPrefix+"access_") || len(token) > 128 {
				writeError(w, 401, messages.Text(requestLocale(r), "server.api.mobile.authorizationRequired"))
				return
			}
			id, err := ro.cfg.Store.AuthenticateMobile(r.Context(), ro.cfg.AppOrigin, token, !ro.loginEnabled())
			if err != nil {
				mobileError(w, r, err)
				return
			}
			if id.Audience != audience {
				writeError(w, 403, messages.Text(requestLocale(r), "server.api.mobile.scopeDenied"))
				return
			}
			p := Principal{Kind: PrincipalMobile, OwnerID: id.OwnerID, Mobile: &id}
			next.ServeHTTP(w, r.WithContext(withPrincipal(r.Context(), p)))
		})
	}
}

func mobileError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, store.ErrMobileDenied):
		writeError(w, 401, messages.Text(requestLocale(r), "server.api.mobile.authorizationExpired"))
	case errors.Is(err, store.ErrNotFound):
		writeError(w, 404, messages.Text(requestLocale(r), "server.api.status.notFound"))
	case errors.Is(err, store.ErrDeviceLimit):
		writeError(w, 409, err.Error())
	default:
		writeError(w, 503, messages.Text(requestLocale(r), "server.api.mobile.unavailable"))
	}
}

func (ro *Router) mobileName(r *http.Request, owner int64) (string, error) {
	if !ro.loginEnabled() {
		return messages.Text(requestLocale(r), "server.api.mobile.serverOwner"), nil
	}
	user, err := ro.cfg.Store.GetUser(r.Context(), owner)
	if err != nil {
		return "", err
	}
	if user == nil || user.Disabled {
		return "", store.ErrMobileDenied
	}
	name, _ := user.DisplayName()
	return name, nil
}

func (ro *Router) mobileLibrary(w http.ResponseWriter, r *http.Request) {
	viewer := ownerIDFromCtx(r.Context())
	name, err := ro.mobileName(r, viewer)
	if err != nil {
		mobileError(w, r, err)
		return
	}
	const page = 50
	after := r.URL.Query().Get("after")
	if len(after) > 128 {
		writeError(w, 400, messages.Text(requestLocale(r), "server.api.mobile.invalidCursor"))
		return
	}
	tools, err := ro.cfg.Store.MobileLibrary(r.Context(), viewer, after, page+1)
	if err != nil {
		mobileError(w, r, err)
		return
	}
	next := ""
	if len(tools) > page {
		tools = tools[:page]
		next = tools[page-1].ID
	}
	writeJSON(w, 200, map[string]any{"account": name, "tools": tools, "next": next})
}

func (ro *Router) mobileLogout(w http.ResponseWriter, r *http.Request) {
	p := principalFromCtx(r.Context())
	if err := ro.cfg.Store.RevokeDevice(r.Context(), p.OwnerID, p.Mobile.DeviceID); err != nil {
		mobileError(w, r, err)
		return
	}
	if ro.cfg.Agent != nil {
		ro.cfg.Agent.CloseDevice(p.OwnerID, p.Mobile.DeviceID)
	}
	w.WriteHeader(204)
}

// mobileDeviceView is a paired device as Settings lists it: LastUse is when
// it was last used, written in the reader's locale.
type mobileDeviceView struct {
	ID, Label, LastUse string
}

func newMobileDeviceViews(loc messages.Locale, devices []store.MobileDevice) []mobileDeviceView {
	views := make([]mobileDeviceView, 0, len(devices))
	for _, d := range devices {
		views = append(views, mobileDeviceView{
			ID: d.ID, Label: d.Label,
			LastUse: messages.Date(loc, time.Unix(d.LastUsed, 0).UTC(), messages.DateTimeUTC),
		})
	}
	return views
}

func (ro *Router) listDevices(w http.ResponseWriter, r *http.Request) {
	if !sessionAuthed(r.Context()) || r.Header.Get("Authorization") != "" {
		writeError(w, 403, messages.Text(requestLocale(r), "server.api.mobile.signInDevices"))
		return
	}
	devices, err := ro.cfg.Store.MobileDevices(r.Context(), ownerIDFromCtx(r.Context()))
	if err != nil {
		mobileError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"devices": devices})
}

func (ro *Router) revokeDevice(w http.ResponseWriter, r *http.Request) {
	if !sessionAuthed(r.Context()) || r.Header.Get("Authorization") != "" || !ro.sameMobileOrigin(r) {
		writeError(w, 403, messages.Text(requestLocale(r), "server.api.mobile.signInDevices"))
		return
	}
	if err := ro.cfg.Store.RevokeDevice(r.Context(), ownerIDFromCtx(r.Context()), urlParamID(r, "deviceID")); err != nil {
		mobileError(w, r, err)
		return
	}
	if ro.cfg.Agent != nil {
		ro.cfg.Agent.CloseDevice(ownerIDFromCtx(r.Context()), urlParamID(r, "deviceID"))
	}
	if r.Header.Get("HX-Request") != "" {
		devices, err := ro.cfg.Store.MobileDevices(r.Context(), ownerIDFromCtx(r.Context()))
		if err != nil {
			fragmentServerError(w, r, "load devices", err)
			return
		}
		html, err := renderPage(requestLocale(r), "mobileDevices", newMobileDeviceViews(requestLocale(r), devices))
		if err != nil {
			fragmentServerError(w, r, "render devices", err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(html))
		return
	}
	w.WriteHeader(204)
}

func (ro *Router) sameMobileOrigin(r *http.Request) bool {
	origins := r.Header.Values("Origin")
	return len(origins) == 1 && origins[0] == ro.cfg.AppOrigin
}

func (ro *Router) mobileToken(w http.ResponseWriter, r *http.Request) {
	if !ro.mobileOrigin() || r.Header.Get("Authorization") != "" || r.Header.Get("Origin") != "" {
		writeError(w, 403, messages.Text(requestLocale(r), "server.api.mobile.nativeTokenRequired"))
		return
	}
	narrowBody(w, r, 4096)
	var req struct {
		Grant    string `json:"grant_type"`
		Client   string `json:"client_id"`
		Issuer   string `json:"issuer"`
		Resource string `json:"resource"`
		Redirect string `json:"redirect_uri"`
		Verifier string `json:"code_verifier"`
		Code     string `json:"code"`
		Refresh  string `json:"refresh_token"`
		Device   string `json:"device"`
	}
	if !decodeStrictJSON(w, r, &req) {
		return
	}
	callback := mobileCallbackOf(req.Client)
	if callback == "" || req.Issuer != ro.cfg.AppOrigin || req.Resource != ro.cfg.AppOrigin+mobileRoot {
		writeError(w, 400, messages.Text(requestLocale(r), "server.api.mobile.wrongClient"))
		return
	}
	if req.Grant == "refresh_token" {
		if !strings.HasPrefix(req.Refresh, store.MobileTokenPrefix+"refresh_") || req.Code != "" {
			mobileError(w, r, store.ErrMobileDenied)
			return
		}
		token, err := ro.cfg.Store.RefreshMobile(r.Context(), req.Issuer, req.Refresh, !ro.loginEnabled())
		if err != nil {
			mobileError(w, r, err)
			return
		}
		writeJSON(w, 200, token)
		return
	}
	key := clientIP(r)
	if wait := ro.mobile.attempts.reserve(key); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(1+int(wait.Seconds())))
		writeError(w, 429, messages.Text(requestLocale(r), "server.api.mobile.pairLater"))
		return
	}
	enrollment := store.MobileEnrollment{Issuer: req.Issuer}
	switch {
	case ro.mobileMode() == "browser" && req.Grant == "authorization_code":
		c, ok := ro.mobile.codes.redeem(req.Code)
		if !ok || req.Redirect != callback || c.redirectURI != req.Redirect || c.clientID != req.Client || c.resource != req.Resource || !pkceVerifies(req.Verifier, c.challenge) {
			mobileError(w, r, store.ErrMobileDenied)
			return
		}
		enrollment.Label = c.label
		enrollment.OwnerID = c.ownerID
	case ro.mobileMode() == "pairing" && req.Grant == "pairing_code" && len(req.Code) == 16 && validMobileLabel(req.Device):
		enrollment.PairingCode = req.Code
		enrollment.OwnerID = defaultOwnerID
		enrollment.Label = req.Device
	default:
		mobileError(w, r, store.ErrMobileDenied)
		return
	}
	grant, err := ro.cfg.Store.EnrollDevice(r.Context(), enrollment)
	if err != nil {
		mobileError(w, r, err)
		return
	}
	ro.mobile.attempts.refund(key)
	writeJSON(w, 200, grant)
}
