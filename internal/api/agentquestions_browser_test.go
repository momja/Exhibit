package api

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/chromedp/chromedp"
	"github.com/momja/Jigsmith/internal/chromium"
	"github.com/momja/Jigsmith/internal/chromium/chromiumtest"
	"github.com/stretchr/testify/require"
)

// Use the shipped page, Stimulus, htmx, real Pi RPC and deterministic provider.
// The form must not merely look complete: only an explicit send/skip may resume
// its waiting tool, on desktop and in the phone's scrollable chat pane. The
// conversation lives on the artifact page's Modify surface (Exh-xj41).
func TestAgentQuestionsBrowser(t *testing.T) {
	h := newPiHarness(t)
	app := httptest.NewServer(h.router)
	browser, err := chromium.New(chromiumtest.Start(t))
	require.NoError(t, err)
	ctx, closeTab, err := browser.Tab(context.Background())
	require.NoError(t, err)
	ctx, timeout := context.WithTimeout(ctx, 30*time.Second)
	defer func() { timeout(); closeTab(); app.CloseClientConnections(); app.Close() }()
	run := func(actions ...chromedp.Action[chromedp.Void]) {
		t.Helper()
		if err := chromedp.Do(ctx, actions...); err != nil {
			state, _ := chromedp.Run(context.WithoutCancel(ctx), chromedp.Evaluate[string](`JSON.stringify({url: location.href,
				mode: {...document.querySelector('#modify-mode')?.dataset}, open: (() => { const b = document.querySelector('#modify-conversation-open'); if (!b) return null; const r = b.getBoundingClientRect(); return {hidden: b.hidden, disabled: b.disabled, w: r.width, h: r.height, display: getComputedStyle(b).display, vis: getComputedStyle(b).visibility}; })(),
				messages: Array.from(document.querySelectorAll('#messages > *')).map(n => n.className + ': ' + n.textContent.slice(0, 60)),
				answers: [...document.querySelectorAll('[data-question-id]')].map(q => ({id: q.dataset.questionId, pressed: [...q.querySelectorAll('[aria-pressed=true]')].map(b => b.value), text: q.querySelector('textarea')?.value}))})`))
			t.Fatalf("%v\nstate: %s", err, state)
		}
	}
	check := func(expression string) {
		t.Helper()
		ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool](expression))
		require.NoError(t, err)
		require.True(t, ok, expression)
	}
	id := createArtifact(t, h.router, map[string]any{"title": "Meal planner", "body": counterBody})
	// The pill's field sends the first change; once the conversation is open its
	// reply box does.
	send := func(message string) {
		t.Helper()
		run(chromedp.Evaluate[chromedp.Void](fmt.Sprintf(`(() => {
			const open = document.querySelector('#modify-mode').dataset.surface === 'conversation';
			const field = document.querySelector(open ? '#modify-reply-text' : '#modify-request');
			field.value = %q;
			field.dispatchEvent(new Event('input', {bubbles: true}));
			if (open) document.querySelector('#modify-reply').requestSubmit();
			else document.querySelector('#modify-send').click();
		})()`, message)))
	}
	// The question can be stationary while the artifact thumbnail still
	// crosses its first choice. Wait for a real hit target before clicking.
	still := func(selector string) {
		t.Helper()
		run(chromedp.Poll[chromedp.Void](fmt.Sprintf(`(() => {
			const element = document.querySelector(%q);
			if (!element) return false;
			const r = element.getBoundingClientRect();
			const at = r.top + ',' + r.left + ',' + r.width;
			const settled = window.__stillAt === at;
			window.__stillAt = at;
			if (!settled || document.querySelector('.modify-float')?.getAnimations().length) return false;
			const hit = document.elementFromPoint(r.left + r.width / 2, r.top + r.height / 2);
			return element.contains(hit);
		})()`, selector), chromedp.WithPollingInterval(100*time.Millisecond)))
	}
	for _, width := range []int64{1280, 390, 320} {
		run(chromedp.EmulateViewport(width, 900), chromedp.Navigate(app.URL+"/artifacts/"+id+"?modify=1"),
			chromedp.Poll[chromedp.Void](`document.querySelector('#modify-mode')?.dataset.intent === 'modify'`))
		send("mock-ask-questions-mixed")
		run(chromedp.Poll[chromedp.Void](`document.querySelectorAll('[data-question-id]').length === 3 && document.querySelector('#modify-mode').dataset.surface === 'conversation'`))
		still(`[data-question-id="view"] [data-question-choice]`)
		// Loading a long set reveals its beginning rather than its footer.
		run(chromedp.Poll[chromedp.Void](`document.querySelector('.question-heading').getBoundingClientRect().top >= document.querySelector('.modify-transcript').getBoundingClientRect().top - 1`))
		run(chromedp.Click(chromedp.CSS(`[data-question-id="view"] [data-question-choice]`)),
			chromedp.Click(chromedp.CSS(`[data-question-id="priorities"] [value="Quick to cook"]`)),
			chromedp.Click(chromedp.CSS(`[data-question-id="priorities"] [value="Budget friendly"]`)),
			chromedp.SendKeys(chromedp.CSS(`[data-question-id="goal"] textarea`), "Meals for my family"))
		// The progress label follows the drafts as they are made.
		run(chromedp.Poll[chromedp.Void](`document.querySelector('.question-progress').textContent === '3 of 3 answered' && document.querySelector('[data-question-form]') !== null`))
		check(`document.documentElement.scrollWidth <= innerWidth`)
		run(chromedp.Click(chromedp.CSS(`.question-submit`)),
			chromedp.Poll[chromedp.Void](`!document.querySelector('[data-question-form]') && document.querySelector('.question-completed')?.textContent.includes('Answers sent')`),
			chromedp.Poll[chromedp.Void](`document.querySelector('#modify-stop').hidden && document.querySelector('#modify-mode').dataset.run === 'idle'`))
		check(`document.querySelector('.question-summary-answer').textContent === 'Weekly calendar'`)
		// The question opened the conversation, so answering it closes it again
		// and focus returns to where the person was (Modify's forced surface).
		run(chromedp.Poll[chromedp.Void](`document.querySelector('#modify-mode').dataset.surface === 'artifact'`))
		check(`document.activeElement && document.activeElement !== document.body && document.querySelector('.question-completed').getAttribute('role') === 'status'`)

		send("mock-ask-questions")
		run(chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-question-form]')`))
		still(`[data-question-form] [data-question-choice]`)
		run(chromedp.Click(chromedp.CSS(`[data-question-form] [data-question-choice]`)),
			chromedp.Click(chromedp.CSS(`[data-agent-questions-target="skipTrigger"]`)),
			chromedp.Poll[chromedp.Void](`!document.querySelector('.question-skip-confirmation').hidden`))
		check(`document.querySelector('[data-question-form]') !== null`)
		run(chromedp.Click(chromedp.CSS(`[data-action="agent-questions#keepAnswering"]`)))
		check(`document.querySelector('.question-skip-confirmation').hidden && document.querySelector('[data-question-form] [aria-pressed="true"]') !== null`)
		run(chromedp.Click(chromedp.CSS(`[data-agent-questions-target="skipTrigger"]`)),
			chromedp.Click(chromedp.CSS(`[data-action="agent-questions#confirmSkip"]`)),
			chromedp.Poll[chromedp.Void](`!document.querySelector('[data-question-form]') && document.querySelector('.question-skipped')?.textContent.includes('Questions skipped')`))
		run(chromedp.Poll[chromedp.Void](`document.querySelector('#modify-mode').dataset.surface === 'artifact'`))
		check(`document.activeElement && document.activeElement !== document.body && document.querySelector('.question-skipped').getAttribute('role') === 'status'`)
	}
}
