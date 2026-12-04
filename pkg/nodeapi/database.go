package nodeapi

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverdb"
)

// Database calls (panel → agent): a server's own MariaDB container, run by
// pkg/serverdb on the server's node. Agents before these calls answer them
// with protocol code "unknown_call"; the panel then says the agent is too old.
//
//	db.ensure   DatabaseEnsure  → serverdb.Status (create or start; answered when MariaDB answers)
//	db.stop     IDParams        → nothing (the container goes, the data stays)
//	db.remove   IDParams        → nothing (container, network and data)
//	db.restart  IDParams        → serverdb.Status
//	db.status   IDParams        → serverdb.Status
//	db.logs     DatabaseLogs    → DatabaseLogsResult
//
// The agent also has to:
//   - make a serverdb.Manager (data dir, serverrt.Manager.Docker),
//   - call serverrt.Manager.SetBeforeStart(db.BeforeStart), so a server's
//     database starts before the server,
//   - set backupfs.Disk.DB to it, so backup.archive with "database": true
//     adds a dump and backup.replace with "database": true restores it.
const (
	CallDatabaseEnsure  = "db.ensure"
	CallDatabaseStop    = "db.stop"
	CallDatabaseRemove  = "db.remove"
	CallDatabaseRestart = "db.restart"
	CallDatabaseStatus  = "db.status"
	CallDatabaseLogs    = "db.logs"
)

// CodeDatabaseMissing: the server has no database container (serverdb.ErrMissing).
const CodeDatabaseMissing = "database_missing"

// CodeNoDocker: the node has no Docker (serverdb.ErrNoDocker).
const CodeNoDocker = "no_docker"

// DatabaseEnsure creates or starts a server's database. The spec carries the
// passwords: the agent passes them to the container and never stores them.
type DatabaseEnsure struct {
	Spec serverdb.Spec `json:"spec"`
}

type DatabaseLogs struct {
	ID    string `json:"id"`
	Lines int    `json:"lines"`
}

type DatabaseLogsResult struct {
	Text string `json:"text"`
}

// HandleDatabases answers the database calls on an agent with m. known
// refuses servers the agent was never told about (nil: allow all).
func HandleDatabases(p *protocol.Peer, m *serverdb.Manager, known func(id string) error) {
	check := func(id string) error {
		if !serverdb.ValidID(id) {
			return errors.New("bad call")
		}
		if known != nil {
			return known(id)
		}
		return nil
	}
	handle := func(typ string, f func(ctx context.Context, id string) (any, error)) {
		p.Handle(typ, func(ctx context.Context, data json.RawMessage) (any, error) {
			var in IDParams
			if err := json.Unmarshal(data, &in); err != nil {
				return nil, errors.New("bad call")
			}
			if err := check(in.ID); err != nil {
				return nil, err
			}
			res, err := f(ctx, in.ID)
			return res, databaseErr(err)
		})
	}
	p.Handle(CallDatabaseEnsure, func(ctx context.Context, data json.RawMessage) (any, error) {
		var in DatabaseEnsure
		if err := json.Unmarshal(data, &in); err != nil {
			return nil, errors.New("bad call")
		}
		if err := check(in.Spec.ServerID); err != nil {
			return nil, err
		}
		st, err := m.Ensure(ctx, in.Spec)
		return st, databaseErr(err)
	})
	handle(CallDatabaseStop, func(ctx context.Context, id string) (any, error) { return nil, m.Stop(ctx, id) })
	handle(CallDatabaseRemove, func(ctx context.Context, id string) (any, error) { return nil, m.Remove(ctx, id) })
	handle(CallDatabaseRestart, func(ctx context.Context, id string) (any, error) { return m.Restart(ctx, id) })
	handle(CallDatabaseStatus, func(ctx context.Context, id string) (any, error) { return m.Status(ctx, id) })
	p.Handle(CallDatabaseLogs, func(ctx context.Context, data json.RawMessage) (any, error) {
		var in DatabaseLogs
		if err := json.Unmarshal(data, &in); err != nil {
			return nil, errors.New("bad call")
		}
		if err := check(in.ID); err != nil {
			return nil, err
		}
		text, err := m.Logs(ctx, in.ID, in.Lines)
		return DatabaseLogsResult{Text: text}, databaseErr(err)
	})
}

// databaseErr carries the database errors to the panel as codes it maps back.
func databaseErr(err error) error {
	switch {
	case errors.Is(err, serverdb.ErrMissing):
		return &protocol.RemoteError{Code: CodeDatabaseMissing, Message: err.Error()}
	case errors.Is(err, serverdb.ErrNoDocker):
		return &protocol.RemoteError{Code: CodeNoDocker, Message: err.Error()}
	}
	return err
}
