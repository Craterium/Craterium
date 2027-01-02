package serverrt

import (
	"context"
	"sort"
	"time"
)

// autostartWait is how long Autostart waits for one server to come up before it
// starts the next. Starting many servers at once makes each start slower (they
// all load worlds and JIT-compile at the same time) and spikes memory.
var autostartWait = 90 * time.Second

// Autostart starts the servers flagged to start with the panel, one after the
// other: proxies first, then by name. Servers that are already running (they
// kept running through a panel restart and were reconnected) are left alone.
// Call it after Restore; it returns when all are started or ctx ends.
func (m *Manager) Autostart(ctx context.Context, servers []*Server) {
	for _, s := range autostartOrder(servers) {
		if ctx.Err() != nil {
			return
		}
		if st, _ := m.Status(s.ID); st != StateStopped && st != StateCrashed {
			continue
		}
		i := m.inst(s.ID)
		if s.Runtime == "docker" && m.DockerPending() {
			// the caller runs Autostart again once Docker is there
			i.note("Waiting for Docker, which does not answer yet. The server starts once it does (autostart is on).")
			continue
		}
		i.note("Starting with the panel (autostart is on).")
		if err := m.Start(s); err != nil {
			i.note("\x1b[31mAutostart failed:\x1b[0m %v", err)
			m.log.Warn("autostart failed", "server", s.ID, "err", err)
			continue
		}
		m.waitStarted(ctx, s.ID, autostartWait)
	}
}

// autostartOrder returns the installed servers flagged for autostart, proxies
// first (backends behind a user's Velocity register with it), then by name.
func autostartOrder(servers []*Server) []*Server {
	var todo []*Server
	for _, s := range servers {
		if s.Autostart && s.InstallState == InstallInstalled {
			todo = append(todo, s)
		}
	}
	sort.SliceStable(todo, func(a, b int) bool {
		if pa, pb := todo[a].Kind == "proxy", todo[b].Kind == "proxy"; pa != pb {
			return pa
		}
		return todo[a].Name < todo[b].Name
	})
	return todo
}

// waitStarted blocks while the server is starting, at most d.
func (m *Manager) waitStarted(ctx context.Context, id string, d time.Duration) {
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if st, _ := m.Status(id); st != StateStarting {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(250 * time.Millisecond):
		}
	}
}
