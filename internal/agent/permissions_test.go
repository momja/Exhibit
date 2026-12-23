package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/require"
)

func permissionDialog(t *testing.T, id string, req PermissionRequest) []byte {
	t.Helper()
	payload, err := json.Marshal(struct {
		PermissionRequest
		ToolCallID string `json:"toolCallId"`
	}{req, "tool-" + id})
	require.NoError(t, err)
	line, err := json.Marshal(map[string]string{"type": "extension_ui_request", "id": id, "method": "input",
		"title": permissionDialogTitle, "placeholder": string(payload)})
	require.NoError(t, err)
	return line
}

func TestPermissionDialogOnlyInBrowserModify(t *testing.T) {
	s, input := newQuestionSession(t)
	s.expireInteractions("")
	r := agentscope.NewRegistry()
	req := PermissionRequest{Kind: "clipboard", Reason: "Copy the list.", SourceRevision: store.ContentRevision("a"), Version: 1}
	for i, scope := range []agentscope.Scope{
		{}, {ArtifactID: "a", DeviceID: "phone"},
		{ArtifactID: "a", Document: agentscope.Home},
		{ArtifactID: "a", Document: agentscope.Gallery},
		{ArtifactID: "a", Document: agentscope.ThemeSource},
	} {
		g, err := r.IssueSession(1, scope.ArtifactID, "session", scope.Document, scope.DeviceID)
		require.NoError(t, err)
		s.grant = g
		id := fmt.Sprintf("forbidden-%d", i)
		s.handleLine(permissionDialog(t, id, req))
		_, ok := s.Interaction(id)
		require.False(t, ok)
		require.Contains(t, input.String(), id)
	}
	g, err := r.Issue(1, "a", "session")
	require.NoError(t, err)
	s.grant = g
	input.Reset()
	s.handleLine(permissionDialog(t, "first", req))
	require.Empty(t, input.String())
	current, ok := s.Interaction("first")
	require.True(t, ok)
	require.True(t, current.Pending())
	require.Equal(t, req, current.Permission)
	raw, err := json.Marshal(current)
	require.NoError(t, err)
	require.NotContains(t, string(raw), req.Reason)
	require.NotContains(t, string(raw), req.SourceRevision)
	require.NotContains(t, string(s.backlog[len(s.backlog)-1].Data), req.Reason)

	req.Reason = "Try again."
	s.handleLine(permissionDialog(t, "parallel", req))
	_, ok = s.Interaction("parallel")
	require.False(t, ok)
	require.ErrorIs(t, s.AnswerQuestions("first", QuestionResponse{Message: "yes"}), ErrQuestionExpired)
	require.NoError(t, s.ResolveInteraction(t.Context(), "first", 1, InteractionPermission, func(context.Context, Interaction) (InteractionCompletion, error) {
		return PermissionDeclined(), nil
	}))
	require.Contains(t, input.String(), `\"status\":\"declined\"`)
	s.handleLine(permissionDialog(t, "retry", req))
	_, ok = s.Interaction("retry")
	require.False(t, ok)
	// Two different sites are independent owner decisions.
	for _, site := range []string{"https://one.example", "https://two.example"} {
		req.Kind, req.Origin = "site", site
		s.handleLine(permissionDialog(t, site, req))
		_, ok = s.Interaction(site)
		require.True(t, ok)
	}
}

func TestPermissionDialogRejectsAmbiguousRequests(t *testing.T) {
	s, input := newQuestionSession(t)
	s.expireInteractions("")
	g, err := agentscope.NewRegistry().Issue(1, "a", "session")
	require.NoError(t, err)
	s.grant = g
	good := PermissionRequest{Kind: "site", Origin: "https://api.example.com", Reason: "Load recipes.", Version: 1, SourceRevision: store.ContentRevision("a")}
	reject := func(req PermissionRequest) {
		t.Helper()
		input.Reset()
		s.handleLine(permissionDialog(t, "unsafe", req))
		_, ok := s.Interaction("unsafe")
		require.False(t, ok)
		require.Contains(t, input.String(), `"cancelled":true`)
		require.NotContains(t, input.String(), "private-value")
	}
	for _, origin := range []string{"", "https://*.example", "https://bad.example/private-value", "https://site.example?private-value", "http://bad.example", "https://USER:private-value@example.test", "https://EXAMPLE.org:443", "https://" + strings.Repeat("z", 340)} {
		req := good
		req.Origin = origin
		reject(req)
	}
	for _, reason := range []string{" ", "<i>click here</i>", "https://example.com", "Bearer private-value", "secret=private-value", "Basic eDp5", "x\u202Ey", strings.Repeat("a", 241)} {
		req := good
		req.Reason = reason
		reject(req)
	}
	req := good
	req.Kind = "ai"
	reject(req)
	req.Origin = ""
	req.Version = 0
	reject(req)
	req.Version = 1
	req.SourceRevision = strings.Repeat("g", 64)
	reject(req)
	for _, kind := range []string{"network_unrestricted", "agent_state_private", "inference", "owner_id", "grant", "share_state_mode", "*"} {
		require.False(t, ValidPermission(kind, ""))
	}
	for _, column := range store.ApprovalColumns {
		kind := strings.TrimSuffix(column, "_approved")
		if kind == "inference" {
			kind = "ai"
		}
		require.True(t, ValidPermission(kind, ""), "missing owner decision %s", column)
	}
}

func TestPermissionPromptScope(t *testing.T) {
	for _, opts := range []CreateOpts{{}, {ArtifactID: "a", MobileDeviceID: "phone"}, {ArtifactID: "a", WidgetOnly: true},
		{ArtifactID: "a", HomeOnly: true}, {ArtifactID: "a", ThemeUpdate: true}} {
		require.NotContains(t, buildSystemPrompt("", nil, opts), "request_permission")
	}
	require.Contains(t, buildSystemPrompt("custom", nil, CreateOpts{ArtifactID: "a"}), "request_permission")
}

func TestPermissionPageIsBoundedAndLocalToTheSession(t *testing.T) {
	var s, other Session
	first := s.NextPermissionPage("http://omitted.example")
	_, ok := other.PermissionPage(first)
	require.False(t, ok)
	for i := 1; i < len(s.permissionPages.keys); i++ {
		s.NextPermissionPage(fmt.Sprintf("https://site%d.example", i))
	}
	got, ok := s.PermissionPage(first)
	require.True(t, ok)
	require.Equal(t, "http://omitted.example", got)
	last := s.NextPermissionPage("https://last.example")
	_, ok = s.PermissionPage(first)
	require.False(t, ok)
	got, ok = s.PermissionPage(last)
	require.True(t, ok)
	require.Equal(t, "https://last.example", got)
}
