package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Migration states.
const (
	MigrationRunning = "running"
	MigrationDone    = "done"
	MigrationFailed  = "failed"
)

// ServerMigration records a change of a server's software or Minecraft
// version: what it ran before, what it changed to, the backup taken first and
// how it went.
type ServerMigration struct {
	ID           string     `json:"id"`
	ServerID     string     `json:"server_id"`
	Status       string     `json:"status"`
	FromSoftware string     `json:"from_software"`
	FromKind     string     `json:"from_kind"`
	FromVersion  string     `json:"from_version"`
	FromBuild    string     `json:"from_build"`
	FromJava     int        `json:"from_java"`
	FromLaunch   string     `json:"-"`
	ToSoftware   string     `json:"to_software"`
	ToKind       string     `json:"to_kind"`
	ToVersion    string     `json:"to_version"`
	ToBuild      string     `json:"to_build"`
	BackupID     string     `json:"backup_id"`
	Error        string     `json:"error"`
	Report       string     `json:"-"` // JSON, owned by the panel's API
	CreatedBy    string     `json:"created_by"`
	CreatedAt    time.Time  `json:"created_at"`
	FinishedAt   *time.Time `json:"finished_at"`
}

const migrationCols = `id, server_id, status, from_software, from_kind, from_version, from_build, from_java, from_launch,
	to_software, to_kind, to_version, to_build, backup_id, error, report, COALESCE(created_by, ''), created_at, finished_at`

func scanMigration(row interface{ Scan(...any) error }) (*ServerMigration, error) {
	var m ServerMigration
	var created int64
	var finished sql.NullInt64
	err := row.Scan(&m.ID, &m.ServerID, &m.Status, &m.FromSoftware, &m.FromKind, &m.FromVersion, &m.FromBuild, &m.FromJava, &m.FromLaunch,
		&m.ToSoftware, &m.ToKind, &m.ToVersion, &m.ToBuild, &m.BackupID, &m.Error, &m.Report, &m.CreatedBy, &created, &finished)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	m.CreatedAt = time.Unix(created, 0).UTC()
	m.FinishedAt = nullTime(finished)
	return &m, nil
}

// CreateMigration inserts m (ID and CreatedAt are filled in).
func (s *Store) CreateMigration(ctx context.Context, m *ServerMigration) error {
	m.ID = NewID()
	m.CreatedAt = time.Now().UTC().Truncate(time.Second)
	if m.Report == "" {
		m.Report = "{}"
	}
	var by any
	if m.CreatedBy != "" {
		by = m.CreatedBy
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO server_migrations (id, server_id, status, from_software, from_kind, from_version, from_build, from_java, from_launch,
		to_software, to_kind, to_version, to_build, backup_id, error, report, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.ServerID, m.Status, m.FromSoftware, m.FromKind, m.FromVersion, m.FromBuild, m.FromJava, m.FromLaunch,
		m.ToSoftware, m.ToKind, m.ToVersion, m.ToBuild, m.BackupID, m.Error, m.Report, by, m.CreatedAt.Unix())
	return err
}

// UpdateMigration saves the status, backup, error, resolved target and report
// of m; a status other than running sets the finish time.
func (s *Store) UpdateMigration(ctx context.Context, m *ServerMigration) error {
	var fin any
	if m.Status != MigrationRunning {
		t := time.Now().UTC().Truncate(time.Second)
		m.FinishedAt = &t
		fin = t.Unix()
	}
	return s.execOne(ctx, `UPDATE server_migrations SET status = ?, to_version = ?, to_build = ?, backup_id = ?, error = ?, report = ?, finished_at = ? WHERE id = ?`,
		m.Status, m.ToVersion, m.ToBuild, m.BackupID, m.Error, m.Report, fin, m.ID)
}

// LatestMigration returns a server's newest migration, or ErrNotFound.
func (s *Store) LatestMigration(ctx context.Context, serverID string) (*ServerMigration, error) {
	return scanMigration(s.db.QueryRowContext(ctx, `SELECT `+migrationCols+` FROM server_migrations WHERE server_id = ? ORDER BY created_at DESC, rowid DESC LIMIT 1`, serverID))
}

// MigrationByBackup returns the migration that took backup b first, or ErrNotFound.
func (s *Store) MigrationByBackup(ctx context.Context, serverID, backupID string) (*ServerMigration, error) {
	return scanMigration(s.db.QueryRowContext(ctx, `SELECT `+migrationCols+` FROM server_migrations WHERE server_id = ? AND backup_id = ? ORDER BY created_at DESC LIMIT 1`, serverID, backupID))
}

// SoftwareAt returns the migration whose "from" side describes what the server
// ran when backup b was taken: the migration that took b, else the first
// finished migration after b. ErrNotFound: the server still runs what it ran
// then.
func (s *Store) SoftwareAt(ctx context.Context, b *Backup) (*ServerMigration, error) {
	m, err := s.MigrationByBackup(ctx, b.ServerID, b.ID)
	if err == nil || !errors.Is(err, ErrNotFound) {
		return m, err
	}
	return scanMigration(s.db.QueryRowContext(ctx, `SELECT `+migrationCols+` FROM server_migrations
		WHERE server_id = ? AND status = ? AND created_at >= ? ORDER BY created_at, rowid LIMIT 1`, b.ServerID, MigrationDone, b.CreatedAt.Unix()))
}

// FailRunningMigrations marks migrations that were running when the panel
// stopped as failed.
func (s *Store) FailRunningMigrations(ctx context.Context, msg string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE server_migrations SET status = ?, error = ?, finished_at = ? WHERE status = ?`, MigrationFailed, msg, now(), MigrationRunning)
	return err
}

// SetServerSoftware changes what a server runs (before a reinstall of the new
// software, or back after a failed one). The install records the resolved
// version, build, Java and launch itself.
func (s *Store) SetServerSoftware(ctx context.Context, id, software, kind, mcVersion, build string) error {
	return s.execOne(ctx, `UPDATE servers SET software = ?, kind = ?, mc_version = ?, build = ?, updated_at = ? WHERE id = ?`,
		software, kind, mcVersion, build, now(), id)
}

// RestoreServerSoftware puts a server's software record back as it was before a
// migration and marks it installed (its files came back from a backup).
func (s *Store) RestoreServerSoftware(ctx context.Context, m *ServerMigration) error {
	return s.execOne(ctx, `UPDATE servers SET software = ?, kind = ?, mc_version = ?, build = ?, java_major = ?, launch = ?, install_state = ?, install_error = '', updated_at = ? WHERE id = ?`,
		m.FromSoftware, m.FromKind, m.FromVersion, m.FromBuild, m.FromJava, m.FromLaunch, InstallInstalled, now(), m.ServerID)
}
