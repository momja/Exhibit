// Package portableactions implements Exhibit's portable artifact format: the
// manifest an artifact declares, the shared runtime and htmx bytes inlined into
// every standalone export, and the standalone materialization itself.
//
// The format is specified in docs/designs/portable-format.md. Two invariants
// from that document decide the shape of this package:
//
//  1. The manifest is DATA. Nothing here executes artifact code, loads it into
//     a VM, or evaluates a handler. The render surface and the export path read
//     a JSON object out of an HTML document with a tokenizer and validate it;
//     the app origin never runs a line of the artifact's JavaScript.
//
//  2. Hosted render and standalone file carry the SAME bytes. The runtime and
//     htmx are embedded here, served on the render origin for a hosted artifact
//     (internal/render), and inlined into the exported file
//     (internal/export, via Inline). A difference between those two paths would
//     be a difference between "works in the preview" and "works when someone
//     downloads it", which is exactly what the format exists to prevent.
//
// The vendored htmx is pinned and committed rather than built, unlike the app's
// own assets under internal/api/assets: these bytes are part of the artifact
// format, must be readable by the Go binary at request time with no Node and no
// network, and must be identical in an exported file years later.
package portableactions

import (
	_ "embed"
	"fmt"
	"strings"
)

// HTMXVersion is the pinned version of the embedded htmx build. It is asserted
// against the embedded bytes by a test, and against web/htmx/package.json's
// dependency on the app side by review.
const HTMXVersion = "4.0.2"

//go:embed assets/htmx.min.js
var htmxJS []byte

//go:embed assets/htmx.LICENSE
var htmxLicense []byte

//go:embed assets/runtime.js
var runtimeJS []byte

// Assets is the byte bundle the format ships. It is a struct rather than three
// package-level variables so a caller cannot accidentally take one half: an
// export that inlined the runtime but not htmx would render a document whose
// every action silently falls back to a full page reload.
type Assets struct {
	// HTMX is the pinned htmx 4 build, verbatim.
	HTMX []byte
	// HTMXLicense is htmx's license, inlined next to the bytes in an export so
	// a downloaded file carries its own attribution.
	HTMXLicense []byte
	// Runtime is the Exhibit portable runtime (§4 of the format spec).
	Runtime []byte
}

// Bundle returns the embedded assets. The returned slices are shared and must
// not be modified.
func Bundle() Assets {
	return Assets{HTMX: htmxJS, HTMXLicense: htmxLicense, Runtime: runtimeJS}
}

// validateBundle is the package's own integrity check: an empty or obviously
// wrong payload would otherwise surface as a file that downloads and does
// nothing.
func validateBundle(a Assets) error {
	if len(a.HTMX) == 0 {
		return fmt.Errorf("portableactions: embedded htmx is empty")
	}
	if len(a.Runtime) == 0 {
		return fmt.Errorf("portableactions: embedded runtime is empty")
	}
	if !strings.Contains(string(a.HTMX), HTMXVersion) {
		return fmt.Errorf("portableactions: embedded htmx does not declare version %s", HTMXVersion)
	}
	if !strings.Contains(string(a.Runtime), "ExhibitPortable") {
		// The marker is the runtime's own global; a wrong file (a build output,
		// an empty module) would be caught here rather than in a browser.
		return fmt.Errorf("portableactions: embedded runtime does not define ExhibitPortable")
	}
	return nil
}
