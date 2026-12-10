package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Install states, persisted so a restart knows whether files are ready.
const (
	InstallPending    = "pending"
	InstallInstalling = "installing"
	InstallInstalled  = "installed"
	InstallFailed     = "failed"
)

type Server struct {
	ID           string `json:"id"`
	NodeID       string `json:"node_id"`
	Name         string `json:"name"`
	Runtime      string `json:"runtime"` // docker, native
	Software     string `json:"software"`
	Kind         string `json:"kind"`
	MCVersion    string `json:"mc_version"`
	Build        string `json:"build"`
	MemoryMB     int    `json:"memory_mb"`
	Port         int    `json:"port"`
	Hostname     string `json:"hostname"`
	JavaMajor    int    `json:"java_major"`
	Launch       string `json:"-"`
	InstallState string `json:"install_state"`
	InstallError string `json:"install_error"`
	// Sleep stops the server after IdleMinutes without players; joining wakes it.
	Sleep       bool   `json:"sleep"`
	WakeMode    string `json:"wake_mode"` // limbo, hold, kick
	IdleMinutes int    `json:"idle_minutes"`
	OfflineMOTD string `json:"offline_motd"`
	// JavaPreset and JavaExtra become the JVM flags (serverrt.PresetFlags).
	JavaPreset string `json:"java_preset"`
	JavaExtra  string `json:"java_extra"`
	// LimboOpLogs shows ops waiting in the limbo the console while the server starts.
	LimboOpLogs bool `json:"limbo_op_logs"`
	// LimboWatermark shows "craterium.app" in the limbo.
	LimboWatermark bool `json:"limbo_watermark"`
	// LimboWorld is where players wait in the limbo: void, room or custom (the
	// structure uploaded for the server).
	LimboWorld string `json:"limbo_world"`
	// Docker runtime: CPU limit in cores (0 = unlimited), image override ("" =
	// Craterium's image for JavaMajor), relaxed hardening.
	CPULimit      float64 `json:"cpu_limit"`
	DockerImage   string  `json:"docker_image"`
	DockerRelaxed bool    `json:"docker_relaxed"`
	// Autostart starts the server when the panel starts.
	Autostart bool `json:"autostart"`
	// Bedrock: Floodgate is installed and Bedrock players (through the
	// panel's Geyser) may join.
	Bedrock bool `json:"bedrock"`
	// DiskQuotaMB bounds the server's folder (0 = unlimited); DiskStopMinutes
	// is how long a running server may stay over it before the panel stops
	// it (0 = never). See internal/quota.
	DiskQuotaMB     int `json:"disk_quota_mb"`
	DiskStopMinutes int `json:"disk_stop_minutes"`
	// ExtraPorts are ports the server opens besides Port.
	ExtraPorts []serverrt.Port `json:"extra_ports"`
	// PluginPorts forwards the ports a plugin opens in the server's Docker
	// container from the host (see pkg/serverrt/forward.go).
	PluginPorts bool `json:"plugin_ports"`
	// Category groups the server in the server list ("" = none).
	Category string `json:"category"`
	// CrashRestart starts the server again after a crash, at most CrashMax
	// times within CrashWindowMinutes (see internal/crashwatch).
	CrashRestart       bool `json:"crash_restart"`
	CrashMax           int  `json:"crash_max"`
	CrashWindowMinutes int  `json:"crash_window_minutes"`
	// CopyOf is the server this one is a test copy of ("" = none): it was
	// cloned from it and may be refreshed from it, never the other way.
	CopyOf    string    `json:"copy_of"`
	CreatedAt time.Time `json:"created_at"`
}

// Wake modes: what the proxy does with a player who joins a sleeping server.
const (
	WakeLimbo = "limbo"
	WakeHold  = "hold"
	WakeKick  = "kick"
)

const serverCols = `id, node_id, name, runtime, software, kind, mc_version, build, memory_mb, port, hostname, java_major, launch, install_state, install_error, sleep, wake_mode, idle_minutes, offline_motd, cpu_limit, docker_image, docker_relaxed, autostart, bedrock, extra_ports, limbo_op_logs, limbo_watermark, limbo_world, java_preset, java_extra, disk_quota_mb, disk_stop_minutes, plugin_ports, category, crash_restart, crash_max, crash_window_minutes, copy_of, created_at`

func scanServer(row interface{ Scan(...any) error }) (*Server, error) {
	var v Server
	var created int64
	var extra string
	err := row.Scan(&v.ID, &v.NodeID, &v.Name, &v.Runtime, &v.Software, &v.Kind, &v.MCVersion, &v.Build, &v.MemoryMB, &v.Port,
		&v.Hostname, &v.JavaMajor, &v.Launch, &v.InstallState, &v.InstallError, &v.Sleep, &v.WakeMode, &v.IdleMinutes, &v.OfflineMOTD, &v.CPULimit, &v.DockerImage, &v.DockerRelaxed, &v.Autostart, &v.Bedrock, &extra, &v.LimboOpLogs, &v.LimboWatermark, &v.LimboWorld, &v.JavaPreset, &v.JavaExtra, &v.DiskQuotaMB, &v.DiskStopMinutes, &v.PluginPorts, &v.Category, &v.CrashRestart, &v.CrashMax, &v.CrashWindowMinutes, &v.CopyOf, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	v.CreatedAt = time.Unix(created, 0).UTC()
	v.ExtraPorts = []serverrt.Port{}
	_ = json.Unmarshal([]byte(extra), &v.ExtraPorts) // a broken value counts as none
	return &v, nil
}

func (s *Store) Servers(ctx context.Context) ([]*Server, error) {
	return s.queryServers(ctx, `SELECT `+serverCols+` FROM servers ORDER BY name`)
}

func (s *Store) ServersOnNode(ctx context.Context, nodeID string) ([]*Server, error) {
	return s.queryServers(ctx, `SELECT `+serverCols+` FROM servers WHERE node_id = ? ORDER BY name`, nodeID)
}

func (s *Store) queryServers(ctx context.Context, q string, args ...any) ([]*Server, error) {
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Server{}
	for rows.Next() {
		v, err := scanServer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func (s *Store) Server(ctx context.Context, id string) (*Server, error) {
	return scanServer(s.db.QueryRowContext(ctx, `SELECT `+serverCols+` FROM servers WHERE id = ?`, id))
}

// CreateServer inserts v (ID and CreatedAt are filled in) and records who accepted the EULA.
func (s *Store) CreateServer(ctx context.Context, v *Server, eulaBy string) error {
	v.ID = NewID()
	v.CreatedAt = time.Now().UTC()
	t := v.CreatedAt.Unix()
	var by, at any
	if eulaBy != "" {
		by, at = eulaBy, t
	}
	if v.WakeMode == "" {
		v.WakeMode = WakeLimbo
	}
	if v.IdleMinutes == 0 {
		v.IdleMinutes = 30
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO servers (id, node_id, name, runtime, software, kind, mc_version, build, memory_mb, port,
		hostname, java_major, launch, install_state, install_error, eula_accepted_by, eula_accepted_at, created_at, updated_at,
		sleep, wake_mode, idle_minutes, offline_motd, cpu_limit, docker_image, docker_relaxed, disk_quota_mb, category)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		v.ID, v.NodeID, v.Name, v.Runtime, v.Software, v.Kind, v.MCVersion, v.Build, v.MemoryMB, v.Port,
		v.Hostname, v.JavaMajor, v.Launch, v.InstallState, by, at, t, t,
		v.Sleep, v.WakeMode, v.IdleMinutes, v.OfflineMOTD, v.CPULimit, v.DockerImage, v.DockerRelaxed, v.DiskQuotaMB, v.Category)
	if isUnique(err) {
		return ErrConflict
	}
	if err == nil {
		// the columns' defaults
		v.PluginPorts = true
		v.CrashRestart, v.CrashMax, v.CrashWindowMinutes = true, 3, 10
	}
	return err
}

// SetInstallResult stores the outcome of an install and what it resolved.
func (s *Store) SetInstallResult(ctx context.Context, id, state, errMsg, mcVersion, build string, javaMajor int, launch string) error {
	return s.execOne(ctx, `UPDATE servers SET install_state = ?, install_error = ?, mc_version = ?, build = ?, java_major = ?, launch = ?, updated_at = ?
		WHERE id = ?`, state, errMsg, mcVersion, build, javaMajor, launch, now(), id)
}

func (s *Store) SetInstallState(ctx context.Context, id, state string) error {
	return s.execOne(ctx, `UPDATE servers SET install_state = ?, install_error = '', updated_at = ? WHERE id = ?`, state, now(), id)
}

func (s *Store) UpdateServerSettings(ctx context.Context, id, name, hostname string, memoryMB int) error {
	return s.execOne(ctx, `UPDATE servers SET name = ?, hostname = ?, memory_mb = ?, updated_at = ? WHERE id = ?`, name, hostname, memoryMB, now(), id)
}

// UpdateServerRuntime saves the runtime and its Docker settings.
func (s *Store) UpdateServerRuntime(ctx context.Context, id, runtime string, cpuLimit float64, image string, relaxed bool) error {
	return s.execOne(ctx, `UPDATE servers SET runtime = ?, cpu_limit = ?, docker_image = ?, docker_relaxed = ?, updated_at = ? WHERE id = ?`,
		runtime, cpuLimit, image, relaxed, now(), id)
}

// SetAutostart saves whether the server starts with the panel.
func (s *Store) SetAutostart(ctx context.Context, id string, on bool) error {
	return s.execOne(ctx, `UPDATE servers SET autostart = ?, updated_at = ? WHERE id = ?`, on, now(), id)
}

// SetBedrock saves whether Bedrock players may join the server.
func (s *Store) SetBedrock(ctx context.Context, id string, on bool) error {
	return s.execOne(ctx, `UPDATE servers SET bedrock = ?, updated_at = ? WHERE id = ?`, on, now(), id)
}

// UpdateServerSleep saves the proxy settings of a server.
func (s *Store) UpdateServerSleep(ctx context.Context, id string, sleep bool, wakeMode string, idleMinutes int, offlineMOTD string, limboOpLogs, limboWatermark bool) error {
	return s.execOne(ctx, `UPDATE servers SET sleep = ?, wake_mode = ?, idle_minutes = ?, offline_motd = ?, limbo_op_logs = ?, limbo_watermark = ?, updated_at = ? WHERE id = ?`,
		sleep, wakeMode, idleMinutes, offlineMOTD, limboOpLogs, limboWatermark, now(), id)
}

// SetLimboWorld saves where players wait in the limbo (void, room, custom).
func (s *Store) SetLimboWorld(ctx context.Context, id, world string) error {
	return s.execOne(ctx, `UPDATE servers SET limbo_world = ?, updated_at = ? WHERE id = ?`, world, now(), id)
}

func (s *Store) DeleteServer(ctx context.Context, id string) error {
	return s.execOne(ctx, `DELETE FROM servers WHERE id = ?`, id)
}

// SetExtraPorts saves the ports a server opens besides its game port.
func (s *Store) SetExtraPorts(ctx context.Context, id string, ports []serverrt.Port) error {
	if ports == nil {
		ports = []serverrt.Port{}
	}
	b, err := json.Marshal(ports)
	if err != nil {
		return err
	}
	return s.execOne(ctx, `UPDATE servers SET extra_ports = ?, updated_at = ? WHERE id = ?`, string(b), now(), id)
}

// SetCategory moves a server to a category of the server list ("" = none).
func (s *Store) SetCategory(ctx context.Context, id, category string) error {
	return s.execOne(ctx, `UPDATE servers SET category = ?, updated_at = ? WHERE id = ?`, category, now(), id)
}

// SetPluginPorts turns forwarding the ports a server's plugins open on or off.
func (s *Store) SetPluginPorts(ctx context.Context, id string, on bool) error {
	return s.execOne(ctx, `UPDATE servers SET plugin_ports = ?, updated_at = ? WHERE id = ?`, on, now(), id)
}

// CloneServer inserts a copy of the server src as v: v names the new
// server's ID (filled in), node, name, port and install state; every other
// setting is copied from src's row, except what must not carry over to a
// copy: the hostname, autostart, Bedrock, extra ports and the disk quota
// (v.DiskQuotaMB). copyOf links the copy to src ("" = a plain copy).
func (s *Store) CloneServer(ctx context.Context, src string, v *Server, copyOf, eulaBy string) error {
	v.ID = NewID()
	v.CreatedAt = time.Now().UTC()
	t := v.CreatedAt.Unix()
	var by, at any
	if eulaBy != "" {
		by, at = eulaBy, t
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO servers (id, node_id, name, runtime, software, kind, mc_version, build, memory_mb, port,
		hostname, java_major, launch, install_state, install_error, eula_accepted_by, eula_accepted_at, created_at, updated_at,
		sleep, wake_mode, idle_minutes, offline_motd, cpu_limit, docker_image, docker_relaxed, autostart, bedrock, extra_ports,
		limbo_op_logs, limbo_watermark, limbo_world, java_preset, java_extra, disk_quota_mb, disk_stop_minutes, plugin_ports, category, crash_restart, crash_max, crash_window_minutes, copy_of)
		SELECT ?, ?, ?, runtime, software, kind, mc_version, build, memory_mb, ?,
		'', java_major, launch, ?, '', ?, ?, ?, ?,
		sleep, wake_mode, idle_minutes, offline_motd, cpu_limit, docker_image, docker_relaxed, 0, 0, '[]',
		limbo_op_logs, limbo_watermark, CASE WHEN limbo_world = 'custom' THEN 'void' ELSE limbo_world END, java_preset, java_extra, ?, disk_stop_minutes, plugin_ports, category, crash_restart, crash_max, crash_window_minutes, ?
		FROM servers WHERE id = ?`,
		v.ID, v.NodeID, v.Name, v.Port, v.InstallState, by, at, t, t, v.DiskQuotaMB, copyOf, src)
	if err != nil {
		return err
	}
	got, err := s.Server(ctx, v.ID)
	if err != nil {
		return err
	}
	*v = *got
	return nil
}

// MoveServer puts a server on another node with its port there, in one step:
// the move is done the moment this succeeds.
func (s *Store) MoveServer(ctx context.Context, id, nodeID string, port int) error {
	return s.execOne(ctx, `UPDATE servers SET node_id = ?, port = ?, updated_at = ? WHERE id = ?`, nodeID, port, now(), id)
}

// SetCopyOf links a server to the server it is a test copy of ("" = none).
func (s *Store) SetCopyOf(ctx context.Context, id, copyOf string) error {
	return s.execOne(ctx, `UPDATE servers SET copy_of = ?, updated_at = ? WHERE id = ?`, copyOf, now(), id)
}

// UsedPorts returns the ports taken on a node: game ports, databases and
// every server's extra ports (either protocol).
func (s *Store) UsedPorts(ctx context.Context, nodeID string) (map[int]bool, error) {
	out, err := s.usedGamePorts(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	list, err := s.ServersOnNode(ctx, nodeID)
	if err != nil {
		return nil, err
	}
	for _, v := range list {
		for _, p := range v.ExtraPorts {
			out[p.Port] = true
		}
	}
	return out, nil
}

func (s *Store) usedGamePorts(ctx context.Context, nodeID string) (map[int]bool, error) {
	// a server's database takes a port of the same range (on 127.0.0.1)
	rows, err := s.db.QueryContext(ctx, `SELECT port FROM servers WHERE node_id = ?
		UNION SELECT d.host_port FROM server_databases d JOIN servers v ON v.id = d.server_id WHERE v.node_id = ?`, nodeID, nodeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]bool{}
	for rows.Next() {
		var p int
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out[p] = true
	}
	return out, rows.Err()
}

// Spec is the part of the record the server runtime needs.
func (v *Server) Spec() *serverrt.Server {
	return &serverrt.Server{
		ID: v.ID, Name: v.Name, Runtime: v.Runtime, Software: v.Software, Kind: v.Kind,
		MCVersion: v.MCVersion, Build: v.Build, MemoryMB: v.MemoryMB, Port: v.Port, JavaMajor: v.JavaMajor,
		Launch: v.Launch, InstallState: v.InstallState, CPULimit: v.CPULimit, DockerImage: v.DockerImage,
		DockerRelaxed: v.DockerRelaxed, Autostart: v.Autostart, ExtraPorts: v.ExtraPorts, NoPluginPorts: !v.PluginPorts,
		JVMArgs: v.JVMArgs(),
	}
}

// JVMArgs resolves the preset (for the current heap and Java) and the extra
// flags. Both were checked on save; a preset that no longer fits (Java
// changed) is left out.
func (v *Server) JVMArgs() []string {
	args, _ := serverrt.PresetFlags(v.JavaPreset, v.Kind, v.MemoryMB, v.JavaMajor)
	extra, err := serverrt.ParseExtraJVM(v.JavaExtra)
	if err == nil {
		args = append(args, extra...)
	}
	return args
}

// SetJavaFlags saves a server's JVM flag preset and extra flags.
func (s *Store) SetJavaFlags(ctx context.Context, id, preset, extra string) error {
	return s.execOne(ctx, `UPDATE servers SET java_preset = ?, java_extra = ?, updated_at = ? WHERE id = ?`, preset, extra, now(), id)
}

// SetDiskQuota saves a server's disk quota (MB, 0 = unlimited) and how many
// minutes it may run over it before it is stopped (0 = never).
func (s *Store) SetDiskQuota(ctx context.Context, id string, quotaMB, stopMinutes int) error {
	return s.execOne(ctx, `UPDATE servers SET disk_quota_mb = ?, disk_stop_minutes = ?, updated_at = ? WHERE id = ?`, quotaMB, stopMinutes, now(), id)
}

// SetCrashRestart saves the restart-after-a-crash policy of a server.
func (s *Store) SetCrashRestart(ctx context.Context, id string, on bool, maxRestarts, windowMinutes int) error {
	return s.execOne(ctx, `UPDATE servers SET crash_restart = ?, crash_max = ?, crash_window_minutes = ?, updated_at = ? WHERE id = ?`, on, maxRestarts, windowMinutes, now(), id)
}

// DiskQuotaBytes is the quota in bytes, 0 when unlimited.
func (v *Server) DiskQuotaBytes() int64 {
	if v.DiskQuotaMB <= 0 {
		return 0
	}
	return int64(v.DiskQuotaMB) << 20
}

// Specs converts a list of records.
func Specs(list []*Server) []*serverrt.Server {
	out := make([]*serverrt.Server, len(list))
	for i, v := range list {
		out[i] = v.Spec()
	}
	return out
}
