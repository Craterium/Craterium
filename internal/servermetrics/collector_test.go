package servermetrics

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// fakeRuntime answers Status only.
type fakeRuntime struct {
	nodes.Runtime
	states map[string]serverrt.State
}

func (f fakeRuntime) Status(id string) (serverrt.State, time.Time) {
	if s, ok := f.states[id]; ok {
		return s, time.Time{}
	}
	return serverrt.StateStopped, time.Time{}
}

func TestTick(t *testing.T) {
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	local, _ := st.EnsureLocalNode(ctx, "local", []byte("x"))
	remote, _ := st.CreateNode(ctx, "far", []byte("y"))
	port := 30000
	mk := func(node, name string) string {
		port++
		v := &store.Server{NodeID: node, Name: name, Runtime: "native", Software: "vanilla", Kind: "server", MCVersion: "1.21.10", MemoryMB: 1024, Port: port}
		if err := st.CreateServer(ctx, v, ""); err != nil {
			t.Fatal(err)
		}
		return v.ID
	}
	aLocal, aStopped, aRemote, aOldAgent := mk(local.ID, "a"), mk(local.ID, "b"), mk(remote.ID, "c"), mk(remote.ID, "d")

	localRT := fakeRuntime{states: map[string]serverrt.State{aLocal: serverrt.StateRunning}}
	remoteRT := fakeRuntime{states: map[string]serverrt.State{aRemote: serverrt.StateRunning, aOldAgent: serverrt.StateStarting}}
	reg := nodes.NewRegistry(local.ID, localRT, func(id string) nodes.Runtime {
		if id == remote.ID {
			return remoteRT
		}
		return nil
	})
	usage := func(nodeID, id string) (serverrt.Usage, bool) {
		if nodeID == remote.ID && id == aRemote {
			return serverrt.Usage{ID: id, CPU: 120, MemUsed: 900 << 20, MemLimit: 1500 << 20}, true
		}
		return serverrt.Usage{}, false
	}
	players := func(id string) int {
		if id == aLocal {
			return 4
		}
		return 0
	}
	c := New(st, reg, nil, usage, players, slog.New(slog.NewTextHandler(io.Discard, nil)))
	now := time.Unix(time.Now().Unix(), 0)
	c.Tick(ctx, now)

	if _, ok := c.Latest(aStopped); ok {
		t.Error("a stopped server has a sample")
	}
	l, ok := c.Latest(aLocal)
	// no local runtime given: players only
	if !ok || l.CPU != nil || l.Players == nil || *l.Players != 4 {
		t.Fatalf("local: %+v", l)
	}
	r, ok := c.Latest(aRemote)
	if !ok || *r.CPU != 120 || *r.MemUsed != 900<<20 || *r.MemLimit != 1500<<20 || *r.Players != 0 {
		t.Fatalf("remote: %+v", r)
	}
	if o, ok := c.Latest(aOldAgent); !ok || o.CPU != nil || o.MemUsed != nil || o.Players == nil {
		t.Fatalf("old agent: %+v", o)
	}

	for id, want := range map[string]int{aLocal: 1, aStopped: 0, aRemote: 1, aOldAgent: 1} {
		pts, err := st.ServerMetrics(ctx, id, store.ResRaw, now.Add(-time.Minute), 10)
		if err != nil || len(pts) != want {
			t.Errorf("%s: %d points, %v", id, len(pts), err)
		}
	}

	// the server stops: it drops out of the live samples
	delete(localRT.states, aLocal)
	c.Tick(ctx, now.Add(Every))
	if _, ok := c.Latest(aLocal); ok {
		t.Error("stopped server still live")
	}
}
