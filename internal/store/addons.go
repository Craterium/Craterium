package store

import (
	"context"
	"time"
)

// AddonInstall records a plugin or mod the panel installed.
type AddonInstall struct {
	ServerID    string
	Dir         string
	File        string
	Source      string
	ProjectID   string
	VersionID   string
	VersionName string
	SHA512      string
	SHA256      string
	InstalledBy string
	InstalledAt time.Time
}

// AddonInstalls lists a server's records.
func (s *Store) AddonInstalls(ctx context.Context, serverID, dir string) ([]*AddonInstall, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT server_id, dir, file, source, project_id, version_id, version_name, sha512, sha256, COALESCE(installed_by, ''), installed_at
		FROM addon_installs WHERE server_id = ? AND dir = ? ORDER BY file`, serverID, dir)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*AddonInstall
	for rows.Next() {
		var a AddonInstall
		var at int64
		if err := rows.Scan(&a.ServerID, &a.Dir, &a.File, &a.Source, &a.ProjectID, &a.VersionID, &a.VersionName, &a.SHA512, &a.SHA256, &a.InstalledBy, &at); err != nil {
			return nil, err
		}
		a.InstalledAt = time.Unix(at, 0).UTC()
		out = append(out, &a)
	}
	return out, rows.Err()
}

// PutAddonInstall stores a record, replacing one for the same file.
func (s *Store) PutAddonInstall(ctx context.Context, a *AddonInstall) error {
	var by any
	if a.InstalledBy != "" {
		by = a.InstalledBy
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO addon_installs (server_id, dir, file, source, project_id, version_id, version_name, sha512, sha256, installed_by, installed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (server_id, dir, file) DO UPDATE SET source = excluded.source, project_id = excluded.project_id, version_id = excluded.version_id,
			version_name = excluded.version_name, sha512 = excluded.sha512, sha256 = excluded.sha256, installed_by = excluded.installed_by, installed_at = excluded.installed_at`,
		a.ServerID, a.Dir, a.File, a.Source, a.ProjectID, a.VersionID, a.VersionName, a.SHA512, a.SHA256, by, now())
	return err
}

// DeleteAddonInstall forgets the record of a file.
func (s *Store) DeleteAddonInstall(ctx context.Context, serverID, dir, file string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM addon_installs WHERE server_id = ? AND dir = ? AND file = ?`, serverID, dir, file)
	return err
}

// AuditActions lists the audit log actions recorded for target, oldest first.
func (s *Store) AuditActions(ctx context.Context, target string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT action FROM audit_log WHERE target = ? ORDER BY at`, target)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}
