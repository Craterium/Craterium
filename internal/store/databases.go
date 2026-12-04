package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/Craterium/Craterium/pkg/serverdb"
)

// ServerDatabase is a server's own MariaDB (see migration 00015).
type ServerDatabase struct {
	ServerID     string
	Enabled      bool
	HostPort     int
	Name         string
	User         string
	Password     string
	RootPassword string
	Image        string
	ImageDigest  string
	MemoryMB     int
	Backup       bool // include a dump in the server's backups
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// Spec is what the node needs to run the database.
func (d *ServerDatabase) Spec() serverdb.Spec {
	return serverdb.Spec{
		ServerID: d.ServerID, Image: d.Image, MemoryMB: d.MemoryMB, HostPort: d.HostPort,
		Database: d.Name, User: d.User, Password: d.Password, RootPassword: d.RootPassword,
	}
}

const dbCols = `server_id, enabled, host_port, db_name, db_user, password, root_password, image, image_digest, memory_mb, backup, created_at, updated_at`

// ServerDatabase returns a server's database, or ErrNotFound.
func (s *Store) ServerDatabase(ctx context.Context, serverID string) (*ServerDatabase, error) {
	var d ServerDatabase
	var created, updated int64
	err := s.db.QueryRowContext(ctx, `SELECT `+dbCols+` FROM server_databases WHERE server_id = ?`, serverID).Scan(
		&d.ServerID, &d.Enabled, &d.HostPort, &d.Name, &d.User, &d.Password, &d.RootPassword,
		&d.Image, &d.ImageDigest, &d.MemoryMB, &d.Backup, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	d.CreatedAt, d.UpdatedAt = time.Unix(created, 0), time.Unix(updated, 0)
	return &d, nil
}

// SaveServerDatabase creates or replaces a server's database row.
func (s *Store) SaveServerDatabase(ctx context.Context, d *ServerDatabase) error {
	t := now()
	_, err := s.db.ExecContext(ctx, `INSERT INTO server_databases (`+dbCols+`) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (server_id) DO UPDATE SET enabled = excluded.enabled, host_port = excluded.host_port,
		db_name = excluded.db_name, db_user = excluded.db_user, password = excluded.password,
		root_password = excluded.root_password, image = excluded.image, image_digest = excluded.image_digest,
		memory_mb = excluded.memory_mb, backup = excluded.backup, updated_at = excluded.updated_at`,
		d.ServerID, d.Enabled, d.HostPort, d.Name, d.User, d.Password, d.RootPassword,
		d.Image, d.ImageDigest, d.MemoryMB, d.Backup, t, t)
	if err == nil {
		d.UpdatedAt = time.Unix(t, 0)
		if d.CreatedAt.IsZero() {
			d.CreatedAt = d.UpdatedAt
		}
	}
	return err
}

// DeleteServerDatabase removes a server's database row.
func (s *Store) DeleteServerDatabase(ctx context.Context, serverID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM server_databases WHERE server_id = ?`, serverID)
	return err
}
