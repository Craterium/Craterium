-- +goose Up
-- The chat right (send in-game chat from the panel) is new: whoever was
-- granted the console could already do the same with "say" or "tellraw", so
-- console grants get it too. Rights are stored in store.Rights order, which
-- the store restores on read.
UPDATE server_members SET permissions = permissions || ',chat'
WHERE (',' || permissions || ',') LIKE '%,console,%'
  AND (',' || permissions || ',') NOT LIKE '%,chat,%';

-- +goose Down
UPDATE server_members SET permissions = TRIM(REPLACE(',' || permissions || ',', ',chat,', ','), ',');
