// Package federation holds what two Craterium panels agree on when one shares
// a server with the other (docs/decisions.md, "Shared servers"): the share
// code, the credential, the protocol version and the API surface a share may
// reach. The HTTP handlers live in internal/httpapi (share_owner.go on the
// panel that runs the server, share_remote.go on the panel that shows it).
package federation

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"math/big"
	"net/url"
	"strings"
)

// Version is the federation protocol this panel speaks. MinVersion is the
// oldest it still answers and accepts. A change that an older panel would
// misread raises Version; MinVersion rises only when old peers must stop
// working.
const (
	Version    = 1
	MinVersion = 1
)

// Headers between the panels. The recipient sends Version, Rights and User
// with every call; the owner answers with Version and, when a share no longer
// works, Share.
const (
	HeaderVersion = "X-Craterium-Federation"
	// HeaderSupported (on a refused version): "min-max" the owner speaks
	HeaderSupported = "X-Craterium-Federation-Supported"
	// HeaderRights: the rights the recipient's signed-in user has on the
	// shared server, comma separated. The owner intersects them with the
	// share's rights, so a recipient can only narrow.
	HeaderRights = "X-Craterium-Rights"
	// HeaderUser: the recipient's user, for the owner's audit log only
	HeaderUser = "X-Craterium-User"
	// HeaderShare: why a credential no longer works: revoked, paused or expired
	HeaderShare = "X-Craterium-Share"
)

// Share states in HeaderShare.
const (
	StateRevoked = "revoked"
	StatePaused  = "paused"
	StateExpired = "expired"
)

// CodePrefix starts every share code.
const CodePrefix = "crt-share:"

// CredentialPrefix starts the credential a claimed share code is exchanged
// for. Session cookies start with "crts_", API tokens with "crt_".
const CredentialPrefix = "crtf_"

const (
	secretLen = 43 // base62 characters: 256 bits
	idLen     = 16 // store.NewID
	shownLen  = 6
	base62    = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	maxURLLen = 512
)

func randomBase62() string {
	b := make([]byte, 32)
	rand.Read(b)
	n := new(big.Int).SetBytes(b)
	out := make([]byte, secretLen)
	base := big.NewInt(62)
	mod := new(big.Int)
	for i := secretLen - 1; i >= 0; i-- {
		n.DivMod(n, base, mod)
		out[i] = base62[mod.Int64()]
	}
	return string(out)
}

func isBase62(s string) bool {
	for i := 0; i < len(s); i++ {
		if strings.IndexByte(base62, s[i]) < 0 {
			return false
		}
	}
	return true
}

// Hash is what the owner stores of a code secret or a credential: sha256 is
// enough for 256 random bits.
func Hash(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// NewSecret returns a code secret (256 bits, base62).
func NewSecret() string { return randomBase62() }

// Code is a parsed share code.
type Code struct {
	// URL: the owner panel's public address, as the owner wrote it
	URL     string
	ShareID string
	Secret  string
}

// String is the code as it is handed out:
// crt-share:<base64url(owner URL)>.<share id>.<secret>
func (c Code) String() string {
	return CodePrefix + base64.RawURLEncoding.EncodeToString([]byte(c.URL)) + "." + c.ShareID + "." + c.Secret
}

// ErrBadCode is the answer to anything that is not a share code.
var ErrBadCode = errors.New("this is not a Craterium share code. Paste the whole code, starting with crt-share:")

// ParseCode reads a code. It checks the shape only; the URL is checked by
// the caller (scheme, address) before anything is sent there.
func ParseCode(s string) (Code, error) {
	s = strings.Join(strings.Fields(s), "") // pasted from a chat: drop line breaks and spaces
	rest, ok := strings.CutPrefix(s, CodePrefix)
	if !ok {
		return Code{}, ErrBadCode
	}
	parts := strings.Split(rest, ".")
	if len(parts) != 3 {
		return Code{}, ErrBadCode
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || len(raw) == 0 || len(raw) > maxURLLen {
		return Code{}, ErrBadCode
	}
	c := Code{URL: string(raw), ShareID: parts[1], Secret: parts[2]}
	if !ValidShareID(c.ShareID) || !ValidSecret(c.Secret) {
		return Code{}, ErrBadCode
	}
	u, err := url.Parse(c.URL)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return Code{}, ErrBadCode
	}
	return c, nil
}

// ValidShareID reports whether s has the shape of a share id (store.NewID).
func ValidShareID(s string) bool {
	if len(s) != idLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '2' && c <= '7') {
			return false
		}
	}
	return true
}

// ValidSecret reports whether s has the shape of a code secret.
func ValidSecret(s string) bool { return len(s) == secretLen && isBase62(s) }

// NewCredential returns a share credential, the part of it that may be shown
// again, and its hash.
func NewCredential() (cred, prefix string, hash []byte) {
	cred = CredentialPrefix + randomBase62()
	return cred, cred[:len(CredentialPrefix)+shownLen], Hash(cred)
}

// LooksLikeCredential reports whether s has the shape of a share credential.
func LooksLikeCredential(s string) bool {
	rest, ok := strings.CutPrefix(s, CredentialPrefix)
	return ok && ValidSecret(rest)
}

// Supports reports whether this panel speaks version v.
func Supports(v int) bool { return v >= MinVersion && v <= Version }

// SharableRights are the per-server rights a share can carry in this
// version: those the federation surface below has routes for. Backups,
// schedules, settings, resources, SFTP and the database stay with the
// owner's own users.
var SharableRights = []string{"view", "console", "chat", "power", "files.read", "files.write", "secrets", "config", "players", "plugins"}

// route is one allowed request below /api/v1/servers/{id}.
type route struct {
	method string
	path   string // "" = the server itself; a trailing "*" matches one more segment
}

// surface is version 1 of what a share may call on the owner, below
// /api/v1/servers/{id}. Every route still checks its right on the owner as
// for any user; this list only keeps a share away from everything else
// (uploads, backups, access, other servers, panel settings).
var surface = []route{
	{"GET", ""},
	{"GET", "console"}, // WebSocket
	{"GET", "chat"},    // WebSocket
	{"POST", "chat"},
	{"GET", "logs"},
	{"POST", "command"},
	{"POST", "power"},
	{"DELETE", "countdown"}, // cancel a warning before a restart or stop (power right)
	{"GET", "metrics"},
	{"GET", "disk"},
	{"GET", "tick"},
	{"GET", "notices"},
	{"GET", "players"},
	{"GET", "players/online"},
	{"POST", "players"},
	{"GET", "files"},
	{"GET", "files/content"},
	{"GET", "files/download"},
	{"GET", "files/search"},
	{"PUT", "files/content"},
	{"POST", "files/mkdir"},
	{"POST", "files/create"},
	{"POST", "files/rename"},
	{"POST", "files/delete"},
	{"POST", "files/extract"},
	{"POST", "files/compress"},
	{"GET", "config"},
	{"GET", "config/doc"},
	{"PUT", "config/doc"},
	{"GET", "coc"},
	{"PUT", "coc"},
	{"GET", "addons"},
	{"GET", "addons/search"},
	{"GET", "addons/project"},
	{"GET", "addons/versions"},
	{"GET", "addons/installed"},
	{"POST", "addons/install"},
	{"POST", "addons/toggle"},
	{"POST", "addons/remove"},
}

// Allowed reports whether a share may make this request; sub is the path
// below /api/v1/servers/{id} without slashes around it ("" = the server).
func Allowed(method, sub string) bool {
	if method == "HEAD" {
		method = "GET"
	}
	for _, r := range surface {
		if r.method == method && r.path == sub {
			return true
		}
	}
	return false
}

// Socket reports whether sub is a WebSocket route.
func Socket(sub string) bool { return sub == "console" || sub == "chat" }
