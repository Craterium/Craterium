package players

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

func TestValidName(t *testing.T) {
	for _, ok := range []string{"Steve", "abc", "Notch_", "a_b_c_d_e_f_g_h_", "123"} {
		if !ValidName(ok) {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{
		"", "ab", "seventeen_chars_x", "Steve;op Bob", "Steve\nop Bob", "Steve op", "Ste-ve", "Stéve",
		"@a", "@p", "Steve\r", " Steve", "Steve\x00", "../x", "§cRed",
	} {
		if ValidName(bad) {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestCommandsRefuseInjection(t *testing.T) {
	builders := map[string]func(string) (string, error){
		"whitelist add": WhitelistAddCmd, "whitelist remove": WhitelistRemoveCmd,
		"op": OpCmd, "deop": DeopCmd, "pardon": PardonCmd,
	}
	for verb, b := range builders {
		if cmd, err := b("Steve"); err != nil || cmd != verb+" Steve" {
			t.Errorf("%s: %q %v", verb, cmd, err)
		}
		for _, bad := range []string{"Steve\nstop", "Steve stop", "@a", "x"} {
			if cmd, err := b(bad); err == nil {
				t.Errorf("%s accepted %q: %q", verb, bad, cmd)
			}
		}
	}
	if cmd, err := KickCmd("Steve", "  be nice  "); err != nil || cmd != "kick Steve be nice" {
		t.Errorf("kick: %q %v", cmd, err)
	}
	if cmd, err := KickCmd("Steve", ""); err != nil || cmd != "kick Steve" {
		t.Errorf("kick without reason: %q %v", cmd, err)
	}
	for _, r := range []string{"bye\nstop", "bye\rstop", "a\x00b", "line sep", strings.Repeat("x", MaxReason+1)} {
		if cmd, err := BanCmd("Steve", r); err == nil {
			t.Errorf("ban reason %q accepted: %q", r, cmd)
		}
	}
	if cmd, err := BanIPCmd("::ffff:203.0.113.9", "spam"); err != nil || cmd != "ban-ip 203.0.113.9 spam" {
		t.Errorf("ban-ip: %q %v", cmd, err)
	}
	for _, bad := range []string{"Steve", "203.0.113.0/24", "1.2.3.4; stop", "fe80::1%eth0", ""} {
		if cmd, err := BanIPCmd(bad, ""); err == nil {
			t.Errorf("ban-ip accepted %q: %q", bad, cmd)
		}
		if cmd, err := PardonIPCmd(bad); err == nil {
			t.Errorf("pardon-ip accepted %q: %q", bad, cmd)
		}
	}
}

func TestOfflineUUID(t *testing.T) {
	// values from Java 25: UUID.nameUUIDFromBytes("OfflinePlayer:<name>")
	for name, want := range map[string]string{
		"Notch": "b50ad385-829d-3141-a216-7e7d7539ba7f",
		"jeb_":  "a762f560-4fce-3236-812a-b80efff0b62b",
	} {
		if got := OfflineUUID(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
	if NormalizeUUID("069A79F444E94726A5BEFCA90E38AAF5") != "069a79f4-44e9-4726-a5be-fca90e38aaf5" || NormalizeUUID("nope") != "" {
		t.Error("NormalizeUUID")
	}
}

func TestParseList(t *testing.T) {
	cases := []struct {
		line  string
		count int
		names []string
		need  bool
	}{
		{"[12:00:00 INFO]: There are 0 of a max of 20 players online: ", 0, nil, false},
		{"\x1b[0m[12:00:00 INFO]: There are 2 of a max of 20 players online: Alice, Bob_2\x1b[0m", 2, []string{"Alice", "Bob_2"}, false},
		{"[12:00:00] [Server thread/INFO]: There are 1 of a max of 10 players online: [AFK] Carl", 1, []string{"Carl"}, false},
		{"[12:00:00 INFO]: There are 1/20 players online:", 1, nil, true},
	}
	for _, c := range cases {
		r, ok := ParseListLine(c.line)
		if !ok || r.Count != c.count || r.NeedNames != c.need || len(r.Names) != len(c.names) {
			t.Errorf("%q: %+v %v", c.line, r, ok)
			continue
		}
		for i := range c.names {
			if r.Names[i] != c.names[i] {
				t.Errorf("%q: names %v", c.line, r.Names)
			}
		}
	}
	if _, ok := ParseListLine("[12:00:00 INFO]: <Steve> There are 5 of a max of 20 players online: x"); ok {
		// chat is skipped by the caller before parsing; the parser itself may match
		t.Log("chat line matched the parser (the caller drops chat lines)")
	}
	if got := CleanLine("[14:34:19] [Server thread/INFO]: System chat: Banned Grumm: Testing bans"); got != "Banned Grumm: Testing bans" {
		t.Errorf("clean 26.x: %q", got)
	}
	if got := CleanLine("[12:34:56 INFO]: Added Steve to the whitelist"); got != "Added Steve to the whitelist" {
		t.Errorf("clean: %q", got)
	}
}

func TestListFiles(t *testing.T) {
	wl, err := ParseList[WhitelistEntry](``)
	if err != nil || len(wl) != 0 {
		t.Fatal(wl, err)
	}
	wl, changed := AddWhitelist(wl, WhitelistEntry{UUID: "u1", Name: "Steve"})
	if !changed {
		t.Fatal("not added")
	}
	if _, changed := AddWhitelist(wl, WhitelistEntry{UUID: "u2", Name: "steve"}); changed {
		t.Error("duplicate name added")
	}
	out := EncodeList(wl)
	if out != "[\n  {\n    \"uuid\": \"u1\",\n    \"name\": \"Steve\"\n  }\n]\n" {
		t.Errorf("encoded %q", out)
	}
	wl, changed = RemoveWhitelist(wl, "STEVE")
	if !changed || EncodeList(wl) != "[]\n" {
		t.Errorf("remove: %v %q", changed, EncodeList(wl))
	}

	ops := []OpEntry{{UUID: "u1", Name: "Steve", Level: 4}}
	ops, changed = SetOp(ops, OpEntry{UUID: "u1", Name: "Steve", Level: 2, BypassesPlayerLimit: true})
	if !changed || len(ops) != 1 || ops[0].Level != 2 || !ops[0].BypassesPlayerLimit {
		t.Errorf("op update: %+v", ops)
	}

	exp := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	created, e := BanTimes(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC), &exp)
	if created != "2026-12-01 10:00:00 +0000" || e != "2027-01-02 03:04:05 +0000" {
		t.Errorf("ban times %q %q", created, e)
	}
	if got := ParseBanTime(e); got == nil || !got.Equal(exp) {
		t.Errorf("parse %v", got)
	}
	if ParseBanTime("forever") != nil {
		t.Error("forever has a time")
	}
	bans := SetBan(nil, BanEntry{Name: "Steve", Reason: "a"})
	bans = SetBan(bans, BanEntry{Name: "steve", Reason: "b"})
	if len(bans) != 1 || bans[0].Reason != "b" {
		t.Errorf("ban replace: %+v", bans)
	}
	ips := SetIPBan(nil, IPBanEntry{IP: "203.0.113.9"})
	if _, ok := RemoveIPBan(ips, "::ffff:203.0.113.9"); !ok {
		t.Error("mapped address not matched")
	}
	if _, err := ParseList[OpEntry](`{"not":"a list"}`); err == nil {
		t.Error("broken file accepted")
	}
}

// ---- service with a fake node ----

type fakeNode struct {
	root    string
	mu      sync.Mutex
	state   serverrt.State
	canCmd  bool
	cmds    []string
	replies map[string]string // command prefix -> console line
	subs    []chan serverrt.Event
}

func (f *fakeNode) Status(string) (serverrt.State, time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.state, time.Time{}
}
func (f *fakeNode) CanCommand(string) bool { return f.canCmd }
func (f *fakeNode) Held(string) string     { return "" }
func (f *fakeNode) Subscribe(string) (serverrt.Snapshot, <-chan serverrt.Event, func()) {
	c := make(chan serverrt.Event, 16)
	f.mu.Lock()
	f.subs = append(f.subs, c)
	f.mu.Unlock()
	return serverrt.Snapshot{}, c, func() {}
}
func (f *fakeNode) Command(_ string, line string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.state != serverrt.StateRunning {
		return serverrt.ErrNotRunning
	}
	f.cmds = append(f.cmds, line)
	for prefix, reply := range f.replies {
		if strings.HasPrefix(line, prefix) {
			for _, c := range f.subs {
				c <- serverrt.Event{Type: "line", Line: "[12:00:00 INFO]: <Steve> chat is ignored"}
				for _, l := range strings.Split(reply, "\n") {
					c <- serverrt.Event{Type: "line", Line: "\x1b[0m[12:00:00 INFO]: " + l}
				}
			}
		}
	}
	return nil
}
func (f *fakeNode) FileOp(_ context.Context, _ string, op string, params, out any) error {
	root, err := os.OpenRoot(f.root)
	if err != nil {
		return err
	}
	defer root.Close()
	raw, _ := json.Marshal(params)
	res, err := fileops.Do(root, op, raw)
	if err != nil || out == nil {
		return err
	}
	b, _ := json.Marshal(res)
	return json.Unmarshal(b, out)
}

func (f *fakeNode) file(t *testing.T, name string) string {
	t.Helper()
	b, _ := os.ReadFile(filepath.Join(f.root, name))
	return string(b)
}

func newService(t *testing.T, props string) (*Service, *fakeNode, *store.Server, *store.Store) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	node, err := st.EnsureLocalNode(ctx, "local", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	v := &store.Server{NodeID: node.ID, Name: "S", Runtime: "docker", Software: "vanilla", Kind: "server", MCVersion: "26.3", Build: "1", MemoryMB: 1024, Port: 30001, InstallState: store.InstallInstalled}
	if err := st.CreateServer(ctx, v, ""); err != nil {
		t.Fatal(err)
	}
	f := &fakeNode{root: t.TempDir(), state: serverrt.StateStopped, canCmd: true, replies: map[string]string{}}
	os.WriteFile(filepath.Join(f.root, "server.properties"), []byte(props), 0o644)
	s := New(st, func(string) Runtime { return f }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	s.ReplyWait = 100 * time.Millisecond
	return s, f, v, st
}

func TestStoppedEditsFiles(t *testing.T) {
	s, f, v, st := newService(t, "#Minecraft server properties\nonline-mode=false\nwhite-list=false\nenforce-whitelist=false\nop-permission-level=3\n")
	ctx := context.Background()
	apply := func(c Change) Result {
		t.Helper()
		res, err := s.Apply(ctx, v, c)
		if err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
		if res.Via != "file" {
			t.Fatalf("%s via %s", c.Action, res.Via)
		}
		return res
	}
	res := apply(Change{Action: "whitelist.add", Name: "Steve"})
	if res.UUID != OfflineUUID("Steve") {
		t.Errorf("offline uuid %s", res.UUID)
	}
	var wl []WhitelistEntry
	json.Unmarshal([]byte(f.file(t, "whitelist.json")), &wl)
	if len(wl) != 1 || wl[0].Name != "Steve" || wl[0].UUID != OfflineUUID("Steve") {
		t.Errorf("whitelist.json: %s", f.file(t, "whitelist.json"))
	}
	apply(Change{Action: "whitelist.toggle", Enabled: new(true), Enforce: new(true)})
	if p := f.file(t, "server.properties"); !strings.Contains(p, "white-list=true") || !strings.Contains(p, "enforce-whitelist=true") || !strings.HasPrefix(p, "#Minecraft server properties\n") {
		t.Errorf("server.properties: %q", p)
	}
	apply(Change{Action: "op.add", Name: "Alex"}) // default level from op-permission-level
	apply(Change{Action: "op.add", Name: "Herobrine", Level: 2, Bypass: true})
	var ops []OpEntry
	json.Unmarshal([]byte(f.file(t, "ops.json")), &ops)
	if len(ops) != 2 || ops[0].Level != 3 || ops[1].Level != 2 || !ops[1].BypassesPlayerLimit {
		t.Errorf("ops.json: %s", f.file(t, "ops.json"))
	}
	exp := time.Now().Add(48 * time.Hour)
	apply(Change{Action: "ban.add", Name: "Griefer", Reason: "TNT", Expires: &exp})
	apply(Change{Action: "ipban.add", IP: "203.0.113.9"})
	o, err := s.Overview(ctx, v, true)
	if err != nil {
		t.Fatal(err)
	}
	if !o.Properties.Whitelist || !o.Properties.Enforce || o.Properties.OnlineMode || o.UUIDMode != ModeOffline || o.Apply != "file" {
		t.Errorf("overview props %+v mode %s apply %s", o.Properties, o.UUIDMode, o.Apply)
	}
	if len(o.Bans) != 1 || o.Bans[0].Reason != "TNT" || o.Bans[0].Expires == nil || o.Bans[0].LiftedByPanel || o.Bans[0].Source != Source {
		t.Errorf("bans %+v", o.Bans)
	}
	if len(o.IPBans) != 1 || o.IPBans[0].IP != "203.0.113.9" || o.IPBanCount != 1 {
		t.Errorf("ip bans %+v", o.IPBans)
	}
	if hidden, _ := s.Overview(ctx, v, false); hidden.IPBans != nil || hidden.IPBanCount != 1 {
		t.Errorf("viewer sees ip bans: %+v", hidden.IPBans)
	}
	// removals
	apply(Change{Action: "whitelist.remove", Name: "STEVE"})
	apply(Change{Action: "op.remove", Name: "alex"})
	apply(Change{Action: "ban.remove", Name: "griefer"})
	apply(Change{Action: "ipban.remove", IP: "203.0.113.9"})
	if _, err := s.Apply(ctx, v, Change{Action: "ban.remove", Name: "Nobody"}); err == nil {
		t.Error("pardon of someone not banned")
	}
	if _, err := s.Apply(ctx, v, Change{Action: "kick", Name: "Steve"}); err == nil {
		t.Error("kick on a stopped server")
	}
	o, _ = s.Overview(ctx, v, true)
	if len(o.Whitelist) != 0 || len(o.Ops) != 1 || len(o.Bans) != 0 || len(o.IPBans) != 0 {
		t.Errorf("after removals %+v", o)
	}
	if f.cmds != nil {
		t.Errorf("commands sent to a stopped server: %v", f.cmds)
	}
	_ = st
}

func TestStoppedOnlineModeUsesMojang(t *testing.T) {
	s, f, v, _ := newService(t, "online-mode=true\n")
	var calls int
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		switch strings.TrimPrefix(r.URL.Path, "/") {
		case "notch":
			w.Write([]byte(`{"id":"069a79f444e94726a5befca90e38aaf5","name":"Notch"}`))
		case "slow":
			time.Sleep(300 * time.Millisecond)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer api.Close()
	s.Mojang.Base = api.URL + "/"
	s.Mojang.Client = &http.Client{Timeout: 100 * time.Millisecond}
	ctx := context.Background()
	res, err := s.Apply(ctx, v, Change{Action: "whitelist.add", Name: "notch"})
	if err != nil || res.Name != "Notch" || res.UUID != "069a79f4-44e9-4726-a5be-fca90e38aaf5" {
		t.Fatalf("lookup: %+v %v", res, err)
	}
	if !strings.Contains(f.file(t, "whitelist.json"), `"name": "Notch"`) {
		t.Errorf("whitelist.json %s", f.file(t, "whitelist.json"))
	}
	// cached
	s.Apply(ctx, v, Change{Action: "ban.add", Name: "Notch"})
	if calls != 1 {
		t.Errorf("mojang calls %d", calls)
	}
	_, err = s.Apply(ctx, v, Change{Action: "whitelist.add", Name: "nobody_here"})
	if e, ok := err.(*Error); !ok || e.Status != 422 || !strings.Contains(e.Message, "no Minecraft account") {
		t.Errorf("unknown: %v", err)
	}
	_, err = s.Apply(ctx, v, Change{Action: "whitelist.add", Name: "slow"})
	if e, ok := err.(*Error); !ok || e.Status != 502 || !strings.Contains(e.Message, "Start the server") {
		t.Errorf("timeout: %v", err)
	}
}

func TestRunningUsesCommands(t *testing.T) {
	s, f, v, st := newService(t, "online-mode=true\nop-permission-level=4\nenforce-whitelist=false\n")
	f.state = serverrt.StateRunning
	f.replies["whitelist add"] = "Added Steve to the whitelist"
	f.replies["list"] = "There are 2 of a max of 20 players online: Alice, Bob"
	ctx := context.Background()
	res, err := s.Apply(ctx, v, Change{Action: "whitelist.add", Name: "Steve"})
	if err != nil || res.Via != "console" || res.Reply != "Added Steve to the whitelist" {
		t.Fatalf("whitelist add: %+v %v", res, err)
	}
	exp := time.Now().Add(time.Hour)
	steps := []Change{
		{Action: "op.add", Name: "Steve"},
		{Action: "op.remove", Name: "Steve"},
		{Action: "ban.add", Name: "Griefer", Reason: "TNT again", Expires: &exp},
		{Action: "ban.remove", Name: "Other"},
		{Action: "ipban.add", IP: "2001:db8::1", Reason: "bots"},
		{Action: "ipban.remove", IP: "2001:db8::1"},
		{Action: "kick", Name: "Steve", Reason: "AFK"},
		{Action: "whitelist.toggle", Enabled: new(true)},
		{Action: "whitelist.remove", Name: "Steve"},
	}
	for _, c := range steps {
		if _, err := s.Apply(ctx, v, c); err != nil {
			t.Fatalf("%s: %v", c.Action, err)
		}
	}
	want := []string{"whitelist add Steve", "op Steve", "deop Steve", "ban Griefer TNT again", "pardon Other", "ban-ip 2001:db8::1 bots", "pardon-ip 2001:db8::1", "kick Steve AFK", "whitelist on", "whitelist remove Steve"}
	if strings.Join(f.cmds, "|") != strings.Join(want, "|") {
		t.Errorf("commands\n got %q\nwant %q", f.cmds, want)
	}
	// running: no file writes
	if f.file(t, "whitelist.json") != "" || f.file(t, "banned-players.json") != "" {
		t.Error("files written while running")
	}
	// the timed ban is recorded for the panel to lift
	ex, _ := st.BanExpiries(ctx, v.ID)
	if _, ok := ex[[2]string{store.BanKindPlayer, "griefer"}]; !ok || len(ex) != 1 {
		t.Errorf("expiries %v", ex)
	}
	// things a running vanilla server cannot do by command
	for _, c := range []Change{
		{Action: "op.add", Name: "Steve", Level: 2},
		{Action: "op.add", Name: "Steve", Bypass: true},
		{Action: "whitelist.toggle", Enforce: new(true)},
	} {
		if _, err := s.Apply(ctx, v, c); err == nil {
			t.Errorf("%+v accepted while running", c)
		} else if e, ok := err.(*Error); !ok || e.Status != 409 {
			t.Errorf("%+v: %v", c, err)
		}
	}
	// invalid names never reach the console
	n := len(f.cmds)
	for _, c := range []Change{
		{Action: "kick", Name: "Steve\nstop"},
		{Action: "ban.add", Name: "@a"},
		{Action: "ban.add", Name: "Steve", Reason: "x\nstop"},
		{Action: "ipban.add", IP: "1.2.3.4 \nstop"},
		{Action: "op.add", Name: "a b"},
		{Action: "nope", Name: "Steve"},
	} {
		if _, err := s.Apply(ctx, v, c); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
	if len(f.cmds) != n {
		t.Errorf("commands sent for invalid input: %v", f.cmds[n:])
	}

	// console fallback for the online list (proxy off)
	list, err := s.Online(ctx, v)
	if err != nil || list.Source != "console" || len(list.Players) != 2 || list.Players[1].Name != "Bob" || list.Max != 20 {
		t.Fatalf("console list: %+v %v", list, err)
	}
	// reused within ListTTL
	s.Online(ctx, v)
	listed := 0
	for _, c := range f.cmds {
		if c == "list" {
			listed++
		}
	}
	if listed != 1 {
		t.Errorf("list sent %d times", listed)
	}
	f.canCmd = false
	s.lists = map[string]*listCache{}
	if list, _ := s.Online(ctx, v); list.Source != "none" || list.Note == "" {
		t.Errorf("no commands: %+v", list)
	}
}

func TestOnlineFromProxy(t *testing.T) {
	s, f, v, _ := newService(t, "online-mode=false\n")
	f.state = serverrt.StateRunning
	since := time.Now()
	s.SetProxy(func(id string) []gameproxy.OnlinePlayer {
		return []gameproxy.OnlinePlayer{{Name: "Steve", UUID: "8667ba71-b85a-4004-af54-457a9734eed7", Since: since}}
	})
	list, err := s.Online(context.Background(), v)
	if err != nil || list.Source != "proxy" || len(list.Players) != 1 {
		t.Fatalf("%+v %v", list, err)
	}
	// offline mode: the server knows Steve by the OfflinePlayer UUID
	if list.Players[0].UUID != OfflineUUID("Steve") {
		t.Errorf("uuid %s", list.Players[0].UUID)
	}
	if len(f.cmds) != 0 {
		t.Error("list command sent although the proxy knows")
	}
	f.state = serverrt.StateStopped
	if list, _ := s.Online(context.Background(), v); len(list.Players) != 0 {
		t.Error("players listed on a stopped server")
	}
}

func TestProxyServersAreNotSupported(t *testing.T) {
	s, _, v, _ := newService(t, "")
	v.Kind = "proxy"
	o, err := s.Overview(context.Background(), v, true)
	if err != nil || o.Supported {
		t.Errorf("%+v %v", o, err)
	}
	if _, err := s.Apply(context.Background(), v, Change{Action: "whitelist.add", Name: "Steve"}); err == nil {
		t.Error("whitelist on a Velocity server")
	}
}

func TestLiftExpired(t *testing.T) {
	s, f, v, st := newService(t, "online-mode=false\n")
	ctx := context.Background()
	// a running server got a timed ban: the file says forever, the panel lifts it
	f.state = serverrt.StateRunning
	exp := time.Now().Add(time.Hour)
	if _, err := s.Apply(ctx, v, Change{Action: "ban.add", Name: "Griefer", Expires: &exp}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetBanExpiry(ctx, v.ID, store.BanKindPlayer, "Griefer", time.Now().Add(-time.Second), ""); err != nil {
		t.Fatal(err)
	}
	s.LiftExpired(ctx)
	if f.cmds[len(f.cmds)-1] != "pardon griefer" {
		t.Errorf("commands %v", f.cmds)
	}
	if ex, _ := st.BanExpiries(ctx, v.ID); len(ex) != 0 {
		t.Errorf("expiry kept: %v", ex)
	}
	// stopped: the file is edited
	os.WriteFile(filepath.Join(f.root, "banned-ips.json"), []byte(`[{"ip":"203.0.113.9","created":"2026-01-01 00:00:00 +0000","source":"Server","expires":"forever","reason":"x"}]`), 0o644)
	st.SetBanExpiry(ctx, v.ID, store.BanKindIP, "203.0.113.9", time.Now().Add(-time.Second), "")
	f.state = serverrt.StateStopped
	s.LiftExpired(ctx)
	if got := f.file(t, "banned-ips.json"); strings.Contains(got, "203.0.113.9") {
		t.Errorf("ip ban not lifted: %s", got)
	}
	// starting: tried again later
	st.SetBanExpiry(ctx, v.ID, store.BanKindPlayer, "Other", time.Now().Add(-time.Second), "")
	f.state = serverrt.StateStarting
	s.LiftExpired(ctx)
	if ex, _ := st.BanExpiries(ctx, v.ID); len(ex) != 1 {
		t.Errorf("expiry dropped while starting: %v", ex)
	}
}

func TestFace(t *testing.T) {
	skin := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := 8; y < 16; y++ {
		for x := 8; x < 16; x++ {
			skin.Set(x, y, color.NRGBA{200, 150, 100, 255})
		}
	}
	skin.Set(40, 8, color.NRGBA{0, 0, 255, 255}) // hat pixel top-left
	var buf bytes.Buffer
	png.Encode(&buf, skin)
	out, err := Face(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	img, _ := png.Decode(bytes.NewReader(out))
	if img.Bounds().Dx() != 8 {
		t.Fatalf("size %v", img.Bounds())
	}
	if r, g, b, _ := img.At(0, 0).RGBA(); r != 0 || g != 0 || b>>8 != 255 {
		t.Errorf("hat not over face: %v", img.At(0, 0))
	}
	if r, _, _, _ := img.At(1, 1).RGBA(); r>>8 != 200 {
		t.Errorf("face %v", img.At(1, 1))
	}
	// a legacy skin whose hat area is all opaque (Notch's): the hat is ignored
	legacy := image.NewNRGBA(image.Rect(0, 0, 64, 32))
	for y := range 32 {
		for x := range 64 {
			legacy.Set(x, y, color.NRGBA{0, 0, 0, 255})
		}
	}
	for y := 8; y < 16; y++ {
		for x := 8; x < 16; x++ {
			legacy.Set(x, y, color.NRGBA{200, 150, 100, 255})
		}
	}
	buf.Reset()
	png.Encode(&buf, legacy)
	out, _ = Face(buf.Bytes())
	img, _ = png.Decode(bytes.NewReader(out))
	if r, _, _, _ := img.At(0, 0).RGBA(); r>>8 != 200 {
		t.Errorf("opaque legacy hat drawn over the face: %v", img.At(0, 0))
	}
	if _, err := Face([]byte("not png")); err == nil {
		t.Error("garbage accepted")
	}
}

func TestHeadsFetch(t *testing.T) {
	skin := image.NewNRGBA(image.Rect(0, 0, 64, 32))
	var buf bytes.Buffer
	png.Encode(&buf, skin)
	var tex *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/profile/", func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/profile/")
		if id == "00000000000040008000000000000002" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		host := strings.TrimPrefix(tex.URL, "http://")
		if id == "00000000000040008000000000000003" {
			host = "evil.example"
		}
		val := base64.StdEncoding.EncodeToString([]byte(`{"textures":{"SKIN":{"url":"http://` + host + `/texture/abc"}}}`))
		w.Write([]byte(`{"id":"` + id + `","properties":[{"name":"textures","value":"` + val + `"}]}`))
	})
	mux.HandleFunc("/texture/", func(w http.ResponseWriter, r *http.Request) { w.Write(buf.Bytes()) })
	tex = httptest.NewServer(mux)
	defer tex.Close()
	h := NewHeads()
	h.Session = tex.URL + "/profile/"
	h.TextureHosts = []string{strings.TrimPrefix(tex.URL, "http://")}
	ctx := context.Background()
	if out, err := h.Head(ctx, "00000000-0000-4000-8000-000000000001"); err != nil || len(out) == 0 {
		t.Errorf("head: %v", err)
	}
	if _, err := h.Head(ctx, "00000000-0000-4000-8000-000000000002"); err != ErrNoSkin {
		t.Errorf("no profile: %v", err)
	}
	if _, err := h.Head(ctx, "00000000-0000-4000-8000-000000000003"); err == nil {
		t.Error("skin from another host fetched")
	}
	if _, err := h.Head(ctx, OfflineUUID("Steve")); err != ErrNoSkin {
		t.Errorf("offline uuid: %v", err)
	}
}
