package connectors

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/momja/Jigsmith/internal/egress"
	"github.com/momja/Jigsmith/internal/store"
)

const (
	VendorInject         = "inject"
	VendorForward        = "forward"
	VendorNeedsReconnect = "needs_reconnect"
	VendorRateLimited    = "rate_limited"
	VendorRefused        = "refused"
	VendorUpstreamError  = "upstream_error"
)

// VendorError never incorporates vendor response bodies or request URLs. The
// same codes reach the relay, trusted UI and operator activity for each engine.
type VendorError struct {
	Engine     string
	Code       string
	RetryAfter string
	HTTPStatus int
}

func (e *VendorError) Error() string {
	switch e.Code {
	case VendorNeedsReconnect:
		return "managed connection needs to be reconnected"
	case VendorRateLimited:
		return "managed connector request limit reached; retry later"
	case VendorRefused:
		return "managed connector refused this request"
	default:
		return "managed connector is temporarily unavailable"
	}
}
func (e *VendorError) Unwrap() error {
	if e.Code == VendorRefused {
		return errors.Join(ErrEgress, ErrInvalid)
	}
	return nil
}
func vendorFailure(engine, code string) *VendorError { return &VendorError{Engine: engine, Code: code} }

// VendorProvider is operator-reviewed configuration. A copy is pinned to each
// flow and saved connection: changing a provider affects new connections only.
type VendorProvider struct {
	Name         string   `json:"name"`
	Origins      []string `json:"origins"`
	Engine       string   `json:"engine,omitempty"`
	AuthConfigID string   `json:"auth_config_id,omitempty"`
	Toolkit      string   `json:"toolkit,omitempty"`
	DeliveryMode string   `json:"delivery_mode,omitempty"`
	DailyLimit   int      `json:"daily_limit,omitempty"`
	CacheMinutes int      `json:"cache_minutes,omitempty"`
}

func (p VendorProvider) defaults(provider string) VendorProvider {
	if p.Engine == "" {
		p.Engine = "nango"
	}
	if p.DeliveryMode == "" {
		p.DeliveryMode = VendorInject
		if p.Engine == "composio" {
			p.DeliveryMode = VendorForward
		}
	}
	if p.Name == "" {
		p.Name = provider
	}
	if p.Toolkit == "" {
		p.Toolkit = provider
	}
	p.Origins = append([]string{}, p.Origins...)
	return p
}

type VendorConfig struct {
	BaseURL         string // Nango: retained for existing operator configuration.
	SecretKey       string
	ComposioBaseURL string
	ComposioAPIKey  string
	Providers       map[string]VendorProvider
	IdleDays        int
	UserNamespace   string
}

func (v VendorConfig) configured() bool {
	for id, raw := range v.Providers {
		p := raw.defaults(id)
		if v.engineConfigured(p.Engine) {
			return true
		}
	}
	return false
}
func (v VendorConfig) engineConfigured(engine string) bool {
	switch engine {
	case "nango":
		return v.SecretKey != ""
	case "composio":
		return v.ComposioAPIKey != ""
	}
	return false
}
func (v VendorConfig) engineBase(engine string) string {
	switch engine {
	case "nango":
		if v.BaseURL != "" {
			return strings.TrimSuffix(v.BaseURL, "/")
		}
		return "https://api.nango.dev"
	case "composio":
		if v.ComposioBaseURL != "" {
			return strings.TrimSuffix(v.ComposioBaseURL, "/")
		}
		return "https://backend.composio.dev"
	}
	return ""
}
func (v VendorConfig) ownerTag(ownerID int64) string {
	return v.UserNamespace + ":exhibit:" + strconv.FormatInt(ownerID, 10)
}

type VendorSession struct {
	ID           string `json:"session_id"`
	URL          string `json:"url"`
	ExpiresAt    string `json:"expires_at"`
	Provider     string `json:"provider"`
	Engine       string `json:"engine"`
	DeliveryMode string `json:"delivery_mode"`
	ExternalRef  string `json:"-"`
}

type VendorFlowRequest struct {
	ID          string
	OwnerTag    string
	Provider    string
	Spec        VendorProvider
	ExternalRef string
}
type VendorConnectionSpec struct {
	OwnerTag    string
	Provider    string
	ExternalRef string
	Spec        VendorProvider
}

type vendorFlow struct {
	ownerID             int64
	provider            string
	binding             [32]byte
	expires             time.Time
	cleanupExpires      time.Time
	resultID            string
	awaitingReplacement bool
	request             VendorFlowRequest
	setup               SetupContext
	repair              *store.ConnectionRecord
}

type VendorProviderInfo struct {
	Toolkit      string   `json:"-"` // Display the right app even for an operator-defined provider ID.
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Origins      []string `json:"origins"`
	Engine       string   `json:"engine"`
	DeliveryMode string   `json:"delivery_mode"`
}

func (s *Service) VendorProviders() []VendorProviderInfo {
	out := []VendorProviderInfo{}
	if !s.cfg.VendorEnabled {
		return out
	}
	for id, raw := range s.cfg.Vendor.Providers {
		p := raw.defaults(id)
		if !s.cfg.Vendor.engineConfigured(p.Engine) {
			continue
		}
		out = append(out, VendorProviderInfo{ID: id, Toolkit: p.Toolkit, Name: p.Name, Origins: p.Origins, Engine: p.Engine, DeliveryMode: p.DeliveryMode})
	}
	slices.SortFunc(out, func(a, b VendorProviderInfo) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func (s *Service) vendorEngine(id string) (VendorEngine, error) {
	if !s.cfg.VendorEnabled || !s.cfg.Vendor.engineConfigured(id) {
		return nil, ErrDisabled
	}
	switch id {
	case "nango":
		return nangoEngine{s: s}, nil
	case "composio":
		return composioEngine{s: s}, nil
	}
	return nil, ErrInvalid
}
func (s *Service) BeginVendor(ctx context.Context, ownerID int64, provider string, limits Limits) (*VendorSession, error) {
	return s.BeginVendorBound(ctx, ownerID, provider, limits, "direct-service")
}
func (s *Service) BeginVendorBound(ctx context.Context, ownerID int64, provider string, limits Limits, binding string) (*VendorSession, error) {
	return s.BeginVendorFor(ctx, ownerID, provider, limits, binding, SetupContext{})
}

func (s *Service) BeginVendorFor(ctx context.Context, ownerID int64, provider string, limits Limits, binding string, setup SetupContext) (*VendorSession, error) {
	if !s.cfg.VendorEnabled {
		return nil, ErrDisabled
	}
	if ownerID <= 0 || binding == "" {
		return nil, ErrInvalid
	}
	if _, err := s.validateSetup(ctx, ownerID, setup, "vendor", provider); err != nil {
		return nil, err
	}
	raw, ok := s.cfg.Vendor.Providers[provider]
	ownerTag := s.cfg.Vendor.ownerTag(ownerID)
	var repair *store.ConnectionRecord
	if setup.ConnectionID != "" {
		var err error
		repair, err = s.cfg.Store.GetConnection(ctx, ownerID, setup.ConnectionID)
		if err != nil {
			return nil, err
		}
		if repair.Kind != "vendor" || repair.Provider != provider {
			return nil, ErrInvalid
		}
		if setup.Review != nil && !s.matchesConnectionRequest(repair) {
			return nil, store.ErrSetupConflict
		}
		r, c, err := s.readCredential(repair)
		if err != nil {
			return nil, err
		}
		pinned, err := s.vendorConnectionSpec(repair, r, c)
		if err != nil {
			return nil, err
		}
		raw, ownerTag, ok = pinned.Spec, pinned.OwnerTag, true
	}
	if !ok {
		return nil, ErrInvalid
	}
	spec := raw.defaults(provider)
	engine, err := s.vendorEngine(spec.Engine)
	if err != nil {
		return nil, err
	}
	if spec.DeliveryMode != engine.DeliveryMode() {
		return nil, ErrInvalid
	}
	if engine.ID() == "composio" && spec.AuthConfigID == "" {
		return nil, ErrInvalid
	}
	// An unreadable account still occupies a slot even though its public
	// metadata omits the provider and account type. Match the store's limit.
	list, err := s.cfg.Store.ListConnections(ctx, ownerID)
	if err != nil {
		return nil, err
	}
	count := 0
	for _, c := range list {
		if c.Kind == "vendor" && (c.Status == "active" || c.Status == "reconnect") {
			count++
		}
	}
	if repair == nil && limits.Vendor >= 0 && count >= limits.Vendor {
		return nil, &ConnectionLimitError{Limit: limits.Vendor}
	}
	id := randomToken()
	request := VendorFlowRequest{ID: id, OwnerTag: ownerTag, Provider: provider, Spec: spec}
	flow := vendorFlow{ownerID: ownerID, provider: provider, binding: sha256.Sum256([]byte(binding)), expires: s.cfg.Now().Add(30 * time.Minute), request: request, setup: setup, repair: repair}
	release := s.vendorFlowLocks.acquire(id)
	defer release()
	s.mu.Lock()
	for oldID, f := range s.vendorFlows {
		if !f.expires.After(s.cfg.Now()) {
			delete(s.vendorFlows, oldID)
		}
	}
	if len(s.vendorFlows) >= 512 {
		s.mu.Unlock()
		return nil, errors.New("too many pending managed connections; try again later")
	}
	s.vendorFlows[id] = flow
	s.mu.Unlock()
	if err := s.cfg.Store.CreatePendingVendorConnection(ctx, pendingVendorConnection(flow)); err != nil {
		s.mu.Lock()
		delete(s.vendorFlows, id)
		s.mu.Unlock()
		return nil, err
	}
	result, err := engine.Start(ctx, request)
	if result != nil {
		flow.request.ExternalRef = result.ExternalRef
		if expires, parseErr := time.Parse(time.RFC3339, result.ExpiresAt); parseErr == nil {
			flow.cleanupExpires = expires
		}
	}
	if err != nil {
		s.mu.Lock()
		delete(s.vendorFlows, id)
		s.mu.Unlock()
		if flow.request.ExternalRef != "" {
			return nil, errors.Join(err, s.abortVendorFlow(ctx, flow))
		}
		var failure *VendorError
		if engine.ID() == "nango" || errors.As(err, &failure) && failure.HTTPStatus >= 400 && failure.HTTPStatus < 500 && failure.HTTPStatus != http.StatusRequestTimeout {
			// Nango has created only a session whose link was never delivered.
			// An explicit client rejection also did not create a remote account.
			_ = s.cfg.Store.DeletePendingVendorConnection(context.WithoutCancel(ctx), ownerID, id)
		}
		// An indeterminate Composio POST may have created an account even
		// without a usable response. Keep its reconciliation record.
		return nil, err
	}
	if err := s.cfg.Store.UpdatePendingVendorConnection(ctx, pendingVendorConnection(flow)); err != nil {
		return nil, errors.Join(err, s.abortVendorFlow(ctx, flow))
	}
	s.mu.Lock()
	s.vendorFlows[id] = flow
	s.mu.Unlock()
	result.ID = id
	result.Provider = provider
	result.Engine = engine.ID()
	result.DeliveryMode = engine.DeliveryMode()
	return result, nil
}

// CompleteVendor polls only the server-created engine flow. The caller cannot
// supply a remote connection identity, switch its engine, or alter its policy.
func (s *Service) CompleteVendor(ctx context.Context, ownerID int64, binding, id, name string, limits Limits) (*Connection, bool, error) {
	c, ready, _, err := s.CompleteVendorFor(ctx, ownerID, binding, id, name, limits)
	return c, ready, err
}

func (s *Service) CompleteVendorFor(ctx context.Context, ownerID int64, binding, id, name string, limits Limits) (*Connection, bool, *SetupContext, error) {
	if !s.cfg.VendorEnabled {
		return nil, false, nil, ErrDisabled
	}
	s.mu.Lock()
	_, exists := s.vendorFlows[id]
	s.mu.Unlock()
	if !exists {
		return nil, false, nil, ErrInvalid
	}
	release := s.vendorFlowLocks.acquire(id)
	defer release()
	s.mu.Lock()
	flow, ok := s.vendorFlows[id]
	s.mu.Unlock()
	hash := sha256.Sum256([]byte(binding))
	if !ok || flow.ownerID != ownerID || !flow.expires.After(s.cfg.Now()) || subtle.ConstantTimeCompare(hash[:], flow.binding[:]) != 1 {
		return nil, false, nil, fmt.Errorf("%w: managed OAuth session expired or did not match this browser", ErrInvalid)
	}
	if _, err := s.validateSetup(ctx, ownerID, flow.setup, "vendor", flow.provider); err != nil {
		if flow.resultID == "" {
			err = errors.Join(err, s.abortVendorFlow(ctx, flow))
		}
		return nil, false, nil, err
	}
	if flow.resultID != "" {
		record, err := s.cfg.Store.GetConnection(ctx, ownerID, flow.resultID)
		if err != nil {
			return nil, false, nil, err
		}
		c, err := s.metadata(ctx, record)
		return c, true, &flow.setup, err
	}
	if flow.awaitingReplacement {
		return nil, false, &flow.setup, &ReplacementRequired{ID: id}
	}
	engine, err := s.vendorEngine(flow.request.Spec.Engine)
	if err != nil {
		return nil, false, nil, err
	}
	ref, complete, err := engine.Complete(ctx, flow.request)
	if err != nil || !complete {
		return nil, false, nil, err
	}
	flow.request.ExternalRef = ref
	if err := s.cfg.Store.UpdatePendingVendorConnection(ctx, pendingVendorConnection(flow)); err != nil {
		return nil, false, nil, errors.Join(err, s.abortVendorFlow(ctx, flow))
	}
	if flow.repair != nil {
		// A managed reference identifies a vendor authorization, not the
		// underlying user. Pause before transferring any existing access.
		if err := s.checkReplacement(ctx, flow.repair, flow.setup); err != nil {
			return nil, false, nil, errors.Join(err, s.abortVendorFlow(ctx, flow))
		}
		flow.awaitingReplacement = true
		s.mu.Lock()
		s.vendorFlows[id] = flow
		s.mu.Unlock()
		return nil, false, &flow.setup, &ReplacementRequired{ID: id}
	}
	c, err := s.saveReadyVendor(ctx, flow, name, limits)
	if err != nil {
		return nil, false, nil, err
	}
	return c, true, &flow.setup, nil
}

// Caller holds the flow lock. Once the local transaction commits, failure
// to retire the previous authorization is a retryable maintenance job.
func (s *Service) saveReadyVendor(ctx context.Context, flow vendorFlow, name string, limits Limits) (*Connection, error) {
	id := flow.request.ID
	c, err := s.completeVendorFlow(ctx, flow, name, limits)
	if err != nil {
		return nil, errors.Join(err, s.abortVendorFlow(ctx, flow))
	}
	flow.awaitingReplacement = false
	flow.resultID = c.ID
	s.mu.Lock()
	s.vendorFlows[id] = flow
	s.mu.Unlock()
	// If this bookkeeping fails, maintenance recognizes the saved reference
	// and discards the pending row without revoking the adopted account.
	if flow.repair == nil || flow.repair.ExternalRef == flow.request.ExternalRef {
		_ = s.cfg.Store.DeletePendingVendorConnection(ctx, flow.ownerID, id)
	}
	return c, nil
}

func (s *Service) completeVendorFlow(ctx context.Context, flow vendorFlow, name string, limits Limits) (*Connection, error) {
	ownerID, ref := flow.ownerID, flow.request.ExternalRef
	if strings.TrimSpace(name) == "" {
		name = flow.request.Spec.Name
	}
	setup, err := s.validateSetup(ctx, ownerID, flow.setup, "vendor", flow.provider)
	if err != nil {
		return nil, err
	}
	var c *Connection
	if flow.repair != nil {
		lock, _ := s.locks.LoadOrStore(flow.repair.ID, &sync.Mutex{})
		mu := lock.(*sync.Mutex)
		mu.Lock()
		defer mu.Unlock()
		current, lookupErr := s.cfg.Store.GetConnection(ctx, ownerID, flow.repair.ID)
		if lookupErr != nil {
			return nil, lookupErr
		}
		if current.EncryptedSecret != flow.repair.EncryptedSecret || current.RecipeJSON != flow.repair.RecipeJSON {
			return nil, ErrInvalid
		}
		repair, old, readErr := s.prepareRepair(current)
		if readErr != nil {
			return nil, readErr
		}
		previous, specErr := s.vendorConnectionSpec(current, repair.policy, old)
		if specErr != nil {
			return nil, specErr
		}
		if previous.ExternalRef != ref {
			repair.retirement = s.retireVendorAccount(flow, previous)
		}
		repair.setup = setup
		c, err = s.repairCredential(ctx, repair, credential{VendorConnectionID: ref})
		if err == nil && repair.retirement != nil {
			// Cleanup checks ownership and leaves the durable job in place
			// if the provider refuses, times out, or this request is cancelled.
			_ = s.cleanupVendorConnection(ctx, *repair.retirement)
		}
	} else {
		c, err = s.saveVendorForSetup(ctx, ownerID, name, flow.request.Provider, flow.request.OwnerTag, ref, flow.request.Spec, limits, setup)
	}
	return c, err
}

func (s *Service) saveVendor(ctx context.Context, ownerID int64, name, provider, ownerTag, ref string, spec VendorProvider, limits Limits) (*Connection, error) {
	return s.saveVendorForSetup(ctx, ownerID, name, provider, ownerTag, ref, spec, limits, nil)
}

func (s *Service) saveVendorForSetup(ctx context.Context, ownerID int64, name, provider, ownerTag, ref string, spec VendorProvider, limits Limits, setup *store.ConnectionSetup) (*Connection, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 || !validVendorReference(ref) {
		return nil, ErrInvalid
	}
	if spec.DailyLimit < 0 || spec.CacheMinutes < 0 || spec.CacheMinutes > 525600 {
		return nil, ErrInvalid
	}
	spec = spec.defaults(provider)
	engine, err := s.vendorEngine(spec.Engine)
	if err != nil {
		return nil, err
	}
	if spec.DeliveryMode != engine.DeliveryMode() || len(spec.Origins) == 0 || len(spec.Origins) > 8 {
		return nil, ErrInvalid
	}
	for i, entry := range spec.Origins {
		normalized, err := normalizeHTTPSOrigin(entry)
		if err != nil {
			return nil, err
		}
		spec.Origins[i] = normalized
	}
	r := recipe{Origins: append([]string{}, spec.Origins...), Header: "Authorization", Scheme: "Bearer ", Sensitivity: "personal", DailyLimit: spec.DailyLimit, CacheSeconds: spec.CacheMinutes * 60, VendorProvider: provider, VendorEngine: spec.Engine, VendorSpec: &spec, VendorOwnerTag: ownerTag}
	return s.saveForSetup(ctx, ownerID, name, provider, "vendor", r, credential{VendorConnectionID: ref}, limits, setup)
}

func (s *Service) vendorConnectionSpec(rec *store.ConnectionRecord, r recipe, c credential) (VendorConnectionSpec, error) {
	provider := r.VendorProvider
	if provider == "" {
		provider = rec.Provider
	}
	spec := VendorProvider{Name: rec.Name, Origins: append([]string{}, r.Origins...), Engine: rec.Engine}
	if r.VendorSpec != nil {
		spec = *r.VendorSpec
		spec.Origins = append([]string{}, r.VendorSpec.Origins...)
	}
	if rec.Engine != "" {
		spec.Engine = rec.Engine
	} else if r.VendorEngine != "" {
		spec.Engine = r.VendorEngine
	}
	spec = spec.defaults(provider)
	// Migration of older references completes before any vendor calls.
	ref := rec.ExternalRef
	tag := r.VendorOwnerTag
	if tag == "" {
		tag = s.cfg.Vendor.ownerTag(rec.OwnerID)
	}
	if ref == "" || ref != c.VendorConnectionID {
		return VendorConnectionSpec{}, vendorFailure(spec.Engine, VendorNeedsReconnect)
	}
	return VendorConnectionSpec{OwnerTag: tag, Provider: provider, ExternalRef: ref, Spec: spec}, nil
}

// VendorStatus is an explicit health check; listing metadata does not spend a
// vendor API call. Changing configured engines recommends reconnecting while
// the pinned engine remains usable until the user does so.
func (s *Service) VendorStatus(ctx context.Context, ownerID int64, id string) (string, error) {
	rec, err := s.cfg.Store.GetConnection(ctx, ownerID, id)
	if err != nil {
		return "", err
	}
	if rec.Kind != "vendor" {
		return "", ErrInvalid
	}
	r, c, err := s.readCredential(rec)
	if err != nil {
		return "", err
	}
	spec, err := s.vendorConnectionSpec(rec, r, c)
	if err != nil {
		return "", err
	}
	engine, err := s.vendorEngine(spec.Spec.Engine)
	if err != nil {
		return "", err
	}
	status, statusErr := engine.Status(ctx, spec)
	var failure *VendorError
	needsReconnect := status == VendorNeedsReconnect || status == "revoked" || errors.As(statusErr, &failure) && failure.Code == VendorNeedsReconnect
	if needsReconnect {
		if err := s.cfg.Store.MarkVendorConnectionReconnect(ctx, rec.OwnerID, rec.ID); err != nil {
			return "", err
		}
	}
	return status, statusErr
}

func (s *Service) vendorAPIRequest(ctx context.Context, engineID, provider, method, path string, body []byte, operation string) (*egress.Response, error) {
	if !s.cfg.VendorEnabled || !s.cfg.Vendor.engineConfigured(engineID) {
		return nil, ErrDisabled
	}
	baseString := s.cfg.Vendor.engineBase(engineID)
	base, err := url.Parse(baseString)
	if err != nil || base.Scheme != "https" || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
		return nil, vendorFailure(engineID, VendorRefused)
	}
	expected := requestOrigin(base)
	gate, err := s.cfg.GateFactory([]string{expected})
	if err != nil {
		return nil, err
	}
	defer gate.Close()
	req, err := http.NewRequestWithContext(ctx, method, baseString+path, bytes.NewReader(body))
	if err != nil {
		return nil, vendorFailure(engineID, VendorRefused)
	}
	response, err := gate.DoAuthorized(ctx, req, func(hop *http.Request) error {
		if requestOrigin(hop.URL) != expected {
			return ErrEgress
		}
		if err := s.cfg.Store.RecordVendorCall(ctx, engineID, provider, operation, s.cfg.Now()); err != nil {
			return err
		}
		if engineID == "nango" {
			hop.Header.Set("Authorization", "Bearer "+s.cfg.Vendor.SecretKey)
		} else {
			hop.Header.Set("x-api-key", s.cfg.Vendor.ComposioAPIKey)
		}
		hop.Header.Set("Content-Type", "application/json")
		hop.Header.Set("Accept", "application/json")
		return nil
	})
	if err != nil {
		var known *VendorError
		if errors.As(err, &known) {
			return nil, err
		}
		return nil, vendorFailure(engineID, VendorUpstreamError)
	}
	if response.Status < 200 || response.Status >= 300 {
		if method == http.MethodDelete && response.Status == http.StatusNotFound {
			return response, nil
		}
		return nil, vendorHTTPError(engineID, response.Status, response.Header)
	}
	return response, nil
}
func vendorHTTPError(engine string, status int, header http.Header) *VendorError {
	code := VendorUpstreamError
	switch {
	case status == 401:
		code = VendorNeedsReconnect
	case status == 429:
		code = VendorRateLimited
	case status == 403 || status == 400 || status == 404 || status == 409 || status == 422:
		code = VendorRefused
	}
	return &VendorError{Engine: engine, Code: code, RetryAfter: header.Get("Retry-After"), HTTPStatus: status}
}

func (s *Service) deleteVendor(ctx context.Context, rec *store.ConnectionRecord, r recipe, c credential) error {
	spec, err := s.vendorConnectionSpec(rec, r, c)
	if err != nil {
		return err
	}
	engine, err := s.vendorEngine(spec.Spec.Engine)
	if err != nil {
		return err
	}
	revokeErr := engine.Revoke(ctx, spec)
	var failure *VendorError
	if errors.As(revokeErr, &failure) && failure.Code == VendorNeedsReconnect {
		if err := s.cfg.Store.MarkVendorConnectionReconnect(ctx, rec.OwnerID, rec.ID); err != nil {
			return err
		}
	}
	return revokeErr
}

// PruneIdle retains local records on failed remote deletion so cost leakage
// remains visible and retryable. Revocation always uses the saved engine.
func (s *Service) PruneIdle(ctx context.Context) (int, error) {
	if !s.cfg.VendorEnabled {
		return 0, nil
	}
	count, joined := s.cleanupVendorConnections(ctx, 0, s.cfg.Now())
	days := s.cfg.Vendor.IdleDays
	if days <= 0 {
		days = 30
	}
	idle, err := s.cfg.Store.ListIdleVendorConnections(ctx, s.cfg.Now().Add(-time.Duration(days)*24*time.Hour))
	if err != nil {
		return count, errors.Join(joined, err)
	}
	for _, rec := range idle {
		if err = s.Revoke(ctx, rec.OwnerID, rec.ID); err != nil {
			joined = errors.Join(joined, fmt.Errorf("prune connection %s: %w", rec.ID, err))
			continue
		}
		count++
	}
	return count, joined
}

func validVendorReference(ref string) bool {
	if ref == "" || len(ref) > 256 || ref == "." || ref == ".." {
		return false
	}
	for _, c := range ref {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("_-.:@", c)) {
			return false
		}
	}
	return true
}

func (s *Service) vendorOperatorSecrets() []string {
	out := []string{}
	for _, secret := range []string{s.cfg.Vendor.SecretKey, s.cfg.Vendor.ComposioAPIKey} {
		if secret != "" && !slices.Contains(out, secret) {
			out = append(out, secret)
		}
	}
	return out
}
