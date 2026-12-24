package agent

import (
	"bytes"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGuardrailFromEnv(t *testing.T) {
	set := func(provider, model, key string) {
		t.Setenv("GUARDRAIL_PROVIDER", provider)
		t.Setenv("GUARDRAIL_MODEL", model)
		t.Setenv("GUARDRAIL_API_KEY", key)
	}

	t.Run("unset is no guardrail", func(t *testing.T) {
		set("", "", "  ")
		g, err := GuardrailFromEnv()
		require.NoError(t, err)
		assert.Nil(t, g)
	})

	t.Run("all three set", func(t *testing.T) {
		set(" typesafe ", "jev-latest", "k")
		g, err := GuardrailFromEnv()
		require.NoError(t, err)
		assert.Equal(t, &Guardrail{Provider: "typesafe", Model: "jev-latest", APIKey: "k"}, g)
	})

	t.Run("partly set names what is missing", func(t *testing.T) {
		set("typesafe", "", "")
		_, err := GuardrailFromEnv()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "GUARDRAIL_MODEL")
		assert.Contains(t, err.Error(), "GUARDRAIL_API_KEY")
		assert.NotContains(t, err.Error(), "GUARDRAIL_PROVIDER")
	})
}

func TestGuardSignalOf(t *testing.T) {
	verb, detail, ok := guardSignalOf([]byte(`{"type":"extension_ui_request","id":"1","method":"notify","message":"exhibit_guard:blocked p(violates)=0.910","notifyType":"warning"}`))
	assert.True(t, ok)
	assert.Equal(t, "blocked", verb)
	assert.Equal(t, "p(violates)=0.910", detail)

	verb, detail, ok = guardSignalOf([]byte(`{"type":"extension_ui_request","method":"notify","message":"exhibit_guard:usage {\"model\":\"m\"}"}`))
	assert.True(t, ok)
	assert.Equal(t, "usage", verb)
	assert.Equal(t, `{"model":"m"}`, detail)

	for _, line := range []string{
		`{"type":"extension_ui_request","method":"notify","message":"something else"}`,
		`{"type":"extension_ui_request","method":"setStatus","message":"exhibit_guard:blocked"}`,
		`{"type":"message_update","message":"exhibit_guard:blocked"}`,
		`not json`,
	} {
		_, _, ok := guardSignalOf([]byte(line))
		assert.False(t, ok, line)
	}
}

// Only a block or an error is a refusal. A usage report arrives after every
// screen, allowed ones included, and must neither mark the prompt blocked nor
// reach the browser — but it is the meter's input (av-2yws): one guardrail
// row per screen, tagged as operator spend.
func TestGuardUsageSignalIsMeteredNotABlock(t *testing.T) {
	s, db := newMeteringSession(t, false)
	s.handleGuardSignal("usage", `{"provider":"p","model":"m","usage":{"input":10,"output":2,"cost":{"total":0.001}}}`)
	assert.False(t, s.guardBlocked)
	assert.Empty(t, s.backlog)

	assert.Equal(t, int64(0), sessionTotals(t, db, s).CostMicros,
		"screening is not one conversation's spend — the session ceiling never sees it")
	instance, err := db.InstanceAgentSpend(context.Background(), time.Time{})
	require.NoError(t, err)
	assert.Equal(t, int64(1_000), instance.CostMicros,
		"operator money whatever key the session runs on — here a BYO one")
	assert.Equal(t, int64(0), ownerTotals(t, db).CostMicros, "and never the owner's budget")

	s.handleGuardSignal("blocked", "p(violates)=0.99")
	assert.True(t, s.guardBlocked)
	require.Len(t, s.backlog, 1)
	assert.Contains(t, string(s.backlog[0].Data), "exhibit_guard_blocked")
}

// A refusal signal names its admission so a late refusal from a stopped screen
// can never mark the next prompt blocked or discard its staged files.
func TestGuardRefusalForSupersededAdmissionLeavesNextPendingAlone(t *testing.T) {
	s := newAttachmentSession(t)
	oldSet, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{
		{ID: "old", Name: "old.txt", MimeType: "text/plain", Data: []byte("old")},
	}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(oldSet, nil))
	s.attachmentMu.Lock()
	require.Equal(t, oldSet, s.cancelUnacceptedPendingAttachmentsLocked())
	s.attachmentMu.Unlock()
	s.removeStagedFiles(oldSet.entries)

	nextSet, err := s.stageAttachments(AttachmentAdmission{Attachments: []ResolvedAttachment{
		{ID: "next", Name: "next.txt", MimeType: "text/plain", Data: []byte("next")},
	}})
	require.NoError(t, err)
	require.NoError(t, s.armPendingAttachments(nextSet, nil))
	nextFiles := attachmentFiles(t, s)
	require.Len(t, nextFiles, 1)

	s.handleGuardSignal("blocked", "p(violates)=0.99 admission="+oldSet.ref)
	assert.False(t, s.PromptBlockedByGuardrail(), "a superseded refusal must not block the next prompt")
	assert.Empty(t, s.backlog, "a superseded refusal is not surfaced to the page")
	s.attachmentMu.Lock()
	pending := s.pendingAttachment
	s.attachmentMu.Unlock()
	require.NotNil(t, pending)
	assert.Equal(t, nextSet.ref, pending.staged.ref)
	assert.Equal(t, nextFiles, attachmentFiles(t, s), "the next admission keeps its staged files")
	assert.Equal(t, nextSet.ref, readAttachmentManifest(t, s).Pending.Ref)

	s.handleGuardSignal("error", "screen failed admission="+nextSet.ref)
	assert.True(t, s.PromptBlockedByGuardrail(), "the refusal naming the live admission still applies")
	s.attachmentMu.Lock()
	assert.Nil(t, s.pendingAttachment)
	s.attachmentMu.Unlock()
	assert.Nil(t, readAttachmentManifest(t, s).Pending)
	assert.Empty(t, attachmentFiles(t, s))
	require.Len(t, s.backlog, 1)
	assert.Contains(t, string(s.backlog[0].Data), `"exhibit_guard_blocked"`)
}

// A prompt carries the user's own words and nothing else — stored content
// reaches the model only as tool results (av-5s7g) — so the screen is told to
// cut nothing: what it judges is the whole message.
func TestGuardrailEnvNamesNoDataFence(t *testing.T) {
	g := &Guardrail{Provider: "p", Model: "m", APIKey: "k"}
	env := g.env()
	assert.Contains(t, env, "EXHIBIT_GUARD_PROVIDER=p")
	assert.Contains(t, env, "EXHIBIT_GUARD_MODEL=m")
	assert.Contains(t, env, "EXHIBIT_GUARD_API_KEY=k")
	for _, kv := range env {
		assert.NotContains(t, kv, "EXHIBIT_GUARD_DATA_FENCE")
	}
}

// Guard screens attachment content, so model replies or provider errors that
// echo it must never reach operator logs.
func TestGuardDiagnosticsKeepFixedCategoriesWithoutPrivateContent(t *testing.T) {
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(previous)

	s := newDetachedSession(t, "")
	const marker = "PRIVATE_ATTACHMENT_MARKER_7f3a"
	s.handleGuardSignal("error", marker)
	s.handleGuardSignal("blocked", marker)
	s.handleGuardSignal("blocked", "p(violates)=0.123")
	s.handleGuardSignal("usage", `{"provider":"p","model":"m","usage":`+marker+`}`)
	assert.NotContains(t, logged.String(), marker)
	assert.Contains(t, logged.String(), "screen failed")
	assert.Contains(t, logged.String(), "p(violates)=0.123")
}
