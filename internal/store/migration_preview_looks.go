package store

import (
	"context"
	"database/sql"

	"github.com/pressly/goose/v3"
)

// Theme previews applied 063–065 as 059–061. Other previews used the same
// numbers for unrelated features, including hosted actions at 061. Only adopt
// the theme schema we can actually see. A fresh install always uses the SQL.
func adoptPreviewLooks(ctx context.Context, db *sql.DB) error {
	if ok, err := hasTable(ctx, db, "owner_library_look"); err != nil || !ok {
		return err
	}
	var preview bool
	err := db.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM goose_db_version WHERE version_id = 59 AND is_applied)
		   AND NOT EXISTS (SELECT 1 FROM goose_db_version WHERE version_id >= 63 AND is_applied)
		   AND EXISTS (SELECT 1 FROM pragma_table_info('artifacts') WHERE name = 'look')
		   AND EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'trigger' AND name = 'owner_library_look_user_delete')`).Scan(&preview)
	if err != nil || !preview {
		return err
	}

	// Install hosted actions first. Recording 063 before 062 would leave
	// a gap below Goose's high-water mark and prevent the next startup.
	if err := goose.UpToContext(ctx, db, "migrations", 62); err != nil {
		return err
	}

	// Record the equivalent migrations in one atomic statement. The original
	// rows stay intact. Never rerun the six-look CHECK on Nightshade data.
	_, err = db.ExecContext(ctx, `
		WITH preview(old_version, new_version, marker) AS (
			VALUES (59, 63, 'studio'), (60, 64, 'iris'), (61, 65, 'nightshade')
		)
		INSERT INTO goose_db_version (version_id, is_applied)
		SELECT new_version, 1 FROM preview
		WHERE EXISTS (SELECT 1 FROM goose_db_version WHERE version_id = old_version AND is_applied)
		  AND NOT EXISTS (SELECT 1 FROM goose_db_version WHERE version_id = new_version AND is_applied)
		  AND 2 = (SELECT count(*) FROM sqlite_schema
		           WHERE type = 'table' AND name IN ('artifacts', 'owner_library_look')
		             AND instr(sql, quote(marker)) > 0)
		ORDER BY new_version`)
	return err
}
