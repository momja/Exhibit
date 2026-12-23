// Package chromiumtest starts a real headless Chromium for tests of the code
// that drives one. The browser is an optional sidecar and not a build
// dependency, so a test that needs one is skipped when none is installed.
package chromiumtest

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Start launches a headless Chromium with a DevTools port, stopped when the
// test ends, and returns its websocket address. The binary comes from
// CHROMIUM_TEST_BINARY, else a Playwright headless shell if one is installed.
// flags are added to the command line. Short test runs skip browser integration
// tests even when a binary is installed or explicitly configured.
//
// Local Network Access is off. It refuses some requests to loopback, where
// every test server is, and it is Chromium's protection rather than ours: an
// operator's browser may not apply it, so code under test must stand without it.
//
// The Google Fonts hosts never resolve. The app self-hosts its fonts
// (Exh-wjqh), and TestNoAppOriginMarkupReferencesGoogleFonts keeps it that way;
// this is the second guard: a page that linked them again would get a fast
// failure and the system-font fallback here, never a test that depends on the
// internet or waits on a network round trip.
func Start(t *testing.T, flags ...string) string {
	t.Helper()
	if testing.Short() {
		t.Skip("Chromium integration disabled in short test runs")
	}
	bin := os.Getenv("CHROMIUM_TEST_BINARY")
	if bin == "" {
		home, _ := os.UserHomeDir()
		matches, _ := filepath.Glob(filepath.Join(home, ".cache/ms-playwright/chromium_headless_shell-*/*/chrome-headless-shell"))
		if len(matches) > 0 {
			bin = matches[len(matches)-1]
		}
	}
	if bin == "" {
		t.Skip("no Chromium: set CHROMIUM_TEST_BINARY to run the browser tests")
	}
	ctx, cancel := context.WithCancel(context.Background())
	profile := t.TempDir()
	args := append([]string{"--headless", "--no-sandbox", "--disable-gpu",
		"--disable-features=LocalNetworkAccessChecks",
		"--host-resolver-rules=MAP fonts.googleapis.com ~NOTFOUND, MAP fonts.gstatic.com ~NOTFOUND",
		"--remote-debugging-port=0", "--user-data-dir=" + profile}, flags...)
	cmd := exec.CommandContext(ctx, bin, args...)
	// Ask Chrome to shut down its children before resorting to a kill.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 2 * time.Second
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
		if err := removeProfile(profile); err != nil {
			t.Errorf("remove Chromium profile: %v", err)
		}
	})

	found := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			if _, ws, ok := strings.Cut(sc.Text(), "DevTools listening on "); ok {
				found <- strings.TrimSpace(ws)
			}
		}
	}()
	select {
	case ws := <-found:
		return ws
	case <-time.After(15 * time.Second):
		t.Fatal("Chromium did not report a DevTools endpoint")
		return ""
	}
}

// Chrome's network process can finish a write after the parent exits, while
// RemoveAll is walking the profile. Retry only that race before TempDir cleanup.
func removeProfile(dir string) error {
	deadline := time.Now().Add(time.Second)
	for {
		err := os.RemoveAll(dir)
		if !errors.Is(err, syscall.ENOTEMPTY) || time.Now().After(deadline) {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
}
