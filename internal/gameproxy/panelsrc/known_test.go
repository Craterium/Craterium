package panelsrc

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/store"
)

func knownStore(t *testing.T) (*store.Store, []string) {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	node, err := st.EnsureLocalNode(ctx, "local", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for i, name := range []string{"Survival", "Creative"} {
		v := &store.Server{NodeID: node.ID, Name: name, Runtime: "native", Software: "paper", Kind: "server",
			MCVersion: "1.21.11", Build: "1", MemoryMB: 1024, Port: 30001 + i, InstallState: store.InstallInstalled}
		if err := st.CreateServer(ctx, v, ""); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, v.ID)
	}
	return st, ids
}

func waitUntil(t *testing.T, f func() bool) {
	t.Helper()
	for range 200 {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func TestKnownPlayers(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st, ids := knownStore(t)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	k, err := NewKnownPlayers(ctx, st, log)
	if err != nil {
		t.Fatal(err)
	}
	const alex = "0f4c7d2a-0000-4000-8000-000000000001"
	if k.Known("Alex", alex) {
		t.Fatal("known before joining")
	}
	k.Seen(ids[0], gameproxy.LoginStart{Name: "Alex", UUID: alex})
	k.Seen(ids[1], gameproxy.LoginStart{Name: "OldClient"}) // before 1.19.1: no UUID
	k.Seen(ids[0], gameproxy.LoginStart{Name: "Steve", UUID: "00000000-0000-0000-0009-01f4e1e5a1b2", Bedrock: true})
	// known at once (memory), on any server, name in any case, same UUID only
	if !k.Known("alex", "0F4C7D2A-0000-4000-8000-000000000001") || k.Known("Alex", "") || k.Known("Alex", "0f4c7d2a-0000-4000-8000-000000000002") {
		t.Fatal("name and UUID matching")
	}
	if !k.Known("oldclient", "") || k.Known("OldClient", alex) {
		t.Fatal("old clients match without a UUID only")
	}
	waitUntil(t, func() bool { rows, _ := st.KnownPlayers(ctx); return len(rows) == 3 })

	// a fresh cache (panel restart) reads them back
	k2, err := NewKnownPlayers(ctx, st, log)
	if err != nil {
		t.Fatal(err)
	}
	if !k2.Known("Alex", alex) || !k2.Known("Steve", "00000000-0000-0000-0009-01f4e1e5a1b2") || k2.Count() != 3 {
		t.Fatalf("after reload: %d", k2.Count())
	}
	rows, _ := st.KnownPlayers(ctx)
	for _, r := range rows {
		if r.Name == "Steve" && (!r.Bedrock || r.ServerID != ids[0]) {
			t.Fatalf("row: %+v", r)
		}
	}

	// an erase (player data tool) removes the rows; both caches notice
	n, err := st.DeleteKnownPlayers(ctx, []string{"ALEX"}, nil)
	if err != nil || n != 1 {
		t.Fatalf("delete: %d %v", n, err)
	}
	waitUntil(t, func() bool { return !k.Known("Alex", alex) && !k2.Known("Alex", alex) })
	if !k.Known("oldclient", "") {
		t.Fatal("others stay")
	}

	// retention: not seen for long → gone
	old := store.KnownPlayer{ServerID: ids[1], Name: "Gone", UUID: "11111111-1111-4111-8111-111111111111", LastSeen: time.Now().Add(-200 * 24 * time.Hour)}
	if err := st.SeeKnownPlayer(ctx, old); err != nil {
		t.Fatal(err)
	}
	if n, err := st.PurgeKnownPlayers(ctx, time.Now().Add(-180*24*time.Hour)); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	// a deleted server takes its rows along
	if err := st.DeleteServer(ctx, ids[1]); err != nil {
		t.Fatal(err)
	}
	rows, _ = st.KnownPlayers(ctx)
	if len(rows) != 1 || rows[0].Name != "Steve" {
		t.Fatalf("left: %+v", rows)
	}
}

func TestProtectionSettings(t *testing.T) {
	ctx := context.Background()
	st, ids := knownStore(t)
	c, err := LoadProtection(ctx, st)
	if err != nil || c.Logins != gameproxy.DefaultProtection.Logins || c.Servers == nil {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	c.AutoThreshold = 99
	c.Servers[ids[0]] = gameproxy.ServerAttackNever
	if err := SaveProtection(ctx, st, c); err != nil {
		t.Fatal(err)
	}
	bad := c
	bad.QuietMinutes = 0
	if SaveProtection(ctx, st, bad) == nil {
		t.Fatal("invalid saved")
	}
	got, _ := LoadProtection(ctx, st)
	if got.AutoThreshold != 99 || got.Servers[ids[0]] != gameproxy.ServerAttackNever {
		t.Fatalf("loaded: %+v", got)
	}
	// a fields missing from an older saved value keep their default
	st.SetSettings(ctx, map[string]string{SettingProtection: `{"auto_threshold": 7}`})
	got, _ = LoadProtection(ctx, st)
	if got.AutoThreshold != 7 || got.QuietMinutes != gameproxy.DefaultProtection.QuietMinutes {
		t.Fatalf("partial: %+v", got)
	}

	// only a mode switched on by hand survives a restart
	if _, ok := LoadProtectionState(ctx, st); ok {
		t.Fatal("state without one saved")
	}
	SaveProtectionState(ctx, st, gameproxy.ProtectionState{On: true, By: "admin", Reason: "by hand"})
	if s, ok := LoadProtectionState(ctx, st); !ok || s.By != "admin" {
		t.Fatalf("manual: %+v %v", s, ok)
	}
	SaveProtectionState(ctx, st, gameproxy.ProtectionState{On: true, Auto: true})
	if _, ok := LoadProtectionState(ctx, st); ok {
		t.Fatal("automatic mode kept")
	}
}
