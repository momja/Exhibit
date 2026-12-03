package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Exhibit/internal/agent"
	"github.com/momja/Exhibit/internal/agentscope"
	"github.com/momja/Exhibit/internal/chromium"
	"github.com/momja/Exhibit/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

// Drive the real attachment routes, replay buffer, renderer and page script.
// The scripted Pi sidecar lets us trim exactly two records, leaving part of
// the settled reply in the buffer while the next reply is still streaming.
func TestLiveAgentAttachmentPreservesTrimmedHistory(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	r := newTestRouter(t)
	enablePlatformMode(r)
	id := createArtifact(t, r, map[string]any{"title": "Live history", "body": "<html><body>Live history</body></html>"})

	const settled = `{"type":"session","version":3,"id":"history","cwd":"/"}
{"type":"message","message":{"role":"user","content":"Settled prompt"}}
{"type":"message","message":{"role":"assistant","content":[{"type":"text","text":"Settled reply"}]}}
`
	// Simulate Pi appending the next user message before Go handles the
	// settle. A read-to-EOF here would duplicate that user on attachment.
	const ahead = `{"type":"message","message":{"role":"user","content":"In-flight prompt"}}
`
	root := t.TempDir()
	script := filepath.Join(root, "pi")
	require.NoError(t, os.WriteFile(script, []byte(fmt.Sprintf(`#!/bin/sh
cat > "$4" <<'TRANSCRIPT'
%s%sTRANSCRIPT
cat <<'EVENTS'
{"type":"agent_start"}
{"type":"message_end","message":{"role":"user","content":"Settled prompt"}}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Settled reply"}}
{"type":"message_update","assistantMessageEvent":{"type":"text_end","content":"Settled reply"}}
{"type":"extension_ui_request","method":"notify","message":"exhibit_transcript_size:%d"}
{"type":"agent_settled"}
EVENTS
awk 'BEGIN { for (i=0; i<4089; i++) print "{\"type\":\"queue_update\"}" }'
cat <<'EVENTS'
{"type":"agent_start"}
{"type":"message_end","message":{"role":"user","content":"In-flight prompt"}}
{"type":"message_start","message":{"role":"assistant"}}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"**In-flight reply**"}}
EVENTS
exec cat >/dev/null
`, settled, ahead, len(settled))), 0700))
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: script, WorkRoot: root, Credentials: creds}, r.cfg.Store)
	require.NoError(t, err)
	r.cfg.Agent, r.cfg.AgentCredentials = mgr, creds
	session, err := mgr.Create(context.Background(), agent.CreateOpts{
		OwnerID: defaultOwnerID, ArtifactID: id, Provider: "anthropic", APIKey: "test",
	})
	require.NoError(t, err)
	t.Cleanup(func() { mgr.Close(defaultOwnerID, session.ID) })
	require.Eventually(t, func() bool {
		_, unsubscribe, oldest := session.Subscribe()
		unsubscribe()
		return oldest == 3 && session.AttachmentSnapshot().Since == 5
	}, 3*time.Second, 10*time.Millisecond, "the settled prefix must be available after replay trims")
	transcript, err := r.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, id, session.ID)
	require.NoError(t, err)
	require.Equal(t, settled, transcript.SessionFile, "the next user's message is beyond the settled boundary")

	server := httptest.NewServer(r)
	defer server.Close()
	for _, entry := range []string{"Activity", "History"} {
		t.Run(entry, func(t *testing.T) {
			ctx, cancel, err := browser.Tab(context.Background())
			require.NoError(t, err)
			defer cancel()
			ctx, cancel = context.WithTimeout(ctx, 15*time.Second)
			defer cancel()
			url := server.URL + "/agent?artifact=" + id
			if entry == "Activity" {
				url += "&live=" + session.ID
			} else {
				url += "&conversation=" + session.ID
			}
			require.NoError(t, chromedp.Do(ctx, chromedp.EmulateViewport(390, 844), chromedp.Navigate(url)))
			if entry == "History" {
				require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`typeof window.send === "function"`),
					chromedp.Click(chromedp.CSS(`[data-resume]`))))
			}
			require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`document.querySelector("#messages strong")?.textContent === "In-flight reply"`)))
			rows, err := chromedp.Run(ctx, chromedp.Evaluate[[]string](`[...document.querySelectorAll("#messages > *")].map(row =>
				(row.querySelector("[data-message-source]")?.dataset.messageSource ?? row.textContent).trim())`))
			require.NoError(t, err)
			require.Equal(t, []string{"Settled prompt", "Settled reply", "In-flight prompt", "**In-flight reply**"}, rows)
			if dir := os.Getenv("AGENT_ATTACHMENT_SCREENSHOT_DIR"); dir != "" {
				shot, err := chromedp.Run(ctx, chromedp.Screenshot(chromedp.CSS(`body`)))
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(filepath.Join(dir, "trimmed-"+strings.ToLower(entry)+".png"), shot, 0644))
			}
		})
	}
}
