package agentlink

import (
	"context"
	"errors"
	"time"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverdb"
)

// Databases of remote servers run on the node (pkg/serverdb in the agent).

// dbCallTimeout covers an image pull and MariaDB's first start.
const dbCallTimeout = 10 * time.Minute

var _ nodes.Databases = (*Remote)(nil)

// dbErr turns the agent's answer into the errors the local node gives.
func dbErr(err error) error {
	var re *protocol.RemoteError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, protocol.ErrClosed):
		return errOffline
	case errors.As(err, &re):
		switch re.Code {
		case "unknown_call":
			return nodes.ErrAgentTooOld
		case nodeapi.CodeDatabaseMissing:
			return serverdb.ErrMissing
		case nodeapi.CodeNoDocker:
			return serverdb.ErrNoDocker
		}
		return errors.New(re.Message)
	}
	return err
}

func (r *Remote) dbCall(ctx context.Context, d time.Duration, typ string, params, out any) error {
	p, err := r.peerOrErr()
	if err != nil {
		return err
	}
	cctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	return dbErr(p.Call(cctx, typ, params, out))
}

func (r *Remote) DatabaseEnsure(ctx context.Context, spec serverdb.Spec) (serverdb.Status, error) {
	var st serverdb.Status
	err := r.dbCall(ctx, dbCallTimeout, nodeapi.CallDatabaseEnsure, nodeapi.DatabaseEnsure{Spec: spec}, &st)
	return st, err
}

func (r *Remote) DatabaseStop(ctx context.Context, id string) error {
	return r.dbCall(ctx, 2*time.Minute, nodeapi.CallDatabaseStop, nodeapi.IDParams{ID: id}, nil)
}

func (r *Remote) DatabaseRemove(ctx context.Context, id string) error {
	return r.dbCall(ctx, 2*time.Minute, nodeapi.CallDatabaseRemove, nodeapi.IDParams{ID: id}, nil)
}

func (r *Remote) DatabaseRestart(ctx context.Context, id string) (serverdb.Status, error) {
	var st serverdb.Status
	err := r.dbCall(ctx, 5*time.Minute, nodeapi.CallDatabaseRestart, nodeapi.IDParams{ID: id}, &st)
	return st, err
}

func (r *Remote) DatabaseStatus(ctx context.Context, id string) (serverdb.Status, error) {
	var st serverdb.Status
	err := r.dbCall(ctx, callTimeout, nodeapi.CallDatabaseStatus, nodeapi.IDParams{ID: id}, &st)
	return st, err
}

func (r *Remote) DatabaseLogs(ctx context.Context, id string, n int) (string, error) {
	var res nodeapi.DatabaseLogsResult
	err := r.dbCall(ctx, callTimeout, nodeapi.CallDatabaseLogs, nodeapi.DatabaseLogs{ID: id, Lines: n}, &res)
	return res.Text, err
}
