package api

import (
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

const connectionArtifactPageSize = 10

type connectionArtifactResults struct {
	ConnectionID string
	ViewerID     int64
	Artifacts    []*store.SharedArtifact
	Query        string
	Offset       int
	NextURL      string
	NextOffset   int
}

func (ro *Router) connectionArtifactsPartial(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	params := r.URL.Query()
	view := connectionArtifactResults{
		ConnectionID: params.Get("connection"),
		ViewerID:     ownerIDFromCtx(r.Context()),
		Query:        strings.TrimSpace(params.Get("q")),
	}
	if !ro.cfg.Relay.Enabled || ro.cfg.Connections == nil || view.ConnectionID == "" {
		writeFragmentMessage(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.connectionArtifacts.accountUnavailable"))
		return
	}
	active, err := ro.cfg.Connections.HasActiveConnection(r.Context(), view.ViewerID, view.ConnectionID)
	if err != nil {
		fragmentServerError(w, r, "connection lookup", err)
		return
	}
	if !active {
		writeFragmentMessage(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.connectionArtifacts.accountUnavailable"))
		return
	}
	if raw := params.Get("offset"); raw != "" {
		view.Offset, err = strconv.Atoi(raw)
		if err != nil || view.Offset < 0 || view.Offset > math.MaxInt-connectionArtifactPageSize {
			writeFragmentMessage(w, http.StatusBadRequest, messages.Text(requestLocale(r), "server.api.connectionArtifacts.invalidPage"))
			return
		}
	}
	view.Artifacts, err = ro.cfg.Store.SearchArtifactsReadableBy(r.Context(), store.ViewerID(view.ViewerID), view.Query, connectionArtifactPageSize+1, view.Offset)
	if err != nil {
		fragmentServerError(w, r, "connection artifact search", err)
		return
	}
	if len(view.Artifacts) > connectionArtifactPageSize {
		view.Artifacts = view.Artifacts[:connectionArtifactPageSize]
		view.NextOffset = view.Offset + connectionArtifactPageSize
		view.NextURL = "/partials/connection-artifacts?" + url.Values{
			"connection": {view.ConnectionID},
			"q":          {view.Query},
			"offset":     {strconv.Itoa(view.NextOffset)},
		}.Encode()
	}
	ro.writeFragment(w, r, "connectionArtifactResults", view)
}
