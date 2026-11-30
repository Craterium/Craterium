// Package nodes gives the panel one view of every node's server runtime: the
// local node runs pkg/serverrt in-process, remote nodes run it in the agent
// and are driven over the agent connection (internal/agentlink).
package nodes

import (
	"context"
	"errors"
	"net"
	"time"

	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Runtime is what the panel does with servers on one node.
type Runtime interface {
	Status(id string) (serverrt.State, time.Time)
	Subscribe(id string) (serverrt.Snapshot, <-chan serverrt.Event, func())
	CanCommand(id string) bool
	ProxyProtocol(id string) bool
	HasDocker() bool

	Install(s *serverrt.Server, acceptEULA bool)
	Start(s *serverrt.Server) error
	Restart(s *serverrt.Server) error
	Stop(id string) error
	Kill(id string) error
	Delete(ctx context.Context, id string) error
	Command(id, line string) error
	Note(id, format string, a ...any)

	// DialGame connects to the server's game port, for the panel's proxy.
	DialGame(ctx context.Context, s *serverrt.Server) (net.Conn, error)
}

// ErrNoRuntime: the node is unknown, or the agent never connected.
var ErrNoRuntime = errors.New("this node has no runtime")

// Local adapts the in-process manager.
type Local struct{ *serverrt.Manager }

func (l Local) DialGame(ctx context.Context, s *serverrt.Server) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", l.BackendAddr(s))
}

// Registry picks the runtime of a node.
type Registry struct {
	localID string
	local   Runtime
	remote  func(nodeID string) Runtime // nil result: not a known remote node
}

func NewRegistry(localID string, local Runtime, remote func(nodeID string) Runtime) *Registry {
	return &Registry{localID: localID, local: local, remote: remote}
}

// For returns the runtime of a node, or nil.
func (r *Registry) For(nodeID string) Runtime {
	if r == nil {
		return nil
	}
	if nodeID == r.localID && r.local != nil {
		return r.local
	}
	if r.remote != nil {
		return r.remote(nodeID)
	}
	return nil
}

// IsLocal reports whether nodeID is the panel's own node.
func (r *Registry) IsLocal(nodeID string) bool { return r != nil && nodeID == r.localID && r.local != nil }
