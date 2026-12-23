// Command jigsmith-mcp runs the optional Streamable HTTP MCP service.
// Configure it with JIGSMITH_URL, JIGSMITH_PUBLIC_URL, MCP_PUBLIC_URL, MCP_ADDR and
// MAX_REQUEST_BODY_BYTES, plus JIGSMITH_AI_KINDS ("complete,decide", or a
// subset, and "images" when complete() accepts images) naming the
// window.jigsmith.ai kinds the core offers, so the agent instructions teach
// them. Each request supplies its own library grant;
// the service holds no authority, database or secrets of its own.
package main

import (
	"fmt"
	"log/slog"
	"os"
	"runtime/debug"

	"github.com/momja/Jigsmith/internal/messages"
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, messages.Text(messages.EnglishUS, "cmd.jigsmithMcp.usage"))
		os.Exit(2)
	}
	if err := serve(); err != nil {
		slog.Error("jigsmith-mcp stopped", "err", err)
		os.Exit(1)
	}
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "devel"
}
