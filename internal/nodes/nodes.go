// Package nodes gives the panel one view of every node's server runtime: the
// local node runs pkg/serverrt in-process, remote nodes run it in the agent
// and are driven over the agent connection (internal/agentlink).
package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"time"

	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverdb"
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
	// CommandEcho is Command with echo shown in the console instead of the
	// command ("" = the command).
	CommandEcho(id, line, echo string) error
	Note(id, format string, a ...any)
	// Probe asks a running server for its tick stats (serverrt.ProbeKindFor
	// picks kind); the answer stays out of the console.
	Probe(ctx context.Context, id, kind string) (serverrt.TickStats, error)
	// WaitStopped blocks until the server stopped (true) or d passed (false).
	WaitStopped(id string, d time.Duration) bool
	// Hold makes Start, Restart, Install and file writes fail until release is
	// called, so a restore can replace the server's folder.
	Hold(id, reason string) (release func(), err error)
	// Held returns why the server is held, or "".
	Held(id string) string

	// DialGame connects to the server's game port, for the panel's proxy.
	DialGame(ctx context.Context, s *serverrt.Server) (net.Conn, error)

	// FileOp runs a pkg/fileops operation in the server's folder; the result
	// is decoded into out. Failures are *fileops.Error.
	FileOp(ctx context.Context, serverID, op string, params, out any) error
	// Upload stores r at path in the server's folder.
	Upload(ctx context.Context, serverID, path string, r io.Reader) (int64, error)
	// Download writes paths (see fileops.StatResult) to w.
	Download(ctx context.Context, serverID string, paths []string, w io.Writer) error

	// The node's backups folder (see backupfs.Disk). Backups of a server are
	// stored on its node; S3 uploads and downloads for restores run there too.
	BackupArchive(ctx context.Context, serverID string, req backupfs.ArchiveRequest) (backupfs.ArchiveResult, error)
	BackupUpload(ctx context.Context, serverID, file string, t backupfs.S3Target) error
	BackupRemove(ctx context.Context, serverID, file string) error
	BackupOpen(ctx context.Context, serverID, file string) (io.ReadCloser, int64, error)
	// BackupReplace swaps the server's folder for a backup's contents; it
	// fails while the server is not stopped.
	BackupReplace(ctx context.Context, serverID string, src backupfs.Source) ([]string, error)
}

// ErrNoRuntime: the node is unknown, or the agent never connected.
var ErrNoRuntime = errors.New("this node has no runtime")

// ErrOffline: the node's agent is not connected.
var ErrOffline = errors.New("the node is offline: its agent is not connected")

// Local adapts the in-process manager. Its backups are in <data>/backups,
// its servers' databases in <data>/databases (see databases.go).
type Local struct {
	*serverrt.Manager
	backupfs.Disk
	DB *serverdb.Manager
}

// NewLocal wraps the panel's own manager. It also makes the manager start a
// server's database before the server.
func NewLocal(m *serverrt.Manager) Local {
	// the manager keeps servers in <data>/servers
	data := filepath.Dir(m.Dir(""))
	db := serverdb.New(data, m.Docker, m.Logger())
	m.SetBeforeStart(db.BeforeStart)
	return Local{Manager: m, Disk: backupfs.Disk{Root: filepath.Join(data, "backups"), ServerDir: m.Dir, DB: db}, DB: db}
}

// BackupReplace refuses to touch the folder of a server that is not stopped.
// The panel holds the server first, so it cannot start meanwhile.
func (l Local) BackupReplace(ctx context.Context, id string, src backupfs.Source) ([]string, error) {
	if !l.Manager.Stopped(id) {
		return nil, errors.New("the server must be stopped before its files are replaced")
	}
	return l.Disk.BackupReplace(ctx, id, src)
}

// BackupRestorePaths refuses to replace paths of a server that must be
// stopped (a world) unless it is. The panel holds the server first.
func (l Local) BackupRestorePaths(ctx context.Context, id string, req backupfs.RestorePathsRequest) (backupfs.RestorePathsResult, error) {
	if req.Stopped && !l.Manager.Stopped(id) {
		return backupfs.RestorePathsResult{}, errors.New("the server must be stopped before a world is restored in place")
	}
	return l.Disk.BackupRestorePaths(ctx, id, req)
}

// FreeSpace is the space left on the disk of the panel's data dir (servers
// and backups).
func (l Local) FreeSpace(context.Context) (int64, error) {
	return backupfs.FreeSpace(filepath.Dir(l.Disk.Root))
}

// ServerSize measures a server's folder.
func (l Local) ServerSize(_ context.Context, id string) (int64, error) {
	return backupfs.DirSize(l.Dir(id))
}

func (l Local) DiskName() string { return "the panel host" }

func (l Local) DialGame(ctx context.Context, s *serverrt.Server) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", l.BackendAddr(s))
}

func (l Local) root(id string) (*os.Root, error) {
	r, err := os.OpenRoot(l.Dir(id))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, &fileops.Error{Code: fileops.CodeConflict, Message: "The server has no files yet. Install it first."}
	}
	return r, err
}

func (l Local) FileOp(ctx context.Context, id, op string, params, out any) error {
	root, err := l.root(id)
	if err != nil {
		return err
	}
	defer root.Close()
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	res, err := fileops.DoContext(ctx, root, op, raw)
	if err != nil || out == nil {
		return err
	}
	b, err := json.Marshal(res)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (l Local) Upload(_ context.Context, id, path string, r io.Reader) (int64, error) {
	root, err := l.root(id)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	return fileops.Upload(root, path, r)
}

func (l Local) Download(_ context.Context, id string, paths []string, w io.Writer) error {
	root, err := l.root(id)
	if err != nil {
		return err
	}
	defer root.Close()
	return fileops.WriteDownload(root, paths, w)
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

// LocalID is the panel's own node, or "" without one.
func (r *Registry) LocalID() string {
	if r == nil || r.local == nil {
		return ""
	}
	return r.localID
}

// IsLocal reports whether nodeID is the panel's own node.
func (r *Registry) IsLocal(nodeID string) bool {
	return r != nil && nodeID == r.localID && r.local != nil
}
