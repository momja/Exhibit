package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/agentscope"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

// The two moments a settled turn can land relative to a page's attachment.
const (
	settledBeforeTicket = "settled-before-ticket"
	settledBeforeStream = "settled-before-stream"
)

// Drive the real attachment routes, replay buffer, renderer and page script,
// for each attachment entry point and both timings of the settlement.
//
// The page asks the server twice — once for a ticket with the transcript prefix
// it should install, once for the stream that resumes after it — and a turn can
// settle between them. settledBeforeTicket is the ordinary trim: the ticket
// already carries the settled rows. settledBeforeStream holds the settlement
// back until the stream request arrives, so the page installs a prefix that is
// stale by the time the stream opens; the stream must then hand it the
// settlement it can no longer replay. Both timings must leave the same
// transcript on screen, with one copy of every row and the tool chip completed
// by the record that finished it.
func TestLiveAgentAttachmentPreservesTrimmedHistory(t *testing.T) {
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	for _, timing := range []string{settledBeforeTicket, settledBeforeStream} {
		for _, entry := range []string{"Activity", "History", "Reload"} {
			t.Run(timing+"/"+entry, func(t *testing.T) {
				checkLiveAgentAttachment(t, browser, entry, timing)
			})
		}
	}
}

func checkLiveAgentAttachment(t *testing.T, browser *chromium.Browser, entry, timing string) {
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
	// The scripted sidecar settles one turn, then stalls until the test writes
	// release. Releasing it appends enough records to evict the start of the
	// replay and streams one more turn, so the test decides exactly when the
	// settled rows and the trimmed replay become available.
	release := filepath.Join(root, "release")
	require.NoError(t, os.WriteFile(script, []byte(fmt.Sprintf(`#!/bin/sh
cat > "$4" <<'TRANSCRIPT'
%s%sTRANSCRIPT
cat <<'EVENTS'
{"type":"agent_start"}
{"type":"message_end","message":{"role":"user","content":"Settled prompt"}}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"Settled reply"}}
{"type":"message_update","assistantMessageEvent":{"type":"text_end","content":"Settled reply"}}
{"type":"extension_ui_request","method":"notify","message":"jigsmith_transcript_size:%d"}
{"type":"agent_settled"}
EVENTS
while [ ! -f "%s" ]; do sleep 0.01; done
awk 'BEGIN { for (i=0; i<4086; i++) print "{\"type\":\"queue_update\"}" }'
cat <<'EVENTS'
{"type":"agent_start"}
{"type":"message_end","message":{"role":"user","content":"In-flight prompt"}}
{"type":"message_start","message":{"role":"assistant"}}
{"type":"tool_execution_start","toolName":"edit_artifact","toolCallId":"edit-1"}
{"type":"tool_execution_end","toolName":"edit_artifact","toolCallId":"edit-1","result":{"details":{"jigsmith":"artifact_saved","action":"updated"}}}
{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"**In-flight reply**"}}
EVENTS
exec cat >/dev/null
`, settled, ahead, len(settled), release)), 0700))
	creds := agentscope.NewRegistry()
	mgr, err := agent.New(agent.Config{PiBin: script, WorkRoot: root, Credentials: creds}, r.cfg.Store)
	require.NoError(t, err)
	r.cfg.Agent, r.cfg.AgentCredentials = mgr, creds
	session, err := mgr.Create(context.Background(), agent.CreateOpts{
		OwnerID: defaultOwnerID, ArtifactID: id, Provider: "anthropic", APIKey: "test",
	})
	require.NoError(t, err)
	t.Cleanup(func() { mgr.Close(defaultOwnerID, session.ID) })
	// The settled prefix is durable before anything is released; the next
	// user's message is beyond its boundary.
	require.Eventually(t, func() bool {
		transcript, err := r.cfg.Store.GetTranscript(context.Background(), defaultOwnerID, id, session.ID)
		return err == nil && transcript != nil && transcript.SessionFile == settled
	}, 3*time.Second, 10*time.Millisecond, "the settled transcript must exclude the next turn")
	require.Zero(t, session.AttachmentState().Transcript.Since, "the full replay is still available")

	// trimmed reports whether retention has moved past the settlement, which is
	// what makes a page's installed prefix stale rather than merely older.
	trimmed := func() bool {
		_, unsubscribe, oldest := session.Subscribe()
		unsubscribe()
		return oldest == 3 && session.AttachmentState().Transcript.Since == 5
	}
	evict := func() bool {
		if err := os.WriteFile(release, nil, 0600); err != nil {
			return false
		}
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if trimmed() {
				return true
			}
			time.Sleep(10 * time.Millisecond)
		}
		return false
	}
	if timing == settledBeforeTicket {
		require.True(t, evict(), "the fixture must settle and trim before the page asks for a ticket")
	}

	// Recording the stream's cursor and attach flag proves which boundary each
	// run exercised. EventSource can only send this request after the ticket
	// response has arrived, so evicting inside it puts the settlement exactly
	// between the two requests the page makes.
	var record struct {
		sync.Mutex
		cursors []string
		attach  []string
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api/agent/sessions/"+session.ID+"/events" {
			record.Lock()
			record.cursors = append(record.cursors, req.URL.Query().Get("since"))
			record.attach = append(record.attach, req.URL.Query().Get("attach"))
			record.Unlock()
			if timing == settledBeforeStream && !evict() {
				http.Error(w, "fixture: the settlement did not land between the requests", http.StatusInternalServerError)
				return
			}
		}
		r.ServeHTTP(w, req)
	}))
	defer server.Close()

	ctx, cancel, err := browser.Tab(context.Background())
	require.NoError(t, err)
	defer cancel()
	ctx, cancel = context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// The three ways into a running conversation on the artifact page
	// (Exh-xj41): an Activity live link, Continue from History, and a reload of
	// the page's own address.
	url := server.URL + "/artifacts/" + id
	switch entry {
	case "Activity":
		url += "?modify=1&live=" + session.ID
	case "History":
		url += "?conversation=" + session.ID
	case "Reload":
		url += "?saved_session=" + session.ID
	}
	require.NoError(t, chromedp.Do(ctx, chromedp.EmulateViewport(390, 844), chromedp.Navigate(url)))
	if entry == "History" {
		require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`!!document.querySelector("[data-resume]")`),
			chromedp.Click(chromedp.CSS(`[data-resume]`))))
	}
	require.NoError(t, chromedp.Do(ctx, chromedp.Poll[chromedp.Void](`document.querySelector("#messages strong")?.textContent === "In-flight reply"`)))

	// Every row appears exactly once, in turn order. The two settled rows come
	// from the transcript the stream vouched for; nothing replays them again.
	// The page adds one status notice between the saved and live messages.
	rows, err := chromedp.Run(ctx, chromedp.Evaluate[[]string](`[...document.querySelectorAll("#messages > *")]
		.map(row => (row.querySelector("[data-message-source]")?.dataset.messageSource ?? row.textContent).trim())`))
	require.NoError(t, err)
	notice := "This conversation is running in another tab. You can answer Jigsmith’s questions here."
	if entry == "Reload" {
		notice = "Reconnected to your conversation."
	}
	require.Equal(t, []string{
		"Settled prompt", "Settled reply", notice, "In-flight prompt",
		"Editing artifact", "Saved a change to the artifact.", "**In-flight reply**",
	}, rows)

	// The tool row is the suffix's own call. Its completion record is what
	// turns the pending label into "Editing artifact" above and marks it done;
	// a row left pending would keep the ellipsis and no class.
	chips, err := chromedp.Run(ctx, chromedp.Evaluate[[]string](
		`[...document.querySelectorAll("#messages .modify-tool")].map(chip => chip.classList.contains("is-done") ? "done" : "pending")`))
	require.NoError(t, err)
	require.Equal(t, []string{"done"}, chips)

	// The page installed a prefix, so it asked for that prefix to be confirmed.
	record.Lock()
	cursors, attach := append([]string(nil), record.cursors...), append([]string(nil), record.attach...)
	record.Unlock()
	require.NotEmpty(t, cursors, "the page opens the stream")
	require.Equal(t, "1", attach[0], "a fresh attachment asks for its prefix to be confirmed")
	wantCursor := "0"
	if timing == settledBeforeTicket {
		wantCursor = "5"
	}
	require.Equal(t, wantCursor, cursors[0], "the stream resumes from the cursor the ticket carried")

	if dir := os.Getenv("AGENT_ATTACHMENT_SCREENSHOT_DIR"); dir != "" {
		require.NoError(t, os.MkdirAll(dir, 0755))
		shot, err := chromedp.Run(ctx, chromedp.Screenshot(chromedp.CSS(`body`)))
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, timing+"-"+strings.ToLower(entry)+".png"), shot, 0644))
	}
}
