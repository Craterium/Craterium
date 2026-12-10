package gameproxy

import (
	"context"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time          { return c.t }
func (c *clock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newClockGuard() (*Guard, *clock) {
	c := &clock{t: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	g := NewGuard()
	g.now = c.now
	return g, c
}

func addr(s string) netip.Addr { return netip.MustParseAddr(s) }

func TestBucketRefill(t *testing.T) {
	l := Limit{Burst: 10, PerMinute: 60} // one a second
	var b bucket
	t0 := time.Unix(1000, 0)
	if got := b.level(l, t0); got != 10 {
		t.Fatalf("a new bucket is full: %v", got)
	}
	b.tokens = 0
	if got := b.level(l, t0.Add(2500*time.Millisecond)); got != 2.5 {
		t.Fatalf("2.5 s refill one a second: %v", got)
	}
	if got := b.level(l, t0.Add(time.Hour)); got != 10 {
		t.Fatalf("capped at the burst: %v", got)
	}
	// time going backwards (clock change) never adds tokens
	b.tokens = 1
	if got := b.level(l, t0); got != 1 {
		t.Fatalf("backwards: %v", got)
	}
}

// A restart where 50 players rejoin within 20 s, all at once from many
// addresses, never hits the default limits.
func TestDefaultsLetARestartBurstThrough(t *testing.T) {
	g, c := newClockGuard()
	for i := range 50 {
		a := netip.AddrFrom4([4]byte{198, 51, byte(i / 10), byte(i)}) // several share a /24
		if r := g.AllowLogin("s1", a, false); r != "" {
			t.Fatalf("player %d refused: %s", i, r)
		}
		c.advance(400 * time.Millisecond)
	}
	// and all of them again at the same instant (a second restart)
	for i := range 50 {
		if r := g.AllowLogin("s1", netip.AddrFrom4([4]byte{203, 0, 113, byte(i)}), true); r != "" {
			t.Fatalf("burst player %d refused: %s", i, r)
		}
	}
	// a LAN party of 10 behind one public address rejoining together
	for i := range 10 {
		if r := g.AllowLogin("s1", addr("192.0.2.77"), false); r != "" {
			t.Fatalf("shared address, player %d refused: %s", i, r)
		}
	}
	if g.State().On {
		t.Fatal("a restart switched under attack mode on")
	}
}

func TestLoginLimits(t *testing.T) {
	g, c := newClockGuard()
	cfg := DefaultProtection
	cfg.Logins = Limit{Burst: 1000, PerMinute: 60000}
	cfg.ServerLogins = Limit{Burst: 5, PerMinute: 60}
	cfg.AddressLogins = Limit{Burst: 3, PerMinute: 6}
	cfg.SubnetLogins = Limit{Burst: 4, PerMinute: 6}
	cfg.Auto = false
	if err := g.SetConfig(cfg); err != nil {
		t.Fatal(err)
	}
	// one address: 3, then refused
	for range 3 {
		if r := g.AllowLogin("s1", addr("203.0.113.1"), false); r != "" {
			t.Fatal(r)
		}
	}
	if r := g.AllowLogin("s1", addr("203.0.113.1"), false); r != RefusedRateAddress {
		t.Fatalf("4th from one address: %q", r)
	}
	// the /24 has one left
	if r := g.AllowLogin("s1", addr("203.0.113.2"), false); r != "" {
		t.Fatal(r)
	}
	if r := g.AllowLogin("s1", addr("203.0.113.3"), false); r != RefusedRateSubnet {
		t.Fatalf("5th from the /24: %q", r)
	}
	// the server took 4 so far (refused logins take nothing)
	if r := g.AllowLogin("s1", addr("198.51.100.1"), false); r != "" {
		t.Fatal(r)
	}
	if r := g.AllowLogin("s1", addr("198.51.100.2"), false); r != RefusedRateServer {
		t.Fatalf("6th to s1: %q", r)
	}
	if r := g.AllowLogin("s2", addr("198.51.100.2"), false); r != "" {
		t.Fatalf("another server is not limited by s1: %q", r)
	}
	// IPv6: one /64 is one address
	for i := range 3 {
		a := netip.AddrFrom16([16]byte{0x20, 0x01, 0x0d, 0xb8, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, byte(i + 1)})
		if r := g.AllowLogin("s3", a, false); r != "" {
			t.Fatal(r)
		}
	}
	if r := g.AllowLogin("s3", addr("2001:db8:1::ffff"), false); r != RefusedRateAddress {
		t.Fatalf("4th from the /64: %q", r)
	}
	// local and private addresses (tunnels, LAN) have no per-address limit
	for range 20 {
		if r := g.AllowLogin("s4", addr("127.0.0.1"), false); r != "" && r != RefusedRateServer {
			t.Fatalf("loopback: %q", r)
		}
	}
	// refills: 6 a minute = one every 10 s
	c.advance(10 * time.Second)
	if r := g.AllowLogin("s5", addr("203.0.113.1"), false); r != "" {
		t.Fatalf("after 10 s: %q", r)
	}
	if r := g.AllowLogin("s5", addr("203.0.113.1"), false); r != RefusedRateAddress {
		t.Fatalf("only one refilled: %q", r)
	}
	st := g.Stats()
	if st.Refused[RefusedRateAddress] != 3 || st.Refused[RefusedRateSubnet] != 1 || st.Refused[RefusedRateServer] != 1+15 {
		t.Fatalf("counts: %v", st.Refused)
	}
	if tot := g.RefusedTotals(); tot[RefusedRateAddress] != 3 {
		t.Fatalf("totals: %v", tot)
	}
	// an hour later the counts are gone, the totals stay
	c.advance(time.Hour)
	if n := g.Stats().Refused[RefusedRateAddress]; n != 0 {
		t.Fatalf("after an hour: %d", n)
	}
	if tot := g.RefusedTotals(); tot[RefusedRateAddress] != 3 {
		t.Fatalf("totals after an hour: %v", tot)
	}
}

func TestNetworkLimitAndOff(t *testing.T) {
	g, _ := newClockGuard()
	cfg := DefaultProtection
	cfg.Logins = Limit{Burst: 5, PerMinute: 60}
	cfg.Auto = false
	g.SetConfig(cfg)
	for i := range 5 {
		if r := g.AllowLogin("", netip.AddrFrom4([4]byte{198, 18, byte(i), 1}), false); r != "" {
			t.Fatal(r)
		}
	}
	if r := g.AllowLogin("", addr("198.19.0.1"), false); r != RefusedRateNetwork {
		t.Fatalf("network: %q", r)
	}
	if RefusalMessage(RefusedRateNetwork) != MsgBusy || RefusalMessage(RefusedRateSubnet) != MsgAddressBusy || RefusalMessage(RefusedUnknown) != MsgKnownOnly {
		t.Fatal("messages")
	}
	cfg.Logins = Limit{} // off
	g.SetConfig(cfg)
	if r := g.AllowLogin("", addr("198.19.0.1"), false); r != "" {
		t.Fatalf("limit off: %q", r)
	}
}

func TestPingLimit(t *testing.T) {
	g, c := newClockGuard()
	cfg := DefaultProtection
	cfg.AddressPings = Limit{Burst: 2, PerMinute: 60}
	g.SetConfig(cfg)
	a := addr("203.0.113.9")
	if !g.AllowPing(a) || !g.AllowPing(a) || g.AllowPing(a) {
		t.Fatal("two pings, then none")
	}
	if !g.AllowPing(addr("203.0.113.10")) || !g.AllowPing(addr("::1")) {
		t.Fatal("other addresses")
	}
	c.advance(time.Second)
	if !g.AllowPing(a) {
		t.Fatal("refilled")
	}
	st := g.Stats()
	if st.Refused[RefusedPings] != 1 || g.State().On {
		t.Fatalf("pings are counted but are not suspicious logins: %v %v", st.Refused, g.State())
	}
}

func TestConfigValidate(t *testing.T) {
	ok := DefaultProtection
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, f := range map[string]func(c *ProtectionConfig){
		"negative burst":    func(c *ProtectionConfig) { c.Logins.Burst = -1 },
		"on without rate":   func(c *ProtectionConfig) { c.AddressLogins = Limit{Burst: 3} },
		"threshold 0":       func(c *ProtectionConfig) { c.AutoThreshold = 0 },
		"window too long":   func(c *ProtectionConfig) { c.AutoSeconds = 301 },
		"quiet 0":           func(c *ProtectionConfig) { c.QuietMinutes = 0 },
		"bad override":      func(c *ProtectionConfig) { c.Servers = map[string]string{"s1": "sometimes"} },
		"names below zero":  func(c *ProtectionConfig) { c.NamesPerAddress = -1 },
		"huge rate":         func(c *ProtectionConfig) { c.Pings.PerMinute = MaxLimitPerMin + 1 },
		"window too short":  func(c *ProtectionConfig) { c.AutoSeconds = 1 },
		"threshold too big": func(c *ProtectionConfig) { c.AutoThreshold = 1 << 30 },
	} {
		c := DefaultProtection
		c.Servers = nil
		f(&c)
		if c.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	c := DefaultProtection
	c.Servers = map[string]string{"a": "", "b": ServerAttackNever}
	if err := c.Validate(); err != nil || len(c.Servers) != 1 {
		t.Fatalf("empty override dropped: %v %v", err, c.Servers)
	}
}

type events struct {
	mu  sync.Mutex
	got []ProtectionState
}

func (e *events) add(s ProtectionState) {
	e.mu.Lock()
	e.got = append(e.got, s)
	e.mu.Unlock()
}

func (e *events) list() []ProtectionState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]ProtectionState(nil), e.got...)
}

func TestAutoModeSwitching(t *testing.T) {
	g, c := newClockGuard()
	known := map[string]bool{"alex": true}
	g.Known = func(name, uuid string) bool { return known[strings.ToLower(name)] }
	var ev events
	g.OnChange = ev.add
	cfg := DefaultProtection
	cfg.AutoThreshold, cfg.AutoSeconds, cfg.QuietMinutes = 10, 30, 5
	cfg.NamesPerAddress = 0
	cfg.AllowWhitelisted = false
	g.SetConfig(cfg)

	// known players never count
	for range 50 {
		if v := check(g, "s1", LoginStart{Name: "Alex"}, addr("203.0.113.1")); !v.Known || v.Refused != "" {
			t.Fatalf("known: %+v", v)
		}
	}
	// 9 unknown players spread over more than the window: no switch
	for i := range 9 {
		check(g, "s1", LoginStart{Name: "new" + string(rune('a'+i))}, netip.AddrFrom4([4]byte{198, 51, 100, byte(i)}))
		c.advance(4 * time.Second)
	}
	check(g, "s1", LoginStart{Name: "late"}, addr("198.51.100.200"))
	if g.State().On {
		t.Fatalf("switched on below the threshold within the window (%d)", g.Stats().Suspicious)
	}
	// 10 within the window: on
	for i := range 10 {
		check(g, "s1", LoginStart{Name: "bot" + string(rune('a'+i))}, netip.AddrFrom4([4]byte{192, 0, 2, byte(i)}))
	}
	st := g.State()
	if !st.On || !st.Auto || st.Reason == "" {
		t.Fatalf("not on: %+v", st)
	}
	if e := ev.list(); len(e) != 1 || !e[0].On {
		t.Fatalf("events: %+v", e)
	}
	// unknown players are refused now, known ones get in
	if v := check(g, "s1", LoginStart{Name: "Newbie"}, addr("198.51.100.77")); v.Refused != RefusedUnknown {
		t.Fatalf("unknown under attack: %+v", v)
	}
	if v := check(g, "s1", LoginStart{Name: "ALEX"}, addr("198.51.100.77")); v.Refused != "" {
		t.Fatalf("known under attack: %+v", v)
	}
	// still attacked 4 minutes later: the quiet period starts over
	c.advance(4 * time.Minute)
	for i := range 10 {
		check(g, "s1", LoginStart{Name: "bot2" + string(rune('a'+i))}, netip.AddrFrom4([4]byte{192, 0, 2, byte(i)}))
	}
	c.advance(4 * time.Minute)
	g.Tick()
	if !g.State().On {
		t.Fatal("switched off within the quiet period")
	}
	c.advance(90 * time.Second)
	g.Tick()
	st = g.State()
	if st.On || !st.Auto {
		t.Fatalf("not off after the quiet period: %+v", st)
	}
	if e := ev.list(); len(e) != 2 || e[1].On {
		t.Fatalf("events: %+v", e)
	}
}

func TestManualModeAndOverrides(t *testing.T) {
	g, c := newClockGuard()
	g.Known = func(name, uuid string) bool { return false }
	var ev events
	g.OnChange = ev.add
	cfg := DefaultProtection
	cfg.AllowWhitelisted = false
	cfg.NamesPerAddress = 0
	cfg.Servers = map[string]string{"lobby": ServerAttackNever, "vault": ServerAttackAlways}
	g.SetConfig(cfg)

	if v := check(g, "vault", LoginStart{Name: "x"}, addr("203.0.113.1")); v.Refused != RefusedUnknown {
		t.Fatalf("always: %+v", v)
	}
	if v := check(g, "s1", LoginStart{Name: "x"}, addr("203.0.113.1")); v.Refused != "" {
		t.Fatalf("normal: %+v", v)
	}
	st := g.SetUnderAttack(true, "admin", "Switched on by admin.")
	if !st.On || st.Auto || st.By != "admin" {
		t.Fatalf("manual: %+v", st)
	}
	if v := check(g, "s1", LoginStart{Name: "y"}, addr("203.0.113.1")); v.Refused != RefusedUnknown {
		t.Fatalf("manual on: %+v", v)
	}
	if v := check(g, "lobby", LoginStart{Name: "y"}, addr("203.0.113.1")); v.Refused != "" {
		t.Fatalf("never: %+v", v)
	}
	if !g.Restricted("s1") || g.Restricted("lobby") || !g.Restricted("vault") {
		t.Fatal("Restricted")
	}
	// a manual mode never switches off by itself
	c.advance(24 * time.Hour)
	g.Tick()
	if !g.State().On {
		t.Fatal("manual mode switched off by itself")
	}
	g.SetUnderAttack(false, "admin", "Switched off by admin.")
	if g.State().On || g.Restricted("s1") || !g.Restricted("vault") {
		t.Fatal("off")
	}
	// switching off twice tells nobody twice
	g.SetUnderAttack(false, "admin", "again")
	if e := ev.list(); len(e) != 2 {
		t.Fatalf("events: %+v", e)
	}
	// turning automatic switching off ends an automatic mode
	cfg.AutoThreshold = 1
	g.SetConfig(cfg)
	check(g, "s1", LoginStart{Name: "z"}, addr("203.0.113.1"))
	if st := g.State(); !st.On || !st.Auto {
		t.Fatalf("auto: %+v", st)
	}
	cfg.Auto = false
	g.SetConfig(cfg)
	if g.State().On {
		t.Fatal("still on with automatic switching off")
	}
}

func TestNamesPerAddress(t *testing.T) {
	g, c := newClockGuard()
	g.Known = func(name, uuid string) bool { return name == "Known" }
	cfg := DefaultProtection
	cfg.NamesPerAddress = 3
	cfg.Auto = false
	g.SetConfig(cfg)
	a := addr("203.0.113.50")
	for _, n := range []string{"a", "b", "c", "A", "b"} { // case and repeats do not count twice
		if v := check(g, "s1", LoginStart{Name: n}, a); v.Refused != "" {
			t.Fatalf("%s: %+v", n, v)
		}
	}
	if v := check(g, "s1", LoginStart{Name: "d"}, a); v.Refused != RefusedNames {
		t.Fatalf("4th name: %+v", v)
	}
	if v := check(g, "s1", LoginStart{Name: "Known"}, a); v.Refused != "" {
		t.Fatalf("known players do not count: %+v", v)
	}
	if v := check(g, "s1", LoginStart{Name: "d"}, addr("10.0.0.5")); v.Refused != "" {
		t.Fatalf("private addresses are not limited: %+v", v)
	}
	if v := check(g, "s1", LoginStart{Name: "e"}, addr("203.0.113.51")); v.Refused != "" {
		t.Fatalf("another address: %+v", v)
	}
	c.advance(NamesWindow + time.Second)
	if v := check(g, "s1", LoginStart{Name: "d"}, a); v.Refused != "" {
		t.Fatalf("after the window: %+v", v)
	}
}

type countingAccess struct {
	mu    sync.Mutex
	calls int
	names map[string]bool
}

func (f *countingAccess) Whitelist(ctx context.Context) (bool, bool, error) { return true, true, nil }
func (f *countingAccess) Allowed(ctx context.Context, name string, uuid [16]byte, bedrock bool) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.names[strings.ToLower(name)], nil
}

func TestWhitelistedUnderAttack(t *testing.T) {
	g, _ := newClockGuard()
	g.Known = func(name, uuid string) bool { return false }
	g.SetUnderAttack(true, "admin", "")
	acc := &countingAccess{names: map[string]bool{"wl": true}}
	tg := Target{ServerID: "s1", Access: acc}
	v := check(g, "s1", LoginStart{Name: "WL"}, addr("203.0.113.1"))
	if !v.NeedWhitelist || v.Refused != "" {
		t.Fatalf("verdict: %+v", v)
	}
	if !g.Whitelisted(context.Background(), tg, LoginStart{Name: "WL"}, false) {
		t.Fatal("whitelisted player refused")
	}
	if !g.Whitelisted(context.Background(), tg, LoginStart{Name: "wl"}, false) || acc.calls != 1 {
		t.Fatalf("a yes is cached: %d calls", acc.calls)
	}
	if g.Whitelisted(context.Background(), tg, LoginStart{Name: "other"}, false) {
		t.Fatal("not whitelisted, let in")
	}
	if n := g.Stats().Refused[RefusedUnknown]; n != 1 {
		t.Fatalf("refusals: %d", n)
	}
	if g.Whitelisted(context.Background(), Target{ServerID: "s2"}, LoginStart{Name: "wl"}, false) {
		t.Fatal("no access: refused")
	}
	// all slots busy: refused without reading
	for range cap(g.wlSlots) {
		g.wlSlots <- struct{}{}
	}
	if g.Whitelisted(context.Background(), tg, LoginStart{Name: "new"}, false) {
		t.Fatal("busy: let in")
	}
}

// Known == nil: nobody counts as unknown, so nothing switches on and under
// attack mode lets everyone in (no source of known players).
func TestNoKnownSource(t *testing.T) {
	g, _ := newClockGuard()
	g.SetUnderAttack(true, "", "")
	if v := check(g, "s1", LoginStart{Name: "x"}, addr("203.0.113.1")); v.Refused != "" || !v.Known {
		t.Fatalf("%+v", v)
	}
}

func TestTrackingIsBounded(t *testing.T) {
	g, c := newClockGuard()
	for i := range maxTracked + 50 {
		a := netip.AddrFrom4([4]byte{byte(1 + i>>16), byte(i >> 8), byte(i), 1})
		g.AllowPing(a)
	}
	if len(g.buckets) > maxTracked+1 {
		t.Fatalf("%d buckets", len(g.buckets))
	}
	c.advance(time.Minute)
	g.Tick()
	if len(g.buckets) > 2 {
		t.Fatalf("full buckets not swept: %d", len(g.buckets))
	}
}

// check is what the proxy does after the rate limits.
func check(g *Guard, serverID string, who LoginStart, a netip.Addr) Verdict {
	return g.CheckPlayer(serverID, who, a, g.IsKnown(who))
}

// Known players have their own network and server buckets: a flood of
// unknown names does not use up their logins.
func TestKnownPlayersHaveTheirOwnBuckets(t *testing.T) {
	g, _ := newClockGuard()
	cfg := DefaultProtection
	cfg.ServerLogins = Limit{Burst: 5, PerMinute: 60}
	g.SetConfig(cfg)
	for i := range 5 {
		if r := g.AllowLogin("s1", netip.AddrFrom4([4]byte{198, 18, byte(i), 1}), false); r != "" {
			t.Fatal(r)
		}
	}
	if r := g.AllowLogin("s1", addr("198.19.0.1"), false); r != RefusedRateServer {
		t.Fatalf("unknown: %q", r)
	}
	if r := g.AllowLogin("s1", addr("198.19.0.2"), true); r != "" {
		t.Fatalf("known: %q", r)
	}
}
