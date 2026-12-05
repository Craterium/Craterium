package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
)

// Backup kinds and states.
const (
	BackupManual    = "manual"
	BackupScheduled = "scheduled"
	BackupSafety    = "safety" // taken automatically before a restore

	BackupRunning = "running"
	BackupDone    = "done"
	BackupFailed  = "failed"
)

// Setting keys for backups, schedules and the optional S3 target. The S3 secret
// is never sent back to the browser.
const (
	SettingBackupMax   = "backup_max_per_server" // 0 or empty = no limit
	SettingScheduleTZ  = "schedule_timezone"     // IANA name; empty = the panel host's zone
	SettingS3Enabled   = "s3_enabled"
	SettingS3Endpoint  = "s3_endpoint"
	SettingS3Region    = "s3_region"
	SettingS3Bucket    = "s3_bucket"
	SettingS3Prefix    = "s3_prefix"
	SettingS3AccessKey = "s3_access_key"
	SettingS3SecretKey = "s3_secret_key"
	SettingS3PathStyle = "s3_path_style"
	SettingS3KeepLocal = "s3_keep_local"
)

// Backup is one archive of a server folder.
type Backup struct {
	ID         string     `json:"id"`
	ServerID   string     `json:"server_id"`
	ScheduleID string     `json:"schedule_id"` // "" for manual and safety backups
	Kind       string     `json:"kind"`
	Status     string     `json:"status"`
	File       string     `json:"-"` // name in <data>/backups/<server id>; "" = not on disk
	RemoteKey  string     `json:"-"` // object key in S3; "" = not uploaded
	Size       int64      `json:"size"`
	Unpacked   int64      `json:"unpacked"` // bytes before compression; 0 = unknown
	SHA256     string     `json:"sha256"`
	Note       string     `json:"note"`
	UploadName string     `json:"upload_name"` // the uploaded file's name; "" = taken by the panel
	Error      string     `json:"error"`
	Warnings   []string   `json:"warnings"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
	FinishedAt *time.Time `json:"finished_at"`
}

const backupCols = `id, server_id, COALESCE(schedule_id, ''), kind, status, file, remote_key, size, sha256, note, error, warnings,
	COALESCE(created_by, ''), created_at, finished_at, unpacked, upload_name`

func scanBackup(row interface{ Scan(...any) error }) (*Backup, error) {
	var b Backup
	var warnings string
	var created int64
	var finished sql.NullInt64
	if err := row.Scan(&b.ID, &b.ServerID, &b.ScheduleID, &b.Kind, &b.Status, &b.File, &b.RemoteKey, &b.Size, &b.SHA256,
		&b.Note, &b.Error, &warnings, &b.CreatedBy, &created, &finished, &b.Unpacked, &b.UploadName); err != nil {
		return nil, err
	}
	b.Warnings = splitLines(warnings)
	b.CreatedAt = time.Unix(created, 0).UTC()
	b.FinishedAt = nullTime(finished)
	return &b, nil
}

func splitLines(s string) []string {
	out := []string{}
	for l := range strings.SplitSeq(s, "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// CreateBackup inserts a backup in the running state. The ID is set here, and
// CreatedAt unless the caller set it.
func (s *Store) CreateBackup(ctx context.Context, b *Backup) error {
	b.ID = NewID()
	if b.CreatedAt.IsZero() {
		b.CreatedAt = time.Now().UTC()
	}
	b.Status = BackupRunning
	_, err := s.db.ExecContext(ctx, `INSERT INTO backups (id, server_id, schedule_id, kind, status, file, note, created_by, created_at, upload_name)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.ID, b.ServerID, nullString(b.ScheduleID), b.Kind, b.Status, b.File, b.Note, nullString(b.CreatedBy), b.CreatedAt.Unix(), b.UploadName)
	return err
}

// FinishBackup stores the outcome of a backup: status, size, checksum, where it lives.
func (s *Store) FinishBackup(ctx context.Context, b *Backup) error {
	t := time.Now().UTC()
	b.FinishedAt = &t
	return s.execOne(ctx, `UPDATE backups SET status = ?, file = ?, remote_key = ?, size = ?, sha256 = ?, error = ?, warnings = ?, finished_at = ?,
		unpacked = ? WHERE id = ?`, b.Status, b.File, b.RemoteKey, b.Size, b.SHA256, b.Error, strings.Join(b.Warnings, "\n"), t.Unix(), b.Unpacked, b.ID)
}

// SetBackupLocation updates where a finished backup lives (after an upload or a
// local copy was removed).
func (s *Store) SetBackupLocation(ctx context.Context, id, file, remoteKey string) error {
	return s.execOne(ctx, `UPDATE backups SET file = ?, remote_key = ? WHERE id = ?`, file, remoteKey, id)
}

func (s *Store) Backup(ctx context.Context, id string) (*Backup, error) {
	b, err := scanBackup(s.db.QueryRowContext(ctx, `SELECT `+backupCols+` FROM backups WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return b, err
}

// Backups returns a server's backups, newest first.
func (s *Store) Backups(ctx context.Context, serverID string) ([]*Backup, error) {
	return s.queryBackups(ctx, `WHERE server_id = ? ORDER BY created_at DESC, rowid DESC`, serverID)
}

// RunningBackups returns backups that never finished, on every server.
func (s *Store) RunningBackups(ctx context.Context) ([]*Backup, error) {
	return s.queryBackups(ctx, `WHERE status = ?`, BackupRunning)
}

func (s *Store) queryBackups(ctx context.Context, where string, args ...any) ([]*Backup, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+backupCols+` FROM backups `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Backup{}
	for rows.Next() {
		b, err := scanBackup(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

// SetBackupNote changes a backup's note.
func (s *Store) SetBackupNote(ctx context.Context, id, note string) error {
	return s.execOne(ctx, `UPDATE backups SET note = ? WHERE id = ?`, note, id)
}

func (s *Store) DeleteBackup(ctx context.Context, id string) error {
	return s.execOne(ctx, `DELETE FROM backups WHERE id = ?`, id)
}

// BackupIgnore returns a server's ignore patterns (one per line).
func (s *Store) BackupIgnore(ctx context.Context, serverID string) (string, error) {
	var v string
	err := s.db.QueryRowContext(ctx, `SELECT ignore FROM backup_options WHERE server_id = ?`, serverID).Scan(&v)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return v, err
}

func (s *Store) SetBackupIgnore(ctx context.Context, serverID, ignore string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO backup_options (server_id, ignore) VALUES (?, ?)
		ON CONFLICT (server_id) DO UPDATE SET ignore = excluded.ignore`, serverID, ignore)
	return err
}

// BackupFiles returns "<server id>/<file>" of every backup that has a file on
// its node, for finding archives without a record.
func (s *Store) BackupFiles(ctx context.Context) (map[string]bool, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT server_id, file FROM backups WHERE file != ''`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var srv, file string
		if err := rows.Scan(&srv, &file); err != nil {
			return nil, err
		}
		out[srv+"/"+file] = true
	}
	return out, rows.Err()
}
