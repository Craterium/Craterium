package tickwatch

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

const lagLine = "[12:00:00 WARN]: Can't keep up! Is the server overloaded? Running 2500ms or 50 ticks behind"

type clock struct{ t time.Time }

func (c *clock) now() time.Time      { return c.t }
func (c *clock) add(d time.Duration) { c.t = c.t.Add(d) }
func newWatch(bus *notify.Bus) (*Watch, *clock) {
	c := &clock{t: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)}
	w := New(bus)
	w.now = c.now
	return w, c
}

func drain(b *notify.Bus) []notify.Event {
	var out []notify.Event
	for {
		select {
		case ev := <-b.Events():
			out = append(out, ev)
		default:
			return out
		}
	}
}

func TestLagAlert(t *testing.T) {
	bus := notify.NewBus(16)
	w, c := newWatch(bus)
	w.State("s1", serverrt.StateRunning)

	// while loading worlds: counted, no alert
	w.Line("s1", lagLine)
	w.Line("s1", lagLine)
	if evs := drain(bus); len(evs) != 0 {
		t.Fatalf("alert during start grace: %+v", evs)
	}
	c.add(startGrace + time.Second)
	w.Line("s1", "[12:00:00 INFO]: <Steve> Can't keep up! Is the server overloaded? lol")
	w.Line("s1", lagLine) // one after the grace: not enough
	if evs := drain(bus); len(evs) != 0 {
		t.Fatalf("alert after one lag: %+v", evs)
	}
	c.add(30 * time.Second)
	w.Line("s1", lagLine)
	evs := drain(bus)
	if len(evs) != 1 || evs[0].Type != notify.ServerLagging || evs[0].ServerID != "s1" {
		t.Fatalf("events %+v", evs)
	}
	// cooldown
	c.add(time.Minute)
	w.Line("s1", lagLine)
	w.Line("s1", lagLine)
	if evs := drain(bus); len(evs) != 0 {
		t.Fatalf("alert in cooldown: %+v", evs)
	}
	c.add(alertCooldown)
	w.Line("s1", lagLine)
	w.Line("s1", lagLine)
	if evs := drain(bus); len(evs) != 1 {
		t.Fatalf("after cooldown: %+v", evs)
	}
	_, lags := w.Fresh(time.Minute)
	if lags["s1"] != 8 {
		t.Errorf("lag total %d", lags["s1"])
	}

	// lags far apart do not add up
	w2, c2 := newWatch(bus)
	w2.Line("s2", lagLine) // server ran before the panel started: no grace
	c2.add(alertWindow + time.Second)
	w2.Line("s2", lagLine)
	if evs := drain(bus); len(evs) != 0 {
		t.Fatalf("spread out lags alerted: %+v", evs)
	}
	w2.Line("s2", lagLine)
	if evs := drain(bus); len(evs) != 1 {
		t.Fatalf("no alert without a start: %+v", evs)
	}
}

// fakeRT answers Status and Probe; everything else panics (nil embedded interface).
type fakeRT struct {
	nodes.Runtime
	state  serverrt.State
	calls  atomic.Int32
	gate   chan struct{}
	answer serverrt.TickStats
	err    error
}

func (f *fakeRT) Status(string) (serverrt.State, time.Time) { return f.state, time.Time{} }
func (f *fakeRT) Probe(ctx context.Context, id, kind string) (serverrt.TickStats, error) {
	f.calls.Add(1)
	if f.gate != nil {
		<-f.gate
	}
	return f.answer, f.err
}

func TestGetCachesAndShares(t *testing.T) {
	w, c := newWatch(nil)
	rt := &fakeRT{state: serverrt.StateRunning, gate: make(chan struct{}),
		answer: serverrt.TickStats{Kind: serverrt.ProbePaper, TPS: []serverrt.TPSWindow{{Window: "5s", TPS: 19.5}}, MSPT: []serverrt.MSPTWindow{{Window: "5s", Avg: 12}}}}
	w.Runtime = func(string) nodes.Runtime { return rt }
	v := &store.Server{ID: "s1", Software: "paper", Kind: "server", MCVersion: "1.21.4"}

	var wg sync.WaitGroup
	res := make([]Result, 5)
	for i := range res {
		wg.Add(1)
		go func() { defer wg.Done(); res[i] = w.Get(context.Background(), v) }()
	}
	time.Sleep(50 * time.Millisecond)
	close(rt.gate)
	wg.Wait()
	if n := rt.calls.Load(); n != 1 {
		t.Errorf("%d probes for concurrent pages", n)
	}
	for _, r := range res {
		if !r.Supported || !r.Running || r.TPS != 19.5 || r.MSPT != 12 {
			t.Errorf("result %+v", r)
		}
	}
	w.Get(context.Background(), v)
	if rt.calls.Load() != 1 {
		t.Error("cache not used")
	}
	c.add(cacheFor + time.Millisecond)
	w.Get(context.Background(), v)
	if rt.calls.Load() != 2 {
		t.Error("stale cache used")
	}
	if s, _ := w.Fresh(time.Minute); len(s) != 1 || s[0].TPS != 19.5 {
		t.Errorf("fresh %+v", s)
	}

	// stopped servers and proxies are not probed
	w.State("s1", serverrt.StateStopped)
	rt.state = serverrt.StateStopped
	if r := w.Get(context.Background(), v); r.Running || r.Stats != nil {
		t.Errorf("stopped %+v", r)
	}
	rt.state = serverrt.StateRunning
	if r := w.Get(context.Background(), &store.Server{ID: "p", Software: "velocity", Kind: "proxy"}); r.Supported {
		t.Errorf("proxy %+v", r)
	}
	if rt.calls.Load() != 2 {
		t.Errorf("probed %d times", rt.calls.Load())
	}

	// an error is reported and cached too
	rt.err = serverrt.ErrNoAnswer
	c.add(time.Minute)
	if r := w.Get(context.Background(), v); r.Error == "" || r.Stats != nil {
		t.Errorf("error %+v", r)
	}
}
