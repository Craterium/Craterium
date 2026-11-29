package store

import (
	"context"
	"database/sql"
	"time"
)

// Schedule kinds and last-run outcomes.
const (
	ScheduleBackup  = "backup"
	ScheduleRestart = "restart"
	ScheduleCommand = "command"

	RunOK      = "ok"
	RunFailed  = "failed"
	RunSkipped = "skipped"
)

// Schedule runs a backup, a restart or console commands on a cron expression.
type Schedule struct {
	ID          string     `json:"id"`
	ServerID    string     `json:"server_id"`
	Name        string     `json:"name"`
	Kind        string     `json:"kind"`
	Cron        string     `json:"cron"`
	Payload     string     `json:"payload"`
	WarnSeconds int        `json:"warn_seconds"`
	Keep        int        `json:"keep"`
	Enabled     bool       `json:"enabled"`
	LastRun     *time.Time `json:"last_run"`
	LastStatus  string     `json:"last_status"`
	LastError   string     `json:"last_error"`
	NextRun     *time.Time `json:"next_run"`
	CreatedAt   time.Time  `json:"created_at"`
}

const scheduleCols = `id, server_id, name, kind, cron, payload, warn_seconds, keep, enabled, last_run, last_status, last_error, next_run, created_at`

func scanSchedule(row interface{ Scan(...any) error }) (*Schedule, error) {
	var v Schedule
	var last, next sql.NullInt64
	var created int64
	if err := row.Scan(&v.ID, &v.ServerID, &v.Name, &v.Kind, &v.Cron, &v.Payload, &v.WarnSeconds, &v.Keep, &v.Enabled,
		&last, &v.LastStatus, &v.LastError, &next, &created); err != nil {
		return nil, err
	}
	v.LastRun, v.NextRun = nullTime(last), nullTime(next)
	v.CreatedAt = time.Unix(created, 0).UTC()
	return &v, nil
}

func unixOrNil(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Unix()
}

func (s *Store) CreateSchedule(ctx context.Context, v *Schedule) error {
	v.ID = NewID()
	v.CreatedAt = time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `INSERT INTO schedules (id, server_id, name, kind, cron, payload, warn_seconds, keep, enabled, next_run, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.ServerID, v.Name, v.Kind, v.Cron, v.Payload, v.WarnSeconds, v.Keep, v.Enabled, unixOrNil(v.NextRun), v.CreatedAt.Unix(), v.CreatedAt.Unix())
	return err
}

// UpdateSchedule saves the editable fields and the next run.
func (s *Store) UpdateSchedule(ctx context.Context, v *Schedule) error {
	return s.execOne(ctx, `UPDATE schedules SET name = ?, kind = ?, cron = ?, payload = ?, warn_seconds = ?, keep = ?, enabled = ?, next_run = ?, updated_at = ?
		WHERE id = ?`, v.Name, v.Kind, v.Cron, v.Payload, v.WarnSeconds, v.Keep, v.Enabled, unixOrNil(v.NextRun), now(), v.ID)
}

// SetScheduleNext stores when a schedule runs next (nil: not planned).
func (s *Store) SetScheduleNext(ctx context.Context, id string, next *time.Time) error {
	return s.execOne(ctx, `UPDATE schedules SET next_run = ? WHERE id = ?`, unixOrNil(next), id)
}

// FinishScheduleRun records the outcome of a run.
func (s *Store) FinishScheduleRun(ctx context.Context, id string, at time.Time, status, errText string) error {
	return s.execOne(ctx, `UPDATE schedules SET last_run = ?, last_status = ?, last_error = ? WHERE id = ?`, at.Unix(), status, errText, id)
}

func (s *Store) Schedule(ctx context.Context, id string) (*Schedule, error) {
	v, err := scanSchedule(s.db.QueryRowContext(ctx, `SELECT `+scheduleCols+` FROM schedules WHERE id = ?`, id))
	if err == sql.ErrNoRows {
		return nil, ErrNotFound
	}
	return v, err
}

// Schedules returns a server's schedules, oldest first.
func (s *Store) Schedules(ctx context.Context, serverID string) ([]*Schedule, error) {
	return s.querySchedules(ctx, `WHERE server_id = ? ORDER BY created_at, rowid`, serverID)
}

// EnabledSchedules returns every enabled schedule on every server.
func (s *Store) EnabledSchedules(ctx context.Context) ([]*Schedule, error) {
	return s.querySchedules(ctx, `WHERE enabled = 1`)
}

// DueSchedules returns enabled schedules whose next run is at or before t.
func (s *Store) DueSchedules(ctx context.Context, t time.Time) ([]*Schedule, error) {
	return s.querySchedules(ctx, `WHERE enabled = 1 AND next_run IS NOT NULL AND next_run <= ? ORDER BY next_run`, t.Unix())
}

// NextScheduleRun returns the earliest planned run, or nil when nothing is planned.
func (s *Store) NextScheduleRun(ctx context.Context) (*time.Time, error) {
	var v sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT MIN(next_run) FROM schedules WHERE enabled = 1`).Scan(&v); err != nil {
		return nil, err
	}
	return nullTime(v), nil
}

func (s *Store) querySchedules(ctx context.Context, where string, args ...any) ([]*Schedule, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+scheduleCols+` FROM schedules `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Schedule{}
	for rows.Next() {
		v, err := scanSchedule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) DeleteSchedule(ctx context.Context, id string) error {
	return s.execOne(ctx, `DELETE FROM schedules WHERE id = ?`, id)
}
