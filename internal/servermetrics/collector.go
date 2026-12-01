// Package servermetrics samples every running server every 10 seconds (CPU,
// memory, players), stores the samples with rollups and keeps the latest
// sample of each server for the live view.
//
// CPU and memory come from the server's node: the local node's runtime is
// measured in-process (serverrt.Manager.SampleUsage), remote nodes report the
// same numbers with their metrics (nodeapi.Metrics.Servers). Players come from
// the panel's proxy, which routes every player of every node.
package servermetrics

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

const (
	// Every is the sampling interval: the raw resolution.
	Every       = 10 * time.Second
	rollupEvery = time.Minute
	// rollupOverlap: each rollup recomputes the buckets this far back
	rollupOverlap = 5 * time.Minute
	purgeEvery    = time.Hour
)

// Collector samples servers and stores the samples.
type Collector struct {
	st  *store.Store
	reg *nodes.Registry
	log *slog.Logger

	local *serverrt.Manager // the local node's runtime; nil without one
	// remote returns what a node's agent last reported for a server
	remote func(nodeID, serverID string) (serverrt.Usage, bool)
	// players returns a server's player count, -1 when unknown (proxy off)
	players func(serverID string) int

	mu     sync.RWMutex
	latest map[string]store.ServerSample
}

// New makes a collector. local may be nil (no local node); remote and
// players may be nil too.
func New(st *store.Store, reg *nodes.Registry, local *serverrt.Manager,
	remote func(nodeID, serverID string) (serverrt.Usage, bool), players func(string) int, log *slog.Logger) *Collector {
	return &Collector{st: st, reg: reg, log: log, local: local, remote: remote, players: players,
		latest: map[string]store.ServerSample{}}
}

// Latest returns the newest sample of a running server.
func (c *Collector) Latest(serverID string) (store.ServerSample, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	s, ok := c.latest[serverID]
	return s, ok
}

// Run samples until ctx ends.
func (c *Collector) Run(ctx context.Context) {
	t := time.NewTicker(Every)
	defer t.Stop()
	// catch up on what was sampled before a restart but not rolled up
	lastRollup, lastPurge := time.Now().Add(-2*time.Hour), time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			c.Tick(ctx, now)
			if now.Sub(lastRollup) >= rollupEvery {
				since := now.Add(-rollupOverlap)
				if lastRollup.Before(since) {
					since = lastRollup
				}
				if err := c.st.RollupServerMetrics(ctx, since); err != nil && ctx.Err() == nil {
					c.log.Warn("roll up server metrics", "err", err)
				} else {
					lastRollup = now
				}
			}
			if now.Sub(lastPurge) >= purgeEvery {
				if err := c.st.PurgeServerMetrics(ctx, now); err != nil && ctx.Err() == nil {
					c.log.Warn("purge server metrics", "err", err)
				}
				lastPurge = now
			}
		}
	}
}

// Tick takes one sample of every running server and stores them together.
func (c *Collector) Tick(ctx context.Context, now time.Time) {
	servers, err := c.st.Servers(ctx)
	if err != nil {
		if ctx.Err() == nil {
			c.log.Warn("server metrics: list servers", "err", err)
		}
		return
	}
	var local map[string]serverrt.Usage
	if c.local != nil {
		list := c.local.SampleUsage(ctx)
		local = make(map[string]serverrt.Usage, len(list))
		for _, u := range list {
			local[u.ID] = u
		}
	}
	at := now.Unix()
	samples := []store.ServerSample{}
	for _, v := range servers {
		rt := c.reg.For(v.NodeID)
		if rt == nil {
			continue
		}
		switch st, _ := rt.Status(v.ID); st {
		case serverrt.StateStarting, serverrt.StateRunning, serverrt.StateStopping:
		default:
			continue
		}
		s := store.ServerSample{ServerID: v.ID, At: at}
		var u serverrt.Usage
		ok := false
		if c.reg.IsLocal(v.NodeID) {
			u, ok = local[v.ID]
		} else if c.remote != nil {
			u, ok = c.remote(v.NodeID, v.ID)
		}
		if ok {
			cpu, used := u.CPU, int64(u.MemUsed)
			s.CPU, s.MemUsed = &cpu, &used
			if u.MemLimit > 0 {
				lim := int64(u.MemLimit)
				s.MemLimit = &lim
			}
		}
		if c.players != nil {
			if n := c.players(v.ID); n >= 0 {
				p := int64(n)
				s.Players = &p
			}
		}
		samples = append(samples, s)
	}

	latest := make(map[string]store.ServerSample, len(samples))
	for _, s := range samples {
		latest[s.ServerID] = s
	}
	c.mu.Lock()
	c.latest = latest
	c.mu.Unlock()

	if err := c.st.AddServerSamples(ctx, samples); err != nil && ctx.Err() == nil {
		c.log.Warn("store server metrics", "err", err)
	}
}
