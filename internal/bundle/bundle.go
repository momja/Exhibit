// Package bundle exports browser-only apps with a local relay. Bundles contain
// connection requirements, never Jigsmith connection IDs, credentials or server
// scripts. Both runners enforce the same origin and public-address boundary.
package bundle

import (
	"archive/zip"
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/momja/Jigsmith/internal/exhibitcompat"
	"github.com/momja/Jigsmith/internal/inference/standin"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/origin"
	"github.com/momja/Jigsmith/internal/portableui"
)

// themeCSSMarker is the one build-time placeholder in files/serve.mjs. Write
// replaces it with the bundle look's canonical CSS, quoted as a single JS
// string, so the Node runner themes its own chrome from files it already has.
// A runner file copied without an export keeps the placeholder, which CSS
// parsing drops at the end of the stylesheet: the neutral default remains.
const themeCSSMarker = "__JIGSMITH_THEME_CSS__"

//go:embed files/serve.mjs
var serveSource string

var serveMJS = []byte(messages.ExpandScript(messages.EnglishUS, serveSource))

//go:embed files/shim.js
var shimSource string

// shimJS runs before the page's own scripts, and replaces window.jigsmith with a
// frozen object. It therefore installs the unavailable AI stand-in first and
// keeps its window.jigsmith.ai, or the page's own stand-in (Exh-i902) would find
// window.jigsmith frozen without one.
var shimJS = standin.Script + messages.ExpandScript(messages.EnglishUS, shimSource)

//go:embed files/host.js
var hostSource string

var hostJS = messages.ExpandScript(messages.EnglishUS, hostSource)

//go:embed files/connect.js
var connectJS string

const FormatVersion = 1
const maxBundleFile = 64 << 20

// ConnectionRequirement is intentionally incapable of representing a secret or
// a reference to a Jigsmith's user's connection. Local credentials are acquired
// again by the runner, outside the artifact frame.
type ConnectionRequirement struct {
	Name         string `json:"name"`
	Kind         string `json:"kind"`
	Origin       string `json:"origin"`
	Header       string `json:"header,omitempty"`
	DailyLimit   int    `json:"daily_limit,omitempty"`
	CacheMinutes int    `json:"cache_minutes,omitempty"`
	// DataOrigins is ignored legacy metadata; network_allowlist is authoritative.
	DataOrigins []string `json:"data_origins,omitempty"`
}
type Files struct {
	Page  string `json:"page"`
	State string `json:"state"`
}
type Manifest struct {
	Format           string                  `json:"format"`
	FormatVersion    int                     `json:"format_version"`
	Title            string                  `json:"title"`
	ExportedAt       time.Time               `json:"exported_at"`
	Files            Files                   `json:"files"`
	NetworkAllowlist []string                `json:"network_allowlist"`
	Connections      []ConnectionRequirement `json:"connections"`
	// Look names the look the export resolved for this app, so a runner's
	// own toolbar and Connections form can wear it too. It is a canonical
	// ID, never style text: each runner resolves the CSS from the styles it
	// already ships. Empty in bundles exported before looks were recorded,
	// and those runners show the default look.
	Look string `json:"look,omitempty"`
}
type Bundle struct {
	Manifest Manifest
	Page     string
	State    map[string]string
}

func New(title, page string, state map[string]string, origins []string, requirements []ConnectionRequirement) *Bundle {
	if state == nil {
		state = map[string]string{}
	}
	if origins == nil {
		origins = []string{}
	}
	if requirements == nil {
		requirements = []ConnectionRequirement{}
	}
	return &Bundle{Manifest: Manifest{Format: "jigsmith-relay", FormatVersion: FormatVersion, Title: title, ExportedAt: time.Now().UTC().Truncate(time.Second), Files: Files{Page: "index.html", State: "state.json"}, NetworkAllowlist: origins, Connections: requirements}, Page: page, State: state}
}

func (b *Bundle) validate() error {
	if (b.Manifest.Format != "jigsmith-relay" && b.Manifest.Format != exhibitcompat.BundleFormat) || b.Manifest.FormatVersion != FormatVersion {
		return errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.unsupportedJigsmithRelayBundleFormat"))
	}
	if b.Manifest.Files != (Files{Page: "index.html", State: "state.json"}) {
		return errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.bundleMustUseTheStandardPageAndState"))
	}
	origins, err := origin.NormalizeOrigins(b.Manifest.NetworkAllowlist)
	if err != nil {
		return err
	}
	b.Manifest.NetworkAllowlist = origins
	allowed := make(map[string]bool)
	for _, o := range origins {
		allowed[o] = true
	}
	for i := range b.Manifest.Connections {
		requirement := &b.Manifest.Connections[i]
		o, err := origin.NormalizeOrigin(requirement.Origin)
		if err != nil || !strings.HasPrefix(o, "https://") || !allowed[o] {
			return errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.localConnectionOriginMustBeAnAllowedHttps"))
		}
		requirement.Origin = o
		switch requirement.Kind {
		case "bearer", "basic", "api-key":
		default:
			return errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.unsupportedLocalConnectionKindExportAgainAndReconnect"))
		}
		if requirement.Kind == "api-key" && !credentialHeader(requirement.Header) {
			return errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.invalidApiKeyHeader"))
		}
		if requirement.DailyLimit < 0 || requirement.CacheMinutes < 0 || requirement.CacheMinutes > 525600 {
			return errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.invalidConnectionRequestOrResponseReuseLimit"))
		}
	}
	// A look is a key into the canonical stylesheet list, so anything the
	// normalization would rewrite is not an ID this runner can resolve.
	if b.Manifest.Look != portableui.NormalizeLook(b.Manifest.Look) {
		return errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.unsupportedLook"))
	}
	if b.State == nil {
		b.State = map[string]string{}
	}
	return nil
}

func (b *Bundle) Write(w io.Writer, dirName string) error {
	if err := b.validate(); err != nil {
		return err
	}
	if dirName == "" || path.Base(dirName) != dirName || strings.ContainsAny(dirName, "\\\x00") || dirName == "." || dirName == ".." {
		return errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.invalidBundleDirectoryName"))
	}
	manifest, err := json.MarshalIndent(b.Manifest, "", "  ")
	if err != nil {
		return err
	}
	state, err := json.MarshalIndent(b.State, "", "  ")
	if err != nil {
		return err
	}
	// The placeholder is the quoted empty string in serve.mjs, so a copy of the
	// runner keeps a valid string constant and the neutral default.
	serve := strings.Replace(string(serveMJS), jsonString(themeCSSMarker), jsonString(portableui.LookTokens(b.Manifest.Look)), 1)
	zw := zip.NewWriter(w)
	for _, entry := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{"jigsmith.json", manifest, 0644}, {"index.html", []byte(b.Page), 0644}, {"state.json", state, 0600},
		{"serve.mjs", []byte(serve), 0755}, {"shim.js", []byte(shimJS), 0644}, {"host.js", []byte(hostJS), 0644}, {"connect.js", []byte(connectJS), 0644}, {"README.md", []byte(b.readme()), 0644},
	} {
		header := &zip.FileHeader{Name: dirName + "/" + entry.name, Method: zip.Deflate, Modified: b.Manifest.ExportedAt}
		header.SetMode(entry.mode)
		file, err := zw.CreateHeader(header)
		if err != nil {
			return err
		}
		if _, err := file.Write(entry.data); err != nil {
			return err
		}
	}
	return zw.Close()
}
func (b *Bundle) Bytes(dirName string) ([]byte, error) {
	var buf bytes.Buffer
	err := b.Write(&buf, dirName)
	return buf.Bytes(), err
}

func (b *Bundle) readme() string {
	origins := messages.List(messages.EnglishUS, b.Manifest.NetworkAllowlist)
	if origins == "" {
		origins = messages.Text(messages.EnglishUS, "runtime.bundle.noAllowedOrigins")
	}
	return messages.Text(messages.EnglishUS, "runtime.bundle.readme", "title", b.Manifest.Title, "origins", origins)
}

// Read accepts a standard ZIP or directory. It never extracts files or follows
// archive paths supplied by the bundle's manifest.
func Read(filename string) (*Bundle, error) {
	info, err := os.Stat(filename)
	if err != nil {
		return nil, err
	}
	var read func(string) ([]byte, error)
	if info.IsDir() {
		read = func(name string) ([]byte, error) {
			f, err := os.Open(filepath.Join(filename, name))
			if err != nil {
				return nil, err
			}
			defer f.Close()
			return readBounded(f, maxBundleFile)
		}
	} else {
		zr, err := zip.OpenReader(filename)
		if err != nil {
			return nil, err
		}
		defer zr.Close()
		entries := map[string]*zip.File{}
		root := ""
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			if f.Mode()&os.ModeSymlink != 0 || strings.ContainsAny(f.Name, "\\\x00") || path.Clean(f.Name) != f.Name || strings.HasPrefix(f.Name, "/") {
				return nil, errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.unsafeBundleArchivePath"))
			}
			parts := strings.Split(f.Name, "/")
			if len(parts) != 2 || parts[0] == ".." || parts[0] == "." {
				return nil, errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.bundleEntriesRequireOneCommonDirectory"))
			}
			if root == "" {
				root = parts[0]
			}
			if parts[0] != root {
				return nil, errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.bundleEntriesHaveDifferentRoots"))
			}
			if _, exists := entries[parts[1]]; exists {
				return nil, errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.duplicateBundleArchiveEntry"))
			}
			if f.UncompressedSize64 > maxBundleFile {
				return nil, errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.bundleEntryExceedsSizeLimit"))
			}
			entries[parts[1]] = f
		}
		read = func(name string) ([]byte, error) {
			f := entries[name]
			if f == nil {
				return nil, fmt.Errorf("bundle missing %s", name)
			}
			r, err := f.Open()
			if err != nil {
				return nil, err
			}
			defer r.Close()
			return readBounded(r, maxBundleFile)
		}
	}
	raw, err := read("jigsmith.json")
	if err != nil {
		// Bundles exported before the rename.
		if old, oldErr := read(exhibitcompat.BundleManifest); oldErr == nil {
			raw, err = old, nil
		}
	}
	if err != nil {
		return nil, err
	}
	b := &Bundle{}
	if err = json.Unmarshal(raw, &b.Manifest); err != nil {
		return nil, fmt.Errorf("jigsmith.json: %w", err)
	}
	// A newer exporter can add a look without changing the bundle format.
	// This runner uses its local fallback for any palette it doesn't ship.
	b.Manifest.Look = portableui.NormalizeLook(b.Manifest.Look)
	if err = b.validate(); err != nil {
		return nil, err
	}
	page, err := read("index.html")
	if err != nil {
		return nil, err
	}
	b.Page = string(page)
	state, err := read("state.json")
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(state, &b.State); err != nil {
		return nil, fmt.Errorf("state.json: %w", err)
	}
	return b, nil
}
func readBounded(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, errors.New(messages.Text(messages.EnglishUS, "runtime.bundle.go.bundleFileExceedsSizeLimit"))
	}
	return b, nil
}
