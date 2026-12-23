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

func TestCookieName(t *testing.T) {
	assert.Equal(t, "exhibit_session", CookieName("jigsmith_session"))
	assert.Empty(t, CookieName("__session"))
}

func TestRequestsPresentsOldNamesAsNew(t *testing.T) {
	serve := func(r *http.Request) (seen *http.Request) {
		Requests(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { seen = r })).ServeHTTP(httptest.NewRecorder(), r)
		return seen
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("X-Exhibit-State-Version", "7")
	r.AddCookie(&http.Cookie{Name: "exhibit_session", Value: "old"})
	got := serve(r)
	assert.Equal(t, "7", got.Header.Get("X-Jigsmith-State-Version"))
	assert.Empty(t, got.Header.Get("X-Exhibit-State-Version"))
	cookie, err := got.Cookie("jigsmith_session")
	require.NoError(t, err)
	assert.Equal(t, "old", cookie.Value)

	r.Header.Set("X-Exhibit-State-Version", "7")
	r.Header.Set("X-Jigsmith-State-Version", "8")
	r.Header.Set("Cookie", "exhibit_session=old; jigsmith_session=new")
	got = serve(r)
	assert.Equal(t, []string{"8"}, got.Header.Values("X-Jigsmith-State-Version"))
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
window.jigsmith = {
  connections: 'connections', actions: 'actions',
  ai: {
    available: function() { return 'available'; },
    complete: function(request) { return Promise.resolve(request); },
    decide: function() { var e = new Error('no'); e.name = 'JigsmithAIError'; e.code = 'denied'; return Promise.reject(e); }
  }
};
(async function() {
  var failure = await window.exhibit.ai.decide({}).catch(function(e) { return e; });
  console.log(JSON.stringify([window.exhibit.connections, window.exhibit.actions, window.exhibit.ai.available(),
    await window.exhibit.ai.complete('echo'), failure.name, failure.code]));
})();`).CombinedOutput()
	require.NoError(t, err, string(out))
	var got []string
	require.NoError(t, json.Unmarshal(out, &got), string(out))
	assert.Equal(t, []string{"connections", "actions", "available", "echo", "ExhibitAIError", "denied"}, got)
}
