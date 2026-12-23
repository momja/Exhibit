package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/momja/Jigsmith/internal/connectors"
	"github.com/momja/Jigsmith/internal/messages"
	"github.com/momja/Jigsmith/internal/secrets"
	"github.com/momja/Jigsmith/internal/store"
)

func upgradeConnections(ctx context.Context, db *store.SQLiteStore, box, previous *secrets.Box) error {
	upgraded, unreadable, err := connectors.UpgradeLegacyCredentials(ctx, db, box, previous)
	if previous != nil && errors.Is(err, connectors.ErrNeedsReconnect) {
		return errors.New(messages.Text(messages.EnglishUS, "cmd.server.connectionLegacySecretFailed"))
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(os.Stdout, messages.Text(messages.EnglishUS, "cmd.server.connectionUpgradeResult",
		"upgraded", messages.Number(messages.EnglishUS, int64(upgraded)),
		"unreadable", messages.Number(messages.EnglishUS, int64(unreadable))))
	return err
}
