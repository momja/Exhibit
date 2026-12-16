package api

import (
	"context"
	"net/http"

	"github.com/google/uuid"
	"github.com/momja/Exhibit/internal/homewidget"
	"github.com/momja/Exhibit/internal/store"
)

func (ro *Router) homeTemplates(w http.ResponseWriter, r *http.Request) {
	type entry struct {
		homewidget.Starter
		Body string `json:"body"`
	}
	w.Header().Set("Cache-Control", "private, no-store")
	entries := []entry{}
	for _, s := range homewidget.Starters() {
		content, err := homewidget.BuildStarter(homewidget.StarterInput{Kind: s.Kind})
		if err != nil {
			serverError(w, r, "load Home Screen templates", err)
			return
		}
		entries = append(entries, entry{s, content.Document})
	}
	writeJSON(w, 200, map[string]any{"templates": entries})
}

func (ro *Router) createFromTemplate(w http.ResponseWriter, r *http.Request) {
	narrowBody(w, r, 2048)
	var input homewidget.StarterInput
	if !decodeStrictJSON(w, r, &input) {
		return
	}
	draft, err := homewidget.BuildStarter(input)
	if err != nil {
		writeError(w, 422, err.Error())
		return
	}
	tool, err := ro.saveStarter(r.Context(), ownerIDFromCtx(r.Context()), draft)
	if err != nil {
		writeArtifactError(w, r, "save Home Screen template", err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"tool": tool})
}

// Stage both validated documents under one quota reservation and publish
// them in the same v1 transaction. A failed create cannot expose a partial tool.
func (ro *Router) saveStarter(ctx context.Context, owner int64, draft homewidget.StarterContent) (store.MobileTool, error) {
	source, home := uuid.NewString(), uuid.NewString()
	tool := store.MobileTool{ID: uuid.NewString(), Title: draft.Title, Role: "owner", HasHomeWidget: true}
	a := &store.Artifact{
		ID: tool.ID, OwnerID: owner, Title: tool.Title, SourceBlobID: source, Tier: store.Tier1,
		SourceText:  store.ExtractSearchText(draft.Source),
		InitialHome: store.HomeContent{BlobID: home, SourceID: source, Scope: draft.Definition.Scope(), Title: draft.Definition.Title},
	}
	sizes := map[string]int64{source: int64(len(draft.Source)), home: int64(len(draft.Document))}
	release, err := ro.beginStorageWrite(ctx, owner, sizes)
	if err != nil {
		return tool, err
	}
	defer release()
	err = ro.storeBlobSet(ctx, map[string]string{source: draft.Source, home: draft.Document}, func() error { return ro.stores.artifacts.PutArtifact(ctx, a) })
	return tool, err
}
