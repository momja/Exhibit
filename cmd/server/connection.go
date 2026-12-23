package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
)

// Validate the entire command before opening SQLite, which applies migrations.
// Neither maintenance operation needs a provider configuration.
func connectionCommand(ctx context.Context, args []string) error {
	usageErr := errors.New(messages.Text(messages.EnglishUS, "cmd.server.connectionUsage"))
	var ownerID int64
	switch {
	case len(args) == 1 && args[0] == "upgrade":
	case len(args) == 2 && args[0] == "upgrade" && args[1] == "--legacy-secret-stdin":
	case len(args) == 4 && args[0] == "forget-unreadable" && args[3] == "--remote-revoked":
		var err error
		ownerID, err = strconv.ParseInt(args[1], 10, 64)
		if err != nil || ownerID <= 0 || strconv.FormatInt(ownerID, 10) != args[1] || strings.TrimSpace(args[2]) == "" {
			return usageErr
		}
	default:
		return usageErr
	}

	dataDir := getenv("DATA_DIR", "./data")
	box, err := secrets.LoadServer(dataDir, true)
	if err != nil {
		return err
	}
	var previous *secrets.Box
	if len(args) == 2 {
		// Do not echo a secret typed into a terminal. The input is the
		// exact previous environment value supplied through a pipe or file.
		info, err := os.Stdin.Stat()
		if err != nil || info.Mode()&os.ModeCharDevice != 0 {
			return errors.New(messages.Text(messages.EnglishUS, "cmd.server.connectionLegacySecretInput"))
		}
		previous, err = secrets.ReadShortSecret(os.Stdin)
		if err != nil {
			return errors.New(messages.Text(messages.EnglishUS, "cmd.server.connectionLegacySecretInput"))
		}
	}
	path := dataDir + "/app.db"
	if _, err := os.Stat(path); err != nil {
		return err
	}
	db, err := store.OpenSQLite(path)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()

	if args[0] == "upgrade" {
		return upgradeConnections(ctx, db, box, previous)
	}
	err = connectors.ForgetUnreadableConnection(ctx, db, box, ownerID, args[2])
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, connectors.ErrInvalid) {
		return errors.New(messages.Text(messages.EnglishUS, "cmd.server.connectionRecoveryRefused"))
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, messages.Text(messages.EnglishUS, "cmd.server.connectionForgotten"))
	return nil
}
