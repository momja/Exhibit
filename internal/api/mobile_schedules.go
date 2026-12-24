package api

import (
	"net/http"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// The app may inspect and stop the current viewer's own jobs. It has no
// relay authority. Leave configuring sources and making requests on the
// existing human-only web surface, including when the relay is disabled.
type mobileSchedule struct {
	ID          string `json:"id"`
	Key         string `json:"key"`
	Interval    int64  `json:"interval"`
	LastAttempt int64  `json:"last_attempt"`
	LastSuccess int64  `json:"last_success"`
	Failed      bool   `json:"failed"`
	Enabled     bool   `json:"enabled"`
}

func (ro *Router) mobileSchedules(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	viewer, id := ownerIDFromCtx(ctx), urlParamID(r, "artifactID")
	w.Header().Set("Cache-Control", "private, no-store")
	a, err := ro.cfg.Store.GetArtifactReadableBy(ctx, store.ViewerID(viewer), id)
	if err != nil {
		mobileError(w, r, err)
		return
	}
	if a == nil {
		mobileError(w, r, store.ErrNotFound)
		return
	}
	s, ok := ro.relayStore()
	if !ok {
		writeError(w, 404, messages.Text(requestLocale(r), "server.api.mobileschedules.unavailable"))
		return
	}
	if r.Method == http.MethodDelete {
		if err := s.DeleteRelaySchedule(ctx, viewer, id, urlParamID(r, "scheduleID")); err != nil {
			mobileError(w, r, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	rows, err := s.ListRelaySchedules(ctx, viewer, id)
	if err != nil {
		mobileError(w, r, err)
		return
	}
	result := make([]mobileSchedule, 0, len(rows))
	for _, job := range rows {
		result = append(result, mobileSchedule{
			ID: job.ID, Key: job.StateKey, Interval: job.IntervalSeconds, LastAttempt: job.LastRunAt,
			LastSuccess: job.LastSuccessAt,
			Failed:      job.LastError != "", Enabled: job.Enabled && ro.cfg.Relay.Enabled && ro.cfg.Relay.SchedulesEnabled,
		})
	}
	writeJSON(w, 200, map[string]any{"schedules": result})
}
