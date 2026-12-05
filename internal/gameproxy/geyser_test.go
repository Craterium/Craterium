package gameproxy

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// startGeyserProxy runs a proxy with both listeners: the public one and the
// one for the panel's Geyser.
func startGeyserProxy(t *testing.T, dir *fakeDir, bans fakeBans) (public, geyser string, p *Proxy) {
	pub, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gl, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p = New(dir, bans, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go p.Serve(ctx, pub)
	go p.ServeGeyser(ctx, gl)
	return pub.Addr().String(), gl.Addr().String(), p
}

// floodgateHost is what Geyser sends with auth-type floodgate and
// forward-hostname: the address the Bedrock player typed, a NUL byte, and
// the encrypted player data.
func floodgateHost(host string) string {
	return host + "\x00^Floodgate^>" + strings.Repeat("QUJD", 120) + "!" + strings.Repeat("eHl6", 60)
}

func TestGeyserRoutesWithRealAddressAndFloodgateData(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"survival.example.com": {ServerID: "s1", Name: "Survival", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true, ProxyProtocol: true, Bedrock: true},
	}}
	_, gaddr, p := startGeyserProxy(t, dir, fakeBans{})

	c := dial(t, gaddr)
	c.Write(ProxyHeaderV2(netip.MustParseAddrPort("198.51.100.23:40000"), netip.MustParseAddrPort("127.0.0.1:19132")))
	hs := Handshake{Protocol: 775, Host: floodgateHost("survival.example.com"), Port: 25565, Intent: IntentLogin}
	c.Write(hs.Encode())
	c.Write(loginStart("Bedrocker"))
	c.Write([]byte("END"))

	got := <-be.got
	if !bytes.HasPrefix(got, proxyV2Sig) {
		t.Fatal("no PROXY header to the backend")
	}
	if src := netip.AddrFrom4([4]byte(got[16:20])); src != netip.MustParseAddr("198.51.100.23") {
		t.Errorf("backend sees %v, want the Bedrock player's address", src)
	}
	fwd, err := ReadHandshake(bufio.NewReader(bytes.NewReader(got[28:])))
	if err == nil {
		t.Fatalf("a Java-sized handshake reader accepted Floodgate data: %q", fwd.Host)
	}
	fwd, err = readHandshake(bufio.NewReader(bytes.NewReader(got[28:])), maxGeyserHost)
	if err != nil || fwd.Host != hs.Host {
		t.Fatalf("Floodgate data not passed on unchanged: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	on := p.Online("s1")
	if len(on) != 1 || !on[0].Bedrock || on[0].Name != "Bedrocker" {
		t.Fatalf("online: %+v", on)
	}
}

func TestGeyserNeedsProxyHeader(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true, Bedrock: true},
	}}
	_, gaddr, _ := startGeyserProxy(t, dir, fakeBans{})
	c := dial(t, gaddr)
	c.Write(Handshake{Protocol: 775, Host: "a.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Steve"))
	c.Write([]byte("END"))
	if _, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatal("connection without PROXY header was answered")
	}
	select {
	case <-be.got:
		t.Fatal("forwarded without PROXY header")
	case <-time.After(200 * time.Millisecond):
	}
}

// The public listener never trusts a PROXY header: a client sending one is
// not routed, whatever address it claims.
func TestPublicListenerIgnoresProxyHeader(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true, Bedrock: true},
	}}
	pub, _, _ := startGeyserProxy(t, dir, fakeBans{"198.51.100.1|": "spoof test"})
	c := dial(t, pub)
	c.Write(ProxyHeaderV2(netip.MustParseAddrPort("203.0.113.9:1"), netip.MustParseAddrPort("127.0.0.1:25565")))
	c.Write(Handshake{Protocol: 775, Host: "a.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Steve"))
	c.Write([]byte("END"))
	select {
	case got := <-be.got:
		t.Fatalf("a PROXY header on the public port was accepted: %q", got)
	case <-time.After(300 * time.Millisecond):
	}
}

// Floodgate data from a Java client on the public port would let it log in as
// any Bedrock player once the key leaks: refused.
func TestPublicListenerRefusesFloodgateData(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true, Bedrock: true},
	}}
	pub, _, _ := startGeyserProxy(t, dir, fakeBans{})
	c := dial(t, pub)
	// short enough for the Java limit
	c.Write(Handshake{Protocol: 775, Host: "a.example.com\x00^Floodgate^>abc!def", Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Steve"))
	if msg := readLoginDisconnect(t, c); !strings.Contains(msg, "Bedrock port") {
		t.Fatalf("got %q", msg)
	}
	// Forge markers stay allowed
	if HasFloodgateData("a.example.com\x00FML3\x00") || !HasFloodgateData(floodgateHost("x")) {
		t.Fatal("HasFloodgateData")
	}
}

func TestGeyserToServerWithoutFloodgate(t *testing.T) {
	dir := &fakeDir{targets: map[string]*Target{
		"vanilla.example.com": {ServerID: "s1", Name: "Vanilla", State: "stopped", Installed: true, Sleep: true, WakeMode: "limbo"},
	}}
	_, gaddr, _ := startGeyserProxy(t, dir, fakeBans{})
	c := dial(t, gaddr)
	c.Write(ProxyHeaderV2(netip.MustParseAddrPort("198.51.100.23:40000"), netip.MustParseAddrPort("127.0.0.1:19132")))
	c.Write(Handshake{Protocol: 775, Host: floodgateHost("vanilla.example.com"), Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Bedrocker"))
	if msg := readLoginDisconnect(t, c); !strings.Contains(msg, "does not accept Bedrock players") {
		t.Fatalf("got %q", msg)
	}
	if len(dir.starts) != 0 {
		t.Fatal("a Bedrock player woke a server that cannot take them")
	}
}

func TestGeyserBansUseRealAddress(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true, Bedrock: true},
	}}
	_, gaddr, _ := startGeyserProxy(t, dir, fakeBans{"198.51.100.23|": "Griefing"})
	login := func(src string) net.Conn {
		c := dial(t, gaddr)
		c.Write(ProxyHeaderV2(netip.MustParseAddrPort(src), netip.MustParseAddrPort("127.0.0.1:19132")))
		c.Write(Handshake{Protocol: 775, Host: floodgateHost("a.example.com"), Port: 25565, Intent: IntentLogin}.Encode())
		c.Write(loginStart("Bedrocker"))
		return c
	}
	if msg := readLoginDisconnect(t, login("198.51.100.23:5000")); !strings.Contains(msg, "Griefing") {
		t.Fatalf("banned Bedrock address got %q", msg)
	}
	c := login("198.51.100.24:5000")
	c.Write([]byte("END"))
	select {
	case <-be.got:
	case <-time.After(2 * time.Second):
		t.Fatal("unbanned Bedrock player not forwarded")
	}
}

func TestGeyserPerIPLimitUsesRealAddress(t *testing.T) {
	dir := &fakeDir{targets: map[string]*Target{}}
	_, gaddr, p := startGeyserProxy(t, dir, fakeBans{})
	var conns []net.Conn
	for i := range maxPerIP + 2 {
		c := dial(t, gaddr)
		src := "198.51.100.23:1000"
		if i == maxPerIP+1 {
			src = "198.51.100.99:1000" // another player: not affected
		}
		c.Write(ProxyHeaderV2(netip.MustParseAddrPort(src), netip.MustParseAddrPort("127.0.0.1:19132")))
		conns = append(conns, c)
	}
	time.Sleep(200 * time.Millisecond)
	p.mu.Lock()
	n, other := p.perIP[netip.MustParseAddr("198.51.100.23")], p.perIP[netip.MustParseAddr("198.51.100.99")]
	loop := p.perIP[netip.MustParseAddr("127.0.0.1")]
	p.mu.Unlock()
	if n != maxPerIP || other != 1 || loop != 0 {
		t.Fatalf("per-address counts: player %d, other %d, loopback %d", n, other, loop)
	}
	for _, c := range conns {
		c.Close()
	}
}

func TestGeyserStatusPassthrough(t *testing.T) {
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", State: "stopped", Installed: true, Sleep: true, Bedrock: true},
	}}
	_, gaddr, p := startGeyserProxy(t, dir, fakeBans{})
	p.BedrockStatus = func() (string, int, int) { return "§aCraterium\n§7Bedrock", 3, 40 }
	c := dial(t, gaddr)
	c.Write(ProxyHeaderV2(netip.MustParseAddrPort("127.0.0.1:50000"), netip.MustParseAddrPort("127.0.0.1:25600")))
	c.Write(Handshake{Protocol: 775, Host: "127.0.0.1", Port: 25600, Intent: IntentStatus}.Encode())
	c.Write(Frame(0x00, nil))
	r := bufio.NewReader(c)
	pk, err := ReadPacket(r, MaxPacket)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := (&sliceReader{b: pk.Data}).string(1 << 15)
	if !strings.Contains(body, `"online":3`) || !strings.Contains(body, `"max":40`) || !strings.Contains(body, "Bedrock") {
		t.Fatalf("status %s", body)
	}
	if len(dir.starts) != 0 {
		t.Fatal("a ping woke a server")
	}
}

// Bedrock players are never put in the limbo (Geyser cannot follow its
// Transfer packet): they are held until the server is up.
func TestGeyserWakeHoldsInsteadOfLimbo(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: "stopped", Installed: true, Sleep: true, WakeMode: "limbo", Bedrock: true},
	}}
	dir.onStart = func(*Target) {
		time.Sleep(300 * time.Millisecond)
		dir.set("s1", func(t *Target) { t.State = StateRunning })
	}
	_, gaddr, p := startGeyserProxy(t, dir, fakeBans{})
	limbo := make(chan struct{}, 1)
	p.Limbo = func(context.Context, net.Conn, *bufio.Reader, Handshake, Target, func() <-chan error, WakeCheck) {
		limbo <- struct{}{}
	}
	c := dial(t, gaddr)
	c.Write(ProxyHeaderV2(netip.MustParseAddrPort("198.51.100.23:40000"), netip.MustParseAddrPort("127.0.0.1:19132")))
	c.Write(Handshake{Protocol: 775, Host: floodgateHost("a.example.com"), Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Bedrocker"))
	c.Write([]byte("END"))
	select {
	case <-limbo:
		t.Fatal("Bedrock player sent to the limbo")
	case got := <-be.got:
		if !bytes.Contains(got, []byte("Bedrocker")) {
			t.Fatalf("got %q", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("Bedrock player was not held and forwarded")
	}
	for _, c := range []struct{ mode, want string }{{"limbo", "hold"}, {"hold", "hold"}, {"kick", "kick"}} {
		if got := WakeModeFor(c.mode, true); got != c.want {
			t.Errorf("WakeModeFor(%s, bedrock) = %s", c.mode, got)
		}
	}
	if WakeModeFor("limbo", false) != "limbo" {
		t.Error("Java players lost the limbo")
	}
}

// RouteHost after Geyser's forward-hostname: Geyser passes the host part of
// the Bedrock client's ServerAddress (Cloudburst's JoinAddress.parse strips
// the port, a scheme and IPv6 brackets). A BedrockConnect transfer carries
// the address the player typed (or, with BedrockConnect's fetch_ips=true, the
// resolved IP, which falls back to the Default server like a Java join by IP).
func TestRouteHostBedrockForms(t *testing.T) {
	for in, want := range map[string]string{
		"survival.example.com":                     "survival.example.com",
		"Survival.Example.COM":                     "survival.example.com",
		"survival.example.com.":                    "survival.example.com",
		"survival.example.com:19132":               "survival.example.com",
		"survival.example.com.:19132":              "survival.example.com",
		" survival.example.com ":                   "survival.example.com",
		floodgateHost("Survival.Example.com"):      "survival.example.com",
		floodgateHost("survival.example.com:1913"): "survival.example.com",
		"203.0.113.5":                              "203.0.113.5",
		"203.0.113.5:19132":                        "203.0.113.5",
		"2001:db8::1":                              "2001:db8::1",
		"[2001:db8::1]:19132":                      "2001:db8::1",
		"[2001:db8::1]":                            "2001:db8::1",
		// NetherNet clients (gophertunnel's serverAddress mirrors them)
		"https://survival.example.com:19132:19132": "survival.example.com",
		"https://Survival.Example.com:19132":       "survival.example.com",
		"http://survival.example.com/":             "survival.example.com",
		"https://[2001:db8::1]:19132:19132":        "2001:db8::1",
	} {
		if got := RouteHost(in); got != want {
			t.Errorf("RouteHost(%q) = %q, want %q", in, got, want)
		}
	}
}

// A Bedrock player who typed an IP (or came from BedrockConnect with
// fetch_ips) is routed through the directory's Lookup, which answers with
// the Default server for names no server claims.
func TestGeyserByIPUsesLookup(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"203.0.113.5": {ServerID: "def", Name: "Default", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true, Bedrock: true},
	}}
	_, gaddr, _ := startGeyserProxy(t, dir, fakeBans{})
	c := dial(t, gaddr)
	c.Write(ProxyHeaderV2(netip.MustParseAddrPort("198.51.100.23:40000"), netip.MustParseAddrPort("127.0.0.1:19132")))
	c.Write(Handshake{Protocol: 775, Host: floodgateHost("203.0.113.5"), Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Bedrocker"))
	c.Write([]byte("END"))
	select {
	case <-be.got:
	case <-time.After(2 * time.Second):
		t.Fatal("not routed by IP")
	}
}

func TestReadProxyHeader(t *testing.T) {
	v4 := ProxyHeaderV2(netip.MustParseAddrPort("198.51.100.1:1234"), netip.MustParseAddrPort("127.0.0.1:25565"))
	v6 := ProxyHeaderV2(netip.MustParseAddrPort("[2001:db8::7]:99"), netip.MustParseAddrPort("[::1]:25565"))
	local := append(append([]byte{}, proxyV2Sig...), 0x20, 0x00, 0, 0)
	tlv := append(append([]byte{}, v4[:14]...), 0, 12+5)
	tlv = append(tlv, v4[16:]...)
	tlv = append(tlv, 0x04, 0, 2, 'h', 'i') // a TLV after the addresses
	for name, c := range map[string]struct {
		in   []byte
		want string
	}{
		"v2 ipv4":   {v4, "198.51.100.1:1234"},
		"v2 ipv6":   {v6, "[2001:db8::7]:99"},
		"v2 local":  {local, "invalid AddrPort"},
		"v2 tlv":    {tlv, "198.51.100.1:1234"},
		"v1 tcp4":   {[]byte("PROXY TCP4 203.0.113.5 127.0.0.1 5555 25565\r\n"), "203.0.113.5:5555"},
		"v1 tcp6":   {[]byte("PROXY TCP6 2001:db8::1 ::1 5555 25565\r\n"), "[2001:db8::1]:5555"},
		"v1 unknwn": {[]byte("PROXY UNKNOWN\r\n"), "invalid AddrPort"},
	} {
		r := bufio.NewReader(bytes.NewReader(append(c.in, 0x42)))
		got, err := ReadProxyHeader(r)
		if err != nil || got.String() != c.want {
			t.Errorf("%s: %v %v, want %s", name, got, err, c.want)
			continue
		}
		if b, _ := r.ReadByte(); b != 0x42 {
			t.Errorf("%s: header not consumed exactly", name)
		}
	}
	for name, in := range map[string][]byte{
		"none":      Handshake{Protocol: 775, Host: "a", Port: 1, Intent: 2}.Encode(),
		"v1 long":   []byte("PROXY TCP4 " + strings.Repeat("1", 200) + "\r\n"),
		"v1 junk":   []byte("PROXY TCP4 nope 127.0.0.1 1 2\r\n"),
		"v2 ver1":   append(append([]byte{}, proxyV2Sig...), 0x11, 0x11, 0, 12),
		"v2 short":  append(append([]byte{}, proxyV2Sig...), 0x21, 0x11, 0, 4, 1, 2, 3, 4),
		"v2 huge":   append(append([]byte{}, proxyV2Sig...), 0x21, 0x11, 0xff, 0xff),
		"truncated": v4[:20],
	} {
		if _, err := ReadProxyHeader(bufio.NewReader(bytes.NewReader(in))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
