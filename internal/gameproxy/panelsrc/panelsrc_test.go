package panelsrc

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"path/filepath"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy/limbo"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

func TestSource(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := store.OpenSQLite(ctx, filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	node, err := st.EnsureLocalNode(ctx, "local", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	rt := serverrt.New(st, nil, log, filepath.Join(dir, "servers"), nil, nil)
	mk := func(name, host string, port int) *store.Server {
		v := &store.Server{NodeID: node.ID, Name: name, Runtime: "native", Software: "paper", Kind: "server",
			MCVersion: "1.21.11", Build: "1", MemoryMB: 1024, Port: port, Hostname: host, InstallState: store.InstallInstalled}
		if err := st.CreateServer(ctx, v, ""); err != nil {
			t.Fatal(err)
		}
		return v
	}
	a := mk("A", "a.example.com", 30001)
	b := mk("B", "", 30002)

	key := []byte("ban key")
	src := New(st, nodes.NewRegistry(node.ID, nodes.NewLocal(rt), nil), key, log)
	src.DataDir = "/data"

	tg, ok := src.Lookup("a.example.com")
	if !ok || tg.ServerID != a.ID || tg.Dial == nil || tg.State != "stopped" || tg.WakeMode != store.WakeLimbo || tg.IdleMinutes != 30 || !tg.Installed {
		t.Fatalf("lookup: %v %+v", ok, tg)
	}
	if _, ok := src.Lookup("b.example.com"); ok {
		t.Fatal("server without hostname routed")
	}
	// a default server catches IPs and unknown names; a hostname still wins
	if err := st.SetSettings(ctx, map[string]string{store.SettingDefaultServer: b.ID}); err != nil {
		t.Fatal(err)
	}
	src.Invalidate()
	if tg, ok := src.Lookup("203.0.113.7"); !ok || tg.ServerID != b.ID {
		t.Fatalf("default server: %v %+v", ok, tg)
	}
	if tg, ok := src.Lookup("a.example.com"); !ok || tg.ServerID != a.ID {
		t.Fatalf("hostname after default: %+v", tg)
	}
	st.SetSettings(ctx, map[string]string{store.SettingDefaultServer: ""})
	src.Invalidate()
	if _, ok := src.Lookup("203.0.113.7"); ok {
		t.Fatal("routed without a default server")
	}
	if len(src.Targets()) != 2 {
		t.Fatalf("targets: %+v", src.Targets())
	}

	// changes show up after Invalidate, without waiting for the cache
	if err := st.UpdateServerSleep(ctx, a.ID, true, store.WakeKick, 5, "zzz", true, true); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour)
	for _, ban := range []*store.IPBan{
		{CIDR: "203.0.113.0/24", Reason: "range"},
		{CIDR: "198.51.100.9/32", ServerID: b.ID, Reason: "only B"},
		{CIDR: "192.0.2.1/32", Reason: "expired", ExpiresAt: &past},
		{IPHash: HashIP(key, netip.MustParseAddr("2001:db8::1")), Reason: "player"},
	} {
		if err := st.CreateIPBan(ctx, ban); err != nil {
			t.Fatal(err)
		}
	}
	src.Invalidate()
	if tg, _ := src.Get(a.ID); !tg.Sleep || tg.WakeMode != store.WakeKick || tg.IdleMinutes != 5 || tg.OfflineMOTD != "zzz" {
		t.Errorf("after invalidate: %+v", tg)
	}
	if tg, _ := src.Get(a.ID); tg.LimboWorld != "void" || tg.LimboStructure != "" {
		t.Errorf("limbo world %q %q", tg.LimboWorld, tg.LimboStructure)
	}
	if err := st.SetLimboWorld(ctx, a.ID, limbo.WorldCustom); err != nil {
		t.Fatal(err)
	}
	src.Invalidate()
	if tg, _ := src.Get(a.ID); tg.LimboWorld != "custom" || tg.LimboStructure != limbo.StructurePath("/data", a.ID) {
		t.Errorf("custom limbo world %q %q", tg.LimboWorld, tg.LimboStructure)
	}

	cases := []struct {
		ip, server, reason string
		banned             bool
	}{
		{"203.0.113.50", "", "range", true},
		{"::ffff:203.0.113.50", "", "range", true}, // mapped form of the same IP
		{"203.0.114.1", "", "", false},
		{"198.51.100.9", b.ID, "only B", true},
		{"198.51.100.9", a.ID, "", false},
		{"198.51.100.9", "", "", false},
		{"192.0.2.1", "", "", false}, // expired
		{"2001:db8::1", "", "player", true},
		{"2001:db8::2", "", "", false},
	}
	for _, c := range cases {
		reason, banned := src.Banned(netip.MustParseAddr(c.ip), c.server)
		if banned != c.banned || reason != c.reason {
			t.Errorf("Banned(%s, %q) = %q %v, want %q %v", c.ip, c.server, reason, banned, c.reason, c.banned)
		}
	}
}

func TestParseCIDR(t *testing.T) {
	for in, want := range map[string]string{
		"203.0.113.7":        "203.0.113.7/32",
		" 203.0.113.77/24 ":  "203.0.113.0/24",
		"::ffff:203.0.113.7": "203.0.113.7/32",
		"2001:db8::1":        "2001:db8::1/128",
		"2001:db8::1234/32":  "2001:db8::/32",
	} {
		p, err := ParseCIDR(in)
		if err != nil || p.String() != want {
			t.Errorf("ParseCIDR(%q) = %v %v, want %s", in, p, err, want)
		}
	}
	for _, in := range []string{"", "nope", "1.2.3.4/33", "::ffff:1.2.3.0/120"} {
		if _, err := ParseCIDR(in); err == nil {
			t.Errorf("ParseCIDR(%q) accepted", in)
		}
	}
}
