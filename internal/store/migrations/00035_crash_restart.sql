-- +goose Up
-- Restart after a crash (internal/crashwatch): on for every server, existing
-- ones included; at most crash_max restarts within crash_window_minutes,
-- then the server stays down until someone starts it.
ALTER TABLE servers ADD COLUMN crash_restart INTEGER NOT NULL DEFAULT 1;
ALTER TABLE servers ADD COLUMN crash_max INTEGER NOT NULL DEFAULT 3;
ALTER TABLE servers ADD COLUMN crash_window_minutes INTEGER NOT NULL DEFAULT 10;
-- channels that tell about crashes also tell when the panel gives up
UPDATE notify_channels SET events = json_insert(events, '$[#]', 'server.crash_loop')
WHERE json_valid(events)
  AND EXISTS (SELECT 1 FROM json_each(notify_channels.events) WHERE value = 'server.crashed')
  AND NOT EXISTS (SELECT 1 FROM json_each(notify_channels.events) WHERE value = 'server.crash_loop');

-- +goose Down
UPDATE notify_channels SET events = (SELECT json_group_array(value) FROM json_each(notify_channels.events) WHERE value != 'server.crash_loop')
WHERE json_valid(events);
ALTER TABLE servers DROP COLUMN crash_window_minutes;
ALTER TABLE servers DROP COLUMN crash_max;
ALTER TABLE servers DROP COLUMN crash_restart;
