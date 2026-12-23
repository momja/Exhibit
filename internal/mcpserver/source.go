package mcpserver

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/momja/Jigsmith/internal/mcpapi"
)

// The core reads these fields from the same version as the source. It uses
// the renderer's marker detection, including opt-ins on a single section.
// Older cores omit these fields. Keep an unknown marker distinct from false.
type sourceMetadata struct {
	ArtifactURL    string              `json:"artifact_url,omitempty"`
	ThemeMarker    *bool               `json:"theme_marker,omitempty"`
	SetupSupported bool                `json:"setup_supported"`
	Setup          *mcpapi.Manifest    `json:"setup,omitempty"`
	SetupStatus    *mcpapi.SetupStatus `json:"setup_status,omitempty"`
}

func (m sourceMetadata) marked() bool { return m.ThemeMarker != nil && *m.ThemeMarker }

// The same source can have a newer setup declaration. Its revision is a
// transport precondition, kept separate from all model-facing metadata.
type sourceSnapshot struct {
	sourceMetadata
	SetupRevision string `json:"setup_revision"`
}

// Pin both revisions together. A committed save can outlive the core's
// follow-up setup read. Keep the handoff, but require a fresh get_artifact
// before another write. A legacy core advertises no setup support at all.
func (r *artifactRevisions) pinSource(revision string, snapshot sourceSnapshot) {
	if snapshot.SetupSupported && snapshot.Setup == nil && snapshot.SetupRevision == "" {
		revision = ""
	}
	r.sourceRevision = revision
	r.setupRevision = snapshot.SetupRevision
	r.themeMarker = snapshot.marked()
}

type sourceReceipt struct {
	sourceMetadata
	Note      string `json:"note"`
	ThemeHint string `json:"theme_hint,omitempty"`
}

// Use only a configured app origin and a validated id, or the trusted core's
// exact app route. Never derive a link from the request Host, a render URL,
// the internal API address or any artifact content.
func (t *tools) artifactURL(id, coreURL string) string {
	path := "/artifacts/" + id
	if t.appOrigin != "" {
		return t.appOrigin + path
	}
	u, err := serviceURL(coreURL)
	if err != nil || u.EscapedPath() != path {
		return ""
	}
	return coreURL
}

func (t *tools) receipt(id string, m sourceMetadata, note string, requested *mcpapi.Manifest, expectTheme bool) sourceReceipt {
	m.ArtifactURL = t.artifactURL(id, m.ArtifactURL)
	if m.ArtifactURL != "" {
		note += " Include [Open in Jigsmith](" + m.ArtifactURL + ") once for this artifact in your final reply."
	} else {
		note += " No public app URL is available. Use the Jigsmith library to open this artifact."
	}
	switch {
	case requested != nil && !m.SetupSupported:
		note += " This Jigsmith core did not confirm setup support. The source was saved. Do not claim requests were queued or repeat the save. Check get_artifact."
	case (m.SetupSupported && m.Setup == nil) || (requested != nil && m.SetupStatus == nil):
		note += " The source was saved but setup status is unavailable. Check get_artifact before reporting access."
	case m.Setup != nil && m.SetupStatus == nil && (m.Setup.AI != nil || len(m.Setup.Connections) != 0):
		note += " Setup status is unavailable. Check list_connections for this artifact before reporting access."
	case m.SetupStatus != nil:
		if m.SetupStatus.NeedsReview {
			note += " Tell the owner which access still needs review in Jigsmith, using setup_status."
		}
		for _, item := range m.SetupStatus.Items {
			if item.Status != "approved" && item.Status != "pending" {
				note += " Explain any feature limitations. The owner can use Review access later. Respect prior choices without asking again."
				break
			}
		}
	}
	result := sourceReceipt{sourceMetadata: m, Note: note}
	if expectTheme && m.ThemeMarker != nil && !m.marked() {
		result.ThemeHint = "No theme marker in the saved HTML. For an ordinary tool, add jigsmith-ui-v1 to the html class list and use --ex-* styles. Respect intentional custom designs."
	}
	return result
}

type patchResponse struct {
	Artifact         artifactView `json:"artifact"`
	NetworkFootprint []string     `json:"network_footprint"`
	sourceSnapshot
}

// A response can disappear after commit. Never hand off a speculative URL
// or encourage a duplicate create when the revision cannot be confirmed.
func (t *tools) writeSource(ctx context.Context, method, path string, payload any) (patchResponse, error) {
	var saved patchResponse
	resp, err := t.api.Do(ctx, method, path, payload)
	if err == nil && resp.Status >= 400 && resp.Status < 500 {
		return saved, refusal(method, path, resp)
	}
	if err != nil || resp.Status < 200 || resp.Status > 299 || json.Unmarshal(resp.Body, &saved) != nil || saved.Artifact.SourceRevision == "" {
		return saved, errors.New("Jigsmith did not confirm the save. Use search_artifacts and get_artifact to check the saved version before another create or edit")
	}
	return saved, nil
}
