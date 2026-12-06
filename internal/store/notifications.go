package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// Notification channel types.
const (
	ChannelPanel   = "panel"
	ChannelDiscord = "discord"
	ChannelNtfy    = "ntfy"
	ChannelWebhook = "webhook"
	ChannelEmail   = "email"
	// ChannelPushover: Pushover (pushover.net), a hosted push service
	ChannelPushover = "pushover"
)

// NotifyChannel is a place notifications go. Config is shown to admins;
// Secrets never leave the panel.
type NotifyChannel struct {
	ID           string
	Name         string
	Type         string
	Enabled      bool
	Events       []string
	Servers      []string // empty: every server
	Config       map[string]string
	Secrets      map[string]string
	AllowPrivate bool

	LastAttemptAt *time.Time
	LastSuccessAt *time.Time
	LastError     string
	LastErrorAt   *time.Time
	Sent          int
	Failed        int

	CreatedAt time.Time
	UpdatedAt time.Time
}

const channelCols = `id, name, type, enabled, events, servers, config, secrets, allow_private,
	last_attempt_at, last_success_at, last_error, last_error_at, sent, failed, created_at, updated_at`

func scanChannel(row interface{ Scan(...any) error }) (*NotifyChannel, error) {
	var c NotifyChannel
	var events, servers, config, secrets string
	var attempt, success, errAt sql.NullInt64
	var created, updated int64
	err := row.Scan(&c.ID, &c.Name, &c.Type, &c.Enabled, &events, &servers, &config, &secrets, &c.AllowPrivate,
		&attempt, &success, &c.LastError, &errAt, &c.Sent, &c.Failed, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal([]byte(events), &c.Events)
	_ = json.Unmarshal([]byte(servers), &c.Servers)
	_ = json.Unmarshal([]byte(config), &c.Config)
	_ = json.Unmarshal([]byte(secrets), &c.Secrets)
	if c.Events == nil {
		c.Events = []string{}
	}
	if c.Servers == nil {
		c.Servers = []string{}
	}
	if c.Config == nil {
		c.Config = map[string]string{}
	}
	if c.Secrets == nil {
		c.Secrets = map[string]string{}
	}
	c.LastAttemptAt, c.LastSuccessAt, c.LastErrorAt = nullTime(attempt), nullTime(success), nullTime(errAt)
	c.CreatedAt, c.UpdatedAt = time.Unix(created, 0).UTC(), time.Unix(updated, 0).UTC()
	return &c, nil
}

func jsonText(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// NotifyChannels lists every channel, oldest first.
func (s *Store) NotifyChannels(ctx context.Context) ([]*NotifyChannel, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+channelCols+` FROM notify_channels ORDER BY created_at, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*NotifyChannel{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) NotifyChannel(ctx context.Context, id string) (*NotifyChannel, error) {
	return scanChannel(s.db.QueryRowContext(ctx, `SELECT `+channelCols+` FROM notify_channels WHERE id = ?`, id))
}

// CreateNotifyChannel inserts c and sets its id and times.
func (s *Store) CreateNotifyChannel(ctx context.Context, c *NotifyChannel) error {
	if c.ID == "" {
		c.ID = NewID()
	}
	t := now()
	c.CreatedAt, c.UpdatedAt = time.Unix(t, 0).UTC(), time.Unix(t, 0).UTC()
	_, err := s.db.ExecContext(ctx, `INSERT INTO notify_channels (id, name, type, enabled, events, servers, config, secrets, allow_private, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Name, c.Type, c.Enabled, jsonText(c.Events), jsonText(c.Servers), jsonText(c.Config), jsonText(c.Secrets), c.AllowPrivate, t, t)
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

// UpdateNotifyChannel saves the editable fields of c (not the status).
func (s *Store) UpdateNotifyChannel(ctx context.Context, c *NotifyChannel) error {
	t := now()
	c.UpdatedAt = time.Unix(t, 0).UTC()
	return s.execOne(ctx, `UPDATE notify_channels SET name = ?, enabled = ?, events = ?, servers = ?, config = ?, secrets = ?, allow_private = ?, updated_at = ?
		WHERE id = ?`, c.Name, c.Enabled, jsonText(c.Events), jsonText(c.Servers), jsonText(c.Config), jsonText(c.Secrets), c.AllowPrivate, t, c.ID)
}

func (s *Store) DeleteNotifyChannel(ctx context.Context, id string) error {
	return s.execOne(ctx, `DELETE FROM notify_channels WHERE id = ?`, id)
}

// NotifyDelivered records the outcome of a delivery (errText "" = success).
func (s *Store) NotifyDelivered(ctx context.Context, id string, at time.Time, errText string) error {
	if errText == "" {
		_, err := s.db.ExecContext(ctx, `UPDATE notify_channels SET last_attempt_at = ?, last_success_at = ?, sent = sent + 1 WHERE id = ?`,
			at.Unix(), at.Unix(), id)
		return err
	}
	_, err := s.db.ExecContext(ctx, `UPDATE notify_channels SET last_attempt_at = ?, last_error = ?, last_error_at = ?, failed = failed + 1 WHERE id = ?`,
		at.Unix(), errText, at.Unix(), id)
	return err
}

// NotifyOnce marks key as delivered and reports whether it was new.
func (s *Store) NotifyOnce(ctx context.Context, key string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO notify_once (key, at) VALUES (?, ?) ON CONFLICT (key) DO NOTHING`, key, now())
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// ---- the in-panel inbox ----

// Notification is one entry of a user's inbox.
type Notification struct {
	ID        string     `json:"id"`
	Type      string     `json:"type"`
	Severity  string     `json:"severity"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	ServerID  string     `json:"server_id,omitempty"`
	NodeID    string     `json:"node_id,omitempty"`
	Link      string     `json:"link,omitempty"`
	Count     int        `json:"count"`
	CreatedAt time.Time  `json:"created_at"`
	ReadAt    *time.Time `json:"read_at"`
}

// AddNotifications puts n into the inbox of each user, in one transaction.
func (s *Store) AddNotifications(ctx context.Context, userIDs []string, n Notification) error {
	if len(userIDs) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	at := n.CreatedAt.Unix()
	for _, u := range userIDs {
		if _, err := tx.ExecContext(ctx, `INSERT INTO notifications (id, user_id, type, severity, title, body, server_id, node_id, link, count, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			NewID(), u, n.Type, n.Severity, n.Title, n.Body, n.ServerID, n.NodeID, n.Link, max(n.Count, 1), at); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Notifications lists a user's inbox, newest first; before (an id) pages.
func (s *Store) Notifications(ctx context.Context, userID, before string, limit int) ([]Notification, error) {
	q := `SELECT id, type, severity, title, body, server_id, node_id, link, count, created_at, read_at FROM notifications WHERE user_id = ?`
	args := []any{userID}
	if before != "" {
		q += ` AND (created_at, id) < (SELECT created_at, id FROM notifications WHERE id = ? AND user_id = ?)`
		args = append(args, before, userID)
	}
	q += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Notification{}
	for rows.Next() {
		var n Notification
		var created int64
		var read sql.NullInt64
		if err := rows.Scan(&n.ID, &n.Type, &n.Severity, &n.Title, &n.Body, &n.ServerID, &n.NodeID, &n.Link, &n.Count, &created, &read); err != nil {
			return nil, err
		}
		n.CreatedAt, n.ReadAt = time.Unix(created, 0).UTC(), nullTime(read)
		out = append(out, n)
	}
	return out, rows.Err()
}

// UnreadNotifications counts a user's unread entries.
func (s *Store) UnreadNotifications(ctx context.Context, userID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notifications WHERE user_id = ? AND read_at IS NULL`, userID).Scan(&n)
	return n, err
}

// MarkNotificationsRead marks the given entries (all when ids is empty) of a user read.
func (s *Store) MarkNotificationsRead(ctx context.Context, userID string, ids []string) error {
	q := `UPDATE notifications SET read_at = ? WHERE user_id = ? AND read_at IS NULL`
	args := []any{now(), userID}
	if len(ids) > 0 {
		q += ` AND id IN (?` + strings.Repeat(", ?", len(ids)-1) + `)`
		for _, id := range ids {
			args = append(args, id)
		}
	}
	_, err := s.db.ExecContext(ctx, q, args...)
	return err
}

// PurgeNotifications drops inbox entries older than before and keeps at most
// keep entries per user.
func (s *Store) PurgeNotifications(ctx context.Context, before time.Time, keep int) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM notifications WHERE created_at < ?`, before.Unix())
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	res, err = s.db.ExecContext(ctx, `DELETE FROM notifications WHERE id IN (
		SELECT id FROM (SELECT id, ROW_NUMBER() OVER (PARTITION BY user_id ORDER BY created_at DESC, id DESC) AS rn FROM notifications) WHERE rn > ?)`, keep)
	if err != nil {
		return n, err
	}
	m, _ := res.RowsAffected()
	return n + m, nil
}

// LoginSeen reports whether the user signed in before at all (any) and from
// the given truncated address (from), going by the audit log.
func (s *Store) LoginSeen(ctx context.Context, userID, ip string) (any, from bool, err error) {
	var n, m int
	err = s.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(CASE WHEN detail = ? THEN 1 ELSE 0 END), 0)
		FROM audit_log WHERE user_id = ? AND action = 'login'`, ip, userID).Scan(&n, &m)
	return n > 0, m > 0, err
}
