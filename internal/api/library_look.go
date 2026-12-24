package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// Library look (mct-4egj): the owner's default presentation for artifacts
// without an override, stored outside authored source. Distinct routes keep
// the per-artifact PATCH shape unchanged: GET reads the default, PUT replaces
// it. Both are owner-only; agent credentials never modify it, and the scope
// check in agentScopeAllows already denies these paths to agents — the
// explicit grant refusal below is defense in depth, matching updateArtifact's
// look handling.

func (ro *Router) getLibraryLook(w http.ResponseWriter, r *http.Request) {
	look, err := ro.cfg.Store.GetLibraryLook(r.Context(), store.OwnerID(ownerIDFromCtx(r.Context())))
	if err != nil {
		serverError(w, r, "get library look", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"look": look})
}

type libraryLookRequest struct {
	Look *string `json:"look"`
}

// libraryLookChangeAllowed is the one authorization gate for changing the
// owner's library theme. Both Settings and the agent's theme card call it.
func (ro *Router) libraryLookChangeAllowed(w http.ResponseWriter, r *http.Request) bool {
	if principalFromCtx(r.Context()).Kind == PrincipalAgentGrant {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.libraryLook.setByOwner"))
		return false
	}
	if !ro.fromAppPage(r) {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.libraryLook.setInJigsmith"))
		return false
	}
	return true
}

// saveLibraryLook records the owner's Settings library default.
func (ro *Router) saveLibraryLook(ctx context.Context, ownerID store.OwnerID, look string) error {
	if !store.ValidLook(look) {
		return store.ErrInvalidLook
	}
	return ro.cfg.Store.SetLibraryLook(ctx, ownerID, look)
}

// saveThemeChoice owns the agent theme card's library write: one transaction
// records the owner's default and the conversation's History outcome.
func (ro *Router) saveThemeChoice(ctx context.Context, ownerID store.OwnerID, artifactID, sessionID, title, look, choices string) error {
	return ro.cfg.Store.SetLibraryLookAndThemeChoices(ctx, ownerID, artifactID, sessionID, title, look, choices)
}

func (ro *Router) setLibraryLook(w http.ResponseWriter, r *http.Request) {
	if !ro.libraryLookChangeAllowed(w, r) {
		return
	}
	var req libraryLookRequest
	form := r.Method == http.MethodPost
	if form {
		if err := r.ParseForm(); err != nil {
			writeError(w, bodyReadStatus(err), messages.Text(requestLocale(r), "server.api.libraryLook.invalidForm"))
			return
		}
		if r.PostForm.Has("library-look") {
			look := r.PostForm.Get("library-look")
			req.Look = &look
		}
	} else if !decodeJSON(w, r, &req) {
		return
	}
	if req.Look == nil || !store.ValidLook(*req.Look) {
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.artifacts.lookUnsupported"))
		return
	}
	if err := ro.saveLibraryLook(r.Context(), store.OwnerID(ownerIDFromCtx(r.Context())), *req.Look); err != nil {
		serverError(w, r, "set library look", err)
		return
	}
	if form {
		http.Redirect(w, r, "/settings#appearance", http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"look": *req.Look})
}

// libraryLookPartial re-renders the Settings library-look choices after a
// successful save, so the radios always show the persisted default. The
// controller PUTs /api/library/look and then dispatches
// jigsmith:library-look-changed; the #library-look-body wrapper above
// re-fetches this fragment via htmx. Same rule as every other partial
// (av-6m3e): one template definition shared by the full page and the
// fragment, no markup rebuilt in page JS, and a scoped event so unrelated
// saves never trigger a refresh.
func (ro *Router) libraryLookPartial(w http.ResponseWriter, r *http.Request) {
	look, err := ro.cfg.Store.GetLibraryLook(r.Context(), store.OwnerID(ownerIDFromCtx(r.Context())))
	if err != nil {
		fragmentServerError(w, r, "library look partial lookup", err)
		return
	}
	fragment, err := renderPage(requestLocale(r), "libraryLookBody", store.ResolveLook("", look))
	if err != nil {
		fragmentServerError(w, r, "library look partial render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, fragment)
}
