package exhibitcompat

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetenvPrefersTheNewName(t *testing.T) {
	t.Setenv("JIGSMITH_SECRET", "")
	t.Setenv("EXHIBIT_SECRET", "old")
	assert.Equal(t, "old", Getenv("JIGSMITH_SECRET"), "an empty new variable, as Compose passes one, must not hide the old value")
	t.Setenv("JIGSMITH_SECRET", "new")
	assert.Equal(t, "new", Getenv("JIGSMITH_SECRET"))
	t.Setenv("EXHIBIT_URL", "old")
	assert.Empty(t, Getenv("MCP_PUBLIC_URL"))
}

func TestCookieNames(t *testing.T) {
	assert.Equal(t, []string{"jigsmith_session", "exhibit_session"}, CookieNames("jigsmith_session"))
	assert.Equal(t, []string{"__session"}, CookieNames("__session"))
}

func TestSetHeaderServesPagesAndAppsFromBeforeTheRename(t *testing.T) {
	h := http.Header{}
	SetHeader(h, "X-Jigsmith-Prompt-Revision", "4")
	SetHeader(h, "Jigsmith-Widget-Status", "paused")
	assert.Equal(t, "4", h.Get("X-Jigsmith-Prompt-Revision"))
	assert.Equal(t, "4", h.Get("X-Exhibit-Prompt-Revision"))
	assert.Equal(t, "paused", h.Get("Jigsmith-Widget-Status"))
	assert.Equal(t, "paused", h.Get("Exhibit-Widget-Status"))
}

func TestRequestsPresentsOldNamesAsNew(t *testing.T) {
	serve := func(r *http.Request) (seen *http.Request) {
		Requests(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r })).ServeHTTP(httptest.NewRecorder(), r)
		return seen
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Exhibit-Version", "7")
	r.AddCookie(&http.Cookie{Name: "exhibit_session", Value: "old"})
	got := serve(r)
	assert.Equal(t, "7", got.Header.Get("X-Jigsmith-Version"))
	assert.Empty(t, got.Header.Get("X-Exhibit-Version"))
	cookie, err := got.Cookie("jigsmith_session")
	require.NoError(t, err)
	assert.Equal(t, "old", cookie.Value)

	r.Header.Set("X-Exhibit-Version", "7")
	r.Header.Set("X-Jigsmith-Version", "8")
	r.Header.Set("Cookie", "exhibit_session=old; jigsmith_session=new")
	got = serve(r)
	assert.Equal(t, []string{"8"}, got.Header.Values("X-Jigsmith-Version"))
	assert.Len(t, got.CookiesNamed("jigsmith_session"), 1)
	cookie, err = got.Cookie("jigsmith_session")
	require.NoError(t, err)
	assert.Equal(t, "new", cookie.Value)
}

func TestScriptForwardsToWhateverJigsmithInstalls(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	out, err := exec.Command(node, "-e", "var window = globalThis;"+Script+`
var asyncAvailable = false;
function denied() { var e = new Error('no'); e.name = 'JigsmithAIError'; e.code = 'denied'; return Promise.reject(e); }
window.jigsmith = {
  connections: 'connections', actions: 'actions',
  ai: {
    available: function() { return asyncAvailable ? denied() : 'available'; },
    complete: function(request) { return Promise.resolve(request); },
    decide: denied
  }
};
(async function() {
  var failure = await window.exhibit.ai.decide({}).catch(function(e) { return e; });
  var available = window.exhibit.ai.available();
  asyncAvailable = true;
  var unavailable = await window.exhibit.ai.available().catch(function(e) { return e.name; });
  console.log(JSON.stringify([window.exhibit.connections, window.exhibit.actions, available, unavailable,
    await window.exhibit.ai.complete('echo'), failure.name, failure.code]));
})();`).CombinedOutput()
	require.NoError(t, err, string(out))
	var got []string
	require.NoError(t, json.Unmarshal(out, &got), string(out))
	assert.Equal(t, []string{"connections", "actions", "available", "ExhibitAIError", "echo", "ExhibitAIError", "denied"}, got)
}
