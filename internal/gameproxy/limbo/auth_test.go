package limbo

import (
	"bufio"
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/hex"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
)

func TestServerHash(t *testing.T) {
	// wiki.vg's examples: sha1 of the name alone
	for name, want := range map[string]string{
		"Notch": "4ed1f46bbe04bc756bcb17c0c7ce3e4632f06a48",
		"jeb_":  "-7c9d5b0044c130109a5d7b5fb5c317c02b4e28c1",
		"simon": "88e16a1019277b15d58faf0541e11910eb756f6",
	} {
		if got := serverHash(name, nil, nil); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

func TestCFB8RoundTrip(t *testing.T) {
	secret := bytes.Repeat([]byte{7}, 16)
	b, _ := aes.NewCipher(secret)
	msg := []byte("hello limbo, this is longer than one block")
	enc := make([]byte, len(msg))
	newCFB8(b, secret, false).XORKeyStream(enc, msg)
	// decrypting in odd chunk sizes must still line up
	d := newCFB8(b, secret, true)
	out := make([]byte, len(enc))
	d.XORKeyStream(out[:5], enc[:5])
	d.XORKeyStream(out[5:], enc[5:])
	if !bytes.Equal(out, msg) {
		t.Fatalf("round trip: %q", out)
	}
}

type fakeConsole struct {
	uuid  [16]byte
	lines chan string
	mu    sync.Mutex
	stops int
}

func (f *fakeConsole) Op(_ context.Context, name string) ([16]byte, bool) {
	return f.uuid, strings.EqualFold(name, "Steve")
}

func (f *fakeConsole) Follow() ([]string, <-chan string, func()) {
	return []string{"\x1b[32m[12:00:00 INFO]: Loading libraries\x1b[0m"}, f.lines, func() {
		f.mu.Lock()
		f.stops++
		f.mu.Unlock()
	}
}

const steveUUID = "abababababababababababababababab"

// sessionServer answers hasJoined: joined says whether the client joined.
func sessionServer(t *testing.T, joined *bool, hashes chan<- string) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/session/minecraft/hasJoined" || r.URL.Query().Get("username") != "Steve" {
			http.Error(w, "bad request", 400)
			return
		}
		hashes <- r.URL.Query().Get("serverId")
		if !*joined {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Write([]byte(`{"id":"` + steveUUID + `","name":"Steve","properties":[{"name":"textures","value":"dGV4","signature":"c2ln"}]}`))
	}))
	old := SessionServer
	SessionServer = srv.URL
	t.Cleanup(func() { SessionServer = old; srv.Close() })
}

// encryptedLogin plays the client's side of the encryption handshake and
// returns the encrypted client and the server hash it joined with.
func encryptedLogin(t *testing.T, c *client) string {
	t.Helper()
	p := c.read()
	if p.ID != loginEncryptionRequest {
		t.Fatalf("expected encryption request, got 0x%02X", p.ID)
	}
	r := &byteReader{b: p.Data}
	id, _ := gameproxy.ReadVarInt(r) // server id ""
	r.i += int(id)
	der, err1 := readBytes(r)
	token, err2 := readBytes(r)
	if err1 != nil || err2 != nil || r.i != len(r.b)-1 || r.b[r.i] != 1 {
		t.Fatalf("encryption request % x", p.Data)
	}
	pubAny, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		t.Fatal(err)
	}
	pub := pubAny.(*rsa.PublicKey)
	secret := make([]byte, 16)
	rand.Read(secret)
	es, _ := rsa.EncryptPKCS1v15(rand.Reader, pub, secret)
	et, _ := rsa.EncryptPKCS1v15(rand.Reader, pub, token)
	resp := gameproxy.AppendVarInt(nil, int32(len(es)))
	resp = append(resp, es...)
	resp = gameproxy.AppendVarInt(resp, int32(len(et)))
	resp = append(resp, et...)
	c.send(loginEncryptionResponse, resp)
	b, _ := aes.NewCipher(secret)
	c.c = &cryptConn{Conn: c.c, enc: newCFB8(b, secret, false)}
	c.br = bufio.NewReader(cipher.StreamReader{S: newCFB8(b, secret, true), R: c.br})
	return serverHash("", secret, der)
}

func startWith(t *testing.T, protocol int32, target gameproxy.Target, ready chan error) (*client, chan struct{}) {
	return startChecked(t, protocol, target, func() <-chan error { return ready }, nil)
}

func startChecked(t *testing.T, protocol int32, target gameproxy.Target, start func() <-chan error, check gameproxy.WakeCheck) (*client, chan struct{}) {
	srv, cli := net.Pipe()
	hs := gameproxy.Handshake{Protocol: protocol, Host: "play.example.com", Port: 25565, Intent: 2}
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(context.Background(), srv, bufio.NewReader(srv), hs, target, start, check)
	}()
	c := &client{t: t, c: cli, br: bufio.NewReader(cli)}
	c.send(0x00, append(gameproxy.AppendString(nil, "Steve"), bytes.Repeat([]byte{0x11}, 16)...))
	return c, done
}

func TestOpSeesConsoleInWorld(t *testing.T) {
	joined := true
	hashes := make(chan string, 1)
	sessionServer(t, &joined, hashes)
	var op [16]byte
	copy(op[:], bytes.Repeat([]byte{0xAB}, 16))
	cons := &fakeConsole{uuid: op, lines: make(chan string, 4)}
	proto := int32(774)
	ids := protocols[proto]
	ready := make(chan error, 1)
	c, done := startWith(t, proto, gameproxy.Target{Name: "Survival", Console: cons}, ready)

	hash := encryptedLogin(t, c)
	if got := <-hashes; got != hash {
		t.Fatalf("session check with %q, client joined with %q", got, hash)
	}
	p := c.read()
	if p.ID != ids.LoginOK {
		t.Fatalf("login answer 0x%02X", p.ID)
	}
	// the verified account's UUID and skin
	if !bytes.HasPrefix(p.Data, op[:]) || !bytes.Contains(p.Data, []byte("textures")) || !bytes.Contains(p.Data, []byte("c2ln")) {
		t.Fatalf("login_finished % x", p.Data)
	}
	c.send(ids.LoginAck, nil)
	for {
		p := c.read()
		if p.ID == ids.Finish {
			break
		}
	}
	c.send(ids.FinishAck, nil)
	var chats []string
	for len(chats) < 2 {
		if p := c.read(); p.ID == ids.PlaySystemChat {
			chats = append(chats, string(p.Data))
		}
	}
	if !strings.Contains(chats[0], "Live console of Survival") {
		t.Errorf("header %q", chats[0])
	}
	if !strings.Contains(chats[1], "[12:00:00 INFO]: Loading libraries") || strings.Contains(chats[1], "\x1b") {
		t.Errorf("recent line %q", chats[1])
	}
	cons.lines <- "[12:00:05 WARN]: Can't keep up!"
	for {
		p := c.read()
		if p.ID != ids.PlaySystemChat {
			continue
		}
		if !bytes.Contains(p.Data, []byte("Can't keep up!")) || !bytes.Contains(p.Data, []byte("yellow")) {
			t.Fatalf("live line %q", p.Data)
		}
		break
	}
	ready <- nil
	for {
		if p := c.read(); p.ID == ids.PlayTransfer {
			break
		}
	}
	c.c.Close()
	<-done
	if cons.stops != 1 {
		t.Errorf("console stopped %d times", cons.stops)
	}
}

func TestImpostorGetsNoConsole(t *testing.T) {
	waitingRoom(t)
	joined := false // the client never joined the session: not Steve's account
	hashes := make(chan string, 1)
	sessionServer(t, &joined, hashes)
	cons := &fakeConsole{lines: make(chan string, 4)}
	proto := int32(774)
	ids := protocols[proto]
	ready := make(chan error, 1)
	c, done := startWith(t, proto, gameproxy.Target{Name: "Survival", Console: cons}, ready)
	encryptedLogin(t, c)
	<-hashes
	if p := c.read(); p.ID != ids.LoginOK || !bytes.HasPrefix(p.Data, bytes.Repeat([]byte{0x11}, 16)) {
		t.Fatalf("login answer 0x%02X % x", p.ID, p.Data)
	}
	c.send(ids.LoginAck, nil)
	d := c.read()
	if d.ID != ids.ShowDialog || bytes.Contains(d.Data, []byte("Console")) || bytes.Contains(d.Data, []byte("Loading libraries")) {
		t.Fatalf("dialog 0x%02X %q", d.ID, d.Data)
	}
	ready <- nil
	c.c.Close()
	<-done
	if cons.stops != 0 {
		t.Error("an unverified player followed the console")
	}
}

func TestOpInWaitingRoomDialog(t *testing.T) {
	waitingRoom(t)
	joined := true
	hashes := make(chan string, 1)
	sessionServer(t, &joined, hashes)
	var op [16]byte
	copy(op[:], bytes.Repeat([]byte{0xAB}, 16))
	cons := &fakeConsole{uuid: op, lines: make(chan string, 4)}
	proto := int32(774)
	ids := protocols[proto]
	ready := make(chan error, 1)
	c, done := startWith(t, proto, gameproxy.Target{Name: "Survival", Console: cons}, ready)
	encryptedLogin(t, c)
	<-hashes
	c.read()
	c.send(ids.LoginAck, nil)
	d := c.read()
	if d.ID != ids.ShowDialog || !bytes.Contains(d.Data, []byte("Loading libraries")) {
		t.Fatalf("dialog %q", d.Data)
	}
	ready <- nil
	c.c.Close()
	<-done
}

func TestNonOpSkipsEncryption(t *testing.T) {
	waitingRoom(t)
	cons := &fakeConsole{lines: make(chan string)}
	proto := int32(774)
	ready := make(chan error, 1)
	srv, cli := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		Run(context.Background(), srv, bufio.NewReader(srv), gameproxy.Handshake{Protocol: proto, Host: "x", Port: 25565, Intent: 2}, gameproxy.Target{Name: "S", Console: cons}, func() <-chan error { return ready }, nil)
	}()
	c := &client{t: t, c: cli, br: bufio.NewReader(cli)}
	c.send(0x00, append(gameproxy.AppendString(nil, "Alex"), make([]byte, 16)...))
	if p := c.read(); p.ID != protocols[proto].LoginOK {
		t.Fatalf("got 0x%02X, want login_finished without encryption", p.ID)
	}
	c.c.Close()
	<-done
}

func TestWakeCheckVerifiesFirst(t *testing.T) {
	joined := true
	hashes := make(chan string, 2)
	sessionServer(t, &joined, hashes)
	proto := int32(774)
	ids := protocols[proto]
	for _, allow := range []bool{false, true} {
		started := make(chan struct{}, 1)
		ready := make(chan error, 1)
		start := func() <-chan error {
			select {
			case started <- struct{}{}:
			default:
			}
			return ready
		}
		var asked [16]byte
		check := func(_ context.Context, name string, uuid [16]byte) (bool, error) {
			asked = uuid
			return allow && name == "Steve", nil
		}
		c, done := startChecked(t, proto, gameproxy.Target{Name: "Survival"}, start, check)
		encryptedLogin(t, c)
		<-hashes
		p := c.read()
		if !allow {
			if p.ID != 0x00 || !strings.Contains(string(p.Data), "whitelist") {
				t.Fatalf("refused player got 0x%02X %q", p.ID, p.Data)
			}
			<-done
			if len(started) != 0 {
				t.Fatal("server started for a player the check refused")
			}
			continue
		}
		if p.ID != ids.LoginOK {
			t.Fatalf("allowed player got 0x%02X", p.ID)
		}
		if hex.EncodeToString(asked[:]) != steveUUID {
			t.Errorf("check got uuid %x, want the verified one", asked)
		}
		c.send(ids.LoginAck, nil)
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("server not started for an allowed player")
		}
		c.c.Close()
		<-done
	}
}

func TestWakeCheckWithoutMojang(t *testing.T) {
	joined := false // hasJoined answers 204: not verified
	hashes := make(chan string, 1)
	sessionServer(t, &joined, hashes)
	start := func() <-chan error { t.Error("server started without a verified account"); return make(chan error) }
	check := func(context.Context, string, [16]byte) (bool, error) { return true, nil }
	c, done := startChecked(t, 774, gameproxy.Target{Name: "Survival"}, start, check)
	encryptedLogin(t, c)
	<-hashes
	if p := c.read(); p.ID != 0x00 || !strings.Contains(string(p.Data), "verified") {
		t.Fatalf("got 0x%02X %q", p.ID, p.Data)
	}
	<-done
}
