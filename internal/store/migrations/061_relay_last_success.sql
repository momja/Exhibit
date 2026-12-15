-- +goose Up
-- Last attempt and last confirmed save are different clocks. Older rows
-- cannot establish a success if the last attempt failed, even after a 2xx.
ALTER TABLE relay_schedules ADD COLUMN last_success_at INTEGER NOT NULL DEFAULT 0;
UPDATE relay_schedules SET last_success_at = last_run_at
WHERE last_status BETWEEN 200 AND 299 AND last_error = '';

-- +goose StatementBegin
CREATE TRIGGER relay_schedule_new_source AFTER UPDATE OF url, state_key ON relay_schedules
WHEN OLD.url != NEW.url OR OLD.state_key != NEW.state_key
BEGIN
    UPDATE relay_schedules SET last_run_at = 0, last_success_at = 0, last_error = '', last_status = 0
    WHERE id = NEW.id;
END;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER relay_schedule_new_source;
ALTER TABLE relay_schedules DROP COLUMN last_success_at;
