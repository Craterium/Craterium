package gameproxy

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Integration tests of the bot protection with fake clients from many
// addresses: each test client first sends "<ip>\n", which the listener below
// turns into the connection's remote address.

type addrListener struct{ net.Listener }

type addrConn struct {
	net.Conn
	r      *bufio.Reader
	remote net.Addr
}

func (c *addrConn) Read(b []byte) (int, error) { return c.r.Read(b) }
func (c *addrConn) RemoteAddr() net.Addr       { return c.remote }

func (l addrListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	r := bufio.NewReader(c)
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	line, err := r.ReadString('\n')
	c.SetReadDeadline(time.Time{})
	if err != nil {
		c.Close()
		return l.Accept()
	}
	a := netip.MustParseAddr(strings.TrimSpace(line))
	return &addrConn{Conn: c, r: r, remote: net.TCPAddrFromAddrPort(netip.AddrPortFrom(a, 50000))}, nil
}

// keepBackend accepts logins and keeps them open until the client leaves.
type keepBackend struct {
	ln     net.Listener
	logins atomic.Int32
}

func newKeepBackend(t *testing.T) *keepBackend {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &keepBackend{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			b.logins.Add(1)
			go func() { io.Copy(io.Discard, c); c.Close() }()
		}
	}()
	t.Cleanup(func() { ln.Close() })
	return b
}

func startGuardedProxy(t *testing.T, dir *fakeDir, setup func(p *Proxy)) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := New(dir, fakeBans{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	setup(p)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go p.Serve(ctx, addrListener{ln})
	return ln.Addr().String()
}

type joinResult struct {
	kicked string // the disconnect message, or "" when forwarded
}

// join logs in as name from ip; a forwarded login stays open until the test ends.
func join(t *testing.T, proxy, ip, host, name string, uuid byte) joinResult {
	t.Helper()
	c, err := net.Dial("tcp", proxy)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.Write([]byte(ip + "\n"))
	c.Write(Handshake{Protocol: 773, Host: host, Port: 25565, Intent: IntentLogin}.Encode())
	b := AppendString(nil, name)
	id := make([]byte, 16)
	id[15] = uuid
	c.Write(Frame(0x00, append(b, id...)))
	c.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	p, err := ReadPacket(bufio.NewReader(c), MaxPacket)
	if err != nil {
		return joinResult{} // nothing came back: forwarded to the backend
	}
	s := &sliceReader{b: p.Data}
	msg, _ := s.string(1 << 15)
	return joinResult{kicked: msg}
}

func ipN(i int) string {
	return netip.AddrFrom4([4]byte{100 + byte(i>>16&0x3f), byte(i >> 8), byte(i), 7}).String()
}

func TestProtectionLoginFlood(t *testing.T) {
	be := newKeepBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true},
		"z.example.com": {ServerID: "s2", Name: "Z", State: "stopped", Installed: true, Sleep: true, WakeMode: "kick"},
	}}
	var mu sync.Mutex
	var switches []ProtectionState
	addr := startGuardedProxy(t, dir, func(p *Proxy) {
		p.Guard.Known = func(name, uuid string) bool {
			return strings.EqualFold(name, "Alex") && uuid == "00000000-0000-0000-0000-000000000001"
		}
		p.Guard.OnChange = func(s ProtectionState) { mu.Lock(); switches = append(switches, s); mu.Unlock() }
	})

	// 150 bots with made-up names from 150 addresses, as fast as possible
	var wg sync.WaitGroup
	var refused, busy atomic.Int32
	for i := range 150 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := join(t, addr, ipN(i), "a.example.com", "bot"+strings.Repeat("x", i%5)+string(rune('a'+i%26)), 9)
			if r.kicked != "" {
				refused.Add(1)
				if strings.Contains(r.kicked, "Too many players") {
					busy.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	if refused.Load() == 0 {
		t.Fatal("a flood of 150 logins went through")
	}
	mu.Lock()
	on := len(switches) > 0 && switches[0].On && switches[0].Auto
	mu.Unlock()
	if !on {
		t.Fatalf("under attack mode did not switch on automatically (refused %d, busy %d)", refused.Load(), busy.Load())
	}

	// now: a new bot is refused with the "known players" message
	if r := join(t, addr, ipN(1000), "a.example.com", "freshbot", 9); !strings.Contains(r.kicked, "only lets in known players") {
		t.Fatalf("unknown player under attack: %q", r.kicked)
	}
	// the known player gets in (own buckets, known name and UUID)
	before := be.logins.Load()
	if r := join(t, addr, ipN(2000), "a.example.com", "Alex", 1); r.kicked != "" {
		t.Fatalf("known player refused: %q", r.kicked)
	}
	waitFor(t, func() bool { return be.logins.Load() == before+1 })
	// the known name with another UUID (an offline-mode copy) is not known
	if r := join(t, addr, ipN(2001), "a.example.com", "Alex", 2); r.kicked == "" {
		t.Fatal("known name with a different UUID let in")
	}
	// a refused login never wakes a sleeping server
	if r := join(t, addr, ipN(3000), "z.example.com", "sleeper", 9); !strings.Contains(r.kicked, "known players") {
		t.Fatalf("sleeping server: %q", r.kicked)
	}
	dir.mu.Lock()
	starts := len(dir.starts)
	dir.mu.Unlock()
	if starts != 0 {
		t.Fatal("a refused login woke a server")
	}
}

func waitFor(t *testing.T, f func() bool) {
	t.Helper()
	for range 100 {
		if f() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("timed out")
}

// A restart: 50 players who played before rejoin within a few seconds, a
// few of them from one address (a household or a LAN party). Nobody is
// refused and the mode stays off.
func TestProtectionRestartBurst(t *testing.T) {
	be := newKeepBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true},
	}}
	var switched atomic.Bool
	addr := startGuardedProxy(t, dir, func(p *Proxy) {
		p.Guard.Known = func(name, uuid string) bool { return strings.HasPrefix(name, "player") }
		p.Guard.OnChange = func(ProtectionState) { switched.Store(true) }
	})
	var wg sync.WaitGroup
	var refused atomic.Int32
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ip := ipN(i)
			if i < 8 {
				ip = "198.51.100.40" // eight behind one address
			}
			if r := join(t, addr, ip, "a.example.com", "player"+string(rune('a'+i%26))+string(rune('a'+i/26)), byte(i)); r.kicked != "" {
				refused.Add(1)
				t.Errorf("player %d refused: %q", i, r.kicked)
			}
		}()
	}
	wg.Wait()
	waitFor(t, func() bool { return be.logins.Load() == 50 })
	if switched.Load() || refused.Load() > 0 {
		t.Fatal("a restart burst tripped the protection")
	}
}

// A player is recorded as known once they stayed connected; one who leaves
// at once is not, and counts as suspicious.
func TestProtectionSeenAfterStaying(t *testing.T) {
	be := newKeepBackend(t)
	dir := &fakeDir{targets: map[string]*Target{
		"a.example.com": {ServerID: "s1", Name: "A", Addr: be.ln.Addr().String(), State: StateRunning, Installed: true},
	}}
	seen := make(chan string, 4)
	addr := startGuardedProxy(t, dir, func(p *Proxy) {
		p.knownAfter = 150 * time.Millisecond
		p.Guard.Known = func(string, string) bool { return false }
		p.Guard.Seen = func(id string, who LoginStart) { seen <- id + "/" + who.Name }
	})
	if r := join(t, addr, ipN(1), "a.example.com", "Newbie", 3); r.kicked != "" {
		t.Fatalf("a new player on a normal server: %q", r.kicked)
	}
	select {
	case s := <-seen:
		if s != "s1/Newbie" {
			t.Fatal(s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("not recorded after staying")
	}

	p := New(dir, fakeBans{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	p.Guard.Seen = func(id string, who LoginStart) { seen <- id }
	done := p.watchSession("s1", LoginStart{Name: "Quick"})
	done()
	select {
	case s := <-seen:
		t.Fatalf("recorded a player who left at once: %s", s)
	case <-time.After(50 * time.Millisecond):
	}
	if n := p.Guard.Stats().Suspicious; n != 1 {
		t.Fatalf("a short session is suspicious: %d", n)
	}
}

// A session is handed to OnSession when it ends, but only once it lasted as
// long as a known player's.
func TestSessionReported(t *testing.T) {
	dir := &fakeDir{targets: map[string]*Target{}}
	p := New(dir, fakeBans{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Unix(1_700_000_000, 0)
	p.now = func() time.Time { return now }
	type got struct {
		id         string
		who        LoginStart
		start, end time.Time
	}
	var out []got
	p.OnSession = func(id string, who LoginStart, start, end time.Time) { out = append(out, got{id, who, start, end}) }

	done := p.watchSession("s1", LoginStart{Name: "Quick"})
	now = now.Add(p.knownAfter - time.Second)
	done()
	if len(out) != 0 {
		t.Fatalf("a short stay was reported: %+v", out)
	}
	start := now
	done = p.watchSession("s1", LoginStart{Name: "Stayer", UUID: "u", Bedrock: true})
	now = now.Add(time.Hour)
	done()
	if len(out) != 1 || out[0].id != "s1" || out[0].who.Name != "Stayer" || !out[0].who.Bedrock || !out[0].start.Equal(start) || out[0].end.Sub(out[0].start) != time.Hour {
		t.Fatalf("session: %+v", out)
	}
}
