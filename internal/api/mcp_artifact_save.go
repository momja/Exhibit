package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/momja/Jigsmith/internal/agent"
	"github.com/momja/Jigsmith/internal/mcpapi"
	"github.com/momja/Jigsmith/internal/portableui"
	"github.com/momja/Jigsmith/internal/store"
)

// The enclosing object has already been parsed. Avoid decoding every
// element of a large rejected list just to recognize the legacy empty array.
func emptyJSONArray(raw json.RawMessage) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	start, err := d.Token()
	return err == nil && start == json.Delim('[') && !d.More()
}

// Agents can write source, and library credentials can also propose setup.
// Authorize fields independently of the tools the model happened to see.
func (ro *Router) decodeArtifactSave(w http.ResponseWriter, r *http.Request, dst any) (*store.ArtifactSetup, bool) {
	grant := agentGrantFromCtx(r.Context())
	if grant == nil {
		return nil, decodeJSON(w, r, dst)
	}
	scope := grant.Scope()
	if updates, patch := dst.(*map[string]any); patch && !scope.Library {
		// PATCH already decodes to an exact-key map. Don't buffer and decode
		// a potentially large source a second time just to inspect its keys.
		if !decodeStrictJSON(w, r, dst) {
			return nil, false
		}
		// Theme jobs have a narrower, edits-only check in updateArtifact.
		if scope.Document == "" {
			for key := range *updates {
				switch key {
				case "title", "body", "edits", "expected_source_revision":
				default:
					writeError(w, http.StatusBadRequest, "A session can only edit source and title. Only the owner can change permissions.")
					return nil, false
				}
			}
		}
		return nil, true
	}
	data, ok := readRequestBody(w, r)
	if !ok {
		return nil, false
	}
	var fields setupObject
	if !utf8.Valid(data) || json.Unmarshal(data, &fields) != nil {
		writeError(w, http.StatusBadRequest, "Supply one JSON object with no repeated fields.")
		return nil, false
	}
	if !scope.Library {
		// Older Pi extensions explicitly sent [] on create. Never accept
		// a populated list, alternate spelling or duplicate field.
		raw, supplied := fields["network_allowlist"]
		if !fields.only("title", "body", "network_allowlist") ||
			(supplied && !emptyJSONArray(raw)) ||
			json.Unmarshal(data, dst) != nil {
			writeError(w, http.StatusBadRequest, "Create an artifact with only title and body. Only the owner can change permissions.")
			return nil, false
		}
		return nil, true
	}
	allowed := []string{"title", "tier", "body", "setup"}
	if r.Method == http.MethodPost {
		allowed = append(allowed, "url", "snapshot")
	} else {
		allowed = append(allowed, "edits", "expected_source_revision", "expected_setup_revision", "source_url")
	}
	if !fields.only(allowed...) {
		writeError(w, http.StatusBadRequest, "A library grant cannot change permissions or other owner settings. Allowed fields are "+strings.Join(allowed, ", ")+".")
		return nil, false
	}
	var setup *store.ArtifactSetup
	if raw, supplied := fields["setup"]; supplied {
		var err error
		setup, err = ro.parseArtifactSetup(raw)
		if err != nil {
			// Agent-only diagnostics describe the allowed shapes. Never quote
			// supplied fields or values, which may contain pasted credentials.
			writeError(w, http.StatusBadRequest, err.Error())
			return nil, false
		}
	}
	if err := json.Unmarshal(data, dst); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid artifact fields.")
		return nil, false
	}
	if updates, patch := dst.(*map[string]any); patch {
		delete(*updates, "setup")
	}
	return setup, true
}

// Unlike a decoded map, this detects repeated keys (including escaped spellings).
// Rejecting them prevents an ambiguous manifest from withdrawing earlier items.
type setupObject map[string]json.RawMessage

func (fields *setupObject) UnmarshalJSON(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return errors.New("expected an object")
	}
	out := make(setupObject)
	for d.More() {
		token, err := d.Token()
		name, ok := token.(string)
		if err != nil || !ok || out[name] != nil {
			return errors.New("expected unique field names")
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return err
		}
		out[name] = value
	}
	*fields = out
	return nil
}

func (fields setupObject) only(names ...string) bool {
	for key := range fields {
		if !slices.Contains(names, key) {
			return false
		}
	}
	return true
}

func (fields setupObject) explanation() (store.SetupAI, error) {
	var item store.SetupAI
	if raw, ok := fields["optional"]; ok && (string(raw) == "null" || json.Unmarshal(raw, &item.Optional) != nil) {
		return item, errors.New("setup optional must be true or false when supplied")
	}
	if json.Unmarshal(fields["reason"], &item.Reason) == nil {
		item.Reason = strings.TrimSpace(item.Reason)
	}
	if !agent.ValidAccessReason(item.Reason, store.MaxConnectionReasonRunes) {
		return item, fmt.Errorf("each setup reason must be plain text of 1 to %d characters without links, markup or credentials", store.MaxConnectionReasonRunes)
	}
	return item, nil
}

func (ro *Router) parseArtifactSetup(raw json.RawMessage) (*store.ArtifactSetup, error) {
	var fields setupObject
	if json.Unmarshal(raw, &fields) != nil || !fields.only("connections", "ai") {
		return nil, errors.New("setup must be an object containing only connections and ai, each at most once")
	}
	setup := &store.ArtifactSetup{}
	if raw, ok := fields["ai"]; ok {
		var ai setupObject
		if json.Unmarshal(raw, &ai) != nil || !ai.only("reason", "optional") {
			return nil, errors.New("setup.ai accepts only a reason and an optional boolean")
		}
		item, err := ai.explanation()
		if err != nil {
			return nil, err
		}
		if !ro.cfg.Inference.Enabled() {
			return nil, errors.New("built-in AI is unavailable on this Jigsmith instance. Omit setup.ai")
		}
		setup.AI = &item
	}
	if raw, ok := fields["connections"]; ok {
		// The body limit also has to accommodate large HTML documents. Stop
		// at the request limit before decoding a long list of nested objects.
		d := json.NewDecoder(bytes.NewReader(raw))
		if token, err := d.Token(); err != nil || token != json.Delim('[') {
			return nil, errors.New("setup.connections must be a list of objects")
		}
		providers := ro.setupProviders()
		seen := make(map[string]bool)
		for d.More() {
			if len(setup.Connections) >= store.MaxConnectionRequests {
				return nil, fmt.Errorf("setup.connections accepts at most %d objects", store.MaxConnectionRequests)
			}
			var item setupObject
			var provider string
			if d.Decode(&item) != nil || !item.only("provider", "reason", "optional") || json.Unmarshal(item["provider"], &provider) != nil {
				return nil, errors.New("each connection accepts only a provider, a reason and an optional boolean")
			}
			if seen[provider] {
				return nil, errors.New("request each connection provider only once")
			}
			seen[provider] = true
			p := providers.find(provider)
			if !store.ValidConnectionProvider(provider) || !p.Enabled || p.kind == "native" {
				return nil, errors.New("choose an enabled provider ID from list_connections")
			}
			fingerprint := ro.cfg.Connections.RequestFingerprint(provider)
			if fingerprint == "" {
				return nil, errors.New("the requested service is unavailable. Check list_connections again")
			}
			reason, err := item.explanation()
			if err != nil {
				return nil, err
			}
			setup.Connections = append(setup.Connections, store.SetupConnection{
				Provider: provider, Fingerprint: fingerprint, Reason: reason.Reason, Optional: reason.Optional,
			})
			setup.ConnectionSites = append(setup.ConnectionSites, p.Origins...)
		}
	}
	return setup, nil
}

func setupRevisionRequired(w http.ResponseWriter) {
	writeJSON(w, http.StatusPreconditionRequired, map[string]string{
		"code": "precondition_required", "resource": "setup",
		"error": "Read the latest artifact and send its setup_revision as expected_setup_revision with expected_source_revision.",
	})
}

// A setup-only save does not change the HTML revision. Even a rewrite that
// omits the manifest would replace the declaration, so it needs both checks.
// Legacy source-only clients may still save when there is no explicit
// declaration to lose. Pin that observation through the commit too.
func (ro *Router) mcpSetupPrecondition(w http.ResponseWriter, r *http.Request, a *store.Artifact, updates map[string]any, explicit, changed bool) (*string, bool) {
	if g := agentGrantFromCtx(r.Context()); g == nil || !g.Scope().Library {
		return nil, true
	}
	if value, ok := updates["expected_setup_revision"]; ok {
		revision, valid := value.(string)
		if !valid || revision == "" {
			writeError(w, http.StatusBadRequest, "expected_setup_revision must be a nonempty string.")
			return nil, false
		}
		delete(updates, "expected_setup_revision")
		return &revision, true
	}
	if explicit {
		setupRevisionRequired(w)
		return nil, false
	}
	if !changed {
		return nil, true
	}
	current, err := ro.cfg.Store.GetArtifactSetup(r.Context(), a.OwnerID, a.ID)
	if err != nil {
		serverError(w, r, "check library setup revision", err)
		return nil, false
	}
	if current != nil && (current.AI != nil || len(current.Connections) > 0) {
		setupRevisionRequired(w)
		return nil, false
	}
	revision := current.DeclarationRevision()
	return &revision, true
}

// A changed MCP source gets its complete scan even with no declaration.
// A no-op without a declaration preserves the current requests.
func setupForSource(r *http.Request, setup *store.ArtifactSetup, changed bool, sites []string) *store.ArtifactSetup {
	g := agentGrantFromCtx(r.Context())
	if g == nil || !g.Scope().Library || (!changed && setup == nil) {
		return nil
	}
	if setup == nil {
		setup = &store.ArtifactSetup{}
	}
	// The scanner returns a set in map iteration order. Keep the serialized
	// declaration stable so retrying a save cannot interrupt account sign-in.
	slices.Sort(sites)
	setup.Agent, setup.Sites, setup.Updated = g.Prompt(), sites, r.Method == http.MethodPatch
	return setup
}

type mcpSourceMetadata struct {
	ArtifactURL    string              `json:"artifact_url"`
	ThemeMarker    *bool               `json:"theme_marker,omitempty"`
	SetupSupported bool                `json:"setup_supported"`
	SetupRevision  string              `json:"setup_revision,omitempty"`
	Setup          *mcpapi.Manifest    `json:"setup"`
	SetupStatus    *mcpapi.SetupStatus `json:"setup_status"`
}

// A failed follow-up read cannot roll back a committed save. Return the URL
// and revision even if another edit has already superseded the declaration.
// A missing status tells the agent to read back before reporting access.
func (ro *Router) mcpSaveReceipt(ctx context.Context, a *store.Artifact, body string, submitted *store.ArtifactSetup) *mcpSourceMetadata {
	meta, err := ro.mcpSourceResponse(ctx, a, body, submitted)
	if err != nil {
		slog.WarnContext(ctx, "could not confirm artifact setup after save", "artifact_id", a.ID)
	}
	return meta
}

// Return exactly the fields a later edit can resubmit. Provider fingerprints,
// owner actions and other runtime details stay server-side.
func (ro *Router) mcpSourceResponse(ctx context.Context, a *store.Artifact, body string, submitted *store.ArtifactSetup) (*mcpSourceMetadata, error) {
	if g := agentGrantFromCtx(ctx); g == nil || !g.Scope().Library {
		return nil, nil
	}
	meta := &mcpSourceMetadata{
		ArtifactURL:    strings.TrimRight(ro.cfg.AppOrigin, "/") + "/artifacts/" + url.PathEscape(a.ID),
		SetupSupported: true,
	}
	if body == "" {
		var err error
		body, err = ro.readBlobString(ctx, a.SourceBlobID)
		if err != nil {
			return meta, err
		}
	}
	marked := portableui.SupportsThemes(body)
	meta.ThemeMarker = &marked
	setup, err := ro.cfg.Store.GetArtifactSetup(ctx, a.OwnerID, a.ID)
	if err != nil {
		return meta, err
	}
	// Another client may have changed just the manifest after our commit.
	// Never let a receipt silently authorize overwriting that client's work.
	if submitted != nil && !sameSetupDeclaration(submitted, setup) {
		return meta, store.ErrSourceChanged
	}
	manifest := &mcpapi.Manifest{}
	if setup != nil {
		if setup.SourceRevision != a.SourceRevision {
			return meta, store.ErrSourceChanged
		}
		if ai := setup.AI; ai != nil {
			manifest.AI = &mcpapi.RequestDetails{Reason: ai.Reason, Optional: ai.Optional}
		}
		for _, c := range setup.Connections {
			manifest.Connections = append(manifest.Connections, mcpapi.ConnectionRequest{
				Provider: c.Provider, RequestDetails: mcpapi.RequestDetails{Reason: c.Reason, Optional: c.Optional},
			})
		}
	}
	meta.SetupRevision = setup.DeclarationRevision()
	meta.Setup, meta.SetupStatus = manifest, ro.mcpSetupStatus(ctx, a, setup)
	return meta, nil
}

func sameSetupDeclaration(submitted, current *store.ArtifactSetup) bool {
	return current != nil && submitted.Agent == current.Agent &&
		slices.Equal(submitted.Connections, current.Connections) && slices.Equal(submitted.Sites, current.Sites) &&
		((submitted.AI == nil && current.AI == nil) || (submitted.AI != nil && current.AI != nil && *submitted.AI == *current.AI))
}
