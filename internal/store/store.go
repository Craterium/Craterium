// Package store is the panel's database access. SQLite for now; queries are kept
// portable so a PostgreSQL backend can be added behind the same methods.
package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"embed"
	"encoding/base32"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"
)

//go:embed migrations/*.sql
var migrations embed.FS

// ErrNotFound is returned when a row does not exist.
var ErrNotFound = errors.New("not found")

// ErrConflict is returned on unique constraint violations.
var ErrConflict = errors.New("already exists")

type Store struct {
	db *sql.DB
}

// OpenSQLite opens (or creates) the database file and runs pending migrations.
func OpenSQLite(ctx context.Context, path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, err
	}
	// the database holds session hashes, TOTP secrets and the S3 key: owner only.
	// SQLite gives the -wal and -shm files the same mode.
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
		f.Close()
		_ = os.Chmod(path, 0o600)
	}
	q := url.Values{}
	for _, p := range []string{"foreign_keys(1)", "journal_mode(WAL)", "busy_timeout(5000)", "synchronous(NORMAL)"} {
		q.Add("_pragma", p)
	}
	q.Set("_txlock", "immediate")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?"+q.Encode())
	if err != nil {
		return nil, err
	}
	// one writer avoids SQLITE_BUSY under load; reads are fast enough for a panel
	db.SetMaxOpenConns(1)
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	sub, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return nil, err
	}
	p, err := goose.NewProvider(goose.DialectSQLite3, db, sub)
	if err != nil {
		db.Close()
		return nil, err
	}
	if _, err := p.Up(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &Store{db: db}, nil
}

func (s *Store) Close() error { return s.db.Close() }

// Ping is used by the readiness probe.
func (s *Store) Ping(ctx context.Context) error { return s.db.PingContext(ctx) }

// NewID returns a random, URL-safe, lowercase id.
func NewID() string {
	b := make([]byte, 10)
	rand.Read(b)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

func now() int64 { return time.Now().Unix() }

func isUnique(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func nullTime(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(v.Int64, 0).UTC()
	return &t
}

// ---- settings ----

// Setting keys stored in the database.
const (
	SettingInstanceName = "instance_name"
	SettingPublicURL    = "public_url"
	// SettingDefaultServer is the server id the game proxy uses for players who
	// connect by IP or by a name no server claims ("" = refuse them).
	SettingDefaultServer = "proxy_default_server"
	SettingCrateriumAPI  = "craterium_api_url"
	// SettingProxyPort is the game proxy's port chosen in the web interface;
	// it overrides proxy.addr's port ("" = use proxy.addr).
	SettingProxyPort      = "proxy_port"
	SettingOnboardingDone = "onboarding_done"
)

func (s *Store) Settings(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		out[k] = v
	}
	return out, rows.Err()
}

func (s *Store) SetSettings(ctx context.Context, kv map[string]string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := setSettingsTx(ctx, tx, kv); err != nil {
		return err
	}
	return tx.Commit()
}

func setSettingsTx(ctx context.Context, tx *sql.Tx, kv map[string]string) error {
	for k, v := range kv {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, k, v); err != nil {
			return err
		}
	}
	return nil
}

// ---- audit ----

// Audit writes an audit entry. A ctx from WithAuditVia records how the user
// acted (an API token).
func (s *Store) Audit(ctx context.Context, userID, action, target, detail string) {
	var uid any
	if userID != "" {
		uid = userID
	}
	_, _ = s.db.ExecContext(ctx, `INSERT INTO audit_log (id, at, user_id, action, target, detail, via) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		NewID(), now(), uid, action, target, detail, auditVia(ctx))
}
