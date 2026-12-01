package agentlink

import (
	"sync"
	"time"

	"github.com/Craterium/Craterium/pkg/serverrt"
)

// usageFresh is how long a server's usage from an agent counts as current.
// Agents report every few seconds.
const usageFresh = 45 * time.Second

// usageCache keeps the latest usage of each remote server, as its node's
// agent reported it with the node's metrics.
type usageCache struct {
	mu sync.Mutex
	m  map[usageKey]remoteUsage
}

type usageKey struct{ node, server string }

type remoteUsage struct {
	at time.Time
	u  serverrt.Usage
}

func (c *usageCache) put(nodeID string, list []serverrt.Usage) {
	if len(list) == 0 {
		return
	}
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[usageKey]remoteUsage{}
	}
	for id, r := range c.m {
		if now.Sub(r.at) > usageFresh {
			delete(c.m, id)
		}
	}
	for _, u := range list {
		c.m[usageKey{nodeID, u.ID}] = remoteUsage{at: now, u: u}
	}
}

// ServerUsage returns the latest usage the agent of nodeID reported for a
// server, if it is recent. Reports for a server on another node are ignored,
// so an agent cannot speak for servers that are not its own.
func (h *Hub) ServerUsage(nodeID, serverID string) (serverrt.Usage, bool) {
	h.usage.mu.Lock()
	defer h.usage.mu.Unlock()
	r, ok := h.usage.m[usageKey{nodeID, serverID}]
	if !ok || time.Since(r.at) > usageFresh {
		return serverrt.Usage{}, false
	}
	return r.u, true
}
