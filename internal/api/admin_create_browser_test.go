package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/stretchr/testify/require"
)

// An account request that gets no answer has to end: the page says the outcome
// is unknown, offers the account list and lets the admin try again.
func TestAdminCreateAccountOfflineBrowser(t *testing.T) {
	for _, width := range []int64{1280, 390} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			in := newAdminInstance(t)
			var creates atomic.Int32
			app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/api/admin/users" {
					creates.Add(1)
				}
				r.AddCookie(in.adminCookie)
				in.ro.ServeHTTP(w, r)
			}))
			defer app.Close()
			in.ro.cfg.AppOrigin = app.URL

			b := newModalBrowser(t, width)
			b.run(chromedp.Navigate(app.URL + "/admin/users"))
			b.wait(`document.getElementById('create-user')`)
			_, err := chromedp.Call(b.ctx, network.Enable, network.EnableParams{})
			require.NoError(t, err)
			offline := func(off bool) {
				t.Helper()
				_, err := chromedp.Call(b.ctx, network.EmulateNetworkConditionsByRule, network.EmulateNetworkConditionsByRuleParams{
					MatchedNetworkConditions: []*network.Conditions{{Offline: off, DownloadThroughput: -1, UploadThroughput: -1}},
				})
				require.NoError(t, err)
			}

			b.eval(`document.getElementById('new-username').value='offline-person';document.getElementById('new-password').value='a long enough password'`)
			offline(true)
			b.eval(`document.getElementById('create-user').focus();document.getElementById('create-user').click()`)
			b.wait(`document.getElementById('admin-status').classList.contains('is-error')`)
			b.check(`document.getElementById('admin-status').textContent.includes('may or may not have been created')`)
			b.check(`!document.getElementById('create-user').disabled && document.activeElement.id==='create-user'`)
			b.check(`document.getElementById('new-username').value==='offline-person'`)
			b.check(`(r => r.top>=0 && r.bottom<=innerHeight)(document.querySelector('#admin-status button').getBoundingClientRect())`)
			b.check(`document.querySelector('#admin-status button').getBoundingClientRect().height>=44`)
			b.capture("Exh-th99", width)

			// A second press while the first is still out must not send twice.
			offline(false)
			b.eval(`window.savedFetch=window.fetch;window.sent=0;window.fetch=(url,options)=>new Promise(resolve=>{window.sent++;window.release=()=>resolve(savedFetch(url,options))})`)
			b.eval(`document.getElementById('create-user').click()`)
			b.check(`document.getElementById('create-user').disabled && !document.querySelector('#admin-status button')`)
			b.eval(`document.getElementById('create-user').click()`)
			b.check(`window.sent===1`)
			b.eval(`window.fetch=savedFetch;release()`)
			// b.wait cannot outlive the reload that follows, so ask again until it has.
			reloaded := func(js string) {
				t.Helper()
				require.Eventually(t, func() bool {
					ok, err := chromedp.Run(b.ctx, chromedp.Evaluate[bool](`document.readyState==="complete" && (`+js+`)`))
					return err == nil && ok
				}, 8*time.Second, 50*time.Millisecond, js)
			}
			reloaded(`[...document.querySelectorAll('#accounts .settings-name')].some(name => name.textContent==='offline-person')`)
			require.EqualValues(t, 1, creates.Load())

			// The offered refresh reloads the list.
			b.eval(`document.getElementById('new-username').value='someone-else';document.getElementById('new-password').value='a long enough password';window.notReloaded=true`)
			offline(true)
			b.eval(`document.getElementById('create-user').click()`)
			b.wait(`document.querySelector('#admin-status button')`)
			offline(false)
			b.eval(`document.querySelector('#admin-status button').click()`)
			reloaded(`!window.notReloaded && !!document.getElementById('accounts')`)
		})
	}
}

// Enter in either text field of the new account form creates the account, and
// a repeat while that request is still out sends nothing.
func TestAdminCreateAccountEnterBrowser(t *testing.T) {
	for _, width := range []int64{1280, 390} {
		for _, field := range []string{"new-username", "new-password"} {
			t.Run(fmt.Sprintf("%d/%s", width, field), func(t *testing.T) {
				in := newAdminInstance(t)
				var creates atomic.Int32
				release := make(chan struct{})
				app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost && r.URL.Path == "/api/admin/users" {
						creates.Add(1)
						<-release
					}
					r.AddCookie(in.adminCookie)
					in.ro.ServeHTTP(w, r)
				}))
				defer app.Close()
				releaseCreate := sync.OnceFunc(func() { close(release) })
				defer releaseCreate()
				in.ro.cfg.AppOrigin = app.URL

				b := newModalBrowser(t, width)
				b.run(chromedp.Navigate(app.URL + "/admin/users"))
				b.wait(`document.getElementById('create-user')`)
				b.eval(`document.getElementById('new-username').value='enter-person';document.getElementById('new-password').value='a long enough password'`)
				b.eval(fmt.Sprintf(`document.getElementById(%q).focus()`, field))
				b.run(chromedp.KeyEvent(kb.Enter))
				require.Eventually(t, func() bool { return creates.Load() == 1 }, 8*time.Second, 20*time.Millisecond)
				b.run(chromedp.KeyEvent(kb.Enter))
				b.check(`document.getElementById('create-user').disabled`)
				b.capture("Exh-y8j6/"+field, width)
				releaseCreate()
				require.Eventually(t, func() bool {
					ok, err := chromedp.Run(b.ctx, chromedp.Evaluate[bool](`[...document.querySelectorAll('#accounts .settings-name')].some(name => name.textContent==='enter-person')`))
					return err == nil && ok
				}, 8*time.Second, 50*time.Millisecond)
				require.EqualValues(t, 1, creates.Load())
			})
		}
	}
}
