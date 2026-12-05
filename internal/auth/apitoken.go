package auth

import (
	"crypto/rand"
	"math/big"
	"strings"
)

// APITokenPrefix starts every personal API token. Session cookies start with
// "crts_", so the two never look alike.
const APITokenPrefix = "crt_"

// apiTokenLen is the number of base62 characters after the prefix: 43
// characters hold 256 bits (62^43 > 2^256).
const apiTokenLen = 43

// apiTokenShown is how many characters of the secret the token's public
// prefix keeps, to tell tokens apart in lists.
const apiTokenShown = 6

const base62 = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// NewAPIToken returns a new personal API token: "crt_" and 32 random bytes in
// base62. Only its hash is stored (HashToken: sha256 is enough for a secret
// with 256 bits of entropy, nobody can guess it from the hash); prefix is
// the part that may be shown again later.
func NewAPIToken() (token, prefix string, hash []byte) {
	b := make([]byte, 32)
	rand.Read(b)
	n := new(big.Int).SetBytes(b)
	out := make([]byte, apiTokenLen)
	base := big.NewInt(62)
	mod := new(big.Int)
	for i := apiTokenLen - 1; i >= 0; i-- {
		n.DivMod(n, base, mod)
		out[i] = base62[mod.Int64()]
	}
	token = APITokenPrefix + string(out)
	return token, token[:len(APITokenPrefix)+apiTokenShown], HashToken(token)
}

// LooksLikeAPIToken reports whether s has the shape of a token from
// NewAPIToken. It saves a database lookup for garbage.
func LooksLikeAPIToken(s string) bool {
	rest, ok := strings.CutPrefix(s, APITokenPrefix)
	if !ok || len(rest) != apiTokenLen {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if strings.IndexByte(base62, rest[i]) < 0 {
			return false
		}
	}
	return true
}
