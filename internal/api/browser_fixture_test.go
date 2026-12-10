package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// newBrowserServer starts a server a browser test drives, and ends it after the
// browser fixtures the test creates later have ended.
//
// The order is not a preference. An artifact page keeps a live state stream
// open for as long as it is loaded (stateEvents), and httptest.Server.Close
// blocks until every outstanding request returns. Closing the tab ends the
// stream; closing the server first waits on it forever. That is what a
// `defer server.Close()` in a test body does whenever the tab is torn down by a
// cleanup instead — and defers always run before cleanups, so that is every
// newModalBrowser test. Registered here, ahead of the browser, the server is
// the last thing to go.
func newBrowserServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}
