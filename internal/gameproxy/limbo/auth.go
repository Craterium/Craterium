package limbo

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha1"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
)

// The limbo normally skips encryption: the real server authenticates the
// player after the transfer. To show an op the console, though, the limbo has
// to know the player really owns the op's account (anyone can type an op's
// name), so for names in ops.json it runs the online-mode login itself:
// encryption request, the client's session join, and Mojang's hasJoined check.

// SessionServer is Mojang's session server (a variable for tests).
var SessionServer = "https://sessionserver.mojang.com"

var sessionClient = &http.Client{Timeout: 5 * time.Second}

// Login packet ids that never moved: encryption request and response.
const (
	loginEncryptionRequest  = 0x01
	loginEncryptionResponse = 0x01
)

var (
	keyOnce sync.Once
	key     *rsa.PrivateKey
	keyDER  []byte
	keyErr  error
)

// serverKey is the RSA key of the encryption request (1024 bits, as the vanilla
// server; the client expects that size). One per process.
func serverKey() (*rsa.PrivateKey, []byte, error) {
	keyOnce.Do(func() {
		key, keyErr = rsa.GenerateKey(rand.Reader, 1024)
		if keyErr == nil {
			keyDER, keyErr = x509.MarshalPKIXPublicKey(&key.PublicKey)
		}
	})
	return key, keyDER, keyErr
}

// profile is the account Mojang confirmed.
type profile struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Properties []struct {
		Name      string `json:"name"`
		Value     string `json:"value"`
		Signature string `json:"signature,omitempty"`
	} `json:"properties"`
}

func (p profile) uuid() ([16]byte, error) {
	var u [16]byte
	b, err := hex.DecodeString(strings.ReplaceAll(p.ID, "-", ""))
	if err != nil || len(b) != 16 {
		return u, errors.New("bad profile id")
	}
	copy(u[:], b)
	return u, nil
}

// authenticate runs the encryption handshake and asks Mojang whether name
// joined. It returns the encrypted connection and reader (also on a failed
// check: encryption is on from the response on) and the profile, nil when the
// player could not be verified.
func authenticate(conn net.Conn, br *bufio.Reader, name string) (net.Conn, *bufio.Reader, *profile, error) {
	priv, der, err := serverKey()
	if err != nil {
		return conn, br, nil, err
	}
	token := make([]byte, 4)
	_, _ = rand.Read(token)
	req := gameproxy.AppendString(nil, "") // server id: empty since 1.7
	req = gameproxy.AppendVarInt(req, int32(len(der)))
	req = append(req, der...)
	req = gameproxy.AppendVarInt(req, int32(len(token)))
	req = append(req, token...)
	req = append(req, 1) // should authenticate (1.20.5+)
	if _, err := conn.Write(gameproxy.Frame(loginEncryptionRequest, req)); err != nil {
		return conn, br, nil, err
	}
	p, err := gameproxy.ReadPacket(br, 1024)
	if err != nil {
		return conn, br, nil, err
	}
	if p.ID != loginEncryptionResponse {
		return conn, br, nil, fmt.Errorf("expected encryption response, got 0x%02X", p.ID)
	}
	r := &byteReader{b: p.Data}
	encSecret, err1 := readBytes(r)
	encToken, err2 := readBytes(r)
	if err1 != nil || err2 != nil {
		return conn, br, nil, errors.New("bad encryption response")
	}
	secret, err := rsa.DecryptPKCS1v15(nil, priv, encSecret)
	if err != nil || len(secret) != 16 {
		return conn, br, nil, errors.New("bad shared secret")
	}
	if got, err := rsa.DecryptPKCS1v15(nil, priv, encToken); err != nil || !bytes.Equal(got, token) {
		return conn, br, nil, errors.New("bad verify token")
	}
	block, _ := aes.NewCipher(secret)
	conn = &cryptConn{Conn: conn, enc: newCFB8(block, secret, false)}
	br = bufio.NewReader(cipher.StreamReader{S: newCFB8(block, secret, true), R: br})

	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	// Mojang unreachable: the player waits like everyone else, without the console
	prof, _ := hasJoined(ctx, name, serverHash("", secret, der))
	return conn, br, prof, nil
}

func readBytes(r *byteReader) ([]byte, error) {
	n, err := gameproxy.ReadVarInt(r)
	if err != nil || n < 0 || int(n) > len(r.b)-r.i {
		return nil, errors.New("bad length")
	}
	b := r.b[r.i : r.i+int(n)]
	r.i += int(n)
	return b, nil
}

// serverHash is Minecraft's hex digest: SHA-1 read as a signed number.
func serverHash(serverID string, secret, pub []byte) string {
	h := sha1.New()
	h.Write([]byte(serverID))
	h.Write(secret)
	h.Write(pub)
	sum := h.Sum(nil)
	neg := sum[0]&0x80 != 0
	if neg {
		// two's complement
		carry := true
		for i := len(sum) - 1; i >= 0; i-- {
			sum[i] = ^sum[i]
			if carry {
				sum[i]++
				carry = sum[i] == 0
			}
		}
	}
	s := new(big.Int).SetBytes(sum).Text(16)
	if neg {
		s = "-" + s
	}
	return s
}

// hasJoined asks Mojang whether name joined with this server hash. A player
// who did not (an unauthenticated client using an op's name) gets nil.
func hasJoined(ctx context.Context, name, hash string) (*profile, error) {
	u := SessionServer + "/session/minecraft/hasJoined?username=" + url.QueryEscape(name) + "&serverId=" + url.QueryEscape(hash)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := sessionClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNoContent:
		return nil, nil
	default:
		return nil, fmt.Errorf("session server: %s", resp.Status)
	}
	var p profile
	if err := json.NewDecoder(http.MaxBytesReader(nil, resp.Body, 64<<10)).Decode(&p); err != nil {
		return nil, err
	}
	if _, err := p.uuid(); err != nil || !strings.EqualFold(p.Name, name) {
		return nil, errors.New("session server sent an unexpected profile")
	}
	return &p, nil
}

// cfb8 is AES/CFB8, the stream cipher of Minecraft connections (key = IV =
// the shared secret). The standard library only has full-block CFB.
type cfb8 struct {
	b       cipher.Block
	reg     [16]byte
	out     [16]byte
	decrypt bool
}

func newCFB8(b cipher.Block, iv []byte, decrypt bool) *cfb8 {
	c := &cfb8{b: b, decrypt: decrypt}
	copy(c.reg[:], iv)
	return c
}

func (c *cfb8) XORKeyStream(dst, src []byte) {
	for i, in := range src {
		c.b.Encrypt(c.out[:], c.reg[:])
		v := in ^ c.out[0]
		copy(c.reg[:], c.reg[1:])
		if c.decrypt {
			c.reg[15] = in
		} else {
			c.reg[15] = v
		}
		dst[i] = v
	}
}

// cryptConn encrypts what is written. Writes come from one goroutine at a
// time (the limbo's writer).
type cryptConn struct {
	net.Conn
	mu  sync.Mutex
	enc cipher.Stream
}

func (c *cryptConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	buf := make([]byte, len(p))
	c.enc.XORKeyStream(buf, p)
	return c.Conn.Write(buf)
}
