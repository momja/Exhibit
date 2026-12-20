package connectors

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/momja/Exhibit/internal/store"
	"golang.org/x/oauth2"
)

// OAuthProvider is operator configuration, never an artifact or agent recipe.
// GitHub is the first built-in provider; endpoint overrides enable enterprise
// instances and mock-provider verification without changing authorization code.
type OAuthProvider struct {
	ClientID     string
	ClientSecret string
	AuthURL      string
	TokenURL     string
	APIOrigin    string
	RevokeURL    string
	Scopes       []string
	RedirectURL  string
}

func (p OAuthProvider) defaults() OAuthProvider {
	if p.AuthURL == "" {
		p.AuthURL = "https://github.com/login/oauth/authorize"
	}
	if p.TokenURL == "" {
		p.TokenURL = "https://github.com/login/oauth/access_token"
	}
	if p.APIOrigin == "" {
		p.APIOrigin = "https://api.github.com"
	}
	if p.RevokeURL == "" {
		p.RevokeURL = "https://api.github.com/applications/" + url.PathEscape(p.ClientID) + "/token"
	}
	if len(p.Scopes) == 0 {
		p.Scopes = []string{"read:user"}
	}
	return p
}
func (p OAuthProvider) oauthConfig(redirect string) *oauth2.Config {
	if p.RedirectURL != "" {
		redirect = p.RedirectURL
	}
	return &oauth2.Config{ClientID: p.ClientID, ClientSecret: p.ClientSecret, Endpoint: oauth2.Endpoint{AuthURL: p.AuthURL, TokenURL: p.TokenURL, AuthStyle: oauth2.AuthStyleInParams}, RedirectURL: redirect, Scopes: p.Scopes}
}

type oauthFlow struct {
	ownerID                  int64
	binding                  [32]byte
	verifier, name, redirect string
	expires                  time.Time
	setup                    SetupContext
	repair                   *credentialRepair
	code                     string // Held only until a replacement is confirmed or expires.
}

func randomToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("operating system random source unavailable")
	}
	return base64.RawURLEncoding.EncodeToString(b[:])
}

func (s *Service) BeginOAuth(ctx context.Context, ownerID int64, binding, name, redirect string) (string, error) {
	return s.BeginOAuthFor(ctx, ownerID, binding, name, redirect, SetupContext{})
}

func (s *Service) BeginOAuthFor(ctx context.Context, ownerID int64, binding, name, redirect string, setup SetupContext) (string, error) {
	if !s.cfg.OAuthEnabled || s.cfg.GitHub.ClientID == "" || s.cfg.GitHub.ClientSecret == "" {
		return "", ErrDisabled
	}
	if binding == "" || ownerID <= 0 {
		return "", ErrInvalid
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "GitHub"
	}
	if len(name) > 100 {
		return "", ErrInvalid
	}
	if _, err := s.validateSetup(ctx, ownerID, setup, "oauth", "github"); err != nil {
		return "", err
	}
	var repair *credentialRepair
	if setup.ConnectionID != "" {
		rec, err := s.cfg.Store.GetConnection(ctx, ownerID, setup.ConnectionID)
		if err != nil {
			return "", err
		}
		repair, _, err = s.prepareRepair(rec)
		if err != nil {
			return "", err
		}
		if rec.Kind != "oauth" || rec.Provider != "github" || len(repair.policy.Origins) != 1 || repair.policy.Origins[0] != s.cfg.GitHub.APIOrigin {
			return "", fmt.Errorf("%w: the saved service must match this sign-in provider", ErrInvalid)
		}
		name = rec.Name
	}
	flow := oauthFlow{ownerID: ownerID, binding: sha256.Sum256([]byte(binding)), verifier: oauth2.GenerateVerifier(), name: name, redirect: redirect, expires: s.cfg.Now().Add(10 * time.Minute), setup: setup, repair: repair}
	state := randomToken()
	s.mu.Lock()
	for key, f := range s.flows {
		if !f.expires.After(s.cfg.Now()) {
			delete(s.flows, key)
		}
	}
	if len(s.flows) >= 1024 {
		s.mu.Unlock()
		return "", errors.New("too many pending OAuth connections; try again later")
	}
	s.flows[state] = flow
	s.mu.Unlock()
	return s.cfg.GitHub.oauthConfig(redirect).AuthCodeURL(state, oauth2.S256ChallengeOption(flow.verifier)), nil
}

func (s *Service) CompleteOAuth(ctx context.Context, ownerID int64, binding, state, code string, limits Limits) (*Connection, error) {
	c, _, err := s.CompleteOAuthFor(ctx, ownerID, binding, state, code, limits)
	return c, err
}

// A non-nil setup is returned only for a verified browser-bound flow. It lets
// the UI return to the originating tool even after provider refusal.
func (s *Service) CompleteOAuthFor(ctx context.Context, ownerID int64, binding, state, code string, limits Limits) (*Connection, *SetupContext, error) {
	if !s.cfg.OAuthEnabled {
		return nil, nil, ErrDisabled
	}
	s.mu.Lock()
	flow, ok := s.flows[state]
	if ok && flow.code == "" {
		delete(s.flows, state)
	} else {
		ok = false // A pending replacement cannot be replayed as a callback.
	}
	s.mu.Unlock()
	hash := sha256.Sum256([]byte(binding))
	if !ok || state == "" || flow.ownerID != ownerID || !flow.expires.After(s.cfg.Now()) || subtle.ConstantTimeCompare(hash[:], flow.binding[:]) != 1 {
		return nil, nil, fmtOAuthState()
	}
	if _, err := s.validateSetup(ctx, ownerID, flow.setup, "oauth", "github"); err != nil {
		if errors.Is(err, store.ErrSetupConflict) {
			return nil, &flow.setup, err
		}
		return nil, nil, err
	}
	if code == "" {
		return nil, &flow.setup, fmtOAuthState()
	}
	if flow.repair != nil {
		if err := s.checkReplacement(ctx, flow.repair.record, flow.setup); err != nil {
			return nil, &flow.setup, err
		}
		// A login can select a different GitHub principal. Keep the short-
		// lived code server-side and exchange it only after the owner agrees.
		id := randomToken()
		flow.code = code
		s.mu.Lock()
		s.flows[id] = flow
		s.mu.Unlock()
		return nil, &flow.setup, &ReplacementRequired{ID: id}
	}
	return s.exchangeOAuth(ctx, flow, code, limits)
}

func (s *Service) exchangeOAuth(ctx context.Context, flow oauthFlow, code string, limits Limits) (*Connection, *SetupContext, error) {
	ownerID := flow.ownerID
	ctx = context.WithValue(ctx, oauth2.HTTPClient, s.oauthClient())
	token, err := s.cfg.GitHub.oauthConfig(flow.redirect).Exchange(ctx, code, oauth2.VerifierOption(flow.verifier))
	if err != nil {
		return nil, &flow.setup, errors.New("GitHub authorization could not be completed; reconnect from Exhibit")
	}
	setup, err := s.validateSetup(ctx, ownerID, flow.setup, "oauth", "github")
	if err != nil {
		if errors.Is(err, store.ErrSetupConflict) {
			return nil, &flow.setup, err
		}
		return nil, nil, err
	}
	raw, err := json.Marshal(token)
	if err != nil {
		return nil, &flow.setup, err
	}
	var c *Connection
	if flow.repair != nil {
		lock, _ := s.locks.LoadOrStore(flow.repair.record.ID, &sync.Mutex{})
		mu := lock.(*sync.Mutex)
		mu.Lock()
		defer mu.Unlock()
		flow.repair.setup = setup
		c, err = s.repairCredential(ctx, flow.repair, credential{OAuthToken: raw})
	} else {
		c, err = s.saveForSetup(ctx, ownerID, flow.name, "github", "oauth", recipe{Origins: []string{s.cfg.GitHub.APIOrigin}, Header: "Authorization", Scheme: "Bearer ", Sensitivity: "personal"}, credential{OAuthToken: raw}, limits, setup)
	}
	return c, &flow.setup, err
}
func fmtOAuthState() error {
	return fmt.Errorf("%w: OAuth state expired or did not match this browser session", ErrInvalid)
}

// oauthTransport sends acquisition, refresh and revocation through the same
// dial-time gate used by relay requests. Its trusted headers come from oauth2,
// never from the artifact's postMessage payload.
type oauthTransport struct{ s *Service }

func (t oauthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	expected := requestOrigin(req.URL)
	gate, err := t.s.cfg.GateFactory([]string{expected})
	if err != nil {
		return nil, err
	}
	defer gate.Close()
	headers := req.Header.Clone()
	response, err := gate.DoAuthorized(req.Context(), req, func(hop *http.Request) error {
		if requestOrigin(hop.URL) != expected {
			return ErrEgress
		}
		for key, values := range headers {
			hop.Header[key] = append([]string{}, values...)
		}
		return nil
	})
	if err != nil {
		return nil, errors.New("OAuth provider request failed")
	}
	return &http.Response{StatusCode: response.Status, Status: response.StatusText, Header: response.Header, Body: io.NopCloser(bytes.NewReader(response.Body)), ContentLength: int64(len(response.Body)), Request: req}, nil
}
func (s *Service) oauthClient() *http.Client {
	return &http.Client{Transport: oauthTransport{s: s}, Timeout: 20 * time.Second}
}

type oauthEngine struct{ s *Service }

func (e oauthEngine) Authorize(ctx context.Context, req *http.Request, rec *store.ConnectionRecord, r recipe, c *credential) error {
	if !e.s.cfg.OAuthEnabled {
		return ErrDisabled
	}
	if requestOrigin(req.URL) != e.s.cfg.GitHub.APIOrigin {
		return ErrEgress
	}
	var current oauth2.Token
	if err := json.Unmarshal(c.OAuthToken, &current); err != nil {
		return errors.New("invalid stored OAuth token")
	}
	ctx = context.WithValue(ctx, oauth2.HTTPClient, e.s.oauthClient())
	token, err := e.s.cfg.GitHub.oauthConfig("").TokenSource(ctx, &current).Token()
	if err != nil {
		return errors.New("GitHub connection needs to be reconnected")
	}
	if token.AccessToken != current.AccessToken || token.RefreshToken != current.RefreshToken || !token.Expiry.Equal(current.Expiry) {
		raw, err := json.Marshal(token)
		if err != nil {
			return err
		}
		c.OAuthToken = raw
		sealed, err := sealCredential(e.s.cfg.Box, rec, r, *c)
		if err != nil {
			return err
		}
		if err = e.s.cfg.Store.UpdateConnectionSecret(ctx, rec.OwnerID, rec.ID, sealed); err != nil {
			return err
		}
	}
	c.Value = token.AccessToken
	return (NativeEngine{}).Authorize(ctx, req, rec, r, c)
}

func (s *Service) Revoke(ctx context.Context, ownerID int64, id string) error {
	rec, err := s.cfg.Store.GetConnection(ctx, ownerID, id)
	if err != nil {
		return err
	}
	lock, _ := s.locks.LoadOrStore(id, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	mu.Lock()
	defer mu.Unlock()
	rec, err = s.cfg.Store.GetConnection(ctx, ownerID, id)
	if err != nil {
		return err
	}
	// Even a local-only deletion relies on the account kind. Verify it before
	// deciding whether a remote authorization also needs to be revoked.
	policy, c, err := s.readCredential(rec)
	if err != nil {
		return err
	}
	switch rec.Kind {
	case "native":
		// No remote authorization to revoke.
	case "oauth":
		if !s.cfg.OAuthEnabled {
			return ErrDisabled
		}
		var token oauth2.Token
		if err = json.Unmarshal(c.OAuthToken, &token); err != nil {
			return err
		}
		body, _ := json.Marshal(map[string]string{"access_token": token.AccessToken})
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, s.cfg.GitHub.RevokeURL, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/vnd.github+json")
		req.SetBasicAuth(s.cfg.GitHub.ClientID, s.cfg.GitHub.ClientSecret)
		resp, err := s.oauthClient().Do(req)
		if err != nil {
			return errors.New("GitHub token could not be revoked; retry or revoke it in GitHub settings")
		}
		defer resp.Body.Close()
		if resp.StatusCode != 204 && resp.StatusCode != 404 {
			return errors.New("GitHub token could not be revoked; retry or revoke it in GitHub settings")
		}
	case "vendor":
		if err = s.deleteVendor(ctx, rec, policy, c); err != nil {
			return err
		}
	default:
		return ErrNeedsReconnect
	}
	var fingerprint string
	if rec.Kind != "native" && s.requestProvider(rec, policy) != "" {
		fingerprint = s.RequestFingerprint(rec.Provider)
	}
	if err = s.cfg.Store.RevokeConnection(ctx, rec, fingerprint); err != nil {
		return err
	}
	s.mu.Lock()
	for token, b := range s.standins {
		if b.connectionID == id {
			delete(s.standins, token)
		}
	}
	s.mu.Unlock()
	s.locks.Delete(id)
	return nil
}

// These helpers keep callers' error mapping independent of provider messages.
func ErrorStatus(err error) int {
	if errors.Is(err, ErrNeedsReconnect) {
		return http.StatusConflict
	}
	var vendorErr *VendorError
	if errors.As(err, &vendorErr) {
		switch vendorErr.Code {
		case VendorNeedsReconnect:
			return http.StatusConflict
		case VendorRateLimited:
			return http.StatusTooManyRequests
		case VendorRefused:
			return http.StatusForbidden
		default:
			return http.StatusBadGateway
		}
	}
	switch {
	case errors.Is(err, ErrDisabled):
		return 404
	case errors.Is(err, store.ErrNotFound):
		return 404
	case errors.Is(err, store.ErrConnectionLimit), errors.Is(err, store.ErrConnectionQuota), errors.Is(err, store.ErrConnectorProposalLimit):
		return 429
	case errors.Is(err, ErrEgress), errors.Is(err, ErrStandin):
		return 403
	case errors.Is(err, store.ErrConnectionSharing), errors.Is(err, store.ErrConnectionOverlap), errors.Is(err, store.ErrConnectionDuplicate), errors.Is(err, store.ErrSetupConflict):
		return 409
	case errors.As(err, new(*CredentialOriginError)):
		// The save is refused, but the refusal is answerable: the same request
		// with confirm_origin_mismatch set succeeds.
		return 409
	case errors.Is(err, ErrInvalid):
		return 400
	default:
		return 502
	}
}

// ErrorCode is stable across vendor engines and never exposes provider text.
func ErrorCode(err error) string {
	if errors.Is(err, ErrNeedsReconnect) {
		return VendorNeedsReconnect
	}
	var vendorErr *VendorError
	if errors.As(err, &vendorErr) {
		return vendorErr.Code
	}
	switch {
	case errors.Is(err, store.ErrConnectionQuota), errors.Is(err, store.ErrConnectionLimit):
		return VendorRateLimited
	case errors.Is(err, ErrEgress), errors.Is(err, ErrStandin):
		return VendorRefused
	}
	return ""
}
