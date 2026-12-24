package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/exhibitcompat"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

const promptRevisionHeader = "X-Jigsmith-Prompt-Revision"

// Only the host page sees this header. It echoes the snapshot when the
// person answers the prompt, even after another tab has made a decision.
func (ro *Router) bindRuntimePrompt(w http.ResponseWriter, r *http.Request, id, kind string) bool {
	revision, err := ro.cfg.Store.RuntimePromptRevision(r.Context(), ownerIDFromCtx(r.Context()), id, kind)
	if err != nil {
		writeArtifactError(w, r, "check runtime prompt", err)
		return false
	}
	w.Header().Set("Cache-Control", "private, no-store")
	exhibitcompat.SetHeader(w.Header(), promptRevisionHeader, revision)
	return true
}

func (ro *Router) approveRuntimePrompt(w http.ResponseWriter, r *http.Request, id, kind string) bool {
	err := ro.commitRuntimePrompt(r.Context(), ownerIDFromCtx(r.Context()), id, kind, r.Header.Get(promptRevisionHeader))
	if errors.Is(err, store.ErrSetupConflict) {
		writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.accessReview.changed"))
		return false
	}
	if err != nil {
		writeArtifactError(w, r, "approve runtime prompt", err)
		return false
	}
	return true
}

// A runtime prompt can cover only capabilities outside the owner's review.
// Use its actual items: if all requested services became unavailable, the
// review no longer offers relay consent for independent API calls. Recipients
// have no owner setup of their own and choose relay access independently.
func (ro *Router) commitRuntimePrompt(ctx context.Context, viewer int64, id, kind, revision string) error {
	setup, err := ro.cfg.Store.GetArtifactSetup(ctx, viewer, id)
	if err != nil {
		return err
	}
	if setup != nil {
		a, err := ro.cfg.Store.GetArtifact(ctx, viewer, id)
		if err != nil {
			return err
		}
		if a == nil {
			return store.ErrNotFound
		}
		review, err := ro.loadReview(ctx, a, setup)
		if err != nil {
			return err
		}
		if review.covers(kind) {
			return store.ErrSetupConflict
		}
	}
	return ro.cfg.Store.ApproveRuntimePrompt(ctx, viewer, id, kind, revision, setup.DeclarationRevision())
}

func (ro *Router) currentReview(ctx context.Context, a *store.Artifact) (*accessReview, error) {
	setup, err := ro.cfg.Store.GetArtifactSetup(ctx, a.OwnerID, a.ID)
	if err != nil || setup == nil {
		return nil, err
	}
	return ro.loadReview(ctx, a, setup)
}

// Combine the two sources only for the owner's page. A pending chat
// request never changes which actions can authorize sites, AI or relay.
// Keep an empty dialog available for a tab returning from the background.
func (ro *Router) browserReview(r *http.Request, a *store.Artifact, checkOnly bool) (*accessReview, error) {
	v, err := ro.currentReview(r.Context(), a)
	if err != nil || !ro.cfg.Relay.Enabled || ro.cfg.Connections.Requests() == nil {
		return v, err
	}
	rows, err := ro.agentSuggestions(r.Context(), requestLocale(r), a.OwnerID, a.ID, connectors.ReviewHandoff, checkOnly)
	if err != nil {
		return nil, err
	}
	if v == nil {
		v = newAccessReview(a, &store.ArtifactSetup{ArtifactID: a.ID})
	}
	for _, row := range rows {
		// If both agents asked for the same service, keep the manifest's
		// account handoff and permission decisions. Showing it also delivers
		// the matching suggestion. An unavailable alias is not a match.
		covered := false
		for i := range v.Items {
			item := &v.Items[i]
			if item.Kind == "connection" && item.Provider == row.Provider && item.Status != "unavailable" {
				// Don't reopen a choice the owner already made.
				if item.Unanswered {
					item.UnseenID = row.UnseenID
				}
				covered = true
				break
			}
		}
		if !covered {
			row.Key = row.Suggestion.ID
			if row.Status == "" {
				row.Status = "pending"
			}
			v.Suggestions = append(v.Suggestions, row)
		}
	}
	return v, nil
}

type reviewRequest struct {
	Revision string `json:"revision"`
	Item     string `json:"item"`
	Decision string `json:"decision"`
}

// The setup ID in an account return URL is a navigation hint. Authority
// comes from the current owner, the page's viewer channel, and the exact
// access snapshot rendered to that page. A GET can never consume a prompt.
func (ro *Router) artifactAccessReview(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	id := urlParamID(r, "artifactID")
	ctx := r.Context()
	owner := ownerIDFromCtx(ctx)
	if !ro.mayManageAgentGrants(r) || !ro.fromAppPage(r) ||
		!ro.artifactChannelMatches(r, id, r.Header.Get("X-Jigsmith-State-Channel")) {
		writeError(w, http.StatusForbidden, messages.Text(requestLocale(r), "server.api.navigation.reopenAsViewer"))
		return
	}
	checkOnly := r.Method == http.MethodGet && r.URL.Query().Get("check") == "1"
	load := func() (*accessReview, error) {
		a, err := ro.cfg.Store.GetArtifact(ctx, owner, id)
		if err != nil {
			return nil, err
		}
		if a == nil {
			return nil, store.ErrNotFound
		}
		return ro.browserReview(r, a, checkOnly)
	}
	v, err := load()
	if err == nil && r.Method == http.MethodPut {
		var in reviewRequest
		if !decodeStrictJSON(w, r, &in) {
			return
		}
		if v == nil || v.Setup.ID == "" || in.Revision != v.Revision {
			err = store.ErrSetupConflict
		} else {
			var choice store.SetupChoice
			choice, err = v.choice(in.Item, in.Decision)
			if err == nil {
				err = ro.cfg.Store.ApplyArtifactSetup(ctx, owner, id, v.Setup.ID, choice)
			}
			if err == nil {
				applied := v.Setup.ID
				v, err = load()
				if err == nil && (v == nil || v.Setup.ID != applied) {
					err = store.ErrSetupConflict
				}
			}
		}
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.artifactNotFound"))
	case errors.Is(err, store.ErrSetupConflict):
		writeError(w, http.StatusConflict, messages.Text(requestLocale(r), "server.api.accessReview.changed"))
	case errors.Is(err, errInvalidReview):
		writeError(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.accessReview.invalid"))
	case err != nil:
		serverError(w, r, "load or save artifact access review", err)
	case v == nil || (v.Setup.ID == "" && !v.HasItems()):
		w.WriteHeader(http.StatusNoContent)
	case checkOnly:
		// Catch up after a dropped event stream without sending the review.
		writeJSON(w, http.StatusOK, map[string]any{
			"id": v.Setup.ID, "revision": v.Revision, "suggestions": v.HasSuggestions(),
			"missed": v.MissedSuggestions(),
		})
	default:
		ro.reviewAccounts(ctx, owner, v)
		writeNetworkFragment(w, r, "accessReviewItems", v)
	}
}
