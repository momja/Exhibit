package agent

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"github.com/momja/Jigsmith/internal/origin"
	"github.com/momja/Jigsmith/internal/store"
)

const permissionDialogTitle = "jigsmith:permission:v1"

var ErrPermissionPending = errors.New("an artifact permission is waiting for review")

// PermissionRequest is an immutable suggestion, never a patch. Only the
// browser's separate action can apply it to the session's own artifact.
type PermissionRequest struct {
	Kind           string `json:"permission"`
	Origin         string `json:"origin"`
	Reason         string `json:"reason"`
	SourceRevision string `json:"sourceRevision"`
	Version        int    `json:"version"`
	ReviewOnly     bool   `json:"reviewOnly,omitempty"`
}

// ValidPermission accepts only the exact targets the permission card can
// explain to the owner. Broader settings have dedicated review surfaces.
func ValidPermission(kind, site string) bool {
	switch kind {
	case "downloads", "clipboard", "links", "camera", "microphone", "geolocation", "ai", "relay":
		return site == ""
	case "connections", "schedules", "sharing", "actions":
		// Navigation only. A reply can never grant these permissions.
		return site == ""
	case "site":
		n, err := origin.NormalizeOrigin(site)
		return len(site) <= store.MaxPermissionOriginBytes && err == nil && n == site
	}
	return false
}

func (s *Session) receivePermission(line []byte) bool {
	var dialog struct{ Type, ID, Method, Title, Placeholder string }
	if json.Unmarshal(line, &dialog) != nil || dialog.Type != "extension_ui_request" || dialog.Method != "input" || dialog.Title != permissionDialogTitle {
		return false
	}
	var req struct {
		PermissionRequest
		ToolCallID string `json:"toolCallId"`
	}
	if len(dialog.Placeholder) > 4096 || json.Unmarshal([]byte(dialog.Placeholder), &req) != nil {
		s.sendQuestionCancellation(dialog.ID)
		return true
	}
	req.Reason = strings.TrimSpace(req.Reason)
	_, err := hex.DecodeString(req.SourceRevision)
	if s.grant == nil || !s.grant.Scope().Modify || dialog.ID == "" || req.ToolCallID == "" ||
		req.Version < 1 || len(req.SourceRevision) != 64 || err != nil ||
		!ValidPermission(req.Kind, req.Origin) || !ValidAccessReason(req.Reason, 240) ||
		!s.addInteraction(Interaction{ID: dialog.ID, ToolCallID: req.ToolCallID, Kind: InteractionPermission,
			Blocking: true, Permission: req.PermissionRequest}) {
		s.sendQuestionCancellation(dialog.ID)
	}
	return true
}

// A page can end on a destination the scanner found but Jigsmith cannot
// approve. Keep the seek key here, never in a tool result or a request URL.
// Recent continuations can be retried without retaining an entire inventory.
type permissionPages struct {
	last uint64
	keys [8]string
}

func (s *Session) NextPermissionPage(after string) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := &s.permissionPages
	p.last++
	p.keys[p.last%uint64(len(p.keys))] = after
	return p.last
}

func (s *Session) PermissionPage(page uint64) (string, bool) {
	if page == 0 {
		return "", true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := &s.permissionPages
	if page > p.last || p.last-page >= uint64(len(p.keys)) {
		return "", false
	}
	return p.keys[page%uint64(len(p.keys))], true
}

// HasAgentActions remembers only whether this immutable source offers a
// Modify checkbox. Paging through sites or refreshing a permission card
// should not reread the whole document. Never cache the owner's decision.
func (s *Session) HasAgentActions(source string, read func() (bool, error)) (bool, error) {
	s.mu.Lock()
	if source != "" && s.agentActionsSource == source {
		has := s.hasAgentActions
		s.mu.Unlock()
		return has, nil
	}
	s.mu.Unlock()

	has, err := read()
	if err == nil {
		s.mu.Lock()
		s.agentActionsSource, s.hasAgentActions = source, has
		s.mu.Unlock()
	}
	return has, err
}

// Called under mu. A parallel tool call or a change of wording cannot turn
// one request into two or reopen a decision the owner declined.
func (s *Session) permissionAlreadyAsked(request PermissionRequest) bool {
	for _, existing := range s.interactions {
		if existing.Kind == InteractionPermission && existing.Permission.Kind == request.Kind &&
			existing.Permission.Origin == request.Origin && existing.State != InteractionExpired {
			return true
		}
	}
	return false
}

// A handoff to another owner control does not imply approval. Neither
// navigation nor continuing the conversation asserts that anything changed.
func PermissionDeclined() InteractionCompletion {
	return InteractionCompletion{kind: InteractionPermission, state: InteractionCancelled, value: `{"status":"declined"}`}
}

func PermissionReviewed() InteractionCompletion {
	return InteractionCompletion{kind: InteractionPermission, state: InteractionCompleted, value: `{"status":"reviewed"}`}
}

// PermissionSaved is used only after commit. Reconciliation reads the
// current decision in case the owner has since withdrawn it.
func PermissionSaved(approved bool) InteractionCompletion {
	result := InteractionCompletion{kind: InteractionPermission, committed: true, state: InteractionCompleted, value: `{"status":"approved"}`}
	if !approved {
		result.state, result.value = InteractionCancelled, `{"status":"withdrawn"}`
	}
	return result
}
