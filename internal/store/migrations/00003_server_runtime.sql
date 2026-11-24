-- +goose Up
ALTER TABLE servers ADD COLUMN kind TEXT NOT NULL DEFAULT 'server';          -- catalog category: server, proxy, loader, hybrid
ALTER TABLE servers ADD COLUMN hostname TEXT NOT NULL DEFAULT '';            -- routed by the built-in proxy
ALTER TABLE servers ADD COLUMN java_major INTEGER NOT NULL DEFAULT 0;
ALTER TABLE servers ADD COLUMN launch TEXT NOT NULL DEFAULT '';              -- JSON: how to start it (jar or args file)
ALTER TABLE servers ADD COLUMN install_state TEXT NOT NULL DEFAULT 'pending'; -- pending, installing, installed, failed
ALTER TABLE servers ADD COLUMN install_error TEXT NOT NULL DEFAULT '';
ALTER TABLE servers ADD COLUMN eula_accepted_by TEXT;
ALTER TABLE servers ADD COLUMN eula_accepted_at INTEGER;
CREATE UNIQUE INDEX servers_hostname ON servers (hostname) WHERE hostname <> '';
CREATE UNIQUE INDEX servers_node_port ON servers (node_id, port);

-- +goose Down
DROP INDEX servers_node_port;
DROP INDEX servers_hostname;
ALTER TABLE servers DROP COLUMN eula_accepted_at;
ALTER TABLE servers DROP COLUMN eula_accepted_by;
ALTER TABLE servers DROP COLUMN install_error;
ALTER TABLE servers DROP COLUMN install_state;
ALTER TABLE servers DROP COLUMN launch;
ALTER TABLE servers DROP COLUMN java_major;
ALTER TABLE servers DROP COLUMN hostname;
ALTER TABLE servers DROP COLUMN kind;
