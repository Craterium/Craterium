// Package tickwatch serves live tick stats (TPS, milliseconds per tick) of
// running servers and warns when a server keeps falling behind.
//
// Stats come from a console probe (serverrt.Manager.Probe) and are cached
// briefly, so many open pages cause one probe per server at most every
// cacheFor. Lag comes from the "Can't keep up!" lines servers print by
// themselves: they are counted for every running server, whether anyone
// watches or not, and a server that falls behind again and again publishes a
// notify.ServerLagging event.
package tickwatch

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

const (
	// cacheFor is how long one probe answers every page.
	cacheFor = 4 * time.Second
	// probeWait bounds one probe; serverrt gives up after 3 s itself.
	probeWait = 6 * time.Second

	// startGrace: a server catching up while it loads worlds is normal.
	startGrace = 3 * time.Minute
	// A warning when a server fell behind alertCount times within alertWindow,
	// then at most one per alertCooldown.
	alertCount    = 2
	alertWindow   = 10 * time.Minute
	alertCooldown = 30 * time.Minute
	// keepLags bounds the lag events kept per server (they are shown).
	keepLags = 20
)

// Lag is one "Can't keep up!" warning of a server.
type Lag struct {
	At       time.Time `json:"at"`
	BehindMS int       `json:"behind_ms"`
	Ticks    int       `json:"ticks"`
}

// Result is what a page shows.
type Result struct {
	// Supported is false when the server has no command that reports tick
	// times (proxies, Folia, releases before 1.20.3).
	Supported bool `json:"supported"`
	Running   bool `json:"running"`
	// TPS and MSPT are the current values (serverrt.TickStats.Now); valid
	// when Stats is set.
	TPS   float64             `json:"tps"`
	MSPT  float64             `json:"mspt"`
	Stats *serverrt.TickStats `json:"stats,omitempty"`
	At    time.Time           `json:"at"`
	Error string              `json:"error,omitempty"`
	// Lag lists the recent "Can't keep up!" warnings, newest last.
	Lag []Lag `json:"lag"`
	// LagTotal counts them since the panel started.
	LagTotal int64 `json:"lag_total"`
}

type entry struct {
	startedAt time.Time // when the server was last seen to start running
	lags      []Lag
	lagTotal  int64
	alertedAt time.Time

	res      Result
	resAt    time.Time
	inflight chan struct{}
}

// Watch is safe for concurrent use. Set Runtime before Get is called.
type Watch struct {
	Notify *notify.Bus
	// Runtime returns the runtime of a node, or nil.
	Runtime func(nodeID string) nodes.Runtime

	mu      sync.Mutex
	servers map[string]*entry
	now     func() time.Time
}

func New(bus *notify.Bus) *Watch {
	return &Watch{Notify: bus, servers: map[string]*entry{}, now: time.Now}
}

func (w *Watch) entry(id string) *entry {
	e := w.servers[id]
	if e == nil {
		e = &entry{}
		w.servers[id] = e
	}
	return e
}

// State records a server's state change (local or mirrored from an agent).
func (w *Watch) State(serverID string, st serverrt.State) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	e := w.entry(serverID)
	switch st {
	case serverrt.StateRunning:
		e.startedAt = w.now()
		e.lags = nil
	case serverrt.StateUnknown:
		// node away: keep what we know
	default:
		e.res, e.resAt = Result{}, time.Time{}
	}
}

// Line looks at a console line of a server for lag warnings. It must not
// block (it runs with the runtime's locks held).
func (w *Watch) Line(serverID, line string) {
	if w == nil {
		return
	}
	ms, ticks, ok := serverrt.LagLine(line)
	if !ok {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	e := w.entry(serverID)
	e.lagTotal++
	e.lags = append(e.lags, Lag{At: now, BehindMS: ms, Ticks: ticks})
	if len(e.lags) > keepLags {
		e.lags = e.lags[len(e.lags)-keepLags:]
	}
	// a zero startedAt: the server ran before the panel started, so it is not loading
	if !e.startedAt.IsZero() && now.Sub(e.startedAt) < startGrace {
		return
	}
	if !e.alertedAt.IsZero() && now.Sub(e.alertedAt) < alertCooldown {
		return
	}
	n, worst := 0, 0
	for _, l := range e.lags {
		if now.Sub(l.At) <= alertWindow && (e.startedAt.IsZero() || l.At.Sub(e.startedAt) >= startGrace) {
			n++
			worst = max(worst, l.BehindMS)
		}
	}
	if n < alertCount {
		return
	}
	e.alertedAt = now
	w.Notify.Publish(notify.Event{
		Type:     notify.ServerLagging,
		ServerID: serverID,
		Message: fmt.Sprintf("It fell behind %d times in the last %d minutes, up to %.1f s at once. Players notice this as rubber-banding and delays.",
			n, int(alertWindow.Minutes()), float64(worst)/1000),
		At: now,
	})
}

// recentLags returns a copy of the lags of the last hour. w.mu must be held.
func (e *entry) recentLags(now time.Time) []Lag {
	out := []Lag{}
	for _, l := range e.lags {
		if now.Sub(l.At) <= time.Hour {
			out = append(out, l)
		}
	}
	return out
}

// Get returns the server's tick stats, probing it when the cached answer is
// older than cacheFor. Concurrent callers share one probe.
func (w *Watch) Get(ctx context.Context, v *store.Server) Result {
	kind := serverrt.ProbeKindFor(v.Software, v.Kind, v.MCVersion)
	var rt nodes.Runtime
	if w.Runtime != nil {
		rt = w.Runtime(v.NodeID)
	}
	running := false
	if rt != nil {
		st, _ := rt.Status(v.ID)
		running = st == serverrt.StateRunning
	}

	w.mu.Lock()
	e := w.entry(v.ID)
	base := Result{Supported: kind != "", Running: running, LagTotal: e.lagTotal, Lag: e.recentLags(w.now())}
	if kind == "" || !running {
		w.mu.Unlock()
		return base
	}
	for {
		if !e.resAt.IsZero() && w.now().Sub(e.resAt) < cacheFor {
			r := e.res
			r.Running, r.Lag, r.LagTotal = true, base.Lag, base.LagTotal
			w.mu.Unlock()
			return r
		}
		if e.inflight == nil {
			break
		}
		ch := e.inflight
		w.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			base.Error = ctx.Err().Error()
			return base
		}
		w.mu.Lock()
	}
	ch := make(chan struct{})
	e.inflight = ch
	w.mu.Unlock()

	pctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), probeWait)
	st, err := rt.Probe(pctx, v.ID, kind)
	cancel()

	r := base
	r.At = w.now()
	switch {
	case err == nil:
		r.Stats = &st
		r.TPS, r.MSPT, _ = st.Now()
	case errors.Is(err, serverrt.ErrProbeUnsupported):
		r.Supported = false
	case errors.Is(err, serverrt.ErrNotRunning):
		r.Running = false
	default:
		r.Error = err.Error()
	}
	w.mu.Lock()
	e.res, e.resAt, e.inflight = r, w.now(), nil
	w.mu.Unlock()
	close(ch)
	return r
}

// Sample is a fresh probe result for /metrics.
type Sample struct {
	ServerID string
	TPS      float64
	MSPT     float64
}

// Fresh returns the probe results younger than maxAge (servers someone
// watches), and the lag counts of every server seen.
func (w *Watch) Fresh(maxAge time.Duration) (samples []Sample, lagTotal map[string]int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	lagTotal = map[string]int64{}
	for id, e := range w.servers {
		lagTotal[id] = e.lagTotal
		if e.res.Stats != nil && now.Sub(e.resAt) <= maxAge {
			samples = append(samples, Sample{ServerID: id, TPS: e.res.TPS, MSPT: e.res.MSPT})
		}
	}
	return samples, lagTotal
}

// Forget drops a deleted server.
func (w *Watch) Forget(serverID string) {
	w.mu.Lock()
	delete(w.servers, serverID)
	w.mu.Unlock()
}
