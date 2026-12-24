package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/store"
	"github.com/stretchr/testify/assert"
)

func TestServerErrorKeepsDiagnosticsOutOfResponses(t *testing.T) {
	for _, path := range []string{"/api/artifacts", "/api/mobile/library"} {
		w := httptest.NewRecorder()
		serverError(w, httptest.NewRequest(http.MethodGet, path, nil), "test failure", errors.New("internal database detail"))
		assert.Equal(t, http.StatusInternalServerError, w.Code)
		assert.NotContains(t, w.Body.String(), "internal database detail")
		assert.Contains(t, w.Body.String(), "Jigsmith couldn’t complete the request.")
	}
}

func TestConnectionLimitMessages(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want string
	}{
		{store.ErrConnectionLimit, "You’ve reached your connection limit."},
		{fmt.Errorf("internal detail: %w", store.ErrConnectionLimit), "You’ve reached your connection limit."},
		{fmt.Errorf("internal detail: %w", &connectors.ConnectionLimitError{Limit: 2}), "You can have up to 2 connections of this type."},
		{&connectors.ConnectionLimitError{Limit: 0}, "Your account doesn’t allow connections of this type."},
		{&connectors.ConnectionLimitError{Limit: 1}, "You can have 1 connection of this type."},
		{&connectors.ConnectionLimitError{Limit: 2000}, "You can have up to 2,000 connections of this type."},
	} {
		w := httptest.NewRecorder()
		connectionError(w, tt.err)
		assert.Equal(t, http.StatusTooManyRequests, w.Code)
		assert.NotContains(t, w.Body.String(), "internal detail")
		assert.Contains(t, w.Body.String(), tt.want)
	}
}
