package store

import (
	"context"
	"time"
)

type Passkey struct {
	ID           string     `json:"id"`
	UserID       string     `json:"-"`
	Name         string     `json:"name"`
	CredentialID []byte     `json:"-"`
	Data         string     `json:"-"`
	CreatedAt    time.Time  `json:"created_at"`
	LastUsedAt   *time.Time `json:"last_used_at"`
}

func (s *Store) CreatePasskey(ctx context.Context, p *Passkey) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO passkeys (id, user_id, name, credential_id, data, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		p.ID, p.UserID, p.Name, p.CredentialID, p.Data, now())
	if isUnique(err) {
		return ErrConflict
	}
	return err
}

func (s *Store) Passkeys(ctx context.Context, userID string) ([]*Passkey, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, user_id, name, credential_id, data, created_at, last_used_at
		FROM passkeys WHERE user_id = ? ORDER BY created_at`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Passkey{}
	for rows.Next() {
		var p Passkey
		var created int64
		var used nullInt
		if err := rows.Scan(&p.ID, &p.UserID, &p.Name, &p.CredentialID, &p.Data, &created, &used); err != nil {
			return nil, err
		}
		p.CreatedAt = time.Unix(created, 0).UTC()
		p.LastUsedAt = nullTime(used.NullInt64)
		out = append(out, &p)
	}
	return out, rows.Err()
}

// UpdatePasskeyAfterLogin stores the new sign counter and flags.
func (s *Store) UpdatePasskeyAfterLogin(ctx context.Context, credentialID []byte, data string) error {
	return s.execOne(ctx, `UPDATE passkeys SET data = ?, last_used_at = ? WHERE credential_id = ?`, data, now(), credentialID)
}

func (s *Store) DeletePasskey(ctx context.Context, userID, id string) error {
	return s.execOne(ctx, `DELETE FROM passkeys WHERE id = ? AND user_id = ?`, id, userID)
}
