package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/momja/Jigsmith/internal/agentguidance"
	"github.com/momja/Jigsmith/internal/exhibitcompat"
	"github.com/momja/Jigsmith/internal/mcpserver"
	"github.com/momja/Jigsmith/internal/messages"
)

func serve() error {
	maxBody := mcpserver.DefaultMaxRequestBodyBytes
	if raw := os.Getenv("MAX_REQUEST_BODY_BYTES"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || value <= 0 {
			return fmt.Errorf("%s", messages.Text(messages.EnglishUS, "cmd.jigsmithMcp.maxBodyPositive"))
		}
		maxBody = value
	}
	aiKinds, err := agentguidance.ParseAIKinds(exhibitcompat.Getenv("JIGSMITH_AI_KINDS"))
	if err != nil {
		return fmt.Errorf("JIGSMITH_AI_KINDS: %w", err)
	}
	handler, err := mcpserver.NewHTTPHandler(mcpserver.HTTPConfig{
		BaseURL: exhibitcompat.Getenv("JIGSMITH_URL"), PublicURL: os.Getenv("MCP_PUBLIC_URL"),
		JigsmithPublicURL: exhibitcompat.Getenv("JIGSMITH_PUBLIC_URL"),
		Version:           version(), MaxRequestBodyBytes: maxBody, AIKinds: aiKinds,
	})
	if err != nil {
		return err
	}
	addr := os.Getenv("MCP_ADDR")
	if addr == "" {
		addr = ":8090"
	}
	server := &http.Server{
		Addr: addr, Handler: handler, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 5 * time.Minute, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 64 << 10,
		// No write timeout: MCP uses long-lived SSE responses.
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			// Close also interrupts idle SSE streams; sessions are ephemeral and the
			// client reconnects to initialize after the service restarts.
			_ = server.Close()
		case <-done:
		}
	}()
	slog.Info("MCP service listening", "addr", addr)
	err = server.ListenAndServe()
	if err == http.ErrServerClosed {
		return nil
	}
	return err
}
