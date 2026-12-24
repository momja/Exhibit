package bundle

import (
	"bufio"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/momja/Jigsmith/internal/portableui"
)

func runNode(t *testing.T, app *Bundle, hook string, reuseDirectory ...string) string {
	t.Helper()
	return runNodeWith(t, nil, app, hook, reuseDirectory...)
}

// runNodeWith starts the runner with env added, overriding runNode's defaults.
func runNodeWith(t *testing.T, env []string, app *Bundle, hook string, reuseDirectory ...string) string {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is not installed")
	}
	var dir string
	if len(reuseDirectory) > 0 {
		dir = reuseDirectory[0]
	} else {
		dir = unpack(t, app)
	}
	args := []string{"serve.mjs"}
	if hook != "" {
		if err := os.WriteFile(filepath.Join(dir, "test-hooks.mjs"), []byte(hook), 0600); err != nil {
			t.Fatal(err)
		}
		args = []string{"--import", "./test-hooks.mjs", "serve.mjs"}
	}
	command := exec.Command(node, args...)
	command.Dir = dir
	command.Env = append(os.Environ(), "PORT=0", "HOST=127.0.0.1", "JIGSMITH_CONNECTIONS=[]", "JIGSMITH_PUBLIC_HOST=")
	command.Env = append(command.Env, env...)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			if match := regexp.MustCompile(`http://localhost:([0-9]+)/`).FindStringSubmatch(scanner.Text()); len(match) == 2 {
				ready <- "http://127.0.0.1:" + match[1]
				return
			}
		}
		ready <- ""
	}()
	select {
	case base := <-ready:
		if base == "" {
			t.Fatal("Node runner stopped before opening its listener")
		}
		return base
	case <-time.After(10 * time.Second):
		t.Fatal("Node runner did not start")
	}
	return ""
}

func TestNodeRunnerLocalConnectionAndNetworkBoundary(t *testing.T) {
	var calls atomic.Int32
	var otherCalls atomic.Int32
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Host == "second.example" {
			otherCalls.Add(1)
			if r.Header.Get("Authorization") != "" {
				t.Error("Node forwarded credentials across redirect")
			}
			_, _ = io.WriteString(w, "redirected")
			return
		}
		if r.URL.Path == "/private/local/accounts" {
			user, password, _ := r.BasicAuth()
			if user != "basic-user" || password != "basic-password" {
				t.Error("missing local Basic credentials")
			}
			_, _ = io.WriteString(w, `{"accounts":[]}`)
			return
		}
		if r.Header.Get("Authorization") != "Bearer local-secret" {
			t.Errorf("wrong Node credential %q", r.Header.Get("Authorization"))
		}
		for _, header := range []string{"Cookie", "Origin", "Referer", "X-Forwarded-For", "X-Arbitrary"} {
			if r.Header.Get(header) != "" {
				t.Errorf("Node forwarded guest %s", header)
			}
		}
		if r.Header.Get("User-Agent") != "Jigsmith-Relay/1" {
			t.Errorf("dishonest Node UA %q", r.Header.Get("User-Agent"))
		}
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "https://second.example/final", 302)
		case "/private":
			http.Redirect(w, r, "https://169.254.169.254/latest/meta-data", 302)
		case "/unapproved":
			http.Redirect(w, r, "https://unapproved.example/final", 302)
		case "/compressed":
			w.Header().Set("Content-Encoding", "gzip")
			writer := gzip.NewWriter(w)
			_, _ = io.WriteString(writer, strings.Repeat("x", 5<<20))
			_ = writer.Close()
		default:
			w.Header().Set("Set-Cookie", "must=not-leave")
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte{0, 1, 2, 255})
		}
	}))
	defer provider.Close()
	// The production runner has no private-host or TLS bypass. These test-only
	// process imports route already-checked public DNS literals to our TLS
	// fixture, while preserving the original authority for header assertions.
	hook := fmt.Sprintf(`import dns from "node:dns/promises";import https from "node:https";
dns.lookup=async host=>host==="inward.example"?[{address:"8.8.8.8",family:4},{address:"127.0.0.1",family:4}]:[{address:"8.8.8.8",family:4}];
const original=https.request;
https.request=(url,options,callback)=>{const fixture=new URL(%q);fixture.pathname=url.pathname;fixture.search=url.search;return original(fixture,{...options,lookup:undefined,headers:{...options.headers,host:url.host},rejectUnauthorized:false},callback)};
`, provider.URL)
	app := New("Node example", "<!doctype html><html><head></head><body>Hello</body></html>", map[string]string{"saved": "yes"}, []string{"https://api.example", "https://second.example", "https://inward.example"}, []ConnectionRequirement{{Name: "Provider", Kind: "bearer", Origin: "https://api.example"}})
	nodeDirectory := unpack(t, app)
	base := runNode(t, app, hook, nodeDirectory)
	authority := strings.TrimPrefix(base, "http://")
	client := &http.Client{Timeout: 10 * time.Second}
	response := localRequest(t, client, base, authority, "GET", "/__jigsmith/connect", "", "", "")
	if response.Header.Get("Referrer-Policy") != "same-origin" {
		t.Error("Node connect form must preserve its same-origin Origin header")
	}
	token := csrfFromPage(t, bodyText(t, response))
	response = localRequest(t, client, base, "evil.example", "GET", "/", "", "", "")
	if response.StatusCode != 403 {
		t.Fatal("Node accepted forged Host")
	}
	response.Body.Close()
	response = localRequest(t, client, base, authority, "GET", "/__jigsmith/render", "", "", "")
	if !strings.Contains(response.Header.Get("Content-Security-Policy"), "sandbox allow-scripts") {
		t.Error("Node direct render is not opaque")
	}
	render := bodyText(t, response)
	if strings.Contains(render, token) {
		t.Error("Node frame has host token")
	}
	policyPattern := regexp.MustCompile(`const policy = "([A-Za-z0-9_-]+)"`)
	policy := policyPattern.FindStringSubmatch(render)[1]
	refreshPolicy := func() {
		t.Helper()
		response := localRequest(t, client, base, authority, "GET", "/__jigsmith/render", "", "", "")
		render := bodyText(t, response)
		match := policyPattern.FindStringSubmatch(render)
		if len(match) != 2 {
			t.Fatal("Node render omitted its network policy token")
		}
		policy = match[1]
	}
	for _, origin := range []string{"null", "http://evil.example", ""} {
		request, _ := http.NewRequest("POST", base+"/__jigsmith/state", strings.NewReader(`{"op":"clear"}`))
		request.Header.Set("Origin", origin)
		request.Header.Set("X-Jigsmith-CSRF", token)
		response, err := client.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != 403 {
			t.Errorf("Node accepted forged origin %q", origin)
		}
		response.Body.Close()
	}
	form := url.Values{"csrf": {token}, "index": {"0"}, "kind": {"bearer"}, "secret": {"local-secret"}, "action": {"connect"}}
	response = localRequest(t, client, base, authority, "POST", "/__jigsmith/connect", form.Encode(), "", "application/x-www-form-urlencoded")
	if response.Header.Get("Referrer-Policy") != "same-origin" {
		t.Error("Node connect result must preserve Origin for reconnect and disconnect forms")
	}
	if strings.Contains(bodyText(t, response), "local-secret") {
		t.Error("Node connect page returned secret")
	}
	oldInput, _ := json.Marshal(relayRequest{URL: "https://api.example/data", Method: "GET", Policy: policy})
	response = localRequest(t, client, base, authority, "POST", "/__jigsmith/relay", string(oldInput), token, "application/json")
	if response.StatusCode != 409 || !strings.Contains(bodyText(t, response), `"reload":true`) {
		t.Error("Node old frame retained authority after connection change")
	}
	refreshPolicy()
	request := func(target string) (int, relayResponse) {
		t.Helper()
		input := relayRequest{URL: target, Method: "GET", Policy: policy, Headers: map[string]string{"Accept": "application/json", "Cookie": "forged=yes", "Authorization": "Bearer guest", "Origin": "https://evil.example", "Referer": "https://evil.example", "X-Forwarded-For": "127.0.0.1", "User-Agent": "Browser", "X-Arbitrary": "bad"}}
		payload, _ := json.Marshal(input)
		response := localRequest(t, client, base, authority, "POST", "/__jigsmith/relay", string(payload), token, "application/json")
		defer response.Body.Close()
		var result relayResponse
		_ = json.NewDecoder(response.Body).Decode(&result)
		return response.StatusCode, result
	}
	status, result := request("https://api.example/data")
	if status != 200 || result.Status != 200 || result.BodyBase64 != base64.StdEncoding.EncodeToString([]byte{0, 1, 2, 255}) {
		t.Fatalf("Node relay failed: %d %#v", status, result)
	}
	if result.Headers["set-cookie"] != "" {
		t.Error("Node leaked Set-Cookie")
	}
	status, _ = request("https://api.example/redirect")
	if status == 200 || otherCalls.Load() != 0 {
		t.Fatal("Node followed a cross-origin connector redirect")
	}
	status, result = request("https://second.example/data")
	if status != 200 || result.Status != 200 {
		t.Fatalf("Node connection blocked a standalone approved origin: %d %#v", status, result)
	}
	for _, target := range []string{"https://api.example/private", "https://api.example/unapproved", "https://api.example/compressed", "https://inward.example/data", "https://127.0.0.1/", "https://2130706433/", "https://0177.0.0.1/", "https://0x7f000001/", "https://[::ffff:127.0.0.1]/", "https://100.100.100.200/", "http://api.example/data"} {
		status, _ := request(target)
		if status == 200 {
			t.Errorf("Node allowed unsafe target %s", target)
		}
	}
	before := calls.Load()
	form = url.Values{"csrf": {token}, "index": {"0"}, "kind": {"basic"}, "access_url": {"https://basic-user:basic-password@api.example/private/local"}, "daily_limit": {"1"}, "cache_minutes": {"60"}, "action": {"connect"}}
	response = localRequest(t, client, base, authority, "POST", "/__jigsmith/connect", form.Encode(), "", "application/x-www-form-urlencoded")
	text := bodyText(t, response)
	if !strings.Contains(text, "Connected locally") || strings.Contains(text, "basic-password") || strings.Contains(text, "/private/local") {
		t.Fatalf("Node Basic connect failed or leaked secret: %s", text)
	}
	refreshPolicy()
	response = localRequest(t, client, base, authority, "GET", "/__jigsmith/render", "", "", "")
	if !strings.Contains(response.Header.Get("Content-Security-Policy"), "second.example") {
		t.Error("Node connection narrowed the artifact network policy")
	}
	response.Body.Close()
	for i := 0; i < 2; i++ {
		status, result = request("https://api.example/accounts")
		if status != 200 || result.URL != "https://api.example/accounts" {
			t.Fatalf("Node Basic endpoint leaked or failed: %d %#v", status, result)
		}
	}
	if calls.Load() != before+1 {
		t.Errorf("Node Basic cache missed: %d calls", calls.Load()-before)
	}
	status, _ = request("https://api.example/accounts?fresh=1")
	if status != 429 || calls.Load() != before+1 {
		t.Fatalf("Node Basic daily quota did not stop provider contact: status %d, %d calls", status, calls.Load()-before)
	}
	status, _ = request("https://second.example/data")
	if status != 200 {
		t.Error("Node connection blocked an approved standalone origin")
	}
	previousOtherCalls := otherCalls.Load()
	for _, action := range []string{"disconnect", "connect"} {
		form = url.Values{"csrf": {token}, "index": {"0"}, "action": {action}, "kind": {"bearer"}, "secret": {"local-secret"}}
		response = localRequest(t, client, base, authority, "POST", "/__jigsmith/connect", form.Encode(), "", "application/x-www-form-urlencoded")
		response.Body.Close()
		refreshPolicy()
		status, _ = request("https://second.example/data")
		if status != 200 {
			t.Errorf("Node %s blocked unrelated approved traffic", action)
		}
		if action == "connect" {
			status, _ = request("https://api.example/redirect")
			if status == 200 {
				t.Error("Node replacement credential permitted connected redirect egress")
			}
		}
		if otherCalls.Load() != previousOtherCalls+1 {
			t.Fatalf("Node %s blocked standalone traffic or forwarded a connector redirect", action)
		}
		previousOtherCalls = otherCalls.Load()
	}
	restarted := runNode(t, app, hook, nodeDirectory)
	restartedAuthority := strings.TrimPrefix(restarted, "http://")
	response = localRequest(t, client, restarted, restartedAuthority, "GET", "/__jigsmith/connect", "", "", "")
	restartedCSRF := csrfFromPage(t, bodyText(t, response))
	response = localRequest(t, client, restarted, restartedAuthority, "GET", "/__jigsmith/render", "", "", "")
	restartedPolicy := policyPattern.FindStringSubmatch(bodyText(t, response))[1]
	payload, _ := json.Marshal(relayRequest{URL: "https://second.example/data", Method: "GET", Policy: restartedPolicy, Headers: map[string]string{}})
	response = localRequest(t, client, restarted, restartedAuthority, "POST", "/__jigsmith/relay", string(payload), restartedCSRF, "application/json")
	if response.StatusCode != 200 || otherCalls.Load() != previousOtherCalls+1 {
		t.Fatal("Node restart blocked an unrelated approved origin")
	}
	response.Body.Close()
}

func TestNodeLocalConnectionResponseReuseAndQuotaSafety(t *testing.T) {
	exerciseLocalConnectionSafety(t, "node")
}

// A deployment from before the rename configures the runner with EXHIBIT_*
// names, which the new ones override unless empty, as in the Go runner
// (Exh-i55c).
func TestNodeRunnerAcceptsTheOldVariableNames(t *testing.T) {
	app := New("Node example", "<!doctype html><title>x</title>", nil, []string{"https://api.example"},
		[]ConnectionRequirement{{Name: "Provider", Kind: "bearer", Origin: "https://api.example"}})
	old := []string{
		`EXHIBIT_CONNECTIONS=[{"origin":"https://api.example","kind":"bearer","secret":"old-secret"}]`,
		"EXHIBIT_PUBLIC_HOST=old.example",
	}
	client := &http.Client{Timeout: 10 * time.Second}
	status := func(base, host string) int {
		response := localRequest(t, client, base, host, "GET", "/", "", "", "")
		response.Body.Close()
		return response.StatusCode
	}
	connectPage := func(base string) string {
		return bodyText(t, localRequest(t, client, base, strings.TrimPrefix(base, "http://"), "GET", "/__jigsmith/connect", "", "", ""))
	}
	const disconnect = `value="disconnect"`

	base := runNodeWith(t, append(old, "JIGSMITH_CONNECTIONS="), app, "")
	if got := status(base, "old.example"); got != 200 {
		t.Errorf("old public host answered %d", got)
	}
	if !strings.Contains(connectPage(base), disconnect) {
		t.Error("old connections variable was ignored")
	}

	base = runNodeWith(t, append(old, "JIGSMITH_PUBLIC_HOST=new.example"), app, "")
	if status(base, "new.example") != 200 || status(base, "old.example") != 403 {
		t.Error("the new public host did not replace the old one")
	}
	if strings.Contains(connectPage(base), disconnect) {
		t.Error("the new connections variable did not replace the old one")
	}
}

// The Node runner themes its own toolbar and Connections form from the look's
// canonical CSS baked into serve.mjs at export, so the standalone page wears
// the bundle's look with no request off the local runner.
func TestNodeRunnerServesTheBakedLook(t *testing.T) {
	app := themedBundle(portableui.LookKiln)
	base := runNode(t, app, "")
	authority := strings.TrimPrefix(base, "http://")
	client := &http.Client{Timeout: 10 * time.Second}
	for _, path := range []string{"/", "/__jigsmith/connect"} {
		response := localRequest(t, client, base, authority, "GET", path, "", "", "")
		body := bodyText(t, response)
		if !strings.Contains(body, `<html lang="en-US" class="jigsmith-ui-v1">`) {
			t.Errorf("%s: Node runner root is missing the canonical class", path)
		}
		if !strings.Contains(body, portableui.LookTokens(portableui.LookKiln)) {
			t.Errorf("%s: Node runner chrome is missing the baked look's tokens", path)
		}
		if strings.Contains(body, themeCSSMarker) {
			t.Errorf("%s: Node runner served its build-time placeholder", path)
		}
		if path == "/" && !strings.Contains(body, "iframe{border:0;width:100%;flex:1;background:white}") {
			t.Error("the artifact frame lost the neutral backing the Go runner also keeps")
		}
	}
}
