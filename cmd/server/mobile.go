package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/momja/Jigsmith/internal/api"
	"github.com/momja/Jigsmith/internal/exhibitcompat"
	"github.com/momja/Jigsmith/internal/logging"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/store"
)

// Preserve the default-admin bootstrap unless the operator explicitly
// requests the old proxy-only mode. Pairing alone never turns off login.
func legacyNoLogin() bool {
	if exhibitcompat.Getenv("JIGSMITH_LEGACY_NO_LOGIN") != "1" {
		return false
	}
	if token := os.Getenv("AUTH_TOKEN"); token == "" || token == "dev-token" {
		fatal("legacy proxy mode", errors.New(messages.Text(messages.EnglishUS, "cmd.server.legacyProxyNeedsToken")))
	}
	slog.Warn("legacy proxy mode enabled, browser access requires protection at the reverse proxy")
	return true
}

// Legacy pairing is an operator console operation. The implicit browser
// principal, even with the server's service bearer, cannot issue a code.
func mobileCommand(args []string) {
	if len(args) < 1 {
		fatal("mobile", errors.New(messages.Text(messages.EnglishUS, "cmd.server.mobileUsage")))
	}
	logging.Configure(slog.LevelWarn)
	st, err := store.OpenSQLite(getenv("DATA_DIR", "./data") + "/app.db")
	if err != nil {
		fatal("open store", err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()
	switch args[0] {
	case "code":
		issuer := os.Getenv("APP_ORIGIN")
		config := api.MobileConfigFromEnv()
		users, err := st.ListUsers(ctx)
		if err != nil {
			fatal("list users", err)
		}
		if config.StopEnrollment || !config.LegacyPairing || !strings.HasPrefix(issuer, "https://") || len(users) > 0 {
			fatal("mobile code", errors.New(messages.Text(messages.EnglishUS, "cmd.server.mobileCodeRequirements")))
		}
		code, err := st.CreatePairingCode(ctx, issuer)
		if err != nil {
			fatal("mobile code", err)
		}
		fmt.Fprintln(os.Stderr, messages.Text(messages.EnglishUS, "cmd.server.pairingCodeNote"))
		fmt.Println(code)
	case "cancel":
		if err := st.CancelPairing(ctx); err != nil {
			fatal("cancel code", err)
		}
	case "list":
		devices, err := st.MobileDevices(ctx, 1)
		if err != nil {
			fatal("list devices", err)
		}
		for _, d := range devices {
			lastUse := messages.Date(messages.EnglishUS, time.Unix(d.LastUsed, 0).UTC(), messages.DateTimeUTC)
			fmt.Printf("%s\t%s\t%s\n", d.ID, d.Label, lastUse)
		}
	case "revoke":
		if len(args) != 2 {
			fatal("revoke", errors.New(messages.Text(messages.EnglishUS, "cmd.server.revokeNeedsDevice")))
		}
		if err := st.RevokeDevice(ctx, 1, args[1]); err != nil {
			fatal("revoke", err)
		}
	default:
		fatal("mobile", errors.New(messages.Text(messages.EnglishUS, "cmd.server.mobileUsage")))
	}
}
