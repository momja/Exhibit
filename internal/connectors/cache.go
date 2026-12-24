package connectors

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/momja/Jigsmith/internal/egress"
	"github.com/momja/Jigsmith/internal/store"
)

// Store no credentials or viewer handles. Each provider credential echo becomes
// a random marker chosen after the response arrives. Operator keys are always
// redacted, so their echoes cannot become stand-ins after key rotation.
type cachedResponse struct {
	*egress.Response
	Marker string `json:"marker"`
}

func encodeConnectionCache(response *egress.Response, r recipe, c credential) ([]byte, error) {
	// The marker must fit wherever a neutral redaction would fit. Body
	// replacement allocates a new slice, but headers are scrubbed in place.
	marker := randomToken()[:len(redactedCredential)]
	clean := *response
	clean.Header = response.Header.Clone()
	if err := replaceResponse(&clean, responseScrubber(r, c, marker)); err != nil {
		return nil, err
	}
	raw, err := json.Marshal(cachedResponse{Response: &clean, Marker: marker})
	if err != nil {
		return nil, err
	}
	if len(raw) > maxConnectionCacheJSONBytes {
		return nil, ErrResponseSize
	}
	return raw, nil
}

func (s *Service) cachedConnectionResponse(ctx context.Context, rec *store.ConnectionRecord, viewerID int64, hash string, operatorKeys []string) (*egress.Response, error) {
	sealed, err := s.cfg.Store.GetConnectionCache(ctx, rec.ID, hash, s.cfg.Now())
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	plain, err := s.openCache(rec, hash, sealed)
	if err != nil {
		return nil, errors.New("connection cache could not be decrypted")
	}
	cached, err := decodeCachedResponse(plain)
	if err != nil {
		return nil, err
	}
	if len(cached.Marker) != len(redactedCredential) || responseForbidsCaching(cached.Header) {
		return nil, s.cfg.Store.DeleteConnectionCache(ctx, rec.ID, hash)
	}
	// Resolve the per-entry marker for the current viewer. Recheck operator
	// keys in case they changed since the write.
	echo := credential{Value: cached.Marker, ExtraSecrets: operatorKeys}
	if err := s.scrubResponse(rec, viewerID, recipe{}, echo, cached.Response); err != nil {
		return nil, err
	}
	if err := s.cfg.Store.TouchConnection(ctx, rec.ID); err != nil {
		return nil, err
	}
	return cached.Response, nil
}

// Read cached body data as encoded text first, so an old oversized cache entry
// cannot allocate an oversized decoded body before the response limit runs.
func decodeCachedResponse(plain string) (*cachedResponse, error) {
	if len(plain) > maxConnectionCacheJSONBytes {
		return nil, ErrResponseSize
	}
	var envelope struct {
		Status     int
		StatusText string
		Header     http.Header
		Body       string
		URL        string
		Marker     string `json:"marker"`
	}
	if json.Unmarshal([]byte(plain), &envelope) != nil {
		return nil, errors.New("connection cache contains an invalid response")
	}
	response := &egress.Response{Status: envelope.Status, StatusText: envelope.StatusText, Header: envelope.Header, URL: envelope.URL}
	if err := responseSizeAllowed(response); err != nil {
		return nil, err
	}
	encoded := envelope.Body
	if len(encoded)%4 != 0 || strings.ContainsAny(encoded, "\r\n") {
		return nil, errors.New("connection cache contains an invalid response")
	}
	padding := 0
	for i := len(encoded) - 1; i >= 0 && encoded[i] == '='; i-- {
		padding++
	}
	if padding > 2 || strings.Contains(encoded[:len(encoded)-padding], "=") {
		return nil, errors.New("connection cache contains an invalid response")
	}
	size := base64.StdEncoding.DecodedLen(len(encoded)) - padding
	if size > maxConnectionResponseBytes {
		return nil, ErrResponseSize
	}
	// With padding restricted to the last two positions, the exact decoded
	// length is known before allocation, including the 4 MiB boundary case.
	body := make([]byte, size)
	n, err := base64.StdEncoding.Decode(body, []byte(encoded))
	if err != nil {
		return nil, errors.New("connection cache contains an invalid response")
	}
	response.Body = body[:n]
	return &cachedResponse{Response: response, Marker: envelope.Marker}, nil
}
