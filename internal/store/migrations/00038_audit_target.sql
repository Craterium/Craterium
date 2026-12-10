-- +goose Up
-- the activity log of one server reads by target, newest first
CREATE INDEX audit_log_target_at ON audit_log (target, at);

-- +goose Down
DROP INDEX audit_log_target_at;
