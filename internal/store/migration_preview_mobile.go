package store

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

// Preview builds used numbers that other branches also shipped. Require both
// the old ledger entry and a trigger unique to the corresponding mobile schema.
// Keep the old entry so a preview database can be identified after an upgrade.
func adoptPreviewMobile(ctx context.Context, db *sql.DB) error {
	if ok, err := hasTable(ctx, db, "mobile_devices"); err != nil || !ok {
		return err
	}
	for _, m := range []struct {
		old, current int64
		trigger      string
	}{
		{59, 66, "mobile_end_legacy"},
		{60, 67, "home_content"},
		{61, 68, "relay_schedule_new_source"},
	} {
		var adopt bool
		err := db.QueryRowContext(ctx, `
			SELECT EXISTS (SELECT 1 FROM goose_db_version WHERE version_id = ? AND is_applied)
			   AND EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'trigger' AND name = ?)
			   AND NOT EXISTS (SELECT 1 FROM goose_db_version WHERE version_id = ? AND is_applied)`,
			m.old, m.trigger, m.current).Scan(&adopt)
		if err != nil {
			return err
		}
		if !adopt {
			continue
		}

		// Apply earlier releases first. Goose refuses to fill gaps below
		// the highest applied version, including hosted actions at 062.
		if err := goose.UpToContext(ctx, db, "migrations", m.current-1); err != nil {
			return err
		}
		if _, err := db.ExecContext(ctx, "INSERT INTO goose_db_version (version_id, is_applied) VALUES (?, 1)", m.current); err != nil {
			return err
		}
	}
	return nil
}
