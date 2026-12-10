package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ---- shares: servers this panel runs and shares with another panel ----

// Share is one share code of a server and, once claimed, the other panel's
// access to it. Secrets are kept as hashes only.
type Share struct {
	ID       string   `json:"id"`
	ServerID string   `json:"server_id"`
	Label    string   `json:"label"`
	Rights   []string `json:"rights"`
	// CodeHash is set until the code is claimed.
	CodeHash      []byte     `json:"-"`
	CodeExpiresAt *time.Time `json:"code_expires_at"`
	// CredentialHash is set once claimed.
	CredentialHash   []byte     `json:"-"`
	CredentialPrefix string     `json:"credential_prefix"`
	ExpiresAt        *time.Time `json:"expires_at"`
	Paused           bool       `json:"paused"`
	// what the other panel said about itself when it claimed the code
	RemoteName string     `json:"remote_name"`
	RemoteURL  string     `json:"remote_url"`
	RemoteUser string     `json:"remote_user"`
	ClaimedAt  *time.Time `json:"claimed_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	CreatedBy  string     `json:"created_by"`
	CreatedAt  time.Time  `json:"created_at"`
}

// Claimed reports whether the code was exchanged for a credential.
func (sh *Share) Claimed() bool { return sh.ClaimedAt != nil }

// Expired reports whether the share itself has expired.
func (sh *Share) Expired(now time.Time) bool {
	return sh.ExpiresAt != nil && !now.Before(*sh.ExpiresAt)
}

// CodeExpired reports whether an unclaimed code can no longer be claimed.
func (sh *Share) CodeExpired(now time.Time) bool {
	return !sh.Claimed() && (sh.CodeExpiresAt == nil || !now.Before(*sh.CodeExpiresAt))
}

const shareCols = `id, server_id, label, rights, code_hash, code_expires_at, credential_hash, credential_prefix, expires_at, paused,
	remote_name, remote_url, remote_user, claimed_at, last_used_at, COALESCE(created_by, ''), created_at`

func unixPtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(v.Int64, 0).UTC()
	return &t
}

func ptrUnix(t *time.Time) any {
	if t == nil {
		return nil
	}
	return t.Unix()
}

func scanShare(row interface{ Scan(...any) error }) (*Share, error) {
	var sh Share
	var rights string
	var codeExp, exp, claimed, used sql.NullInt64
	var created int64
	err := row.Scan(&sh.ID, &sh.ServerID, &sh.Label, &rights, &sh.CodeHash, &codeExp, &sh.CredentialHash, &sh.CredentialPrefix, &exp, &sh.Paused,
		&sh.RemoteName, &sh.RemoteURL, &sh.RemoteUser, &claimed, &used, &sh.CreatedBy, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	sh.Rights = parseRights(rights)
	sh.CodeExpiresAt, sh.ExpiresAt, sh.ClaimedAt, sh.LastUsedAt = unixPtr(codeExp), unixPtr(exp), unixPtr(claimed), unixPtr(used)
	sh.CreatedAt = time.Unix(created, 0).UTC()
	return &sh, nil
}

// CreateShare stores a new, unclaimed share, filling in its creation time
// (sh.ID must be set: it is part of the code).
func (s *Store) CreateShare(ctx context.Context, sh *Share) error {
	sh.CreatedAt = time.Now().UTC().Truncate(time.Second)
	var by any
	if sh.CreatedBy != "" {
		by = sh.CreatedBy
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO shares (id, server_id, label, rights, code_hash, code_expires_at, expires_at, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sh.ID, sh.ServerID, sh.Label, strings.Join(sh.Rights, ","), sh.CodeHash, ptrUnix(sh.CodeExpiresAt), ptrUnix(sh.ExpiresAt), by, sh.CreatedAt.Unix())
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

// Share returns one share by id.
func (s *Store) Share(ctx context.Context, id string) (*Share, error) {
	return scanShare(s.db.QueryRowContext(ctx, `SELECT `+shareCols+` FROM shares WHERE id = ?`, id))
}

// ShareByCredential returns the claimed share with this credential hash.
func (s *Store) ShareByCredential(ctx context.Context, hash []byte) (*Share, error) {
	return scanShare(s.db.QueryRowContext(ctx, `SELECT `+shareCols+` FROM shares WHERE credential_hash = ?`, hash))
}

// Shares lists the shares of a server, newest first.
func (s *Store) Shares(ctx context.Context, serverID string) ([]*Share, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+shareCols+` FROM shares WHERE server_id = ? ORDER BY created_at DESC, id`, serverID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Share{}
	for rows.Next() {
		sh, err := scanShare(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, sh)
	}
	return out, rows.Err()
}

// CountShares counts the shares of a server.
func (s *Store) CountShares(ctx context.Context, serverID string) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM shares WHERE server_id = ?`, serverID).Scan(&n)
	return n, err
}

// ClaimShare exchanges an unclaimed, unexpired code (identified by its hash)
// for a credential in one statement: of two claims at the same time only one
// gets ErrNotFound-free through.
func (s *Store) ClaimShare(ctx context.Context, id string, codeHash, credHash []byte, credPrefix, remoteName, remoteURL string, at time.Time) error {
	return s.execOne(ctx, `UPDATE shares SET code_hash = NULL, credential_hash = ?, credential_prefix = ?, remote_name = ?, remote_url = ?, claimed_at = ?
		WHERE id = ? AND code_hash = ? AND claimed_at IS NULL AND code_expires_at > ?`,
		credHash, credPrefix, remoteName, remoteURL, at.Unix(), id, codeHash, at.Unix())
}

// UpdateShare saves label, rights, paused and expiry.
func (s *Store) UpdateShare(ctx context.Context, sh *Share) error {
	return s.execOne(ctx, `UPDATE shares SET label = ?, rights = ?, paused = ?, expires_at = ? WHERE id = ?`,
		sh.Label, strings.Join(sh.Rights, ","), sh.Paused, ptrUnix(sh.ExpiresAt), sh.ID)
}

// TouchShare records a use of the share and the remote user who made it.
func (s *Store) TouchShare(ctx context.Context, id, remoteUser string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE shares SET last_used_at = ?, remote_user = CASE WHEN ? = '' THEN remote_user ELSE ? END WHERE id = ?`,
		now(), remoteUser, remoteUser, id)
	return err
}

// DeleteShare revokes a share: its code or credential stops working.
func (s *Store) DeleteShare(ctx context.Context, id string) error {
	return s.execOne(ctx, `DELETE FROM shares WHERE id = ?`, id)
}

// ---- remote servers: servers another panel shares with this one ----

// Remote server states, as this panel last saw them.
const (
	RemoteOK          = "ok"
	RemoteUnreachable = "unreachable"
	RemoteRevoked     = "revoked"
	RemotePaused      = "paused"
	RemoteExpired     = "expired"
	RemoteVersion     = "version" // the owner speaks a federation version this panel does not
)

// RemoteServer is a server another panel shares with this one.
type RemoteServer struct {
	ID           string `json:"id"`
	OwnerURL     string `json:"owner_url"`
	OwnerName    string `json:"owner_name"`
	OwnerVersion string `json:"owner_version"`
	RemoteID     string `json:"remote_id"`
	ShareID      string `json:"share_id"`
	// Credential is never sent to a browser.
	Credential     string `json:"-"`
	CredentialHint string `json:"credential_hint"`
	AllowPrivate   bool   `json:"allow_private"`
	// Rights: what the owner shares, as last seen
	Rights       []string   `json:"rights"`
	Name         string     `json:"name"`
	Category     string     `json:"category"`
	Status       string     `json:"status"`
	StatusDetail string     `json:"status_detail"`
	LastOKAt     *time.Time `json:"last_ok_at"`
	CreatedBy    string     `json:"created_by"`
	CreatedAt    time.Time  `json:"created_at"`
}

const remoteCols = `id, owner_url, owner_name, owner_version, remote_id, share_id, credential, credential_hint, allow_private, rights, name, category,
	status, status_detail, last_ok_at, COALESCE(created_by, ''), created_at`

func scanRemote(row interface{ Scan(...any) error }) (*RemoteServer, error) {
	var rs RemoteServer
	var rights string
	var ok sql.NullInt64
	var created int64
	err := row.Scan(&rs.ID, &rs.OwnerURL, &rs.OwnerName, &rs.OwnerVersion, &rs.RemoteID, &rs.ShareID, &rs.Credential, &rs.CredentialHint, &rs.AllowPrivate,
		&rights, &rs.Name, &rs.Category, &rs.Status, &rs.StatusDetail, &ok, &rs.CreatedBy, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	rs.Rights = parseRights(rights)
	rs.LastOKAt = unixPtr(ok)
	rs.CreatedAt = time.Unix(created, 0).UTC()
	return &rs, nil
}

// CreateRemoteServer stores a newly claimed share, filling in id and time.
// ErrConflict: this share is already here.
func (s *Store) CreateRemoteServer(ctx context.Context, rs *RemoteServer) error {
	rs.ID = NewID()
	rs.CreatedAt = time.Now().UTC().Truncate(time.Second)
	var by any
	if rs.CreatedBy != "" {
		by = rs.CreatedBy
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO remote_servers (id, owner_url, owner_name, owner_version, remote_id, share_id, credential, credential_hint,
		allow_private, rights, name, category, status, status_detail, last_ok_at, created_by, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rs.ID, rs.OwnerURL, rs.OwnerName, rs.OwnerVersion, rs.RemoteID, rs.ShareID, rs.Credential, rs.CredentialHint, rs.AllowPrivate,
		strings.Join(rs.Rights, ","), rs.Name, rs.Category, rs.Status, rs.StatusDetail, ptrUnix(rs.LastOKAt), by, rs.CreatedAt.Unix())
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

// RemoteServers lists every shared server, by name.
func (s *Store) RemoteServers(ctx context.Context) ([]*RemoteServer, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+remoteCols+` FROM remote_servers ORDER BY name, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*RemoteServer{}
	for rows.Next() {
		rs, err := scanRemote(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rs)
	}
	return out, rows.Err()
}

// RemoteServer returns one shared server.
func (s *Store) RemoteServer(ctx context.Context, id string) (*RemoteServer, error) {
	return scanRemote(s.db.QueryRowContext(ctx, `SELECT `+remoteCols+` FROM remote_servers WHERE id = ?`, id))
}

// UpdateRemoteStatus saves what the last contact with the owner said.
func (s *Store) UpdateRemoteStatus(ctx context.Context, rs *RemoteServer) error {
	return s.execOne(ctx, `UPDATE remote_servers SET owner_name = ?, owner_version = ?, rights = ?, name = ?, status = ?, status_detail = ?, last_ok_at = ? WHERE id = ?`,
		rs.OwnerName, rs.OwnerVersion, strings.Join(rs.Rights, ","), rs.Name, rs.Status, rs.StatusDetail, ptrUnix(rs.LastOKAt), rs.ID)
}

// SetRemoteCategory sets the local category of a shared server.
func (s *Store) SetRemoteCategory(ctx context.Context, id, category string) error {
	return s.execOne(ctx, `UPDATE remote_servers SET category = ? WHERE id = ?`, category, id)
}

// DeleteRemoteServer forgets a shared server and its local grants.
func (s *Store) DeleteRemoteServer(ctx context.Context, id string) error {
	return s.execOne(ctx, `DELETE FROM remote_servers WHERE id = ?`, id)
}

// RemoteGrantFor returns a local user's rights on a shared server (nil: none).
func (s *Store) RemoteGrantFor(ctx context.Context, remoteID, userID string) ([]string, error) {
	var p string
	err := s.db.QueryRowContext(ctx, `SELECT permissions FROM remote_server_members WHERE remote_id = ? AND user_id = ?`, remoteID, userID).Scan(&p)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return parseRights(p), nil
}

// SetRemoteGrant replaces a local user's rights on a shared server; an empty
// list removes them. rights must already be normalised.
func (s *Store) SetRemoteGrant(ctx context.Context, remoteID, userID string, rights []string) error {
	if len(rights) == 0 {
		_, err := s.db.ExecContext(ctx, `DELETE FROM remote_server_members WHERE remote_id = ? AND user_id = ?`, remoteID, userID)
		return err
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO remote_server_members (remote_id, user_id, permissions, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (remote_id, user_id) DO UPDATE SET permissions = excluded.permissions, updated_at = excluded.updated_at`,
		remoteID, userID, strings.Join(rights, ","), now())
	return err
}

// RemoteGrants lists the local grants on a shared server.
func (s *Store) RemoteGrants(ctx context.Context, remoteID string) ([]Grant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT remote_id, user_id, permissions, updated_at FROM remote_server_members WHERE remote_id = ? ORDER BY user_id`, remoteID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var g Grant
		var p string
		var at int64
		if err := rows.Scan(&g.ServerID, &g.UserID, &p, &at); err != nil {
			return nil, err
		}
		g.Rights = parseRights(p)
		g.UpdatedAt = time.Unix(at, 0).UTC()
		out = append(out, g)
	}
	return out, rows.Err()
}
