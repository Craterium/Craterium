// Package localnode runs the panel host as a node in-process, so a fresh install can
// host servers right away. Remote machines use the agent instead.
package localnode

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/Craterium/Craterium/internal/agentlink"
	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/hostinfo"
	"github.com/Craterium/Craterium/pkg/protocol"
)

const (
	sampleEvery = 10 * time.Second
	keepRaw     = 24 * time.Hour
)

// Refresh stores what the host offers again, after Docker came up late.
func Refresh(ctx context.Context, st *store.Store, nodeID, version, dataDir string) error {
	hello := hostinfo.Describe(ctx, version+" (built-in)", dataDir)
	info, _ := json.Marshal(hello)
	return st.NodeSeen(ctx, nodeID, hello.AgentVersion, info)
}

// Start registers the local node and samples its resources until ctx ends.
func Start(ctx context.Context, st *store.Store, hub *agentlink.Hub, log *slog.Logger, name, version, dataDir string) (*store.Node, protocol.AgentHello, error) {
	// the token is never used: local nodes do not connect over the network
	_, hash := auth.NewToken("crtn_local_")
	n, err := st.EnsureLocalNode(ctx, name, hash)
	if err != nil {
		return nil, protocol.AgentHello{}, err
	}
	hello := hostinfo.Describe(ctx, version+" (built-in)", dataDir)
	info, _ := json.Marshal(hello)
	if err := st.NodeSeen(ctx, n.ID, hello.AgentVersion, info); err != nil {
		return nil, hello, err
	}
	hub.SetLocal(n.ID)
	log.Info("local node ready", "node", n.Name, "docker", hello.Docker.Available, "cpus", hello.CPUs)

	go func() {
		s := hostinfo.NewSampler(dataDir)
		t := time.NewTicker(sampleEvery)
		defer t.Stop()
		lastPurge := time.Time{}
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				u := s.Sample()
				m := store.NodeMetric{At: now.Unix(), CPU: u.CPU, MemUsed: u.MemUsed, MemTotal: u.MemTotal, DiskUsed: u.DiskUsed, DiskTotal: u.DiskTotal}
				if err := st.AddNodeMetric(ctx, n.ID, m); err != nil && ctx.Err() == nil {
					log.Warn("store local metrics", "err", err)
				}
				_ = st.TouchNode(ctx, n.ID)
				if now.Sub(lastPurge) > time.Hour {
					_ = st.PurgeNodeMetrics(ctx, now.Add(-keepRaw))
					lastPurge = now
				}
			}
		}
	}()
	return n, hello, nil
}
