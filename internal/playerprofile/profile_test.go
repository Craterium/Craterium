package playerprofile

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/players"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

const (
	steve    = "8667ba71-b85a-4004-af54-457a9734eed7"
	alex     = "ec561538-f3fd-461d-aff5-086b22154bce"
	floodgte = "00000000-0000-0000-0009-01f4e1e5a1b2"
)

type fakeSource struct {
	lists  map[string]*players.Lists
	errs   map[string]error
	slow   map[string]bool
	online map[string][]gameproxy.OnlinePlayer
	reads  atomic.Int32
	active atomic.Int32
	peak   atomic.Int32
}

func (f *fakeSource) Lists(ctx context.Context, v *store.Server) (*players.Lists, error) {
	f.reads.Add(1)
	n := f.active.Add(1)
	defer f.active.Add(-1)
	for {
		p := f.peak.Load()
		if n <= p || f.peak.CompareAndSwap(p, n) {
			break
		}
	}
	time.Sleep(5 * time.Millisecond)
	if f.slow[v.ID] {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if err := f.errs[v.ID]; err != nil {
		return nil, err
	}
	if l := f.lists[v.ID]; l != nil {
		return l, nil
	}
	return &players.Lists{State: serverrt.StateStopped, Supported: true, Apply: "file", Whitelist: []players.Player{}, Ops: []players.Op{}, Bans: []players.Ban{}, Cache: []players.Player{}}, nil
}
func (f *fakeSource) ProxyOnline(id string) []gameproxy.OnlinePlayer { return f.online[id] }
func (f *fakeSource) HasProxy() bool                                 { return true }

func setup(t *testing.T, n int) (*store.Store, []*store.Server) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "db.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	node, err := st.EnsureLocalNode(ctx, "local", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	var out []*store.Server
	for i := range n {
		v := &store.Server{NodeID: node.ID, Name: "S" + string(rune('A'+i)), Runtime: "native", Software: "paper", Kind: "server", MCVersion: "1.21.11", MemoryMB: 1024, Port: 30001 + i}
		if err := st.CreateServer(ctx, v, ""); err != nil {
			t.Fatal(err)
		}
		out = append(out, v)
	}
	return st, out
}

func stopped(wl []players.Player, ops []players.Op, bans []players.Ban, cache []players.Player) *players.Lists {
	l := &players.Lists{State: serverrt.StateStopped, Supported: true, Apply: "file", Whitelist: wl, Ops: ops, Bans: bans, Cache: cache}
	for _, p := range []*[]players.Player{&l.Whitelist, &l.Cache} {
		if *p == nil {
			*p = []players.Player{}
		}
	}
	if l.Ops == nil {
		l.Ops = []players.Op{}
	}
	if l.Bans == nil {
		l.Bans = []players.Ban{}
	}
	return l
}

func TestProfileAcrossServers(t *testing.T) {
	st, vs := setup(t, 3)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	src := &fakeSource{
		lists: map[string]*players.Lists{
			vs[0].ID: stopped([]players.Player{{Name: "Steve", UUID: steve}, {Name: "Alex", UUID: alex}},
				[]players.Op{{Player: players.Player{Name: "Steve", UUID: steve}, Level: 3}}, nil, nil),
			// the old name, by UUID
			vs[1].ID: stopped(nil, nil, []players.Ban{{Player: players.Player{Name: "SteveOld", UUID: steve}, Reason: "TNT", Source: "Alice"}}, nil),
			vs[2].ID: stopped([]players.Player{{Name: "Alex", UUID: alex}}, nil, nil, nil),
		},
		online: map[string][]gameproxy.OnlinePlayer{vs[0].ID: {{Name: "Steve", UUID: steve, Since: now.Add(-time.Minute)}}},
	}
	st.SeeKnownPlayer(ctx, store.KnownPlayer{ServerID: vs[1].ID, Name: "SteveOld", UUID: steve, LastSeen: now.Add(-48 * time.Hour)})
	st.AddPlayerSession(ctx, store.PlayerSession{ServerID: vs[1].ID, Name: "SteveOld", UUID: steve, Start: now.Add(-50 * time.Hour), End: now.Add(-49 * time.Hour)})
	st.AddPlayerSession(ctx, store.PlayerSession{ServerID: vs[1].ID, Name: "SteveOld", UUID: steve, Start: now.Add(-48 * time.Hour), End: now.Add(-47*time.Hour - 30*time.Minute)})
	st.AddPlayerSession(ctx, store.PlayerSession{ServerID: vs[2].ID, Name: "Alex", UUID: alex, Start: now.Add(-time.Hour), End: now})

	b := New(st, src)
	p, err := b.Build(ctx, Input{Query: "steve", Servers: vs, CanManage: func(v *store.Server) bool { return v.ID == vs[0].ID }})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Found || p.Name != "Steve" || p.UUID != steve || p.Edition != "java" {
		t.Fatalf("who: %+v", p)
	}
	if len(p.Servers) != 2 || p.Servers[0].ServerID != vs[0].ID || p.Servers[1].ServerID != vs[1].ID {
		t.Fatalf("servers (online first, Alex's server left out): %+v", p.Servers)
	}
	a, c := p.Servers[0], p.Servers[1]
	if !a.Whitelisted || a.Op == nil || a.Op.Level != 3 || a.OnlineSince == nil || !a.CanManage || a.Name != "Steve" {
		t.Fatalf("first server: %+v", a)
	}
	if c.Ban == nil || c.Ban.Reason != "TNT" || c.Whitelisted || c.Sessions != 2 || c.PlayedSec != 5400 || c.CanManage || c.Name != "SteveOld" {
		t.Fatalf("second server: %+v", c)
	}
	if c.FirstSeen == nil || !c.FirstSeen.Equal(now.Add(-50*time.Hour)) || c.LastSeen == nil || !c.LastSeen.Equal(now.Add(-48*time.Hour)) {
		t.Fatalf("seen: %v %v", c.FirstSeen, c.LastSeen)
	}
	if len(p.Online) != 1 || len(p.Sessions) != 2 || !p.Sessions[0].Start.Equal(now.Add(-48*time.Hour)) {
		t.Fatalf("online %+v sessions %+v", p.Online, p.Sessions)
	}
	// by UUID: the same player
	p2, _ := b.Build(ctx, Input{Query: steve, Servers: vs})
	if !p2.Found || len(p2.Servers) != 2 || p2.Servers[0].CanManage {
		t.Fatalf("by uuid: %+v", p2)
	}
}

// Only the servers handed in are read and matched: a player known only on
// another server is not found, and the answer is the same as for a name
// nobody knows.
func TestProfileVisibleServersOnly(t *testing.T) {
	st, vs := setup(t, 2)
	ctx := context.Background()
	src := &fakeSource{lists: map[string]*players.Lists{
		vs[1].ID: stopped([]players.Player{{Name: "Hidden", UUID: alex}}, nil, nil, nil),
	}}
	st.SeeKnownPlayer(ctx, store.KnownPlayer{ServerID: vs[1].ID, Name: "Hidden", UUID: alex, LastSeen: time.Now()})
	st.AddPlayerSession(ctx, store.PlayerSession{ServerID: vs[1].ID, Name: "Hidden", UUID: alex, Start: time.Now().Add(-time.Hour), End: time.Now()})
	b := New(st, src)
	p, err := b.Build(ctx, Input{Query: "Hidden", Servers: vs[:1]})
	if err != nil {
		t.Fatal(err)
	}
	q, _ := b.Build(ctx, Input{Query: "Nobody", Servers: vs[:1]})
	if p.Found || len(p.Servers) != 0 || len(p.Sessions) != 0 || len(p.UUIDs) != 1 {
		t.Fatalf("hidden player leaked: %+v", p)
	}
	if len(q.UUIDs) != len(p.UUIDs) || q.Found != p.Found {
		t.Fatalf("answers differ: %+v %+v", p, q)
	}
	if n := src.reads.Load(); n != 2 {
		t.Fatalf("read %d servers, want only the visible one (twice)", n)
	}
	// by UUID too
	if p, _ := b.Build(ctx, Input{Query: alex, Servers: vs[:1]}); p.Found || len(p.Names) != 0 {
		t.Fatalf("hidden player by uuid: %+v", p)
	}
}

// A server that fails or hangs is reported; the rest still answers, within
// the bounds.
func TestProfilePartial(t *testing.T) {
	st, vs := setup(t, 12)
	ctx := context.Background()
	src := &fakeSource{
		lists: map[string]*players.Lists{},
		errs:  map[string]error{vs[1].ID: errors.New("The node is offline")},
		slow:  map[string]bool{vs[2].ID: true},
	}
	for _, v := range vs {
		if src.lists[v.ID] == nil && v != vs[1] && v != vs[2] {
			src.lists[v.ID] = stopped([]players.Player{{Name: "Steve", UUID: steve}}, nil, nil, nil)
		}
	}
	// the hanging server has a session: it still shows, with its error
	st.AddPlayerSession(ctx, store.PlayerSession{ServerID: vs[2].ID, Name: "Steve", UUID: steve, Start: time.Now().Add(-time.Hour), End: time.Now()})
	b := New(st, src)
	b.PerServer = 100 * time.Millisecond
	b.Concurrency = 3
	start := time.Now()
	p, err := b.Build(ctx, Input{Query: "Steve", Servers: vs})
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("a hanging server held the profile")
	}
	if src.peak.Load() > 3 {
		t.Fatalf("read %d servers at once", src.peak.Load())
	}
	if len(p.Unreadable) != 2 || p.Unreadable[0].ServerID != vs[1].ID || p.Unreadable[1].Error != "the node did not answer in time" {
		t.Fatalf("unreadable: %+v", p.Unreadable)
	}
	if len(p.Servers) != 11 {
		t.Fatalf("servers: %d", len(p.Servers))
	}
	for _, e := range p.Servers {
		if e.ServerID == vs[2].ID && (e.Error == "" || e.Sessions != 1 || e.Whitelisted) {
			t.Fatalf("hanging server entry: %+v", e)
		}
	}
}

// A Bedrock player through Geyser: the proxy sees the gamertag without
// Floodgate's prefix; a Java player of that name is someone else.
func TestProfileBedrock(t *testing.T) {
	st, vs := setup(t, 1)
	ctx := context.Background()
	src := &fakeSource{
		lists: map[string]*players.Lists{vs[0].ID: stopped([]players.Player{{Name: ".Builder", UUID: floodgte}}, nil, nil, nil)},
		online: map[string][]gameproxy.OnlinePlayer{vs[0].ID: {
			{Name: "Builder", UUID: floodgte, Bedrock: true, Since: time.Now()},
		}},
	}
	st.AddPlayerSession(ctx, store.PlayerSession{ServerID: vs[0].ID, Name: "Builder", UUID: "77777777-7777-4777-8777-777777777777", Start: time.Now().Add(-time.Hour), End: time.Now()})
	p, err := New(st, src).Build(ctx, Input{Query: ".Builder", Servers: vs})
	if err != nil {
		t.Fatal(err)
	}
	if !p.Found || p.Edition != "bedrock" || p.UUID != floodgte || len(p.Online) != 1 {
		t.Fatalf("bedrock: %+v", p)
	}
	if e := p.Servers[0]; !e.Whitelisted || e.Sessions != 0 {
		t.Fatalf("the Java Builder's session counted: %+v", e)
	}
}

// A name no visible server knows: Mojang's answer gives the UUID, which
// finds the player under an old name.
func TestProfileMojang(t *testing.T) {
	st, vs := setup(t, 1)
	ctx := context.Background()
	src := &fakeSource{lists: map[string]*players.Lists{vs[0].ID: stopped([]players.Player{{Name: "OldName", UUID: steve}}, nil, nil, nil)}}
	b := New(st, src)
	calls := 0
	b.Mojang = func(_ context.Context, name string) (string, string, error) {
		calls++
		if name == "NewName" {
			return "NewName", steve, nil
		}
		return "", "", players.ErrUnknownPlayer
	}
	p, err := b.Build(ctx, Input{Query: "NewName", Servers: vs})
	if err != nil || !p.Found || !p.FromMojang || p.UUID != steve || p.Name != "NewName" || !p.Servers[0].Whitelisted {
		t.Fatalf("renamed: %+v %v", p, err)
	}
	p, _ = b.Build(ctx, Input{Query: "Nobody_", Servers: vs})
	if p.Found || p.FromMojang || p.MojangError != "" {
		t.Fatalf("unknown: %+v", p)
	}
	// a known name is not looked up
	calls = 0
	if p, _ = b.Build(ctx, Input{Query: "OldName", Servers: vs}); !p.Found || calls != 0 {
		t.Fatalf("looked up a known name: %d", calls)
	}
	if _, err := b.Build(ctx, Input{Query: "no spaces allowed", Servers: vs}); !errors.Is(err, ErrBadPlayer) {
		t.Fatalf("bad query: %v", err)
	}
}
