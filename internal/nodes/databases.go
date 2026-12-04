package nodes

import (
	"context"
	"errors"

	"github.com/Craterium/Craterium/pkg/serverdb"
)

// Databases runs servers' own MariaDB containers on a node (pkg/serverdb):
// in-process for the local node, through the agent for remote ones. It is a
// separate interface so runtimes without it (test fakes) keep working; the
// panel asks a runtime for it with a type assertion.
type Databases interface {
	DatabaseEnsure(ctx context.Context, spec serverdb.Spec) (serverdb.Status, error)
	DatabaseStop(ctx context.Context, serverID string) error
	DatabaseRemove(ctx context.Context, serverID string) error
	DatabaseRestart(ctx context.Context, serverID string) (serverdb.Status, error)
	DatabaseStatus(ctx context.Context, serverID string) (serverdb.Status, error)
	DatabaseLogs(ctx context.Context, serverID string, lines int) (string, error)
}

// ErrAgentTooOld: the node's agent does not know the database calls.
var ErrAgentTooOld = errors.New("the agent on this node is too old for databases; update it in Settings, Updates")

func (l Local) DatabaseEnsure(ctx context.Context, spec serverdb.Spec) (serverdb.Status, error) {
	return l.DB.Ensure(ctx, spec)
}

func (l Local) DatabaseStop(ctx context.Context, id string) error { return l.DB.Stop(ctx, id) }

func (l Local) DatabaseRemove(ctx context.Context, id string) error { return l.DB.Remove(ctx, id) }

func (l Local) DatabaseRestart(ctx context.Context, id string) (serverdb.Status, error) {
	return l.DB.Restart(ctx, id)
}

func (l Local) DatabaseStatus(ctx context.Context, id string) (serverdb.Status, error) {
	return l.DB.Status(ctx, id)
}

func (l Local) DatabaseLogs(ctx context.Context, id string, n int) (string, error) {
	return l.DB.Logs(ctx, id, n)
}
