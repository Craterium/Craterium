// Package serverdb runs a server's own MariaDB: one container per server that
// opts in, on the server's node. The panel runs it in-process for its local
// node; the agent runs the same code on a remote node (see pkg/nodeapi,
// database calls). It keeps no state of its own: the container (by name and
// label) says whether a server has a database, the data lives in
// <data>/databases/<server id> (outside the server's folder, so the game
// server, the file manager and SFTP never see raw database files), and the
// credentials come from the panel with every Ensure.
//
// Network (see docs/decisions.md, "Databases"):
//
//   - The container's port 3306 is published on the node's 127.0.0.1 only,
//     at Spec.HostPort: native servers connect there. Nothing is published
//     on other addresses.
//   - It runs on its own bridge network, serverrt.DatabaseNetwork, under the
//     alias "database". A Docker server's container joins that network when
//     it starts, so it reaches its database at database:3306; server
//     containers on the isolated network cannot reach each other's databases.
//   - It also joins AdminNetwork, an internal network (no route out) shared
//     only with the panel's phpMyAdmin container.
//   - MariaDB's root account is limited to localhost inside the container;
//     only the server's own user can log in over the network.
package serverdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

const (
	// DefaultImage is the official MariaDB image, pinned to an LTS series
	// (11.4, supported until 2029). Pulled by tag; the digest is recorded.
	DefaultImage = "mariadb:11.4"
	// Port is MariaDB's port inside the container.
	Port = 3306
	// AdminNetwork joins every database of a node with the panel's phpMyAdmin.
	AdminNetwork = "craterium-dbadmin"

	labelDatabase = "app.craterium.database"
	labelConfig   = "app.craterium.database.config"
	pidsLimit     = 512
	healthWait    = 2 * time.Minute
)

// ErrNoDocker: the node has no Docker, which databases need.
var ErrNoDocker = errors.New("databases need Docker, and Docker is not available on this node")

// ErrMissing: the server has no database container (it is off or was never created).
var ErrMissing = errors.New("the server has no database")

// ContainerName is the database container of a server. Phpmyadmin reaches it
// under this name on AdminNetwork.
func ContainerName(serverID string) string { return "craterium-db-" + serverID }

// Spec is a server's database as the panel stores it.
type Spec struct {
	ServerID string `json:"server_id"`
	Image    string `json:"image"`
	MemoryMB int    `json:"memory_mb"`
	// HostPort is where the database listens on the node's 127.0.0.1.
	HostPort     int    `json:"host_port"`
	Database     string `json:"database"`
	User         string `json:"user"`
	Password     string `json:"password"`
	RootPassword string `json:"root_password"`
}

var (
	idRe     = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)
	nameRe   = regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`)
	secretRe = regexp.MustCompile(`^[A-Za-z0-9]{16,128}$`)
	imageRe  = regexp.MustCompile(`^[a-z0-9.-]+(:[0-9]+)?(/[a-z0-9._-]+)*(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@sha256:[a-f0-9]{64})?$`)
)

// ValidID reports whether id can name a server's database (container, folder).
func ValidID(id string) bool { return idRe.MatchString(id) }

// Validate checks a spec; the agent checks it whatever the panel sends.
func (s Spec) Validate() error {
	switch {
	case !idRe.MatchString(s.ServerID):
		return fmt.Errorf("invalid server id %q", s.ServerID)
	case !imageRe.MatchString(s.Image):
		return fmt.Errorf("invalid image %q", s.Image)
	case s.MemoryMB < 256 || s.MemoryMB > 65536:
		return errors.New("give the database 256 MB to 64 GB of memory")
	case s.HostPort < 1024 || s.HostPort > 65535:
		return fmt.Errorf("invalid port %d", s.HostPort)
	case !nameRe.MatchString(s.Database) || !nameRe.MatchString(s.User):
		return errors.New("invalid database or user name")
	case !secretRe.MatchString(s.Password) || !secretRe.MatchString(s.RootPassword):
		return errors.New("invalid password")
	}
	return nil
}

// Status is the state of a server's database container.
type Status struct {
	Exists    bool      `json:"exists"`
	State     string    `json:"state"`  // missing, created, running, restarting, exited, ...
	Health    string    `json:"health"` // starting, healthy, unhealthy, ""
	Image     string    `json:"image,omitempty"`
	Digest    string    `json:"digest,omitempty"`
	StartedAt time.Time `json:"started_at,omitzero"`
	OOMKilled bool      `json:"oom_killed,omitempty"`
	HostPort  int       `json:"host_port,omitempty"`
}

// Manager runs the databases of one node.
type Manager struct {
	dataDir string
	docker  func() (*dockerapi.Client, serverrt.DockerHost)
	log     *slog.Logger

	mu    sync.Mutex
	locks map[string]*sync.Mutex
}

// New creates the manager. dataDir is the node's data dir; docker returns the
// node's Docker client (nil: none) and how the Docker host sees this process
// (serverrt.Manager.Docker).
func New(dataDir string, docker func() (*dockerapi.Client, serverrt.DockerHost), log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	return &Manager{dataDir: dataDir, docker: docker, log: log, locks: map[string]*sync.Mutex{}}
}

// lock serialises the operations on one server's database.
func (m *Manager) lock(id string) func() {
	m.mu.Lock()
	l, ok := m.locks[id]
	if !ok {
		l = &sync.Mutex{}
		m.locks[id] = l
	}
	m.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// Dir is a server's database folder: <data>/databases/<id>, next to (never
// inside) <data>/servers/<id>.
func (m *Manager) Dir(id string) string { return filepath.Join(m.dataDir, "databases", id) }

// hostDir is Dir as the Docker host sees it.
func (m *Manager) hostDir(id string, h serverrt.DockerHost) string {
	if h.DataDir != "" {
		return filepath.Join(h.DataDir, "databases", id)
	}
	if abs, err := filepath.Abs(m.Dir(id)); err == nil {
		return abs
	}
	return m.Dir(id)
}

func (m *Manager) client() (*dockerapi.Client, serverrt.DockerHost, error) {
	if m.docker == nil {
		return nil, serverrt.DockerHost{}, ErrNoDocker
	}
	dc, h := m.docker()
	if dc == nil {
		return nil, h, ErrNoDocker
	}
	return dc, h, nil
}

// Available reports whether this node can run databases.
func (m *Manager) Available() bool {
	_, _, err := m.client()
	return err == nil
}

// configHash identifies the settings a container was created with; a
// container whose hash differs from the spec's is recreated (the data stays).
func configHash(s Spec, user, hostDir string) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s|%d|%d|%s|%s", s.Image, s.MemoryMB, s.HostPort, user, hostDir)))
	return hex.EncodeToString(h[:8])
}

// ContainerConfig is the container of a server's database: MariaDB as the
// data folder's owner (never root), read-only root filesystem, no
// capabilities, no-new-privileges, memory and PID limits, port 3306 on the
// node's 127.0.0.1 only, on the server's own database network.
func ContainerConfig(s Spec, user, hostDir string) dockerapi.ContainerConfig {
	mem := int64(s.MemoryMB) << 20
	port := fmt.Sprintf("%d/tcp", Port)
	network := serverrt.DatabaseNetwork(s.ServerID)
	return dockerapi.ContainerConfig{
		Image: s.Image,
		User:  user,
		Env: []string{
			"MARIADB_ROOT_PASSWORD=" + s.RootPassword,
			"MARIADB_ROOT_HOST=localhost", // root only from inside the container
			"MARIADB_DATABASE=" + s.Database,
			"MARIADB_USER=" + s.User,
			"MARIADB_PASSWORD=" + s.Password,
			"MARIADB_AUTO_UPGRADE=1", // a newer 11.4 image upgrades the system tables
		},
		Labels:       map[string]string{labelDatabase: s.ServerID, labelConfig: configHash(s, user, hostDir)},
		ExposedPorts: map[string]struct{}{port: {}},
		Healthcheck: &dockerapi.Healthcheck{
			Test:     []string{"CMD", "healthcheck.sh", "--connect", "--innodb_initialized"},
			Interval: 10 * time.Second, Timeout: 5 * time.Second, StartPeriod: 2 * time.Minute, Retries: 3,
		},
		HostConfig: dockerapi.HostConfig{
			Binds:          []string{hostDir + ":/var/lib/mysql"},
			PortBindings:   map[string][]dockerapi.PortBinding{port: {{HostIP: "127.0.0.1", HostPort: fmt.Sprint(s.HostPort)}}},
			Memory:         mem,
			MemorySwap:     mem,
			PidsLimit:      pidsLimit,
			ReadonlyRootfs: true,
			Tmpfs: map[string]string{
				"/tmp":        "rw,noexec,nosuid,nodev,size=256m",
				"/run/mysqld": "rw,noexec,nosuid,nodev,size=16m",
			},
			CapDrop:       []string{"ALL"},
			SecurityOpt:   []string{"no-new-privileges:true"},
			LogConfig:     &dockerapi.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "2"}},
			RestartPolicy: &dockerapi.RestartPolicy{Name: "unless-stopped"},
			NetworkMode:   network,
		},
		NetworkingConfig: &dockerapi.NetworkingConfig{EndpointsConfig: map[string]dockerapi.EndpointSettings{
			network: {Aliases: []string{serverrt.DatabaseAlias}},
		}},
	}
}

// ensureNetworks creates the server's database network and AdminNetwork.
func ensureNetworks(ctx context.Context, dc *dockerapi.Client, id string) error {
	labels := map[string]string{labelDatabase: id}
	if err := ensureNetwork(ctx, dc, dockerapi.NetworkCreate{Name: serverrt.DatabaseNetwork(id), Labels: labels}); err != nil {
		return err
	}
	return ensureNetwork(ctx, dc, dockerapi.NetworkCreate{Name: AdminNetwork, Internal: true, Labels: map[string]string{labelDatabase + ".admin": "1"}})
}

func ensureNetwork(ctx context.Context, dc *dockerapi.Client, n dockerapi.NetworkCreate) error {
	if _, err := dc.Network(ctx, n.Name); err == nil {
		return nil
	} else if !errors.Is(err, dockerapi.ErrNotFound) {
		return err
	}
	if err := dc.CreateNetworkWith(ctx, n); err != nil {
		return fmt.Errorf("creating the network %q: %w", n.Name, err)
	}
	return nil
}

// Ensure creates and starts a server's database, or starts the one that is
// there; a container made with other settings (image, memory, port) is
// recreated on the same data. It waits until MariaDB answers. The first start
// creates the database, the user and the root password from the spec; later
// starts keep what the data folder holds.
func (m *Manager) Ensure(ctx context.Context, s Spec) (Status, error) {
	if err := s.Validate(); err != nil {
		return Status{}, err
	}
	dc, h, err := m.client()
	if err != nil {
		return Status{}, err
	}
	defer m.lock(s.ServerID)()

	dir := m.Dir(s.ServerID)
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		return Status{}, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return Status{}, err
	}
	user, err := serverrt.FolderUser(dir)
	if err != nil {
		return Status{}, err
	}
	if ok, err := dc.ImageExists(ctx, s.Image); err != nil {
		return Status{}, err
	} else if !ok {
		m.log.Info("pulling the database image", "image", s.Image)
		if err := dc.Pull(ctx, s.Image, nil); err != nil {
			return Status{}, fmt.Errorf("pulling %s: %w", s.Image, err)
		}
	}
	if err := ensureNetworks(ctx, dc, s.ServerID); err != nil {
		return Status{}, err
	}

	name := ContainerName(s.ServerID)
	hostDir := m.hostDir(s.ServerID, h)
	cfg := ContainerConfig(s, user, hostDir)
	info, err := dc.Inspect(ctx, name)
	switch {
	case err == nil && info.Config.Labels[labelConfig] == cfg.Labels[labelConfig]:
		// the same settings: keep the container
	case err == nil:
		m.log.Info("recreating the database container with new settings", "server", s.ServerID)
		if err := dc.Remove(ctx, name, true); err != nil {
			return Status{}, err
		}
		fallthrough
	case errors.Is(err, dockerapi.ErrNotFound):
		if _, err := dc.Create(ctx, name, cfg); err != nil {
			return Status{}, err
		}
	default:
		return Status{}, err
	}
	if err := dc.ConnectNetworkAliases(ctx, AdminNetwork, name, nil); err != nil {
		return Status{}, fmt.Errorf("joining %s: %w", AdminNetwork, err)
	}
	if err := m.startAndWait(ctx, dc, name); err != nil {
		return Status{}, err
	}
	m.joinServer(ctx, dc, h, s.ServerID)
	return m.status(ctx, dc, s.ServerID)
}

// joinServer attaches what must reach the database to its network: the
// server's container if it runs already (a database turned on while the
// server is up), and the panel's own container when it is not on the host's
// network (native servers then run inside it and cannot reach the host's
// 127.0.0.1; they use the container name instead).
func (m *Manager) joinServer(ctx context.Context, dc *dockerapi.Client, h serverrt.DockerHost, id string) {
	network := serverrt.DatabaseNetwork(id)
	if info, err := dc.Inspect(ctx, "craterium-"+id); err == nil && info.State.Running && info.HostConfig.NetworkMode != "host" {
		if _, ok := info.NetworkSettings.Networks[network]; !ok {
			if err := dc.ConnectNetwork(ctx, network, info.ID); err != nil {
				m.log.Warn("could not attach the running server to its database network; restart the server", "server", id, "err", err)
			}
		}
	}
	if h.Shared && h.Container != "" {
		if err := dc.ConnectNetworkAliases(ctx, network, h.Container, nil); err != nil {
			m.log.Warn("could not attach the panel container to the database network", "server", id, "err", err)
		}
	}
}

// startAndWait starts the container when it is not running and waits until
// its health check passes.
func (m *Manager) startAndWait(ctx context.Context, dc *dockerapi.Client, name string) error {
	info, err := dc.Inspect(ctx, name)
	if err != nil {
		return err
	}
	if !info.State.Running {
		if err := dc.Start(ctx, name); err != nil {
			return fmt.Errorf("starting the database: %w", err)
		}
	}
	deadline := time.Now().Add(healthWait)
	for {
		info, err := dc.Inspect(ctx, name)
		if err != nil {
			return err
		}
		if info.State.Health != nil && info.State.Health.Status == "healthy" {
			return nil
		}
		if !info.State.Running && info.State.Status != "restarting" {
			return fmt.Errorf("the database stopped (exit code %d)%s", info.State.ExitCode, m.lastLines(ctx, dc, name))
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the database did not become ready within %s%s", healthWait, m.lastLines(ctx, dc, name))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func (m *Manager) lastLines(ctx context.Context, dc *dockerapi.Client, name string) string {
	var b bytes.Buffer
	if dc.LogsTail(ctx, name, 5, &b) != nil || b.Len() == 0 {
		return ""
	}
	return ": " + strings.TrimSpace(b.String())
}

// Stop removes a server's database container; its data folder stays, so
// Ensure with the same spec brings the database back.
func (m *Manager) Stop(ctx context.Context, id string) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("invalid server id %q", id)
	}
	dc, _, err := m.client()
	if err != nil {
		return err
	}
	defer m.lock(id)()
	name := ContainerName(id)
	if err := dc.Stop(ctx, name, 60*time.Second); err != nil && !errors.Is(err, dockerapi.ErrNotFound) {
		return err
	}
	return dc.Remove(ctx, name, true)
}

// Remove deletes a server's database for good: container, network and data.
// Without Docker only the data folder is removed.
func (m *Manager) Remove(ctx context.Context, id string) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("invalid server id %q", id)
	}
	defer m.lock(id)()
	if dc, _, err := m.client(); err == nil {
		if err := dc.Remove(ctx, ContainerName(id), true); err != nil {
			return err
		}
		if err := dc.RemoveNetwork(ctx, serverrt.DatabaseNetwork(id)); err != nil {
			// a server container still on it: it goes when that container is removed
			m.log.Warn("could not remove the database network", "server", id, "err", err)
		}
	}
	return os.RemoveAll(m.Dir(id))
}

// Restart restarts a server's database and waits until it answers.
func (m *Manager) Restart(ctx context.Context, id string) (Status, error) {
	if !idRe.MatchString(id) {
		return Status{}, fmt.Errorf("invalid server id %q", id)
	}
	dc, _, err := m.client()
	if err != nil {
		return Status{}, err
	}
	defer m.lock(id)()
	name := ContainerName(id)
	if err := dc.Stop(ctx, name, 60*time.Second); errors.Is(err, dockerapi.ErrNotFound) {
		return Status{}, ErrMissing
	} else if err != nil {
		return Status{}, err
	}
	if err := m.startAndWait(ctx, dc, name); err != nil {
		return Status{}, err
	}
	return m.status(ctx, dc, id)
}

// Status describes a server's database container.
func (m *Manager) Status(ctx context.Context, id string) (Status, error) {
	if !idRe.MatchString(id) {
		return Status{}, fmt.Errorf("invalid server id %q", id)
	}
	dc, _, err := m.client()
	if err != nil {
		return Status{}, err
	}
	return m.status(ctx, dc, id)
}

func (m *Manager) status(ctx context.Context, dc *dockerapi.Client, id string) (Status, error) {
	info, err := dc.Inspect(ctx, ContainerName(id))
	if errors.Is(err, dockerapi.ErrNotFound) {
		return Status{State: "missing"}, nil
	}
	if err != nil {
		return Status{}, err
	}
	st := Status{Exists: true, State: info.State.Status, Image: info.Config.Image, OOMKilled: info.State.OOMKilled}
	if info.State.Running {
		st.StartedAt = info.State.StartedAt
	}
	if info.State.Health != nil {
		st.Health = info.State.Health.Status
	}
	if d, err := dc.ImageDigest(ctx, info.Image); err == nil {
		st.Digest = d
	}
	for _, b := range info.NetworkSettings.Ports[fmt.Sprintf("%d/tcp", Port)] {
		fmt.Sscan(b.HostPort, &st.HostPort)
	}
	return st, nil
}

// Logs returns the last n lines of the database's output.
func (m *Manager) Logs(ctx context.Context, id string, n int) (string, error) {
	if !idRe.MatchString(id) {
		return "", fmt.Errorf("invalid server id %q", id)
	}
	dc, _, err := m.client()
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := dc.LogsTail(ctx, ContainerName(id), min(max(n, 1), 2000), &b); errors.Is(err, dockerapi.ErrNotFound) {
		return "", ErrMissing
	} else if err != nil {
		return "", err
	}
	return b.String(), nil
}

// BeforeStart starts a server's database, if it has one, before the server
// itself starts (serverrt.Manager.SetBeforeStart).
func (m *Manager) BeforeStart(ctx context.Context, s *serverrt.Server) error {
	if !idRe.MatchString(s.ID) {
		return nil
	}
	dc, _, err := m.client()
	if err != nil {
		return nil // no Docker: no database
	}
	if _, err := dc.Inspect(ctx, ContainerName(s.ID)); errors.Is(err, dockerapi.ErrNotFound) {
		return nil
	} else if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer m.lock(s.ID)()
	if err := m.startAndWait(ctx, dc, ContainerName(s.ID)); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	return nil
}

// ---- dumps (backups, see pkg/backupfs) ----

// HasDatabase reports whether the server has a database container.
func (m *Manager) HasDatabase(ctx context.Context, id string) bool {
	dc, _, err := m.client()
	if err != nil || !idRe.MatchString(id) {
		return false
	}
	_, err = dc.Inspect(ctx, ContainerName(id))
	return err == nil
}

// The root password and the database name are in the container's own
// environment, so a dump needs no secret from the panel.
const (
	dumpScript    = `MYSQL_PWD="$MARIADB_ROOT_PASSWORD" exec mariadb-dump -uroot --single-transaction --quick --routines --events --triggers --add-drop-database --databases "$MARIADB_DATABASE"`
	restoreScript = `MYSQL_PWD="$MARIADB_ROOT_PASSWORD" exec mariadb -uroot`
)

// DumpDatabase writes a logical dump of the server's database to w
// (mariadb-dump --single-transaction: consistent without locking the tables
// the game server writes). Restoring it drops and recreates the database.
func (m *Manager) DumpDatabase(ctx context.Context, id string, w io.Writer) error {
	return m.exec(ctx, id, dumpScript, nil, w)
}

// RestoreDatabase replaces the server's database with a dump from DumpDatabase.
func (m *Manager) RestoreDatabase(ctx context.Context, id string, r io.Reader) error {
	return m.exec(ctx, id, restoreScript, r, io.Discard)
}

func (m *Manager) exec(ctx context.Context, id, script string, stdin io.Reader, stdout io.Writer) error {
	if !idRe.MatchString(id) {
		return fmt.Errorf("invalid server id %q", id)
	}
	dc, _, err := m.client()
	if err != nil {
		return err
	}
	defer m.lock(id)()
	name := ContainerName(id)
	if _, err := dc.Inspect(ctx, name); errors.Is(err, dockerapi.ErrNotFound) {
		return ErrMissing
	} else if err != nil {
		return err
	}
	if err := m.startAndWait(ctx, dc, name); err != nil {
		return err
	}
	var stderr bytes.Buffer
	code, err := dc.Exec(ctx, name, dockerapi.ExecConfig{Cmd: []string{"sh", "-c", script}}, stdin, stdout, &limited{w: &stderr, n: 4096})
	if err != nil {
		return err
	}
	if code != 0 {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = fmt.Sprintf("exit code %d", code)
		}
		return errors.New(msg)
	}
	return nil
}

// limited keeps the first n bytes written to it.
type limited struct {
	w io.Writer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if l.n > 0 {
		k := min(len(p), l.n)
		l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}
