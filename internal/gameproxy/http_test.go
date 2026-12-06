package gameproxy

import (
	"bufio"
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestHTTPOnTheGamePort(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"shop.example.com": {ServerID: "s1", Name: "Shop", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true, ProxyProtocol: true},
		"off.example.com":  {ServerID: "s2", Name: "Off", Addr: be.ln.Addr().String(), State: "stopped", Installed: true},
	}}
	addr, _ := startProxy(t, dir, fakeBans{})

	// a plugin's resource pack: passed on unchanged, after the PROXY header
	c := dial(t, addr)
	req := "GET /pack/abc.zip HTTP/1.1\r\nUser-Agent: Minecraft\r\nhost: Shop.Example.com:25565\r\n\r\nEND"
	c.Write([]byte(req))
	got := <-be.got
	if !bytes.HasPrefix(got, proxyV2Sig) {
		t.Fatalf("no PROXY v2 header: %q", got)
	}
	if rest := string(got[28:]); rest != req {
		t.Errorf("request changed on the way: %q", rest)
	}
	if b, _ := io.ReadAll(c); string(b) != "pong" {
		t.Errorf("answer %q", b)
	}

	for host, want := range map[string]int{"off.example.com": 503, "nowhere.example.com": 404} {
		c := dial(t, addr)
		c.Write([]byte("HEAD / HTTP/1.1\r\nHost: " + host + "\r\n\r\n"))
		res, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil || res.StatusCode != want {
			t.Errorf("%s: %v, %v; want %d", host, res, err, want)
		}
	}

	// a Minecraft login still works on the same port
	c = dial(t, addr)
	c.Write(Handshake{Protocol: 773, Host: "shop.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Steve"))
	c.Write([]byte("END"))
	if got := <-be.got; !strings.HasSuffix(string(got), "END") || bytes.Contains(got, []byte("HTTP")) {
		t.Errorf("login forwarded as %q", got)
	}
}
