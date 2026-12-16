package api

import (
	"errors"
	"io"
	"net/http"
	"slices"

	"github.com/momja/Exhibit/internal/actions"
	"github.com/momja/Exhibit/internal/store"
)

type actionSettings struct {
	ID, Source, Approval             string
	Protected, Active, CanPause      bool
	Enabled, Modify, HasAgentActions bool
	Manifest                         *actions.Manifest
	Grants                           []actionGrantOption
}

type actionGrantOption struct {
	agentGrantRowView
	Allowed bool
}

// Derive the choices and the precondition from the same saved source. Never
// carry an agent selection across an unreviewed change of code.
func (ro *Router) settingsForActions(r *http.Request, a *store.Artifact, source io.Reader) (*actionSettings, error) {
	if principalFromCtx(r.Context()).ReadOnly {
		return nil, nil
	}
	owner := ownerIDFromCtx(r.Context())
	policy, err := ro.stateStore.GetActionPolicy(r.Context(), owner, a.ID)
	if err != nil {
		return nil, err
	}
	protected := policy.Approval != ""
	if !protected && ro.cfg.Actions == nil {
		return nil, nil
	}
	m, err := actions.Read(source)
	if err != nil && !errors.Is(err, actions.ErrInvalid) {
		return nil, err
	}
	if err == nil && m == nil && !protected {
		return nil, nil
	}
	view := &actionSettings{
		ID:        a.ID,
		Source:    a.SourceRevision,
		Approval:  policy.Approval,
		Protected: protected,
		Active:    protected && policy.SourceRevision == a.SourceRevision,
		CanPause:  policy.SourceRevision != "",
		Enabled:   ro.cfg.Actions != nil,
		Manifest:  m,
	}
	if m == nil || !view.Enabled {
		return view, nil
	}
	for _, d := range m.Actions {
		view.HasAgentActions = view.HasAgentActions || d.Agents
	}
	if view.HasAgentActions {
		view.Modify = view.Active && policy.Modify
		grants, err := ro.cfg.Store.ListAgentGrants(r.Context(), owner)
		if err != nil {
			return nil, err
		}
		for _, g := range grants {
			view.Grants = append(view.Grants, actionGrantOption{
				agentGrantRowView: newAgentGrantRow(requestLocale(r), g),
				Allowed:           view.Active && slices.Contains(policy.Grants, g.ID),
			})
		}
	}
	return view, nil
}

func (ro *Router) editActionsPartial(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if principalFromCtx(r.Context()).ReadOnly {
		fragmentNotFound(w, r)
		return
	}
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerIDFromCtx(r.Context()), r.URL.Query().Get("artifact"))
	if err != nil {
		fragmentServerError(w, r, "lookup app actions", err)
		return
	}
	if a == nil {
		fragmentNotFound(w, r)
		return
	}
	blob, err := ro.cfg.Blob.Get(r.Context(), a.SourceBlobID)
	if err != nil {
		fragmentServerError(w, r, "read app actions", err)
		return
	}
	defer blob.Close()
	view, err := ro.settingsForActions(r, a, blob)
	if err != nil {
		fragmentServerError(w, r, "load action settings", err)
		return
	}
	page, err := renderPage(requestLocale(r), "actionSettings", view)
	if err != nil {
		fragmentServerError(w, r, "render action settings", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = io.WriteString(w, page)
}
