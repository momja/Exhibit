package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestDescribe(t *testing.T) {
	var out bytes.Buffer
	require.NoError(t, run([]string{"describe"}, nil, &out))
	var d struct {
		Protocol  int
		Role      string
		Providers map[string]string `json:"provider_env"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &d))
	require.Equal(t, protocol, d.Protocol)
	require.Contains(t, d.Role, "artifact builder inside Exhibit")
	require.Equal(t, "OPENAI_API_KEY", d.Providers["openai"])
}

func TestRejectBadConfig(t *testing.T) {
	for _, input := range []string{`{"protocol":2}`, `{"typo":"secret-value"}`, `{"api_key":"secret-value"}`} {
		var out bytes.Buffer
		err := run([]string{"serve"}, strings.NewReader(input), &out)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "secret-value")
		require.Empty(t, out.Bytes())
	}
}

func TestLocalInstanceLifetime(t *testing.T) {
	in, send := io.Pipe()
	receive, out := io.Pipe()
	defer send.Close()
	defer receive.Close()
	done := make(chan error, 1)
	go func() {
		err := run([]string{"serve"}, in, out)
		_ = out.CloseWithError(err)
		done <- err
	}()
	cfg := config{Protocol: protocol, WorkDir: filepath.Join(t.TempDir(), "fresh"), Provider: "exhibit-mock", APIKey: "test-secret", PiBin: "pi", Role: "Test role"}
	require.NoError(t, json.NewEncoder(send).Encode(cfg))
	var reply struct {
		Protocol   int
		URL, Token string
		Prompt     string `json:"system_prompt"`
	}
	require.NoError(t, json.NewDecoder(receive).Decode(&reply))
	require.Equal(t, protocol, reply.Protocol)
	require.True(t, strings.HasPrefix(reply.URL, "http://127.0.0.1:"))
	require.NotEmpty(t, reply.Token)
	require.NotContains(t, reply.Prompt, cfg.APIKey)
	require.True(t, strings.HasPrefix(reply.Prompt, cfg.Role))
	client := http.Client{Timeout: 3 * time.Second}
	for _, authorized := range []bool{false, true} {
		req, err := http.NewRequest("GET", reply.URL+"/api/artifacts", nil)
		require.NoError(t, err)
		if authorized {
			req.Header.Set("Authorization", "Bearer "+reply.Token)
		}
		resp, err := client.Do(req)
		require.NoError(t, err)
		resp.Body.Close()
		if authorized {
			require.Equal(t, 200, resp.StatusCode)
		} else {
			require.Equal(t, 401, resp.StatusCode)
		}
	}
	require.NoError(t, send.Close())
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("adapter did not stop on EOF")
	}
	require.Error(t, serve(cfg, strings.NewReader(""), io.Discard), "cannot reuse an existing database")
}
