package serverrt

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

// A server's own MariaDB (pkg/serverdb) is reached by a Docker server through
// a small network that only the two containers join, under the name
// DatabaseAlias. The runtime joins the server container to it when the network
// exists; native servers use the database's port on 127.0.0.1 instead.

// DatabaseAlias is the host name a Docker server reaches its database at.
const DatabaseAlias = "database"

// DatabaseNetwork is the network a server and its database share.
func DatabaseNetwork(serverID string) string { return "craterium-db-" + serverID }

// Docker returns the Docker client (nil when this node has no Docker runtime)
// and how the Docker host sees this process.
func (m *Manager) Docker() (*dockerapi.Client, DockerHost) { return m.dockerClient() }

// SetBeforeStart sets a function run before every start of a server, such as
// starting its database. A failure stops the start.
func (m *Manager) SetBeforeStart(f func(ctx context.Context, s *Server) error) {
	m.mu.Lock()
	m.beforeStart = f
	m.mu.Unlock()
}

func (m *Manager) runBeforeStart(s *Server) error {
	m.mu.Lock()
	f := m.beforeStart
	m.mu.Unlock()
	if f == nil || s.Kind == KindGeyser {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	return f(ctx, s)
}

// joinDatabaseNetwork attaches a new server container to its database's
// network, if the server has one.
func joinDatabaseNetwork(ctx context.Context, dc *dockerapi.Client, serverID, container string) error {
	name := DatabaseNetwork(serverID)
	if _, err := dc.Network(ctx, name); errors.Is(err, dockerapi.ErrNotFound) {
		return nil
	} else if err != nil {
		return err
	}
	if err := dc.ConnectNetwork(ctx, name, container); err != nil {
		return fmt.Errorf("joining the database network: %w", err)
	}
	return nil
}

// FolderUser returns the "uid:gid" a container that writes dir runs as: the
// folder's owner, or an unprivileged UID (the folder is handed to it) when
// the process runs as root. Used for database containers too.
func FolderUser(dir string) (string, error) { return (&Manager{}).containerUser(dir) }

// Logger is the manager's logger, for helpers that run next to it.
func (m *Manager) Logger() *slog.Logger { return m.log }
