package sftpserver

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
)

// MaxKeys bounds the authorized keys of one server.
const MaxKeys = 32

// AuthorizedKey is one public key that may log in.
type AuthorizedKey struct {
	Key     ssh.PublicKey
	Comment string
}

// Line is the key in authorized_keys format.
func (k AuthorizedKey) Line() string {
	l := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(k.Key)))
	if k.Comment != "" {
		l += " " + k.Comment
	}
	return l
}

// ParseKeys reads stored keys (as written by NormalizeKeys); bad lines are skipped.
func ParseKeys(text string) []AuthorizedKey {
	var out []AuthorizedKey
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, comment, _, _, err := ssh.ParseAuthorizedKey([]byte(line))
		if err == nil {
			out = append(out, AuthorizedKey{Key: k, Comment: comment})
		}
	}
	return out
}

// NormalizeKeys checks keys pasted by a user (OpenSSH public keys, one per
// line, "#" comments allowed) and returns them one per line, without
// duplicates. Options (from="...", command="...") are refused: they would
// look like restrictions this server does not enforce.
func NormalizeKeys(text string) (string, []AuthorizedKey, error) {
	var out []AuthorizedKey
	seen := map[string]bool{}
	for i, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, comment, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil {
			return "", nil, fmt.Errorf("Line %d is not an SSH public key (it should start with ssh-ed25519, ecdsa-sha2-… or ssh-rsa)", i+1)
		}
		if len(options) > 0 {
			return "", nil, fmt.Errorf("Line %d has options in front of the key; paste the key alone", i+1)
		}
		if len(strings.TrimSpace(string(rest))) > 0 {
			return "", nil, fmt.Errorf("Line %d holds more than one key; put each key on its own line", i+1)
		}
		if err := strongEnough(k); err != nil {
			return "", nil, fmt.Errorf("Line %d: %w", i+1, err)
		}
		if seen[string(k.Marshal())] {
			continue
		}
		seen[string(k.Marshal())] = true
		out = append(out, AuthorizedKey{Key: k, Comment: strings.Join(strings.Fields(comment), " ")})
	}
	if len(out) > MaxKeys {
		return "", nil, fmt.Errorf("At most %d keys", MaxKeys)
	}
	lines := make([]string, len(out))
	for i, k := range out {
		lines[i] = k.Line()
	}
	return strings.Join(lines, "\n"), out, nil
}

func strongEnough(k ssh.PublicKey) error {
	switch k.Type() {
	case ssh.KeyAlgoED25519, ssh.KeyAlgoSKED25519, ssh.KeyAlgoECDSA256, ssh.KeyAlgoECDSA384, ssh.KeyAlgoECDSA521, ssh.KeyAlgoSKECDSA256:
		return nil
	case ssh.KeyAlgoRSA:
		ck, ok := k.(ssh.CryptoPublicKey)
		if !ok {
			return errors.New("unreadable RSA key")
		}
		if rk, ok := ck.CryptoPublicKey().(*rsa.PublicKey); !ok || rk.N.BitLen() < 2048 {
			return errors.New("RSA keys need at least 2048 bits; ed25519 is better")
		}
		return nil
	}
	return fmt.Errorf("%s keys are not accepted; use ed25519, ECDSA or RSA", k.Type())
}

// passwordAlphabet leaves out look-alikes (0/O, 1/l/I).
const passwordAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZabcdefghijkmnopqrstuvwxyz23456789"

// NewPassword returns a random password of 24 characters (about 140 bits).
func NewPassword() string {
	const n = 24
	out := make([]byte, 0, n)
	var b [1]byte
	limit := 256 - 256%len(passwordAlphabet) // no modulo bias
	for len(out) < n {
		rand.Read(b[:])
		if int(b[0]) < limit {
			out = append(out, passwordAlphabet[int(b[0])%len(passwordAlphabet)])
		}
	}
	return string(out)
}

// Username builds a server's SFTP username: its name as a slug and the
// start of its id, e.g. "survival.k3j9ab". It never changes afterwards.
func Username(name, id string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case b.Len() > 0 && !dash:
			b.WriteByte('-')
			dash = true
		}
		if b.Len() >= 20 {
			break
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		slug = "server"
	}
	short := strings.ToLower(id)
	if len(short) > 6 {
		short = short[:6]
	}
	return slug + "." + short
}

// ---- changes from the panel (the HTTP API checks who may make them) ----

// Account returns a server's login, or nil when SFTP was never turned on.
func (s *Service) Account(ctx context.Context, serverID string) (*store.SFTPAccount, error) {
	a, err := s.store.SFTPAccount(ctx, serverID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	return a, err
}

// SetEnabled turns SFTP on or off for server v. Turning it on creates the
// username on first use and a new password, which is returned once; off
// drops the password (keys stay) and closes open sessions.
func (s *Service) SetEnabled(ctx context.Context, v *store.Server, by string, on bool) (*store.SFTPAccount, string, error) {
	a, err := s.Account(ctx, v.ID)
	if err != nil {
		return nil, "", err
	}
	if a == nil {
		if !on {
			return nil, "", nil
		}
		a = &store.SFTPAccount{ServerID: v.ID, Username: Username(v.Name, v.ID)}
	}
	if a.Enabled == on {
		return a, "", nil
	}
	a.Enabled, a.ManagedBy = on, by
	var pw string
	if on {
		pw = NewPassword()
		if a.PasswordHash, err = auth.HashPassword(pw); err != nil {
			return nil, "", err
		}
	} else {
		a.PasswordHash = ""
	}
	err = s.store.SaveSFTPAccount(ctx, a)
	if errors.Is(err, store.ErrConflict) && on && a.Version == 0 {
		// two servers whose names and id prefixes match: use the whole id
		a.Username = strings.SplitN(a.Username, ".", 2)[0] + "." + strings.ToLower(v.ID)
		err = s.store.SaveSFTPAccount(ctx, a)
	}
	if err != nil {
		return nil, "", err
	}
	s.Kick(v.ID)
	return a, pw, nil
}

// ResetPassword replaces the password of an enabled login and closes open
// sessions; the new password is returned once.
func (s *Service) ResetPassword(ctx context.Context, v *store.Server, by string) (*store.SFTPAccount, string, error) {
	a, err := s.Account(ctx, v.ID)
	if err != nil {
		return nil, "", err
	}
	if a == nil || !a.Enabled {
		return nil, "", ErrOff
	}
	pw := NewPassword()
	if a.PasswordHash, err = auth.HashPassword(pw); err != nil {
		return nil, "", err
	}
	a.ManagedBy = by
	if err := s.store.SaveSFTPAccount(ctx, a); err != nil {
		return nil, "", err
	}
	s.Kick(v.ID)
	return a, pw, nil
}

// SetKeys replaces the authorized keys (text as NormalizeKeys takes it) and
// closes open sessions. Keys can be set while SFTP is off.
func (s *Service) SetKeys(ctx context.Context, v *store.Server, by, text string) (*store.SFTPAccount, error) {
	norm, _, err := NormalizeKeys(text)
	if err != nil {
		return nil, &KeyError{err}
	}
	a, err := s.Account(ctx, v.ID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		a = &store.SFTPAccount{ServerID: v.ID, Username: Username(v.Name, v.ID)}
	}
	if a.AuthorizedKeys == norm && a.Version > 0 {
		return a, nil
	}
	a.AuthorizedKeys, a.ManagedBy = norm, by
	if err := s.store.SaveSFTPAccount(ctx, a); err != nil {
		return nil, err
	}
	s.Kick(v.ID)
	return a, nil
}

// ErrOff: the server's SFTP login is turned off.
var ErrOff = errors.New("SFTP is turned off for this server")

// KeyError is a problem with pasted keys, for the user.
type KeyError struct{ Err error }

func (e *KeyError) Error() string { return e.Err.Error() }
