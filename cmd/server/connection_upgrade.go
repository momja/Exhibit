package main

import (
	"context"
	"fmt"
	"os"

	"github.com/momja/Exhibit/internal/connectors"
	"github.com/momja/Exhibit/internal/messages"
	"github.com/momja/Exhibit/internal/secrets"
	"github.com/momja/Exhibit/internal/store"
)

func upgradeConnections(ctx context.Context, db *store.SQLiteStore, box *secrets.Box) error {
	upgraded, unreadable, err := connectors.UpgradeLegacyCredentials(ctx, db, box)
	if err != nil {
		return err
	}
	_, err = fmt.Fprint(os.Stdout, messages.Text(messages.EnglishUS, "cmd.server.connectionUpgradeResult", "upgraded", upgraded, "unreadable", unreadable))
	return err
}
