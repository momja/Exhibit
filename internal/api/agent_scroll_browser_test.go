package api

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

// Reload into a settled session long enough to overflow, then send from
// partway up the transcript. Only the Pi subprocess is scripted.
func TestAgentConversationScrollBrowser(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	r := newTestRouter(t)
	enablePlatformMode(r)
	id := createArtifact(t, r, map[string]any{"title": "Reading list", "body": "<html><body>Reading list</body></html>"})
	root := t.TempDir()
	script := filepath.Join(root, "pi")
	require.NoError(t, os.WriteFile(script, []byte(`#!/bin/sh
echo '{"type":"agent_start"}'
echo '{"type":"message_end","message":{"role":"user","content":"Update the reading list"}}'
for i in 1 2 3 4 5 6 7 8 9 10; do
	echo '{"type":"tool_execution_start","toolName":"edit_artifact","toolCallId":"edit-'$i'"}'
	echo '{"type":"tool_execution_end","toolName":"edit_artifact","toolCallId":"edit-'$i'","result":{"details":{"jigsmith":"artifact_saved","action":"updated"}}}'
done
echo '{"type":"message_update","assistantMessageEvent":{"type":"text_end","content":"Update complete"}}'
echo '{"type":"agent_settled"}'
while IFS= read -r line; do
	id=$(printf '%s\n' "$line" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
	printf '{"type":"response","id":"%s","success":true}\n' "$id"
	case "$line" in
		*hello*)
			echo '{"type":"agent_start"}'
			echo '{"type":"message_end","message":{"role":"user","content":"hello"}}'
			echo '{"type":"message_update","assistantMessageEvent":{"type":"text_end","content":"Hello again"}}'
			echo '{"type":"agent_settled"}'
			;;
	esac
done
`), 0700))
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: script, WorkRoot: root, Credentials: creds}, r.cfg.Store)
	require.NoError(t, err)
	r.cfg.Agent, r.cfg.AgentCredentials = mgr, creds
	session, err := mgr.Create(context.Background(), agent.CreateOpts{OwnerID: defaultOwnerID, ArtifactID: id, Provider: "anthropic", APIKey: "test"})
	require.NoError(t, err)
	defer mgr.Close(defaultOwnerID, session.ID)
	events, unsubscribe, _ := session.Subscribe()
	settles(t, events, 1)
	unsubscribe()

	server := httptest.NewServer(r)
	defer server.Close()
	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		require.NoError(t, chromedp.Do(ctx, actions...))
	}
	run(chromedp.EmulateViewport(1260, 800), chromedp.Navigate(server.URL+"/artifacts/"+id+"?saved_session="+session.ID))
	const atEnd = `(() => {
		const area = document.querySelector('.modify-transcript');
		return area.scrollTop > 0 && area.scrollHeight - area.clientHeight - area.scrollTop <= 1;
	})()`
	run(chromedp.Poll[chromedp.Void](`document.querySelector('#messages').innerText.includes('Update complete')`),
		chromedp.Poll[chromedp.Void](atEnd))

	// Wheel over the messages, not the outer gutter. Setting scrollTop directly
	// would miss an inner overflow container swallowing the gesture.
	run(chromedp.MouseEvent(input.DispatchMouseEventTypeMouseWheel, 630, 400, func(p *input.DispatchMouseEventParams) {
		p.DeltaX = 1 // CDP requires both deltas and omits zero values.
		p.DeltaY = -300
	}), chromedp.Poll[chromedp.Void](`document.querySelector('#messages').lastElementChild.getBoundingClientRect().top > innerHeight`))

	run(chromedp.SendKeys(chromedp.CSS("#modify-reply-text"), "hello"), chromedp.KeyEvent(kb.Enter),
		chromedp.Poll[chromedp.Void](`document.querySelector('#messages').innerText.includes('Hello again')`),
		chromedp.Poll[chromedp.Void](atEnd))
	rows, err := chromedp.Run(ctx, chromedp.Evaluate[[]string](`[...document.querySelectorAll('#messages > *')]
		.filter(row => ['hello', 'Hello again'].includes(row.innerText.trim()))
		.map(row => {
			const rect = row.getBoundingClientRect();
			return rect.top >= 0 && rect.bottom <= document.querySelector('#modify-reply').getBoundingClientRect().top
				? row.innerText.trim() : 'off screen';
		})`))
	require.NoError(t, err)
	require.Equal(t, []string{"hello", "Hello again"}, rows)
}
