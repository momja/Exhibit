package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/momja/Jigsmith/internal/homewidget"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

func (ro *Router) homeRoutes(app, widget chi.Router) {
	app.Get("/library/{artifactID}/review", ro.reviewHome)
	app.Get("/library/{artifactID}/schedules", ro.mobileSchedules)
	app.Delete("/library/{artifactID}/schedules/{scheduleID}", ro.mobileSchedules)
	app.Get("/templates", ro.homeTemplates)
	app.Post("/templates", ro.createFromTemplate)
	// Authoring is owner-only. A recipient can use the review endpoint
	// above but never obtains raw definitions or artifact history here.
	app.Get("/library/{artifactID}/home-widget", ro.getHomeWidget)
	app.Put("/library/{artifactID}/home-widget", ro.changeHomeWidget)
	app.Delete("/library/{artifactID}/home-widget", ro.changeHomeWidget)
	app.Post("/library/{artifactID}/home-widget/preview", ro.previewHomeWidget)
	app.Get("/library/{artifactID}/versions", ro.listVersions)
	app.Post("/library/{artifactID}/versions/{seq}/restore", ro.restoreVersion)
	app.Get("/bindings", ro.listHomeBindings)
	app.Post("/bindings", ro.approveHome)
	app.Post("/bindings/{bindingID}/pause", ro.pauseHome)
	app.Delete("/bindings/{bindingID}", ro.pauseHome)
	widget.Get("/picker", ro.listHomeBindings)
	widget.Get("/bindings/{bindingID}/projection", ro.projectHome)
	widget.Post("/bindings/{bindingID}/actions", ro.actHome)
	widget.Get("/bindings/{bindingID}/operations/{operationID}", ro.projectHome)
}

// A binding ID is not a credential. The normal page gate handles login,
// then this browser's viewer must also match the live device. There is no
// caller-controlled redirect target or mobile token in a link.
func (ro *Router) mobileOpen(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if !ro.mobileOrigin() || ro.loginEnabled() && !sessionAuthed(r.Context()) || r.Header.Get("Authorization") != "" || r.URL.RawQuery != "" {
		http.NotFound(w, r)
		return
	}
	id, err := ro.cfg.Store.ResolveHomeLink(r.Context(), ownerIDFromCtx(r.Context()), urlParamID(r, "bindingID"), ro.cfg.AppOrigin, !ro.loginEnabled())
	if errors.Is(err, store.ErrNotFound) {
		// Do not disclose whether the binding exists, who owns it or its target.
		page, err := renderPage(requestLocale(r), "mobilePage", map[string]any{
			"Header": authPageHeader(messages.Text(requestLocale(r), "server.api.mobilehome.unavailableTitle")), "Clerk": nil, "Unavailable": true,
		})
		if err != nil {
			serverError(w, r, "render widget recovery", err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, page)
		return
	}
	if err != nil {
		serverError(w, r, "resolve home screen widget", err)
		return
	}
	http.Redirect(w, r, "/artifacts/"+url.PathEscape(id), http.StatusSeeOther)
}

func (ro *Router) listHomeBindings(w http.ResponseWriter, r *http.Request) {
	id := *principalFromCtx(r.Context()).Mobile
	bindings, err := ro.cfg.Store.HomeBindings(r.Context(), id)
	if err != nil {
		homeError(w, r, err)
		return
	}
	writeJSON(w, 200, map[string]any{"bindings": bindings})
}

func (ro *Router) pauseHome(w http.ResponseWriter, r *http.Request) {
	id := *principalFromCtx(r.Context()).Mobile
	err := ro.cfg.Store.StopHome(r.Context(), id, urlParamID(r, "bindingID"), r.Method == http.MethodPost)
	if err != nil {
		homeError(w, r, err)
		return
	}
	w.WriteHeader(204)
}

func (ro *Router) reviewHome(w http.ResponseWriter, r *http.Request) {
	ro.useHome(w, r, store.HomeRequest{HomeTarget: store.HomeTarget{ArtifactID: urlParamID(r, "artifactID")}, Simulation: homeSimulation(r)})
}

func (ro *Router) approveHome(w http.ResponseWriter, r *http.Request) {
	narrowBody(w, r, 2048)
	var input struct {
		ArtifactID string `json:"artifact_id"`
		Token      string `json:"review_token"`
	}
	if !decodeStrictJSON(w, r, &input) {
		return
	}
	if input.Token == "" {
		writeError(w, 428, messages.Text(requestLocale(r), "server.api.mobilehome.reviewFirst"))
		return
	}
	ro.useHome(w, r, store.HomeRequest{HomeTarget: store.HomeTarget{ArtifactID: input.ArtifactID}, ReviewToken: input.Token})
}

func (ro *Router) projectHome(w http.ResponseWriter, r *http.Request) {
	ro.useHome(w, r, store.HomeRequest{HomeTarget: store.HomeTarget{BindingID: urlParamID(r, "bindingID")}, Reconcile: urlParamID(r, "operationID")})
}

func (ro *Router) actHome(w http.ResponseWriter, r *http.Request) {
	device := principalFromCtx(r.Context()).Mobile.DeviceID
	if wait := ro.mobile.actions.reserve(device); wait > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(1+int(wait.Seconds())))
		writeError(w, 429, messages.Text(requestLocale(r), "server.api.mobilehome.tooManyActions"))
		return
	}
	narrowBody(w, r, 2048)
	var cmd store.HomeCommand
	if !decodeStrictJSON(w, r, &cmd) {
		return
	}
	ro.useHome(w, r, store.HomeRequest{HomeTarget: store.HomeTarget{BindingID: urlParamID(r, "bindingID")}, Command: &cmd})
}

func (ro *Router) useHome(w http.ResponseWriter, r *http.Request, request store.HomeRequest) {
	started := time.Now()
	ctx := r.Context()
	request.Identity = *principalFromCtx(ctx).Mobile
	zone, err := homeZone(r)
	if err != nil {
		writeError(w, 400, messages.Text(requestLocale(r), "server.api.homewidget.timeZone"))
		return
	}
	request.Zone = zone
	request.StopWrites = ro.cfg.Mobile.StopWrites
	key := ro.mobile.homeKey
	if ro.cfg.Secrets != nil {
		key = ro.cfg.Secrets.DeriveKey("exhibit-home-references-v1")
	}
	request.Key = key[:]
	request.Pointer, err = ro.cfg.Store.HomePointer(ctx, request.HomeTarget)
	if err != nil {
		homeError(w, r, err)
		return
	}
	raw, err := ro.readHomeBlob(ctx, request.Pointer.BlobID)
	if err != nil {
		homeError(w, r, err)
		return
	}
	request.Definition, err = homewidget.Parse([]byte(raw))
	if err != nil {
		writeError(w, 422, messages.Text(requestLocale(r), "server.api.mobilehome.needsRepair"))
		return
	}
	result, err := func() (store.HomeResult, error) {
		ro.connectionDataMu.Lock()
		defer ro.connectionDataMu.Unlock()
		return ro.cfg.Store.UseHome(ctx, request)
	}()
	if err != nil {
		homeError(w, r, err)
		return
	}
	w.Header().Set("Server-Timing", "widget;dur="+strconv.FormatInt(time.Since(started).Milliseconds(), 10))
	writeJSON(w, 200, result)
}
