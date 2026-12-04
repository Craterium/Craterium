package httpapi

import (
	"context"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
)

func TestMaxPlayersParsers(t *testing.T) {
	props := []struct {
		in   string
		want int
	}{
		{"#c\nmotd=x\nmax-players=42\n", 42},
		{"max-players = 7\r\n", 7},
		{"#max-players=3\nmotd=x\n", 20}, // not set: the server's default
		{"max-players=lots\n", -1},
		{"max-players=-1\n", -1},
	}
	for _, c := range props {
		if got := propertiesMaxPlayers(c.in); got != c.want {
			t.Errorf("properties %q: %d, want %d", c.in, got, c.want)
		}
	}
	if got := velocityMaxPlayers("bind = \"0.0.0.0:25577\"\nshow-max-players = 250\n"); got != 250 {
		t.Errorf("velocity: %d", got)
	}
	if got := velocityMaxPlayers("bind = \"0.0.0.0:25577\"\n"); got != 500 {
		t.Errorf("velocity default: %d", got)
	}
	if got := bungeeMaxPlayers("listeners:\n- query_port: 25577\n  max_players: 60\n"); got != 60 {
		t.Errorf("bungee: %d", got)
	}
}

func TestCheckDNS(t *testing.T) {
	a := func(s string) netip.Addr { return netip.MustParseAddr(s) }
	known := panelAddrs{Known: true, set: map[netip.Addr]bool{a("203.0.113.5"): true, a("2001:db8::5"): true}}
	unknown := panelAddrs{set: map[netip.Addr]bool{a("10.0.0.2"): true}}
	cases := []struct {
		name string
		e    dnsEntry
		p    panelAddrs
		want string
	}{
		{"all match", dnsEntry{ips: []netip.Addr{a("203.0.113.5"), a("2001:db8::5")}}, known, dnsOK},
		{"some match", dnsEntry{ips: []netip.Addr{a("203.0.113.5"), a("198.51.100.1")}}, known, dnsPartial},
		{"elsewhere", dnsEntry{ips: []netip.Addr{a("198.51.100.1")}}, known, dnsOther},
		{"panel ip unknown", dnsEntry{ips: []netip.Addr{a("198.51.100.1")}}, unknown, dnsUnknown},
		{"LAN match", dnsEntry{ips: []netip.Addr{a("10.0.0.2")}}, unknown, dnsOK},
		{"no record", dnsEntry{err: &net.DNSError{Err: "no such host", IsNotFound: true}}, known, dnsUnresolved},
		{"empty", dnsEntry{}, known, dnsUnresolved},
	}
	for _, c := range cases {
		if got := checkDNS(c.e, c.p); got.Status != c.want {
			t.Errorf("%s: %s, want %s", c.name, got.Status, c.want)
		}
	}
	if !isPublicIP(a("203.0.113.5")) || isPublicIP(a("10.1.2.3")) || isPublicIP(a("100.64.1.1")) || isPublicIP(a("fd00::1")) || isPublicIP(a("127.0.0.1")) {
		t.Error("isPublicIP")
	}
}

type fakeResolver map[string][]netip.Addr

func (f fakeResolver) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	if ips, ok := f[host]; ok {
		return append([]netip.Addr(nil), ips...), nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
}

type nopProxy struct{}

func (nopProxy) Invalidate() {}

func TestNetworkAPI(t *testing.T) {
	fp := newFilesPanel(t)
	ctx := context.Background()
	a := netip.MustParseAddr
	fp.srv.netw.resolver = fakeResolver{
		"survival.example.com": {a("203.0.113.5")},
		"lobby.example.com":    {a("198.51.100.1")},
	}
	fp.srv.netw.localIPs = func() []netip.Addr { return []netip.Addr{a("203.0.113.5"), a("10.0.0.2")} }
	fp.srv.SetProxy(nopProxy{}, func(id string) int {
		if id == fp.id {
			return 3
		}
		return 0
	})

	// Survival: hostname and default server; a second server with a name that
	// points elsewhere, a third without a name, a fourth whose name has no record
	if c := fp.admin.do("PATCH", "/api/v1/servers/"+fp.id, map[string]any{"hostname": "survival.example.com", "default_server": true}, nil); c != 200 {
		t.Fatalf("PATCH: %d", c)
	}
	node := ""
	if v, err := fp.st.Server(ctx, fp.id); err == nil {
		node = v.NodeID
	}
	for i, h := range []string{"lobby.example.com", "", "missing.example.com"} {
		v := &store.Server{NodeID: node, Name: []string{"Lobby", "Test", "Missing"}[i], Runtime: "native", Software: "paper", Kind: "server",
			MCVersion: "1.21.10", Build: "1", MemoryMB: 1024, Port: 30002 + i, Hostname: h, InstallState: store.InstallPending}
		if err := fp.st.CreateServer(ctx, v, ""); err != nil {
			t.Fatal(err)
		}
	}

	type route struct {
		Hostname, Address string
		Default           bool
		Server            struct {
			Name       string
			State      string
			Players    int
			MaxPlayers int `json:"max_players"`
		}
		DNS *dnsCheck
	}
	var got struct {
		ProxyEnabled bool `json:"proxy_enabled"`
		Listen       string
		Port         int
		Players      int
		Panel        struct {
			Known    bool
			LocalIPs []string `json:"local_ips"`
		}
		Routes   []route
		Unrouted []struct{ Name string }
	}
	// viewers read it too
	if c := fp.viewer.do("GET", "/api/v1/network", nil, &got); c != 200 {
		t.Fatalf("GET /network: %d", c)
	}
	if !got.ProxyEnabled || got.Port != 25565 || got.Players != 3 || !got.Panel.Known || len(got.Panel.LocalIPs) != 2 {
		t.Errorf("summary: %+v", got)
	}
	if len(got.Routes) != 4 {
		t.Fatalf("routes: %+v", got.Routes)
	}
	want := []struct{ host, addr, server, dns string }{
		{"lobby.example.com", "lobby.example.com", "Lobby", dnsOther},
		{"missing.example.com", "missing.example.com", "Missing", dnsUnresolved},
		{"survival.example.com", "survival.example.com", "Survival", dnsOK},
		{"", "203.0.113.5", "Survival", ""}, // the catch-all route, last
	}
	for i, w := range want {
		r := got.Routes[i]
		if r.Hostname != w.host || r.Address != w.addr || r.Server.Name != w.server {
			t.Errorf("route %d: %+v, want %+v", i, r, w)
		}
		if (r.DNS == nil) != (w.dns == "") || (r.DNS != nil && r.DNS.Status != w.dns) {
			t.Errorf("route %d DNS: %+v, want %q", i, r.DNS, w.dns)
		}
	}
	if s := got.Routes[2].Server; s.Players != 3 || s.MaxPlayers != 20 || s.State != "stopped" || !got.Routes[2].Default {
		t.Errorf("survival: %+v", got.Routes[2])
	}
	if s := got.Routes[0].Server; s.MaxPlayers != -1 { // not installed: no files yet
		t.Errorf("lobby max players: %d", s.MaxPlayers)
	}
	if len(got.Unrouted) != 1 || got.Unrouted[0].Name != "Test" {
		t.Errorf("unrouted: %+v", got.Unrouted)
	}

	// signed out: no
	anon := newClientLike(fp.admin)
	if c := anon.do("GET", "/api/v1/network", nil, nil); c != 401 {
		t.Errorf("anonymous: %d", c)
	}
}

func TestMaxPlayersInServerViews(t *testing.T) {
	fp := newFilesPanel(t)
	base := "/api/v1/servers/" + fp.id
	type sv struct {
		Players    int
		MaxPlayers int `json:"max_players"`
	}
	var list []sv
	if c := fp.viewer.do("GET", "/api/v1/servers", nil, &list); c != 200 || len(list) != 1 || list[0].MaxPlayers != 20 || list[0].Players != -1 {
		t.Fatalf("list: %d %+v", c, list)
	}
	// an edit of server.properties shows at once, not after the cache expired
	var file struct{ SHA256 string }
	fp.admin.do("GET", base+"/files/content?path=server.properties", nil, &file)
	if c := fp.admin.do("PUT", base+"/files/content", map[string]string{"path": "server.properties", "content": "max-players=64\n", "base_sha256": file.SHA256}, nil); c != 200 {
		t.Fatalf("write: %d", c)
	}
	var one sv
	if c := fp.viewer.do("GET", base, nil, &one); c != 200 || one.MaxPlayers != 64 {
		t.Errorf("after edit: %d %+v", c, one)
	}
}

func TestEventsAPI(t *testing.T) {
	fp := newFilesPanel(t)
	ctx := context.Background()
	fp.st.Audit(ctx, "", "server.wake", fp.id, "a player joined")
	fp.st.Audit(ctx, "", "login", "", "secret detail")
	fp.st.Audit(ctx, "", "file.write", fp.id, "server.properties")
	fp.st.Audit(ctx, "", "server.deleted", "gone", "Old world")

	var got struct {
		Events []struct {
			Action     string
			UserName   string `json:"user_name"`
			ServerID   string `json:"server_id"`
			ServerName string `json:"server_name"`
			Detail     string
		}
	}
	if c := fp.viewer.do("GET", "/api/v1/events?limit=10", nil, &got); c != 200 {
		t.Fatalf("GET /events: %d", c)
	}
	byAction := map[string]int{}
	for i, e := range got.Events {
		byAction[e.Action] = i + 1
	}
	if byAction["login"] != 0 || byAction["file.write"] != 0 || byAction["setup.admin_created"] != 0 {
		t.Errorf("events outside the server list: %+v", got.Events)
	}
	w, d := byAction["server.wake"], byAction["server.deleted"]
	if w == 0 || d == 0 {
		t.Fatalf("missing events: %+v", got.Events)
	}
	if e := got.Events[w-1]; e.ServerName != "Survival" || e.Detail != "a player joined" {
		t.Errorf("wake: %+v", e)
	}
	if e := got.Events[d-1]; e.ServerName != "Old world" || e.Detail != "" {
		t.Errorf("deleted: %+v", e)
	}

	// paging: 7 power events in the same second, 3 per page, nothing twice
	for i := range 7 {
		fp.st.Audit(ctx, "", "server.start", fp.id, fmt.Sprint(i))
	}
	type page struct {
		Events []struct {
			Action   string
			ServerID string `json:"server_id"`
		}
		Next string
	}
	seen, cursor, pages := 0, "", 0
	for {
		var p page
		if c := fp.viewer.do("GET", "/api/v1/events?type=power&server="+fp.id+"&limit=3&before="+url.QueryEscape(cursor), nil, &p); c != 200 {
			t.Fatalf("page: %d", c)
		}
		for _, e := range p.Events {
			if e.Action != "server.start" || e.ServerID != fp.id {
				t.Errorf("filtered page has %+v", e)
			}
		}
		seen += len(p.Events)
		pages++
		if p.Next == "" || pages > 5 {
			break
		}
		cursor = p.Next
	}
	if seen != 7 || pages != 3 {
		t.Errorf("paging: %d events in %d pages", seen, pages)
	}
	var other page
	if c := fp.viewer.do("GET", "/api/v1/events?server=gone", nil, &other); c != 200 || len(other.Events) != 1 || other.Events[0].Action != "server.deleted" {
		t.Errorf("server filter: %d %+v", c, other)
	}
	if c := fp.viewer.do("GET", "/api/v1/events?type=logins", nil, nil); c != 422 {
		t.Errorf("bad type: %d", c)
	}
	if c := fp.viewer.do("GET", "/api/v1/events?before=x", nil, nil); c != 422 {
		t.Errorf("bad cursor: %d", c)
	}
}
