package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/countdown"
	"github.com/Craterium/Craterium/internal/crashwatch"
	"github.com/Craterium/Craterium/internal/gameproxy/limbo"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/quota"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/craterapi"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

const (
	portRangeStart = 30000
	portRangeEnd   = 39999
)

var (
	hostnameRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	slugRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	versionRe  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$`)
)

// SetRuntime wires the process manager of the local node and, through the
// hub, the runtimes of remote nodes.
func (s *Server) SetRuntime(rt *serverrt.Manager, localNodeID string) {
	s.rt = rt
	s.localNode = localNodeID
	var local nodes.Runtime
	if rt != nil {
		local = nodes.NewLocal(rt)
	}
	s.nodes = nodes.NewRegistry(localNodeID, local, func(id string) nodes.Runtime {
		if r := s.hub.Remote(id); r != nil {
			return r
		}
		return nil
	})
}

// Nodes is the registry of node runtimes (for the game proxy).
func (s *Server) Nodes() *nodes.Registry { return s.nodes }

type serverView struct {
	*store.Server
	NodeName  string         `json:"node_name"`
	State     serverrt.State `json:"state"`
	StartedAt *time.Time     `json:"started_at"`
	// Address is what players type in the client; "" without a hostname or proxy.
	Address string `json:"address"`
	// Players routed by the built-in proxy right now (-1 when the proxy is off).
	Players int `json:"players"`
	// MaxPlayers from the server's config file (-1 = unknown); see network.go.
	MaxPlayers int `json:"max_players"`
	// DefaultServer: players who connect by IP or an unknown name join it.
	DefaultServer bool `json:"default_server"`
	// Rights of the signed-in user on this server (role plus grants, access.go)
	Rights []string `json:"rights"`
	// Disk is the folder's usage and quota as last measured (quota.go).
	Disk quota.Status `json:"disk"`
	// CopyOfName is the name of the server this one is a test copy of ("" =
	// not a copy, or that server was deleted); see transfer.go.
	CopyOfName string `json:"copy_of_name"`
	// AutoRestart is a pending or abandoned restart after a crash (nil:
	// none); LastCrash names the latest crash the panel analysed (crash.go).
	AutoRestart *crashwatch.Status `json:"auto_restart"`
	LastCrash   *crashwatch.Brief  `json:"last_crash"`
	// Countdown is a restart or stop that warns players first (nil: none;
	// see countdown.go). Always present, so a panel that shows this server
	// through a share can tell that the owner knows warnings.
	Countdown *countdown.Status `json:"countdown"`
	// Notice explains an answer to a power request that did something else
	// than asked (a warning skipped because nobody was online).
	Notice string `json:"notice,omitempty"`
}

// viewServerFor is viewServer with the signed-in user's rights.
func (s *Server) viewServerFor(r *http.Request, v *store.Server, nodes map[string]string) serverView {
	sv := s.viewServer(v, nodes)
	sv.Rights = s.rightsOn(r, v)
	return sv
}

// defaultServer is the id of the proxy's default server ("" = none).
func (s *Server) defaultServer() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	kv, err := s.store.Settings(ctx)
	if err != nil {
		return ""
	}
	return kv[store.SettingDefaultServer]
}

func (s *Server) viewServer(v *store.Server, nodes map[string]string) serverView {
	sv := serverView{Server: v, NodeName: nodes[v.NodeID], State: serverrt.StateStopped, Players: -1, MaxPlayers: s.netw.limits.peek(v.ID), DefaultServer: s.defaultServer() == v.ID,
		Disk: s.quota.Status(v), AutoRestart: s.crash.Status(v.ID), LastCrash: s.crash.Brief(v.ID),
		Countdown: s.cd.Status(v.ID)}
	if v.CopyOf != "" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if src, err := s.store.Server(ctx, v.CopyOf); err == nil {
			sv.CopyOfName = src.Name
		}
		cancel()
	}
	if s.proxy != nil {
		sv.Players = s.players(v.ID)
		if v.Hostname != "" {
			sv.Address = v.Hostname
			if port := s.proxyPort(); port != 0 && port != 25565 {
				sv.Address += ":" + strconv.Itoa(port)
			}
		}
	}
	if rt := s.nodes.For(v.NodeID); rt != nil {
		st, at := rt.Status(v.ID)
		sv.State = st
		if !at.IsZero() && (st == serverrt.StateRunning || st == serverrt.StateStarting || st == serverrt.StateStopping) {
			sv.StartedAt = &at
		}
	}
	return sv
}

func (s *Server) nodeNames(ctx context.Context) map[string]string {
	out := map[string]string{}
	if nodes, err := s.store.Nodes(ctx); err == nil {
		for _, n := range nodes {
			out[n.ID] = n.Name
		}
	}
	return out
}

func (s *Server) listServers(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.Servers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	names := s.nodeNames(r.Context())
	s.loadPlayerLimits(r.Context(), list)
	out := make([]any, 0, len(list))
	t := tokenFrom(r)
	for _, v := range list {
		if t != nil && !t.AllowsServer(v.ID) || !s.can(r, v, store.RightView) {
			continue
		}
		out = append(out, s.viewServerFor(r, v, names))
	}
	// servers other panels share with this one, for signed-in users (share_remote.go)
	if u := userFrom(r); t == nil && shareFromCtx(r.Context()) == nil && u != nil {
		for _, e := range s.remoteList(r.Context()) {
			if rights := s.localRemoteRights(r.Context(), u, &e.rs); len(rights) > 0 {
				out = append(out, s.remoteView(&e, rights, nil))
			}
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// loadServer fetches {id} and makes sure this panel can run it.
func (s *Server) loadServer(w http.ResponseWriter, r *http.Request) *store.Server {
	v, err := s.store.Server(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "Server not found.")
		return nil
	}
	if err != nil {
		s.internal(w, r, err)
		return nil
	}
	return v
}

// runtimeFor returns the runtime of the server's node.
func (s *Server) runtimeFor(w http.ResponseWriter, v *store.Server) nodes.Runtime {
	rt := s.nodes.For(v.NodeID)
	if rt == nil {
		problem(w, http.StatusConflict, "This server's node has no runtime. Turn on the local node or connect the node's agent.")
	}
	return rt
}

func (s *Server) getServer(w http.ResponseWriter, r *http.Request) {
	if v := s.loadServer(w, r); v != nil {
		s.loadPlayerLimits(r.Context(), []*store.Server{v})
		writeJSON(w, http.StatusOK, s.viewServerFor(r, v, s.nodeNames(r.Context())))
	}
}

func (s *Server) createServer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name       string `json:"name"`
		NodeID     string `json:"node_id"`
		Runtime    string `json:"runtime"`
		Software   string `json:"software"`
		Version    string `json:"version"`
		Build      string `json:"build"`
		MemoryMB   int    `json:"memory_mb"`
		Hostname   string `json:"hostname"`
		AcceptEULA bool   `json:"accept_eula"`
		// Docker runtime
		CPULimit      float64 `json:"cpu_limit"`
		DockerImage   string  `json:"docker_image"`
		DockerRelaxed bool    `json:"docker_relaxed"`
		// AllowUnverified: the admin confirmed a jar without a sha256 (see checkVerified)
		AllowUnverified bool `json:"allow_unverified"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Hostname = strings.ToLower(strings.TrimSpace(in.Hostname))
	if in.Version == "" {
		in.Version = "latest"
	}
	if in.Build == "" {
		in.Build = "latest"
	}
	switch {
	case in.Name == "" || utf8.RuneCountInString(in.Name) > 48:
		problem(w, http.StatusUnprocessableEntity, "Server names are 1 to 48 characters.")
		return
	case !slugRe.MatchString(in.Software):
		problem(w, http.StatusUnprocessableEntity, "Pick a server software.")
		return
	case !versionRe.MatchString(in.Version) || !versionRe.MatchString(in.Build):
		problem(w, http.StatusUnprocessableEntity, "Pick a version.")
		return
	case in.Hostname != "" && !hostnameRe.MatchString(in.Hostname):
		problem(w, http.StatusUnprocessableEntity, "The hostname must be a domain like survival.example.com.")
		return
	case in.MemoryMB < 256 || in.MemoryMB > 1024*1024:
		problem(w, http.StatusUnprocessableEntity, "Give the server at least 256 MB of RAM.")
		return
	}
	if in.Runtime == "" {
		in.Runtime = "native"
	}
	if in.Runtime != "native" && in.Runtime != "docker" {
		problem(w, http.StatusUnprocessableEntity, "Runtime must be docker or native.")
		return
	}
	if msg := validDocker(in.CPULimit, &in.DockerImage); msg != "" {
		problem(w, http.StatusUnprocessableEntity, msg)
		return
	}

	node, err := s.store.Node(r.Context(), in.NodeID)
	if errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusUnprocessableEntity, "Pick a node.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	nrt := s.nodes.For(node.ID)
	if nrt == nil {
		problem(w, http.StatusConflict, "This node has no runtime. Turn on the local node or install the agent on the node.")
		return
	}
	if !s.nodes.IsLocal(node.ID) {
		if on, _ := s.hub.Online(node.ID); !on {
			problem(w, http.StatusConflict, "The node is offline: its agent is not connected.")
			return
		}
	}
	if in.Runtime == "docker" && !nrt.HasDocker() {
		problem(w, http.StatusConflict, "Docker is not available on this node. Install Docker and give the panel access to its socket, or use native Java.")
		return
	}

	// check the software and version against the Craterium API before creating anything
	e, err := s.settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	list, err := s.api.Software(ctx, e.CrateriumAPI)
	if err != nil {
		problem(w, http.StatusBadGateway, "The Craterium API is not reachable: "+err.Error())
		return
	}
	kind := ""
	for _, sw := range list {
		if sw.ID == in.Software {
			if !sw.DownloadsAvailable {
				problem(w, http.StatusUnprocessableEntity, sw.Name+" is listed but cannot be downloaded from this Craterium API.")
				return
			}
			kind = sw.Category
		}
	}
	if kind == "" {
		problem(w, http.StatusUnprocessableEntity, "Unknown software "+in.Software+".")
		return
	}
	b, err := s.api.Build(ctx, e.CrateriumAPI, in.Software, in.Version, in.Build)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("%s %s was not found on the Craterium API.", in.Software, in.Version))
		return
	}
	art, err := b.Artifact()
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	if !checkVerified(w, art, in.AllowUnverified) {
		return
	}
	eulaRequired := b.EULA != nil && b.EULA.Required
	if eulaRequired && !in.AcceptEULA {
		problem(w, http.StatusUnprocessableEntity, "Accept the Minecraft EULA to create this server.")
		return
	}
	if kind != "proxy" && !in.AcceptEULA {
		// every Minecraft server needs eula=true, whatever the software's own license says
		problem(w, http.StatusUnprocessableEntity, "Accept the Minecraft EULA to create this server.")
		return
	}

	port, err := s.freePort(r.Context(), node.ID, s.nodes.IsLocal(node.ID))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	v := &store.Server{
		NodeID: node.ID, Name: in.Name, Runtime: in.Runtime, Software: in.Software, Kind: kind,
		MCVersion: in.Version, Build: in.Build, MemoryMB: in.MemoryMB, Port: port, Hostname: in.Hostname,
		InstallState: store.InstallPending,
		CPULimit:     in.CPULimit, DockerImage: in.DockerImage, DockerRelaxed: in.DockerRelaxed,
		DiskQuotaMB: s.cfg.Quota.DefaultMB,
	}
	eulaBy := ""
	if in.AcceptEULA {
		eulaBy = userFrom(r).ID
	}
	if err := s.store.CreateServer(r.Context(), v, eulaBy); errors.Is(err, store.ErrConflict) {
		problem(w, http.StatusConflict, "That hostname is already used by another server.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	s.proxyChanged()
	s.store.Audit(r.Context(), userFrom(r).ID, "server.created", v.ID, fmt.Sprintf("%s %s %s eula=%t%s", v.Name, v.Software, v.MCVersion, in.AcceptEULA, unverifiedNote(art, in.AllowUnverified)))
	spec := v.Spec()
	spec.AllowUnverified = in.AllowUnverified
	nrt.Install(spec, in.AcceptEULA)
	v.InstallState = store.InstallInstalling
	writeJSON(w, http.StatusCreated, s.viewServerFor(r, v, map[string]string{node.ID: node.Name}))
}

// freePort picks the lowest port in the node range that no server uses and,
// on the local node, that is free on this host. (Remote servers sit behind
// the agent's stream and bind to loopback; only the node's own servers count.)
func (s *Server) freePort(ctx context.Context, nodeID string, local bool) (int, error) {
	used, err := s.store.UsedPorts(ctx, nodeID)
	if err != nil {
		return 0, err
	}
	for p := portRangeStart; p <= portRangeEnd; p++ {
		if used[p] {
			continue
		}
		if !local {
			return p, nil
		}
		ln, err := net.Listen("tcp", fmt.Sprintf(":%d", p))
		if err != nil {
			continue
		}
		ln.Close()
		return p, nil
	}
	return 0, errors.New("no free port left in 30000-39999")
}

// imageRe is a Docker image reference: [registry[:port]/]path[:tag][@sha256:digest]
var imageRe = regexp.MustCompile(`^([a-z0-9.-]+(:[0-9]+)?/)?[a-z0-9]+([._/-][a-z0-9]+)*(:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127})?(@sha256:[a-f0-9]{64})?$`)

// validDocker checks the Docker settings; it trims the image in place.
func validDocker(cpu float64, image *string) string {
	*image = strings.TrimSpace(*image)
	if cpu < 0 || cpu > 512 || math.IsNaN(cpu) {
		return "The CPU limit is a number of cores, e.g. 2 or 1.5; 0 means unlimited."
	}
	if *image != "" && (len(*image) > 255 || !imageRe.MatchString(*image)) {
		return "That is not a Docker image reference, e.g. eclipse-temurin:21-jre."
	}
	return ""
}

func (s *Server) updateServer(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	var in struct {
		Name           *string `json:"name"`
		Hostname       *string `json:"hostname"`
		MemoryMB       *int    `json:"memory_mb"`
		Sleep          *bool   `json:"sleep"`
		WakeMode       *string `json:"wake_mode"`
		IdleMinutes    *int    `json:"idle_minutes"`
		OfflineMOTD    *string `json:"offline_motd"`
		LimboOpLogs    *bool   `json:"limbo_op_logs"`
		LimboWatermark *bool   `json:"limbo_watermark"`
		LimboWorld     *string `json:"limbo_world"`
		Autostart      *bool   `json:"autostart"`
		// DefaultServer makes this the proxy's default server (false: no default)
		DefaultServer *bool `json:"default_server"`
		// runtime; changing it needs a stopped server
		Runtime       *string  `json:"runtime"`
		CPULimit      *float64 `json:"cpu_limit"`
		DockerImage   *string  `json:"docker_image"`
		DockerRelaxed *bool    `json:"docker_relaxed"`
		// ExtraPorts replaces the list; applies at the next start
		ExtraPorts *[]serverrt.Port `json:"extra_ports"`
		// PluginPorts forwards the ports plugins open in Docker from the host
		PluginPorts *bool `json:"plugin_ports"`
		// Java flags; admins only (a flag can load code into the JVM)
		JavaPreset *string `json:"java_preset"`
		JavaExtra  *string `json:"java_extra"`
		// disk quota in MB (0 = unlimited) and the grace before a server over
		// it is stopped (0 = never); admins only
		DiskQuotaMB     *int `json:"disk_quota_mb"`
		DiskStopMinutes *int `json:"disk_stop_minutes"`
		// Category groups the server in the server list ("" = none)
		Category *string `json:"category"`
		// restart after a crash (crash.go)
		CrashRestart       *bool `json:"crash_restart"`
		CrashMax           *int  `json:"crash_max"`
		CrashWindowMinutes *int  `json:"crash_window_minutes"`
	}
	if !decode(w, r, &in) {
		return
	}
	// the route lets settings or resources in; resources alone covers RAM and CPU
	if !s.can(r, v, store.RightSettings) {
		raw, _ := json.Marshal(in)
		var fields map[string]any
		json.Unmarshal(raw, &fields)
		for k, x := range fields {
			if x != nil && k != "memory_mb" && k != "cpu_limit" {
				s.deny(w, r, v, store.RightSettings)
				return
			}
		}
	}
	if in.Category != nil {
		c, msg := cleanCategory(*in.Category)
		if msg != "" {
			problem(w, http.StatusUnprocessableEntity, msg)
			return
		}
		in.Category = &c
	}
	rtName, cpu, image, relaxed := v.Runtime, v.CPULimit, v.DockerImage, v.DockerRelaxed
	if in.Runtime != nil {
		rtName = *in.Runtime
	}
	if in.CPULimit != nil {
		cpu = *in.CPULimit
	}
	if in.DockerImage != nil {
		image = *in.DockerImage
	}
	if in.DockerRelaxed != nil {
		relaxed = *in.DockerRelaxed
	}
	runtimeChanged := rtName != v.Runtime || cpu != v.CPULimit || image != v.DockerImage || relaxed != v.DockerRelaxed
	// the settings right covers name, hostname, autostart and sleep. Memory and
	// the CPU limit need the resources right (admins hand it out per server, the
	// UI warns that it lets the user take RAM and CPU from the node). The
	// runtime and image (switching to native would turn a files.write grant
	// into code execution as the panel user) and the panel-wide default server
	// stay with admins.
	if userFrom(r).Role != store.RoleAdmin {
		memChanged := in.MemoryMB != nil && *in.MemoryMB != v.MemoryMB
		if (memChanged || cpu != v.CPULimit) && !s.can(r, v, store.RightResources) {
			problem(w, http.StatusForbidden, "Changing RAM and the CPU limit needs the Resources right on this server.")
			return
		}
		engineChanged := rtName != v.Runtime || image != v.DockerImage || relaxed != v.DockerRelaxed
		defChanged := in.DefaultServer != nil && *in.DefaultServer != (s.defaultServer() == v.ID)
		// extra ports open ports on the host to the internet
		portsChanged := in.ExtraPorts != nil && !slices.Equal(*in.ExtraPorts, v.ExtraPorts) ||
			in.PluginPorts != nil && *in.PluginPorts != v.PluginPorts
		javaChanged := in.JavaPreset != nil && *in.JavaPreset != v.JavaPreset || in.JavaExtra != nil && *in.JavaExtra != v.JavaExtra
		// the quota is what a hosting admin sells; an operator raising it would defeat it
		quotaChanged := in.DiskQuotaMB != nil && *in.DiskQuotaMB != v.DiskQuotaMB || in.DiskStopMinutes != nil && *in.DiskStopMinutes != v.DiskStopMinutes
		if engineChanged || defChanged || portsChanged || javaChanged || quotaChanged {
			problem(w, http.StatusForbidden, "Only admins change the runtime, Java flags, ports, the disk quota and the default server.")
			return
		}
	}
	if runtimeChanged {
		if rtName != "native" && rtName != "docker" {
			problem(w, http.StatusUnprocessableEntity, "Runtime must be docker or native.")
			return
		}
		if msg := validDocker(cpu, &image); msg != "" {
			problem(w, http.StatusUnprocessableEntity, msg)
			return
		}
		nrt := s.nodes.For(v.NodeID)
		if rtName == "docker" && (nrt == nil || !nrt.HasDocker()) {
			problem(w, http.StatusConflict, "Docker is not available on this node.")
			return
		}
		if nrt == nil {
			problem(w, http.StatusConflict, "This server's node has no runtime.")
			return
		}
		if st, _ := nrt.Status(v.ID); st != serverrt.StateStopped && st != serverrt.StateCrashed && st != serverrt.StateFailed {
			problem(w, http.StatusConflict, "Stop the server before changing its runtime or limits.")
			return
		}
	}
	sleep, wake, idle, motd, opLogs, mark := v.Sleep, v.WakeMode, v.IdleMinutes, v.OfflineMOTD, v.LimboOpLogs, v.LimboWatermark
	if in.LimboWatermark != nil {
		mark = *in.LimboWatermark
	}
	if in.LimboOpLogs != nil {
		opLogs = *in.LimboOpLogs
	}
	limboWorld := v.LimboWorld
	if in.LimboWorld != nil {
		limboWorld = *in.LimboWorld
		if limboWorld != limbo.WorldVoid && limboWorld != limbo.WorldRoom && limboWorld != limbo.WorldCustom {
			problem(w, http.StatusUnprocessableEntity, "The limbo world must be void, room or custom.")
			return
		}
	}
	if in.Sleep != nil {
		sleep = *in.Sleep
	}
	if in.WakeMode != nil {
		wake = *in.WakeMode
		if wake != store.WakeLimbo && wake != store.WakeHold && wake != store.WakeKick {
			problem(w, http.StatusUnprocessableEntity, "Wake mode must be limbo, hold or kick.")
			return
		}
	}
	if in.IdleMinutes != nil {
		idle = *in.IdleMinutes
		if idle < 1 || idle > 24*60 {
			problem(w, http.StatusUnprocessableEntity, "Idle time must be 1 minute to 24 hours.")
			return
		}
	}
	if in.OfflineMOTD != nil {
		motd = strings.TrimRight(*in.OfflineMOTD, "\n ")
		if utf8.RuneCountInString(motd) > 256 || strings.Count(motd, "\n") > 1 {
			problem(w, http.StatusUnprocessableEntity, "The offline message is at most two lines and 256 characters.")
			return
		}
	}
	preset, jextra := v.JavaPreset, v.JavaExtra
	if in.JavaPreset != nil {
		preset = *in.JavaPreset
	}
	if in.JavaExtra != nil {
		jextra = strings.Join(strings.Fields(*in.JavaExtra), " ")
	}
	if preset != v.JavaPreset || jextra != v.JavaExtra {
		if _, err := serverrt.PresetFlags(preset, v.Kind, v.MemoryMB, v.JavaMajor); err != nil {
			problem(w, http.StatusUnprocessableEntity, "Java flags: "+err.Error()+".")
			return
		}
		if _, err := serverrt.ParseExtraJVM(jextra); err != nil {
			problem(w, http.StatusUnprocessableEntity, "Java flags: "+err.Error()+".")
			return
		}
	}
	quotaMB, stopMin := v.DiskQuotaMB, v.DiskStopMinutes
	if in.DiskQuotaMB != nil {
		quotaMB = *in.DiskQuotaMB
		if quotaMB < 0 || quotaMB > maxDiskQuotaMB {
			problem(w, http.StatusUnprocessableEntity, "The disk quota must be 0 (unlimited) to 64 TB.")
			return
		}
	}
	if in.DiskStopMinutes != nil {
		stopMin = *in.DiskStopMinutes
		if stopMin < 0 || stopMin > maxDiskStopMinutes {
			problem(w, http.StatusUnprocessableEntity, "The time before a server over its quota is stopped must be 0 (never) to 7 days.")
			return
		}
	}
	crashOn, crashMax, crashWindow := v.CrashRestart, v.CrashMax, v.CrashWindowMinutes
	if in.CrashRestart != nil {
		crashOn = *in.CrashRestart
	}
	if in.CrashMax != nil {
		crashMax = *in.CrashMax
		if crashMax < 1 || crashMax > crashwatch.MaxRestarts {
			problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("Restarts after a crash must be 1 to %d.", crashwatch.MaxRestarts))
			return
		}
	}
	if in.CrashWindowMinutes != nil {
		crashWindow = *in.CrashWindowMinutes
		if crashWindow < 1 || crashWindow > crashwatch.MaxWindowMinutes {
			problem(w, http.StatusUnprocessableEntity, "The crash window must be 1 minute to 24 hours.")
			return
		}
	}
	if in.ExtraPorts != nil {
		if msg := s.checkExtraPorts(r.Context(), v, *in.ExtraPorts); msg != "" {
			problem(w, http.StatusUnprocessableEntity, msg)
			return
		}
	}
	name, host, mem := v.Name, v.Hostname, v.MemoryMB
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
		if name == "" || utf8.RuneCountInString(name) > 48 {
			problem(w, http.StatusUnprocessableEntity, "Server names are 1 to 48 characters.")
			return
		}
	}
	if in.Hostname != nil {
		host = strings.ToLower(strings.TrimSpace(*in.Hostname))
		if host != "" && !hostnameRe.MatchString(host) {
			problem(w, http.StatusUnprocessableEntity, "The hostname must be a domain like survival.example.com.")
			return
		}
	}
	if in.MemoryMB != nil {
		mem = *in.MemoryMB
		if mem < 256 || mem > 1024*1024 {
			problem(w, http.StatusUnprocessableEntity, "Give the server between 256 MB and 1 TB of RAM.")
			return
		}
	}
	if err := s.store.UpdateServerSettings(r.Context(), v.ID, name, host, mem); errors.Is(err, store.ErrConflict) {
		problem(w, http.StatusConflict, "That hostname is already used by another server.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	if preset != v.JavaPreset || jextra != v.JavaExtra {
		if err := s.store.SetJavaFlags(r.Context(), v.ID, preset, jextra); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	if runtimeChanged {
		if err := s.store.UpdateServerRuntime(r.Context(), v.ID, rtName, cpu, image, relaxed); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	if sleep != v.Sleep || wake != v.WakeMode || idle != v.IdleMinutes || motd != v.OfflineMOTD || opLogs != v.LimboOpLogs || mark != v.LimboWatermark {
		if err := s.store.UpdateServerSleep(r.Context(), v.ID, sleep, wake, idle, motd, opLogs, mark); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	if limboWorld != v.LimboWorld {
		if err := s.store.SetLimboWorld(r.Context(), v.ID, limboWorld); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	if in.DefaultServer != nil {
		cur := s.defaultServer()
		next := cur
		if *in.DefaultServer {
			next = v.ID
		} else if cur == v.ID {
			next = ""
		}
		if next != cur {
			if err := s.store.SetSettings(r.Context(), map[string]string{store.SettingDefaultServer: next}); err != nil {
				s.internal(w, r, err)
				return
			}
		}
	}
	if quotaMB != v.DiskQuotaMB || stopMin != v.DiskStopMinutes {
		if err := s.store.SetDiskQuota(r.Context(), v.ID, quotaMB, stopMin); err != nil {
			s.internal(w, r, err)
			return
		}
		s.store.Audit(r.Context(), userFrom(r).ID, "server.disk_quota", v.ID, fmt.Sprintf("%d MB, stop after %d min", quotaMB, stopMin))
	}
	if in.PluginPorts != nil && *in.PluginPorts != v.PluginPorts {
		if err := s.store.SetPluginPorts(r.Context(), v.ID, *in.PluginPorts); err != nil {
			s.internal(w, r, err)
			return
		}
		s.store.Audit(r.Context(), userFrom(r).ID, "server.plugin_ports", v.ID, fmt.Sprint(*in.PluginPorts))
	}
	if in.ExtraPorts != nil {
		if err := s.store.SetExtraPorts(r.Context(), v.ID, *in.ExtraPorts); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	if crashOn != v.CrashRestart || crashMax != v.CrashMax || crashWindow != v.CrashWindowMinutes {
		if err := s.store.SetCrashRestart(r.Context(), v.ID, crashOn, crashMax, crashWindow); err != nil {
			s.internal(w, r, err)
			return
		}
		if !crashOn {
			s.crash.Cancel(v.ID, userFrom(r).Username+" (restart after a crash turned off)")
		}
		detail := "off"
		if crashOn {
			detail = fmt.Sprintf("on, %d in %d min", crashMax, crashWindow)
		}
		s.store.Audit(r.Context(), userFrom(r).ID, "server.crash_settings", v.ID, detail)
	}
	if in.Autostart != nil && *in.Autostart != v.Autostart {
		if err := s.store.SetAutostart(r.Context(), v.ID, *in.Autostart); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	if in.Category != nil && *in.Category != v.Category {
		if err := s.store.SetCategory(r.Context(), v.ID, *in.Category); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "server.updated", v.ID, "")
	s.proxyChanged()
	s.getServer(w, r)
}

func (s *Server) deleteServer(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if s.bk != nil && s.bk.Current(v.ID) != nil {
		problem(w, http.StatusConflict, "Wait for the running backup, restore or restart to finish before deleting.")
		return
	}
	if nrt := s.nodes.For(v.NodeID); nrt != nil {
		if err := nrt.Delete(r.Context(), v.ID); errors.Is(err, serverrt.ErrBusy) {
			problem(w, http.StatusConflict, "Wait for the install or restore to finish before deleting.")
			return
		} else if err != nil && s.nodes.IsLocal(v.NodeID) {
			s.internal(w, r, err)
			return
		} else if err != nil {
			problem(w, http.StatusConflict, "The node could not delete the server: "+err.Error()+".")
			return
		}
		// best effort: the records go with the server either way
		s.removeServerDatabase(r.Context(), v)
		s.removePack(v.ID)
		_ = os.Remove(limbo.StructurePath(s.cfg.Data.Dir, v.ID))
		if s.bk != nil {
			if err := s.bk.DeleteServer(r.Context(), v); err != nil {
				s.log.Warn("delete backups of deleted server", "server", v.ID, "err", err)
			}
		}
	}
	if s.defaultServer() == v.ID {
		_ = s.store.SetSettings(r.Context(), map[string]string{store.SettingDefaultServer: ""})
	}
	if err := s.store.DeleteServer(r.Context(), v.ID); err != nil {
		s.internal(w, r, err)
		return
	}
	s.quota.Forget(v.ID)
	s.crash.Forget(v.ID)
	s.proxyChanged()
	s.store.Audit(r.Context(), userFrom(r).ID, "server.deleted", v.ID, v.Name)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) powerServer(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	rt := s.runtimeFor(w, v)
	if rt == nil {
		return
	}
	var in struct {
		Action string `json:"action"`
		// WarnSeconds: warn players in game this long before a restart or
		// stop (0 = now); see countdown.go.
		WarnSeconds int `json:"warn_seconds"`
		// IgnoreMemory starts it although the machine is short of RAM, after
		// an answer with code "low_memory". Needs the resources right.
		IgnoreMemory bool `json:"ignore_memory"`
	}
	if !decode(w, r, &in) {
		return
	}
	if in.IgnoreMemory && !s.can(r, v, store.RightResources) {
		problem(w, http.StatusForbidden, "Starting a server without enough free RAM needs the Resources right.")
		return
	}
	if msg := checkWarn(in.Action, in.WarnSeconds); msg != "" {
		problem(w, http.StatusUnprocessableEntity, msg)
		return
	}
	if in.Action == "start" || in.Action == "restart" {
		if err := s.quota.CheckStart(r.Context(), v); quotaProblem(w, err) {
			return
		}
	}
	u := userFrom(r)
	out := s.powerWarn(context.WithoutCancel(r.Context()), u, rt, v, in.Action, in.WarnSeconds, "")
	if out.status != 0 {
		problem(w, out.status, out.problem)
		return
	}
	if out.started || out.hurried {
		// the countdown does it (and audits it) when its time comes
		writeJSON(w, http.StatusOK, s.viewServerFor(r, v, s.nodeNames(r.Context())))
		return
	}
	var err error
	switch in.Action {
	case "start":
		spec := v.Spec()
		spec.IgnoreMemory = in.IgnoreMemory
		err = rt.Start(spec)
	case "stop":
		// Stop on a crashed server waiting for its automatic restart keeps it down
		if st, _ := rt.Status(v.ID); (st == serverrt.StateCrashed || st == serverrt.StateStopped) && s.crash.Cancel(v.ID, u.Username) {
			s.store.Audit(r.Context(), u.ID, "server.restart_canceled", v.ID, "")
			writeJSON(w, http.StatusOK, s.viewServerFor(r, v, s.nodeNames(r.Context())))
			return
		}
		err = rt.Stop(v.ID)
	case "restart":
		spec := v.Spec()
		spec.IgnoreMemory = in.IgnoreMemory
		err = rt.Restart(spec)
	case "kill":
		// a kill ends a countdown too: there is nothing left to warn about
		if s.cd.Cancel(v.ID, actorName(u)) {
			s.store.Audit(r.Context(), u.ID, "server.countdown_canceled", v.ID, "kill")
		}
		err = rt.Kill(v.ID)
	default:
		problem(w, http.StatusUnprocessableEntity, "Action must be start, stop, restart or kill.")
		return
	}
	if errors.Is(err, serverrt.ErrMemory) {
		problemCode(w, http.StatusConflict, "low_memory", capitalize(err.Error())+".")
		return
	}
	if err != nil {
		problem(w, http.StatusConflict, capitalize(err.Error())+".")
		return
	}
	if in.Action == "start" || in.Action == "restart" {
		s.crash.Reset(v.ID) // a start by a user: the crash count starts over
	}
	detail := ""
	if in.IgnoreMemory {
		detail = "despite low RAM"
	}
	s.store.Audit(r.Context(), u.ID, "server."+in.Action, v.ID, detail)
	sv := s.viewServerFor(r, v, s.nodeNames(r.Context()))
	sv.Notice = out.notice
	writeJSON(w, http.StatusOK, sv)
}

func (s *Server) reinstallServer(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	rt := s.runtimeFor(w, v)
	if rt == nil {
		return
	}
	var in struct {
		AcceptEULA      bool `json:"accept_eula"`
		AllowUnverified bool `json:"allow_unverified"`
	}
	if !decode(w, r, &in) {
		return
	}
	if v.Kind != "proxy" && !in.AcceptEULA {
		problem(w, http.StatusUnprocessableEntity, "Accept the Minecraft EULA to install this server.")
		return
	}
	// ask before the install when the jar has no checksum; if the API cannot
	// be asked now, the install itself refuses an unconfirmed download
	var art *craterapi.Artifact
	if e, err := s.settings(r.Context()); err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
		if b, err := s.api.Build(ctx, e.CrateriumAPI, v.Software, v.MCVersion, v.Build); err == nil {
			art, _ = b.Artifact()
		}
		cancel()
	}
	if art != nil && !checkVerified(w, art, in.AllowUnverified) {
		return
	}
	if st, _ := rt.Status(v.ID); st != serverrt.StateStopped && st != serverrt.StateCrashed && st != serverrt.StateFailed {
		problem(w, http.StatusConflict, "Stop the server before reinstalling.")
		return
	}
	if held := rt.Held(v.ID); held != "" {
		problem(w, http.StatusConflict, "The server is busy: "+held+".")
		return
	}
	spec := v.Spec()
	spec.AllowUnverified = in.AllowUnverified
	rt.Install(spec, in.AcceptEULA)
	s.store.Audit(r.Context(), userFrom(r).ID, "server.reinstall", v.ID, strings.TrimPrefix(unverifiedNote(art, in.AllowUnverified), ", "))
	w.WriteHeader(http.StatusAccepted)
}

// console streams the server console over a WebSocket and accepts commands.
func (s *Server) console(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	rt := s.runtimeFor(w, v)
	if rt == nil {
		return
	}
	u := userFrom(r)
	canWrite := s.can(r, v, store.RightConsole)
	// a changed role or grant closes the socket; the console reconnects with
	// the new rights
	allowed := s.socketCheck(w, r, v, store.RightConsole, canWrite)
	if allowed == nil {
		return
	}
	ws := s.acceptSocket(w, r)
	if ws == nil {
		return
	}
	defer ws.CloseNow()
	ctx := r.Context()

	snap, events, cancel := rt.Subscribe(v.ID)
	defer cancel()
	if err := wsjson.Write(ctx, ws, map[string]any{
		"type": "history", "lines": snap.History, "state": snap.State, "install": snap.Install,
		"can_write": canWrite, "can_command": rt.CanCommand(v.ID),
	}); err != nil {
		return
	}

	go func() {
		for {
			var msg struct {
				Type string `json:"type"`
				Line string `json:"line"`
			}
			if err := wsjson.Read(ctx, ws, &msg); err != nil {
				ws.CloseNow()
				return
			}
			if msg.Type == "command" && canWrite && len(msg.Line) <= 1024 {
				if !allowed() {
					ws.Close(websocket.StatusPolicyViolation, "signed out or rights changed")
					return
				}
				if err := s.runCommand(ctx, u, rt, v, msg.Line); err != nil && !errors.Is(err, serverrt.ErrNotRunning) {
					_ = wsjson.Write(ctx, ws, serverrt.Event{Type: "line", Line: "[31m" + err.Error() + "[0m"})
				}
			}
		}
	}()

	ping := time.NewTicker(30 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-events:
			if err := wsjson.Write(ctx, ws, ev); err != nil {
				return
			}
		case <-ping.C:
			if !allowed() {
				ws.Close(websocket.StatusPolicyViolation, "signed out or rights changed")
				return
			}
			if err := ws.Ping(ctx); err != nil {
				return
			}
		}
	}
}

// catalog passes read-only Craterium API requests through, so the browser never
// talks to a third party directly.
func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	p := "/" + chi.URLParam(r, "*")
	// chi matches on the raw path: refuse escapes, or "%2e%2e" and "%64ownload"
	// would pass the checks below and be decoded upstream
	if strings.ContainsAny(p, "%\\") {
		problem(w, http.StatusNotFound, "Not a catalog path.")
		return
	}
	if !strings.HasPrefix(p, "/software/") && !strings.HasPrefix(p, "/java/") && p != "/software" {
		problem(w, http.StatusNotFound, "Not a catalog path.")
		return
	}
	if strings.Contains(p, "/download") || strings.Contains(p, "/source") || strings.Contains(p, "..") {
		problem(w, http.StatusNotFound, "Downloads are not passed through.")
		return
	}
	e, err := s.settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	q := ""
	if r.URL.RawQuery != "" {
		q = "?" + r.URL.RawQuery
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	status, body, err := s.api.Raw(ctx, e.CrateriumAPI, "/v1"+p+q)
	if err != nil {
		problem(w, http.StatusBadGateway, "The Craterium API is not reachable: "+err.Error())
		return
	}
	ct := "application/json"
	if status >= 400 {
		ct = "application/problem+json"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// ProxyState is what the API needs from the built-in proxy.
type ProxyState interface {
	Invalidate()
}

// SetProxy wires the built-in proxy: routes are reloaded after changes, and
// player counts are shown per server.
func (s *Server) SetProxy(p ProxyState, players func(serverID string) int) {
	s.proxy = p
	s.players = players
}

func (s *Server) proxyChanged() {
	if s.proxy != nil {
		s.proxy.Invalidate()
	}
}

// secretCommands take a password as an argument (AuthMe and similar login
// plugins). The audit log keeps only their name.
var secretCommands = map[string]bool{
	"login": true, "l": true, "log": true, "register": true, "reg": true,
	"changepassword": true, "changepass": true, "changepw": true, "cp": true,
	"authme": true, "unregister": true, "unreg": true, "password": true, "passwd": true,
}

// auditCommand is a console command as written to the audit log.
func auditCommand(line string) string {
	line = strings.TrimSpace(line)
	name, _, hasArgs := strings.Cut(line, " ")
	if hasArgs && secretCommands[strings.ToLower(strings.TrimPrefix(name, "/"))] {
		return name + " [arguments hidden]"
	}
	return line
}
