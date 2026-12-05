-- +goose Up
-- Ops waiting in the limbo see the starting server's console in chat (after
-- the limbo verified their account with Mojang). On unless turned off.
ALTER TABLE servers ADD COLUMN limbo_op_logs INTEGER NOT NULL DEFAULT 1;

-- +goose Down
ALTER TABLE servers DROP COLUMN limbo_op_logs;
