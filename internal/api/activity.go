package api

import (
	"net/http"
	"net/url"
	"sort"
	"time"

	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

var activityGallery = galleryDefinition{
	ID: "activity-gallery", Title: messages.Text(messages.EnglishUS, "server.api.activity.title"), PagePath: "/activity", FragmentPath: "/partials/gallery-grid/activity",
	NoFilters: true, HideSearch: true, Activity: true,
}

type activityFeed struct{ Running, Items []activityItem }
type activityItem struct {
	Title, Description, Label, Icon, URL, When, WhenISO string
	Version                                             int
	Conversation                                        bool
}

func (ro *Router) loadActivity(r *http.Request, grid galleryGridData, offset int) (galleryGridData, error) {
	grid.Activity = &activityFeed{}
	grid.Parameters = url.Values{}
	owner := ownerIDFromCtx(r.Context())
	if offset == 0 && ro.cfg.Agent != nil {
		running := ro.cfg.Agent.RunningSessions(owner)
		sort.Slice(running, func(i, j int) bool {
			if running[i].UpdatedAt.Equal(running[j].UpdatedAt) {
				return running[i].ID < running[j].ID
			}
			return running[i].UpdatedAt.After(running[j].UpdatedAt)
		})
		for _, session := range running {
			// A run with no artifact yet has no page to link to (Exh-xj41):
			// Activity lists destinations, and "somewhere in progress" is not
			// one. It appears as soon as the first turn creates or adopts an
			// artifact.
			if session.ArtifactID == "" {
				continue
			}
			a, err := ro.cfg.Store.GetArtifact(r.Context(), owner, session.ArtifactID)
			if err != nil {
				return grid, err
			}
			if a == nil {
				continue
			}
			item := activityItem{Title: a.Title, Description: session.Title, Label: messages.Text(requestLocale(r), "server.api.activity.agentRunning"), Icon: "ph-robot", Version: a.VersionSeq, URL: artifactConversationURL(session.ArtifactID, session.ID, true), Conversation: true}
			// The native app's run is the app's (Exh-uf6a): a browser cannot
			// attach to it, so the item leads to the artifact.
			if session.NativeApp {
				item.URL, item.Conversation = "/artifacts/"+session.ArtifactID, false
			}
			grid.Activity.Running = append(grid.Activity.Running, item)
		}
	}
	records, err := ro.cfg.Store.ListArtifactActivity(r.Context(), owner, galleryPageSize+1, offset)
	if err != nil {
		return grid, err
	}
	if len(records) > galleryPageSize {
		records = records[:galleryPageSize]
		grid.NextURL = grid.url(activityGallery.FragmentPath, offset+galleryPageSize)
	}
	for _, record := range records {
		item := activityItem{Title: record.Title, Description: record.Message, Label: versionOriginLabel(requestLocale(r), record.Origin), Icon: "ph-pencil-simple", Version: record.Seq, URL: "/artifacts/" + record.ArtifactID + "/edit#versions-panel", When: messages.Date(requestLocale(r), record.CreatedAt.UTC(), messages.DateTimeUTC), WhenISO: record.CreatedAt.UTC().Format(time.RFC3339)}
		if record.Origin == store.VersionAgent {
			item.Label, item.Icon = messages.Text(requestLocale(r), "server.api.activity.agentChange"), "ph-robot"
		}
		if record.Origin == store.VersionInitial {
			item.Icon = "ph-plus-circle"
		}
		if record.HasConversation {
			item.URL, item.Conversation = artifactConversationURL(record.ArtifactID, record.SessionID, false), true
		} else if ro.cfg.Agent != nil && record.SessionID != "" {
			if session := ro.cfg.Agent.Get(owner, record.SessionID); session != nil && session.ArtifactID() == record.ArtifactID && !session.OnAnyDevice() {
				item.URL, item.Conversation = artifactConversationURL(record.ArtifactID, record.SessionID, true), true
			}
		}
		grid.Activity.Items = append(grid.Activity.Items, item)
	}
	return grid, nil
}
