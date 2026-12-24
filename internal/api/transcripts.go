package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// Agent conversations kept with an artifact (av-y7td), read two ways: as JSON
// for a client, and as the two fragments Modify's History panel swaps into
// #history (Exh-xj41). Both are built from the same store reads and the same
// projection (agent.Messages), so what the page shows and what the API returns
// cannot disagree about what was said.
//
// What leaves the server is the projection and never the stored file. The file
// is Pi's: it holds the system prompt, every tool result in full, and the model
// that answered, none of which a person looking back at a conversation needs —
// and on a platform instance the model is deliberately unreported.

type transcriptListResponse struct {
	// HeadSeq is the artifact's current version, which each conversation's
	// version_seq is read against.
	HeadSeq     int                `json:"head_seq"`
	Transcripts []store.Transcript `json:"transcripts"`
}

type transcriptResponse struct {
	store.Transcript
	HeadSeq  int                       `json:"head_seq"`
	Messages []agent.TranscriptMessage `json:"messages"`
}

// listTranscripts returns an artifact's conversations, most recent first, as
// summaries.
func (ro *Router) listTranscripts(w http.ResponseWriter, r *http.Request) {
	ownerID, id := ownerIDFromCtx(r.Context()), urlParamID(r, "artifactID")
	ts, head, err := ro.transcriptList(r, ownerID, id)
	if err != nil {
		serverError(w, r, "list transcripts", err)
		return
	}
	writeJSON(w, http.StatusOK, transcriptListResponse{HeadSeq: head, Transcripts: ts})
}

// getTranscript returns one conversation as what was said in it. Another
// owner's, and one that does not exist, answer alike.
func (ro *Router) getTranscript(w http.ResponseWriter, r *http.Request) {
	ownerID, id := ownerIDFromCtx(r.Context()), urlParamID(r, "artifactID")
	t, head, err := ro.transcript(r, ownerID, id, urlParamID(r, "sessionID"))
	if err != nil {
		serverError(w, r, "get transcript", err)
		return
	}
	if t == nil {
		writeError(w, http.StatusNotFound, messages.Text(requestLocale(r), "server.api.status.conversationNotFound"))
		return
	}
	rows, err := ro.overlayTranscriptAttachments(r.Context(), ownerID, id, t.SessionID, agent.Messages(t))
	if err != nil {
		serverError(w, r, "overlay transcript attachments", err)
		return
	}
	writeJSON(w, http.StatusOK, transcriptResponse{Transcript: *t, HeadSeq: head, Messages: rows})
}

// transcriptList and transcript are the two reads behind both the JSON routes
// and the fragments. Each pairs conversations with the artifact's head version,
// because a conversation's version means nothing without it.
func (ro *Router) transcriptList(r *http.Request, ownerID int64, artifactID string) ([]store.Transcript, int, error) {
	ts, err := ro.cfg.Store.ListTranscripts(r.Context(), ownerID, artifactID)
	if err != nil {
		return nil, 0, err
	}
	head, err := ro.cfg.Store.HeadVersionSeq(r.Context(), ownerID, artifactID)
	return ts, head, err
}

func (ro *Router) transcript(r *http.Request, ownerID int64, artifactID, sessionID string) (*store.Transcript, int, error) {
	t, err := ro.cfg.Store.GetTranscript(r.Context(), ownerID, artifactID, sessionID)
	if err != nil || t == nil {
		return nil, 0, err
	}
	head, err := ro.cfg.Store.HeadVersionSeq(r.Context(), ownerID, artifactID)
	return t, head, err
}

// overlayTranscriptAttachments resolves the ID-only references recorded in a
// stored transcript against the owner's private attachment inventory. It
// returns fresh rows and slices so a caller's snapshot is never mutated. IDs
// missing from the inventory, or tombstoned by removal, remain ordered and
// become unavailable markers rather than exposing another owner's metadata.
func (ro *Router) overlayTranscriptAttachments(ctx context.Context, ownerID int64, artifactID, sessionID string, rows []agent.TranscriptMessage) ([]agent.TranscriptMessage, error) {
	needsOverlay := false
	for _, row := range rows {
		if len(row.Attachments) > 0 {
			needsOverlay = true
			break
		}
	}
	if !needsOverlay {
		return rows, nil
	}
	inventory, err := ro.cfg.Store.ListAttachments(ctx, ownerID, artifactID, sessionID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]store.AttachmentSummary, len(inventory))
	for _, attachment := range inventory {
		byID[attachment.ID] = attachment.Summary()
	}
	out := make([]agent.TranscriptMessage, len(rows))
	copy(out, rows)
	for i := range out {
		if len(out[i].Attachments) == 0 {
			continue
		}
		refs := out[i].Attachments
		resolved := make([]store.AttachmentSummary, len(refs))
		for j, ref := range refs {
			summary, ok := byID[ref.ID]
			if !ok {
				resolved[j] = store.AttachmentSummary{ID: ref.ID, Unavailable: true}
				continue
			}
			if summary.Unavailable {
				resolved[j] = summary
				continue
			}
			resolved[j] = summary
		}
		out[i].Attachments = resolved
	}
	return out, nil
}

// --- The chat page's history pane ---------------------------------------------

// conversationView is one conversation as the history pane words it.
type conversationView struct {
	ArtifactID string
	SessionID  string
	Title      string
	// VersionSeq is the artifact version the conversation was last working
	// against; 0 for one kept before that was recorded.
	VersionSeq int
	// Current says the artifact has not changed since: the conversation's
	// version is the head.
	Current   bool
	Resumable bool
	// When is the last activity in a form a person reads; WhenISO is the same
	// instant for the <time> element.
	When    string
	WhenISO string
}

// untitledConversation stands in for a conversation with no first prompt on
// record, which only a malformed row has.
var untitledConversation = messages.Text(messages.EnglishUS, "server.api.transcripts.untitledConversation")

func newConversationView(t store.Transcript, headSeq int) conversationView {
	title := t.Title
	if title == "" {
		title = untitledConversation
	}
	return conversationView{
		ArtifactID: t.ArtifactID,
		SessionID:  t.SessionID,
		Title:      title,
		VersionSeq: t.VersionSeq,
		Current:    t.VersionSeq != 0 && t.VersionSeq == headSeq,
		Resumable:  t.Resumable,
		When:       messages.Date(messages.EnglishUS, t.UpdatedAt.UTC(), messages.DateTimeUTC),
		WhenISO:    t.UpdatedAt.UTC().Format(time.RFC3339),
	}
}

// agentHistoryData feeds the "agentHistory" partial.
type agentHistoryData struct {
	ArtifactID string
	Items      []conversationView
}

// agentTranscriptData feeds the "agentTranscript" partial: one conversation,
// read-only, with the version it was last working against beside the one the
// artifact is at now — and, when it can be continued, the choice of how.
type agentTranscriptData struct {
	conversationView
	HeadSeq  int
	Messages []agent.TranscriptMessage
	// AgentEnabled says this instance can run an agent at all, which is what
	// continuing a conversation needs and reading one does not.
	AgentEnabled bool
}

// agentHistoryPartial lists the conversations kept with an artifact, newest
// first, for the History panel. Like the other fragments it renders the template
// partial the page would have, owner-scoped through the same store reads as the
// JSON route; an artifact that is not the owner's is the 404 a missing one is.
func (ro *Router) agentHistoryPartial(w http.ResponseWriter, r *http.Request) {
	ownerID, id := ownerIDFromCtx(r.Context()), r.URL.Query().Get("artifact")
	a, err := ro.cfg.Store.GetArtifact(r.Context(), ownerID, id)
	if err != nil {
		fragmentServerError(w, r, "agent history lookup", err)
		return
	}
	if a == nil {
		fragmentNotFound(w, r)
		return
	}
	ts, head, err := ro.transcriptList(r, ownerID, id)
	if err != nil {
		fragmentServerError(w, r, "agent history list", err)
		return
	}
	data := agentHistoryData{ArtifactID: id, Items: make([]conversationView, 0, len(ts))}
	for _, t := range ts {
		data.Items = append(data.Items, newConversationView(t, head))
	}
	ro.writeFragment(w, r, "agentHistory", data)
}

// agentTranscriptPartial shows one stored conversation read-only: the same
// bubbles the live transcript draws, plus the card that decides how it
// continues (agent-conversation.tmpl).
func (ro *Router) agentTranscriptPartial(w http.ResponseWriter, r *http.Request) {
	ownerID := ownerIDFromCtx(r.Context())
	q := r.URL.Query()
	t, head, err := ro.transcript(r, ownerID, q.Get("artifact"), q.Get("session"))
	if err != nil {
		fragmentServerError(w, r, "agent transcript lookup", err)
		return
	}
	if t == nil {
		fragmentNotFound(w, r)
		return
	}
	rows, err := ro.overlayTranscriptAttachments(r.Context(), ownerID, q.Get("artifact"), q.Get("session"), agent.Messages(t))
	if err != nil {
		fragmentServerError(w, r, "overlay transcript attachments", err)
		return
	}
	ro.writeFragment(w, r, "agentTranscript", agentTranscriptData{
		conversationView: newConversationView(*t, head),
		HeadSeq:          head,
		Messages:         rows,
		AgentEnabled:     ro.cfg.Agent != nil,
	})
}

// writeFragment renders a named template partial as a response.
func (ro *Router) writeFragment(w http.ResponseWriter, r *http.Request, name string, data any) {
	fragment, err := renderPage(requestLocale(r), name, data)
	if err != nil {
		fragmentServerError(w, r, name+" render", err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprint(w, fragment)
}
