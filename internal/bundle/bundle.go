// Package bundle exports browser-only apps with a local relay. Bundles contain
// connection requirements, never Exhibit connection IDs, credentials or server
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

	"github.com/momja/Exhibit/internal/inference/standin"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/origin"
	"github.com/momja/Exhibit/internal/portableui"
)

// themeCSSMarker is the one build-time placeholder in files/serve.mjs. Write
// replaces it with the bundle look's canonical CSS, quoted as a single JS
// string, so the Node runner themes its own chrome from files it already has.
// A runner file copied without an export keeps the placeholder, which CSS
// parsing drops at the end of the stylesheet: the neutral default remains.
const themeCSSMarker = "__EXHIBIT_THEME_CSS__"

//go:embed files/serve.mjs
var serveSource string

var serveMJS = []byte(messages.ExpandScript(serveSource))

//go:embed files/shim.js
var shimSource string

// shimJS runs before the page's own scripts, and replaces window.exhibit with a
// frozen object. It therefore installs the unavailable AI stand-in first and
// keeps its window.exhibit.ai, or the page's own stand-in (Exh-i902) would find
// window.exhibit frozen without one.
var shimJS = standin.Script + messages.ExpandScript(shimSource)

//go:embed files/host.js
var hostSource string

var hostJS = messages.ExpandScript(hostSource)

//go:embed files/connect.js
var connectJS string

const FormatVersion = 1
const maxBundleFile = 64 << 20

// ConnectionRequirement is intentionally incapable of representing a secret or
// a reference to an Exhibit's user's connection. Local credentials are acquired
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
	return &Bundle{Manifest: Manifest{Format: "exhibit-relay", FormatVersion: FormatVersion, Title: title, ExportedAt: time.Now().UTC().Truncate(time.Second), Files: Files{Page: "index.html", State: "state.json"}, NetworkAllowlist: origins, Connections: requirements}, Page: page, State: state}
}

func (b *Bundle) validate() error {
	if b.Manifest.Format != "exhibit-relay" || b.Manifest.FormatVersion != FormatVersion {
		return errors.New(messages.Text("runtime.bundle.go.unsupported_exhibit_relay_bundle_format"))
	}
	if b.Manifest.Files != (Files{Page: "index.html", State: "state.json"}) {
		return errors.New(messages.Text("runtime.bundle.go.bundle_must_use_the_standard_page_and_state"))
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
			return errors.New(messages.Text("runtime.bundle.go.local_connection_origin_must_be_an_allowed_https"))
		}
		requirement.Origin = o
		switch requirement.Kind {
		case "bearer", "basic", "api-key":
		default:
			return errors.New(messages.Text("runtime.bundle.go.unsupported_local_connection_kind_export_again_and_reconnect"))
		}
		if requirement.Kind == "api-key" && !credentialHeader(requirement.Header) {
			return errors.New(messages.Text("runtime.bundle.go.invalid_api_key_header"))
		}
		if requirement.DailyLimit < 0 || requirement.CacheMinutes < 0 || requirement.CacheMinutes > 525600 {
			return errors.New(messages.Text("runtime.bundle.go.invalid_connection_request_or_response_reuse_limit"))
		}
	}
	// A look is a key into the canonical stylesheet list, so anything the
	// normalization would rewrite is not an ID this runner can resolve.
	if b.Manifest.Look != portableui.NormalizeLook(b.Manifest.Look) {
		return errors.New("unsupported bundle look")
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
		return errors.New(messages.Text("runtime.bundle.go.invalid_bundle_directory_name"))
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
		{"exhibit.json", manifest, 0644}, {"index.html", []byte(b.Page), 0644}, {"state.json", state, 0600},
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
	origins := strings.Join(b.Manifest.NetworkAllowlist, ", ")
	if origins == "" {
		origins = messages.Text("runtime.bundle.no_allowed_origins")
	}
	return messages.Text("runtime.bundle.readme", b.Manifest.Title, origins)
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
				return nil, errors.New(messages.Text("runtime.bundle.go.unsafe_bundle_archive_path"))
			}
			parts := strings.Split(f.Name, "/")
			if len(parts) != 2 || parts[0] == ".." || parts[0] == "." {
				return nil, errors.New(messages.Text("runtime.bundle.go.bundle_entries_require_one_common_directory"))
			}
			if root == "" {
				root = parts[0]
			}
			if parts[0] != root {
				return nil, errors.New(messages.Text("runtime.bundle.go.bundle_entries_have_different_roots"))
			}
			if _, exists := entries[parts[1]]; exists {
				return nil, errors.New(messages.Text("runtime.bundle.go.duplicate_bundle_archive_entry"))
			}
			if f.UncompressedSize64 > maxBundleFile {
				return nil, errors.New(messages.Text("runtime.bundle.go.bundle_entry_exceeds_size_limit"))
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
	raw, err := read("exhibit.json")
	if err != nil {
		return nil, err
	}
	b := &Bundle{}
	if err = json.Unmarshal(raw, &b.Manifest); err != nil {
		return nil, fmt.Errorf("exhibit.json: %w", err)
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
		return nil, errors.New(messages.Text("runtime.bundle.go.bundle_file_exceeds_size_limit"))
	}
	return b, nil
}
