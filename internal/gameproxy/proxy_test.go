package gameproxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- fakes ----

type fakeDir struct {
	mu      sync.Mutex
	targets map[string]*Target // by host
	starts  []string
	stops   []string
	onStart func(t *Target)
}

func (d *fakeDir) Lookup(host string) (Target, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	t, ok := d.targets[host]
	if !ok {
		return Target{}, false
	}
	return *t, true
}

func (d *fakeDir) Get(id string) (Target, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.targets {
		if t.ServerID == id {
			return *t, true
		}
	}
	return Target{}, false
}

func (d *fakeDir) Targets() []Target {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []Target
	for _, t := range d.targets {
		out = append(out, *t)
	}
	return out
}

func (d *fakeDir) set(id string, f func(t *Target)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, t := range d.targets {
		if t.ServerID == id {
			f(t)
		}
	}
}

func (d *fakeDir) Start(id string) error {
	d.mu.Lock()
	d.starts = append(d.starts, id)
	var t *Target
	for _, x := range d.targets {
		if x.ServerID == id {
			t = x
		}
	}
	t.State = StateStarting
	cb := d.onStart
	d.mu.Unlock()
	if cb != nil {
		go cb(t)
	}
	return nil
}

func (d *fakeDir) Stop(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.stops = append(d.stops, id)
	return nil
}

type fakeBans map[string]string // "ip|server" -> reason

func (b fakeBans) Banned(ip netip.Addr, server string) (string, bool) {
	r, ok := b[ip.String()+"|"+server]
	return r, ok
}

// backend records the first bytes it receives and answers "pong".
type backend struct {
	ln  net.Listener
	got chan []byte
}

func newBackend(t *testing.T) *backend {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &backend{ln: ln, got: make(chan []byte, 4)}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				c.SetDeadline(time.Now().Add(2 * time.Second))
				buf := make([]byte, 4096)
				var all []byte
				for !bytes.HasSuffix(all, []byte("END")) {
					n, err := c.Read(buf)
					all = append(all, buf[:n]...)
					if err != nil {
						break
					}
				}
				b.got <- all
				c.Write([]byte("pong"))
			}()
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return b
}

func startProxy(t *testing.T, dir *fakeDir, bans fakeBans) (string, *Proxy) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := New(dir, bans, slog.New(slog.NewTextHandler(io.Discard, nil)))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go p.Serve(ctx, ln)
	return ln.Addr().String(), p
}

func dial(t *testing.T, addr string) net.Conn {
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	t.Cleanup(func() { c.Close() })
	return c
}

func loginStart(name string) []byte {
	b := AppendString(nil, name)
	return Frame(0x00, append(b, make([]byte, 16)...))
}

func readLoginDisconnect(t *testing.T, c net.Conn) string {
	t.Helper()
	p, err := ReadPacket(bufio.NewReader(c), MaxPacket)
	if err != nil || p.ID != 0 {
		t.Fatalf("want login disconnect, got %v %v", p, err)
	}
	s := &sliceReader{b: p.Data}
	msg, _ := s.string(1 << 15)
	var v struct{ Text string }
	json.Unmarshal([]byte(msg), &v)
	return v.Text
}

func status(t *testing.T, addr, host string) (string, []byte) {
	c := dial(t, addr)
	c.Write(Handshake{Protocol: 773, Host: host, Port: 25565, Intent: IntentStatus}.Encode())
	c.Write(Frame(0x00, nil))
	r := bufio.NewReader(c)
	p, err := ReadPacket(r, MaxPacket)
	if err != nil {
		t.Fatal(err)
	}
	s := &sliceReader{b: p.Data}
	body, _ := s.string(1 << 15)
	c.Write(Frame(0x01, []byte{1, 2, 3, 4, 5, 6, 7, 8}))
	pong, err := ReadPacket(r, 64)
	if err != nil {
		t.Fatal(err)
	}
	return body, pong.Data
}

// ---- tests ----

func TestRoutesByHostWithProxyProtocol(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"survival.example.com": {ServerID: "s1", Name: "Survival", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true, ProxyProtocol: true},
	}}
	addr, p := startProxy(t, dir, fakeBans{})

	c := dial(t, addr)
	// Forge appends "\x00FML3\x00"; players may type upper case and a trailing dot
	hs := Handshake{Protocol: 773, Host: "Survival.Example.COM.\x00FML3\x00", Port: 25565, Intent: IntentTransfer}
	c.Write(hs.Encode())
	c.Write(loginStart("Steve"))
	c.Write([]byte("END"))

	got := <-be.got
	if !bytes.HasPrefix(got, proxyV2Sig) {
		t.Fatalf("no PROXY v2 header: %x", got[:16])
	}
	// header: sig(12) ver(1) fam(1) len(2) src(4) dst(4) sport(2) dport(2)
	src := netip.AddrFrom4([4]byte(got[16:20]))
	if src != netip.MustParseAddr("127.0.0.1") {
		t.Errorf("PROXY source %v", src)
	}
	clientPort := binary.BigEndian.Uint16(got[24:26])
	if want := addrOf(c.LocalAddr()).Port(); clientPort != want {
		t.Errorf("PROXY source port %d, want %d", clientPort, want)
	}
	rest := bufio.NewReader(bytes.NewReader(got[28:]))
	fwd, err := ReadHandshake(rest)
	if err != nil {
		t.Fatal(err)
	}
	if fwd.Intent != IntentLogin {
		t.Errorf("transfer intent was not rewritten to login: %d", fwd.Intent)
	}
	if fwd.Host != hs.Host {
		t.Errorf("host changed on the way: %q", fwd.Host)
	}
	tail, _ := io.ReadAll(rest)
	if !bytes.Equal(tail, append(loginStart("Steve"), "END"...)) {
		t.Errorf("bytes after the handshake changed: %q", tail)
	}
	reply := make([]byte, 4)
	io.ReadFull(c, reply)
	if string(reply) != "pong" {
		t.Errorf("reply %q", reply)
	}
	c.Close()
	time.Sleep(100 * time.Millisecond)
	if n := p.Players("s1"); n != 0 {
		t.Errorf("player count after leaving: %d", n)
	}
}

func TestNoProxyHeaderWhenBackendDoesNotExpectIt(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true}}}
	addr, _ := startProxy(t, dir, fakeBans{})
	c := dial(t, addr)
	c.Write(Handshake{Protocol: 765, Host: "a.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Steve"))
	c.Write([]byte("END"))
	if got := <-be.got; bytes.HasPrefix(got, proxyV2Sig) {
		t.Fatal("PROXY header sent to a backend that does not expect it")
	}
}

func TestStatusForUnknownAndSleepingServers(t *testing.T) {
	dir := &fakeDir{targets: map[string]*Target{
		"lobby.example.com": {ServerID: "s1", Name: "Lobby", State: "stopped", Installed: true, Sleep: true},
		"old.example.com":   {ServerID: "s2", Name: "Old", State: "stopped", Installed: true},
		"own.example.com":   {ServerID: "s3", Name: "Own", State: "stopped", Installed: true, OfflineMOTD: "§bBack on Friday"},
	}}
	addr, _ := startProxy(t, dir, fakeBans{})
	for host, want := range map[string]string{
		"nope.example.com":  "No server at",
		"lobby.example.com": "Lobby is sleeping",
		"old.example.com":   "Old is offline",
		"own.example.com":   "Back on Friday",
	} {
		body, pong := status(t, addr, host)
		if !strings.Contains(body, want) {
			t.Errorf("%s: status %s, want %q", host, body, want)
		}
		if !strings.Contains(body, `"protocol":773`) {
			t.Errorf("%s: client protocol not echoed: %s", host, body)
		}
		if !bytes.Equal(pong, []byte{1, 2, 3, 4, 5, 6, 7, 8}) {
			t.Errorf("%s: pong %v", host, pong)
		}
	}
	if len(dir.starts) != 0 {
		t.Fatal("a server list ping started a server")
	}
}

func TestBans(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true},
	}}
	login := func(addr string) string {
		c := dial(t, addr)
		c.Write(Handshake{Protocol: 773, Host: "a.example.com", Port: 25565, Intent: IntentLogin}.Encode())
		c.Write(loginStart("Steve"))
		return readLoginDisconnect(t, c)
	}
	addr, _ := startProxy(t, dir, fakeBans{"127.0.0.1|": "Griefing"})
	if msg := login(addr); !strings.Contains(msg, "banned from this network") || !strings.Contains(msg, "Griefing") {
		t.Errorf("network ban: %q", msg)
	}
	addr, _ = startProxy(t, dir, fakeBans{"127.0.0.1|s1": ""})
	if msg := login(addr); !strings.Contains(msg, "banned from A") {
		t.Errorf("server ban: %q", msg)
	}
}

func TestOfflineServerRefusesLogin(t *testing.T) {
	dir := &fakeDir{targets: map[string]*Target{"a.example.com": {ServerID: "s1", Name: "A", State: "stopped", Installed: true}}}
	addr, _ := startProxy(t, dir, fakeBans{})
	c := dial(t, addr)
	c.Write(Handshake{Protocol: 773, Host: "a.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	if msg := readLoginDisconnect(t, c); msg != "A is offline." {
		t.Errorf("got %q", msg)
	}
	if len(dir.starts) != 0 {
		t.Fatal("started a server that does not sleep")
	}
}

func TestWakeHoldForwardsOnceUp(t *testing.T) {
	be := newBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: "stopped", Installed: true, Sleep: true, WakeMode: "hold"},
	}}
	dir.onStart = func(*Target) {
		time.Sleep(400 * time.Millisecond)
		dir.set("s1", func(t *Target) { t.State = StateRunning })
	}
	addr, _ := startProxy(t, dir, fakeBans{})
	c := dial(t, addr)
	c.Write(Handshake{Protocol: 773, Host: "a.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Alex"))
	c.Write([]byte("END"))
	select {
	case got := <-be.got:
		if !bytes.Contains(got, []byte("Alex")) {
			t.Fatalf("login not forwarded: %q", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("player was not forwarded after the server came up")
	}
	if len(dir.starts) != 1 {
		t.Fatalf("starts: %v", dir.starts)
	}
}

func TestWakeKickAndLimboFallback(t *testing.T) {
	dir := &fakeDir{targets: map[string]*Target{
		"k.example.com": {ServerID: "s1", Name: "K", State: "stopped", Installed: true, Sleep: true, WakeMode: "kick"},
	}}
	addr, _ := startProxy(t, dir, fakeBans{})
	c := dial(t, addr)
	c.Write(Handshake{Protocol: 773, Host: "k.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Alex"))
	if msg := readLoginDisconnect(t, c); !strings.Contains(msg, "starting up") {
		t.Errorf("kick: %q", msg)
	}
	if len(dir.starts) != 1 {
		t.Fatalf("kick mode did not start the server: %v", dir.starts)
	}

	// limbo without Transfer support (pre-1.20.5) falls back to hold
	dir2 := &fakeDir{targets: map[string]*Target{
		"l.example.com": {ServerID: "s2", Name: "L", State: "stopped", Installed: true, Sleep: true, WakeMode: "limbo"},
	}}
	addr2, p2 := startProxy(t, dir2, fakeBans{})
	called := make(chan struct{}, 1)
	p2.Limbo = func(context.Context, net.Conn, *bufio.Reader, Handshake, Target, func() <-chan error, WakeCheck) {
		called <- struct{}{}
	}
	c2 := dial(t, addr2)
	c2.Write(Handshake{Protocol: 765, Host: "l.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	c2.Write(loginStart("Alex"))
	select {
	case <-called:
		t.Fatal("limbo used for a 1.20.4 client")
	case <-time.After(300 * time.Millisecond):
	}
	c3 := dial(t, addr2)
	c3.Write(Handshake{Protocol: 773, Host: "l.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	c3.Write(loginStart("Alex"))
	select {
	case <-called:
	case <-time.After(2 * time.Second):
		t.Fatal("limbo not used for a 1.21.10 client")
	}
}

type fakeAccess struct {
	on, online bool
	names      []string
}

func (a fakeAccess) Whitelist(context.Context) (bool, bool, error) { return a.on, a.online, nil }

func (a fakeAccess) Allowed(_ context.Context, name string, _ [16]byte, _ bool) (bool, error) {
	return slices.Contains(a.names, name), nil
}

func TestWakeNeedsWhitelist(t *testing.T) {
	be := newBackend(t)
	acc := fakeAccess{on: true, online: true, names: []string{"Alex"}}
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: "stopped", Installed: true, Sleep: true, WakeMode: "hold", Access: acc},
	}}
	dir.onStart = func(*Target) { dir.set("s1", func(t *Target) { t.State = StateRunning }) }
	addr, p := startProxy(t, dir, fakeBans{})

	// not on the whitelist: refused, the server stays asleep
	c := dial(t, addr)
	c.Write(Handshake{Protocol: 773, Host: "a.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Mallory"))
	if msg := readLoginDisconnect(t, c); !strings.Contains(msg, "whitelist") {
		t.Errorf("refusal: %q", msg)
	}
	if len(dir.starts) != 0 {
		t.Fatalf("server woken by a player not on the whitelist: %v", dir.starts)
	}

	// on it: woken and forwarded, Login Start passed on once
	c = dial(t, addr)
	c.Write(Handshake{Protocol: 773, Host: "a.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Alex"))
	c.Write([]byte("END"))
	select {
	case got := <-be.got:
		if bytes.Count(got, []byte("Alex")) != 1 {
			t.Fatalf("login not forwarded once: %q", got)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("whitelisted player was not forwarded")
	}

	// limbo on an online-mode server: the limbo verifies the account, the
	// proxy neither refuses nor starts by name
	dir.set("s1", func(t *Target) { t.State = "stopped"; t.WakeMode = "limbo" })
	dir.starts = nil
	got := make(chan WakeCheck, 1)
	p.Limbo = func(_ context.Context, _ net.Conn, br *bufio.Reader, _ Handshake, _ Target, _ func() <-chan error, check WakeCheck) {
		if pkt, err := ReadPacket(br, MaxLoginStart); err != nil || pkt.ID != 0 {
			t.Errorf("limbo did not get Login Start: %v", err)
		}
		got <- check
	}
	c = dial(t, addr)
	c.Write(Handshake{Protocol: 773, Host: "a.example.com", Port: 25565, Intent: IntentLogin}.Encode())
	c.Write(loginStart("Mallory"))
	select {
	case check := <-got:
		if check == nil {
			t.Fatal("limbo got no wake check")
		}
		if ok, _ := check(context.Background(), "Mallory", [16]byte{1}); ok {
			t.Error("check allowed Mallory")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("limbo not used")
	}
	if len(dir.starts) != 0 {
		t.Fatalf("limbo mode started the server before the check: %v", dir.starts)
	}
}

func TestIdleStop(t *testing.T) {
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", State: StateRunning, Sleep: true, IdleMinutes: 30},
		"b.example.com": {ServerID: "s2", Name: "B", State: StateRunning, Sleep: false, IdleMinutes: 30},
		"c.example.com": {ServerID: "s3", Name: "C", State: StateRunning, Sleep: true, IdleMinutes: 30},
	}}
	p := New(dir, fakeBans{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Unix(1_800_000_000, 0)
	p.now = func() time.Time { return now }
	conn := p.playerJoined("s3", LoginStart{Name: "Alex"}, 773) // someone is playing on C

	p.stopIdle() // first sight: idle clock starts
	now = now.Add(29 * time.Minute)
	p.stopIdle()
	if len(dir.stops) != 0 {
		t.Fatalf("stopped too early: %v", dir.stops)
	}
	now = now.Add(2 * time.Minute)
	p.stopIdle()
	if len(dir.stops) != 1 || dir.stops[0] != "s1" {
		t.Fatalf("stops: %v (only the sleeping, empty server should stop)", dir.stops)
	}
	// the last player leaving restarts the clock
	p.playerLeft("s3", conn)
	now = now.Add(29 * time.Minute)
	p.stopIdle()
	if len(dir.stops) != 1 {
		t.Fatalf("C stopped before its idle time: %v", dir.stops)
	}
}

func TestHandshakeParsing(t *testing.T) {
	for name, in := range map[string][]byte{
		"empty":        {},
		"huge length":  {0xff, 0xff, 0xff, 0xff, 0x0f},
		"varint 6 b":   {0x80, 0x80, 0x80, 0x80, 0x80, 0x01},
		"wrong id":     Frame(0x05, nil),
		"bad intent":   Handshake{Protocol: 1, Host: "x", Port: 1, Intent: 9}.Encode(),
		"legacy ping":  {0xFE, 0x01},
		"long host":    Handshake{Protocol: 1, Host: strings.Repeat("a", 400), Port: 1, Intent: 1}.Encode(),
		"short packet": Frame(0x00, []byte{0x01}),
	} {
		if _, err := ReadHandshake(bufio.NewReader(bytes.NewReader(in))); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for in, want := range map[string]string{
		"Play.Example.com.":         "play.example.com",
		"a.example.com\x00FML2\x00": "a.example.com",
		" a.example.com ":           "a.example.com",
	} {
		if got := RouteHost(in); got != want {
			t.Errorf("RouteHost(%q) = %q", in, got)
		}
	}
}

func TestProxyHeaderV6(t *testing.T) {
	h := ProxyHeaderV2(netip.MustParseAddrPort("[2001:db8::1]:5000"), netip.MustParseAddrPort("192.0.2.1:25565"))
	if h[13] != 0x21 || binary.BigEndian.Uint16(h[14:]) != 36 || len(h) != 16+36 {
		t.Fatalf("mixed families should be sent as IPv6: % x", h[:16])
	}
	if got := netip.AddrFrom16([16]byte(h[16:32])); got != netip.MustParseAddr("2001:db8::1") {
		t.Fatalf("source %v", got)
	}
}

func TestStatusMOTD(t *testing.T) {
	cases := []struct {
		t    Target
		want string
	}{
		{Target{Name: "S", OfflineMOTD: "&6Zzz &Ljoin & go"}, "§6Zzz §ljoin & go"},
		{Target{Name: "S", OfflineMOTD: "custom", State: StateStarting}, "§eS is starting…"},
		{Target{Name: "S", Sleep: true}, "§7S is sleeping.\n§aJoin to wake it up."},
	}
	for _, c := range cases {
		if got := statusMOTD(c.t); got != c.want {
			t.Errorf("statusMOTD(%+v) = %q, want %q", c.t, got, c.want)
		}
	}
}

func TestLimitKey(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":             "203.0.113.7",
		"::ffff:203.0.113.7":      "203.0.113.7",
		"2001:db8:1:2:aaaa::1":    "2001:db8:1:2::",
		"2001:db8:1:2:ffff:1:2:3": "2001:db8:1:2::",
		"2001:db8:1:3::1":         "2001:db8:1:3::",
	} {
		if got := limitKey(netip.MustParseAddr(in)).String(); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

// A packet announced as large is read as it arrives: a short body is an error
// and the full one comes back intact.
func TestReadPacketLarge(t *testing.T) {
	body := append([]byte{0x05}, bytes.Repeat([]byte{7}, 100_000)...)
	frame := append(AppendVarInt(nil, int32(len(body))), body...)
	p, err := ReadPacket(bufio.NewReader(bytes.NewReader(frame)), MaxPacket)
	if err != nil || p.ID != 5 || len(p.Data) != 100_000 {
		t.Fatalf("got id %d, %d bytes, %v", p.ID, len(p.Data), err)
	}
	if _, err := ReadPacket(bufio.NewReader(bytes.NewReader(frame[:5000])), MaxPacket); err == nil {
		t.Fatal("a truncated packet was accepted")
	}
}

func TestWakeModeForSoftware(t *testing.T) {
	for _, c := range []struct{ mode, sw, want string }{
		{"limbo", "neoforge", "hold"},
		{"limbo", "forge", "hold"},
		{"kick", "neoforge", "kick"},
		{"limbo", "fabric", "limbo"},
		{"limbo", "paper", "limbo"},
	} {
		if got := WakeModeForSoftware(c.mode, c.sw); got != c.want {
			t.Errorf("%s %s: %s", c.mode, c.sw, got)
		}
	}
}
