package serverrt

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
	"github.com/Craterium/Craterium/pkg/progress"
)

// Docker runtime: the server runs in a container from Craterium's Java image
// (or the official Temurin image until ours is published), hardened by default:
// the folder owner's UID, read-only root filesystem, no capabilities,
// no-new-privileges, PID and memory limits, optional CPU limit. The server
// folder is the only writable mount. Containers outlive the panel like native
// servers do; the console reattaches through the Docker API.

const (
	ownImage      = "ghcr.io/craterium/java:temurin-%d"
	fallbackImage = "eclipse-temurin:%d-jre"
	// containerUID is used when the folder belongs to root (the panel runs as root)
	containerUID = 10001
	labelServer  = "app.craterium.server"
	pidsLimit    = 2048
)

var errNoDocker = errors.New("Docker is not available on this node")

// errPullFailedRecently: the image is not here and pulling it failed a short
// while ago; the start does not ask the registry again (see imagefresh.go).
var errPullFailedRecently = errors.New("not available locally, and pulling it failed recently")

// oomScoreAdj: when the host runs out of RAM the kernel ends a game server
// before the system's own services, the panel or a database.
const oomScoreAdj = 500

func containerName(id string) string { return "craterium-" + id }

func (m *Manager) dockerClient() (*dockerapi.Client, DockerHost) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.docker, m.dockerHost
}

// hostDir is the server folder as the Docker host sees it.
func (m *Manager) hostDir(id string) string {
	_, h := m.dockerClient()
	if h.DataDir != "" {
		return filepath.Join(h.DataDir, "servers", id)
	}
	// bind mounts need absolute paths; data.dir may be relative
	if abs, err := filepath.Abs(m.Dir(id)); err == nil {
		return abs
	}
	return m.Dir(id)
}

// containerMemoryMB is the heap plus room for metaspace, threads, direct
// buffers and native libraries; without it the kernel kills the JVM long
// before the heap is full.
func containerMemoryMB(heapMB int) int {
	return heapMB + max(512, heapMB/4)
}

// image picks and, if needed, pulls the image for the server. pull forces a
// pull even when the image is present (install and reinstall: newest patches).
func (m *Manager) image(ctx context.Context, s *Server, i *instance, pull bool) (ref string, own bool, err error) {
	dc, _ := m.dockerClient()
	if dc == nil {
		return "", false, errNoDocker
	}
	// skipFailed: with a fallback, do not ask the registry again for an image
	// whose pull failed a short while ago
	get := func(ref string, skipFailed bool) error {
		if !pull {
			ok, err := dc.ImageExists(ctx, ref)
			if err != nil {
				return err
			}
			if ok {
				// start at once with the local copy; refresh an old one in the background
				if m.imageStale(ref) {
					m.refreshImage(ref, i.note)
				}
				return nil
			}
			if skipFailed && m.recentlyFailed(ref) {
				return errPullFailedRecently
			}
		}
		i.note("Pulling %s…", ref)
		// the layers' bytes: on the install's Java step, or else as the
		// server's progress until the pull ends
		var report progress.Func
		if pull {
			report = func(p progress.Progress) { i.stepProgress("java", p.Label+" "+ref, p) }
		} else {
			report = func(p progress.Progress) {
				p.Label += " " + ref
				i.setTask(&p)
			}
			defer i.setTask(nil)
		}
		err := dc.Pull(progress.With(ctx, report), ref, func(line string) {
			if strings.HasPrefix(line, "Status:") || strings.HasPrefix(line, "Digest:") {
				i.note("%s", line)
			}
		})
		if err == nil {
			m.pulledImage(ref)
		} else if ctx.Err() == nil {
			m.pullFailed(ref)
		}
		return err
	}
	if s.DockerImage != "" {
		return s.DockerImage, false, get(s.DockerImage, false)
	}
	major := max(s.JavaMajor, 8)
	ref = fmt.Sprintf(ownImage, major)
	if err := get(ref, true); err == nil {
		return ref, true, nil
	} else if ctx.Err() != nil {
		return "", false, err
	} else {
		i.note("%s is not available (%v); using the official Temurin image instead.", ref, err)
	}
	ref = fmt.Sprintf(fallbackImage, major)
	return ref, false, get(ref, false)
}

// containerUser returns the user the container runs as: the owner of the
// server folder. When the panel runs as root, the folder is handed to an
// unprivileged UID first, so a server never runs as root.
func (m *Manager) containerUser(dir string) (string, error) {
	uid, gid, err := owner(dir)
	if err != nil {
		return "", err
	}
	if os.Geteuid() == 0 {
		if uid == 0 {
			uid, gid = containerUID, containerUID
		}
		// files the panel (root) wrote since must stay usable for the server
		if err := chownTree(dir, uid, gid); err != nil {
			return "", fmt.Errorf("handing the folder to UID %d: %w", uid, err)
		}
	}
	return fmt.Sprintf("%d:%d", uid, gid), nil
}

// containerConfig builds the container for a server.
func (m *Manager) containerConfig(s *Server, image string, ownImg bool, user string, cmd []string, publish bool) dockerapi.ContainerConfig {
	initProc := !ownImg // our image has tini as its entrypoint
	cfg := dockerapi.ContainerConfig{
		Image:        image,
		Cmd:          cmd,
		User:         user,
		WorkingDir:   "/data",
		Env:          []string{"CRATERIUM_SERVER_ID=" + s.ID, "HOME=/data"},
		Labels:       map[string]string{labelServer: s.ID},
		OpenStdin:    true,
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
		HostConfig: dockerapi.HostConfig{
			Binds:         []string{m.hostDir(s.ID) + ":/data"},
			PidsLimit:     pidsLimit,
			OomScoreAdj:   oomScoreAdj,
			SecurityOpt:   []string{"no-new-privileges:true"},
			Init:          &initProc,
			LogConfig:     &dockerapi.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "20m", "max-file": "2"}},
			RestartPolicy: &dockerapi.RestartPolicy{Name: "no"},
		},
	}
	if mem := max(s.MemoryMB, 256); mem > 0 {
		b := int64(containerMemoryMB(mem)) << 20
		cfg.HostConfig.Memory, cfg.HostConfig.MemorySwap = b, b // no swap
	}
	if s.CPULimit > 0 {
		cfg.HostConfig.NanoCPUs = int64(s.CPULimit * 1e9)
	}
	if !s.DockerRelaxed {
		cfg.HostConfig.ReadonlyRootfs = true
		// exec: Netty, SQLite and Geyser's NetherNet extract native libraries to
		// /tmp and load them; Docker mounts a tmpfs noexec unless exec is named
		cfg.HostConfig.Tmpfs = map[string]string{"/tmp": "rw,exec,nosuid,nodev,size=512m"}
		cfg.HostConfig.CapDrop = []string{"ALL"}
	}
	_, h := m.dockerClient()
	cfg.HostConfig.NetworkMode = h.Network // see dockerhost.go
	if s.DockerNetwork != "" {
		cfg.HostConfig.NetworkMode = s.DockerNetwork
		return cfg
	}
	behind := m.isBehindProxy()
	if publish && !(behind && h.Shared) {
		// Without the proxy players connect to the host port. Behind it the port is
		// published on the host's 127.0.0.1, where only the proxy reaches it; a
		// panel sharing a network with its servers dials them there instead.
		port := fmt.Sprintf("%d/tcp", s.Port)
		hostIP := "0.0.0.0"
		if behind {
			hostIP = "127.0.0.1"
		}
		cfg.ExposedPorts = map[string]struct{}{port: {}}
		cfg.HostConfig.PortBindings = map[string][]dockerapi.PortBinding{port: {{HostIP: hostIP, HostPort: fmt.Sprint(s.Port)}}}
	}
	if publish {
		// extra ports (a web map, voice chat) are for everyone, proxy or not
		for _, p := range s.ExtraPorts {
			key := fmt.Sprintf("%d/%s", p.Port, p.Protocol)
			if cfg.ExposedPorts == nil {
				cfg.ExposedPorts = map[string]struct{}{}
			}
			if cfg.HostConfig.PortBindings == nil {
				cfg.HostConfig.PortBindings = map[string][]dockerapi.PortBinding{}
			}
			cfg.ExposedPorts[key] = struct{}{}
			cfg.HostConfig.PortBindings[key] = []dockerapi.PortBinding{{HostIP: "0.0.0.0", HostPort: fmt.Sprint(p.Port)}}
		}
	}
	return cfg
}

// containerIP is the container's address on the network it shares with the
// panel, or "" when they share none (or Docker does not say).
func (m *Manager) containerIP(ctx context.Context, id string) string {
	dc, h := m.dockerClient()
	if dc == nil || !h.Shared {
		return ""
	}
	info, err := dc.Inspect(ctx, id)
	if err != nil {
		return ""
	}
	if _, ok := info.NetworkSettings.Networks[h.Network]; !ok {
		// started before the panel moved into a container: join it to the network
		if dc.ConnectNetwork(ctx, h.Network, id) != nil {
			return ""
		}
		if info, err = dc.Inspect(ctx, id); err != nil {
			return ""
		}
	}
	return info.NetworkSettings.Networks[h.Network].IPAddress
}

// BackendAddr is where the built-in proxy reaches a server: 127.0.0.1 on this
// host, or the server container on the network it shares with a panel
// container that is not on the host's network (see dockerhost.go).
func (m *Manager) BackendAddr(s *Server) string {
	port := fmt.Sprint(s.Port)
	if s.Runtime == "docker" {
		if _, h := m.dockerClient(); h.Shared {
			i := m.inst(s.ID)
			i.mu.Lock()
			ip := i.containerIP
			i.mu.Unlock()
			if ip == "" {
				ip = containerName(s.ID) // Docker's DNS, on user-defined networks
			}
			return net.JoinHostPort(ip, port)
		}
	}
	return net.JoinHostPort("127.0.0.1", port)
}

// startDocker runs the server in a container. logf is the truncated console log.
func (m *Manager) startDocker(s *Server, i *instance, args []string, proxyProtocol bool, logf *os.File) error {
	dc, _ := m.dockerClient()
	if dc == nil {
		logf.Close()
		return errNoDocker
	}
	// pulling can take a while: show "starting" and keep a second Start out
	i.setState(StateStarting)
	fail := func(err error) error {
		logf.Close()
		i.note("\x1b[31mCould not start:\x1b[0m %v", err)
		i.setState(StateStopped)
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	image, own, err := m.image(ctx, s, i, false)
	if err != nil {
		return fail(err)
	}
	user, err := m.containerUser(m.Dir(s.ID))
	if err != nil {
		return fail(err)
	}
	name := containerName(s.ID)
	_ = dc.Remove(ctx, name, true) // left over from a crash or a killed panel
	spec := s
	var learned []Port
	if m.pluginPorts(s) {
		// ports plugins opened in earlier runs: Docker publishes them now
		if learned = m.learnedToPublish(s); len(learned) > 0 {
			c := *s
			c.ExtraPorts = append(slices.Clone(s.ExtraPorts), learned...)
			spec = &c
		}
	}
	cfg := m.containerConfig(spec, image, own, user, append([]string{"java"}, args...), true)
	id, err := dc.Create(ctx, name, cfg)
	if err != nil {
		return fail(err)
	}
	if s.DockerNetwork == "" {
		if err := joinDatabaseNetwork(ctx, dc, s.ID, id); err != nil {
			_ = dc.Remove(ctx, id, true)
			return fail(err)
		}
	}
	att, err := dc.Attach(ctx, id)
	if err != nil {
		_ = dc.Remove(ctx, id, true)
		return fail(err)
	}
	copied := make(chan struct{})
	go func() {
		defer close(copied)
		defer logf.Close()
		_ = att.CopyOutput(logf)
	}()
	if err := dc.Start(ctx, id); err != nil {
		if len(learned) > 0 {
			// one of them was taken in the meantime: the next start goes without
			_ = os.Remove(m.learnedPath(s.ID))
		}
		att.Close()
		<-copied
		_ = dc.Remove(context.Background(), id, true)
		return fail(err)
	}

	startedAt := time.Now()
	ip := ""
	if s.DockerNetwork == "" {
		ip = m.containerIP(ctx, id)
	}
	pf, _ := json.Marshal(pidfile{Container: id, StartedAt: startedAt, Kind: s.Kind, ProxyProtocol: proxyProtocol})
	_ = os.WriteFile(m.pidPath(s.ID), pf, 0o640)

	i.mu.Lock()
	i.install = nil
	i.stdin = att
	i.stopCmd = stopCommand(s.Kind)
	i.kill = func() error { return dc.Kill(context.Background(), id) }
	i.pid = 0
	i.container = id
	i.heapMB = max(s.MemoryMB, 256)
	i.done = make(chan struct{})
	i.stopping = false
	i.adopted = false
	i.proxyProtocol = proxyProtocol
	i.containerIP = ip
	i.startedAt = startedAt
	done := i.done
	i.mu.Unlock()
	limits := fmt.Sprintf("%d MB heap, %d MB container limit", max(s.MemoryMB, 256), containerMemoryMB(max(s.MemoryMB, 256)))
	if s.CPULimit > 0 {
		limits += fmt.Sprintf(", %g CPUs", s.CPULimit)
	}
	i.note("Started in Docker (%s, %s, user %s): java %s", image, limits, user, strings.Join(args, " "))
	m.log.Info("server started in docker", "server", s.Name, "container", id[:12], "image", image)

	tailed := make(chan struct{})
	go m.tail(s.ID, i, 0, done, tailed)
	go m.waitContainer(s, i, id, copied, tailed)
	if m.pluginPorts(s) {
		go m.watchPorts(s, i, id, done)
	}
	return nil
}

// waitContainer reports the container's end like a process exit and removes it.
func (m *Manager) waitContainer(s *Server, i *instance, id string, copied <-chan struct{}, tailed chan struct{}) {
	dc, _ := m.dockerClient()
	code, err := dc.Wait(context.Background(), id)
	select {
	case <-copied: // the last output is in the log
	case <-time.After(3 * time.Second):
	}
	if info, ierr := dc.Inspect(context.Background(), id); ierr == nil && info.State.OOMKilled {
		i.note("\x1b[31mOut of memory:\x1b[0m the container hit its %d MB limit. Give the server more RAM or fewer plugins.", containerMemoryMB(max(s.MemoryMB, 256)))
	}
	if err != nil {
		code = -1
	}
	m.exited(s, i, code, nil, tailed)
	_ = dc.Remove(context.Background(), id, true)
}

// logOverlap is how far before the console log's modification time the
// output of a reconnected container is fetched again.
const logOverlap = 2 * time.Second

// skipLogged drops the leading lines of out that the log already ends with.
// have are the log's last lines in order; the panel's own notes may sit
// between them, so each line of out is looked for further on in have.
func skipLogged(have []string, out []byte) []byte {
	j := 0
	for len(out) > 0 {
		end := bytes.IndexByte(out, '\n')
		if end < 0 {
			break
		}
		line := strings.TrimSuffix(string(out[:end]), "\r")
		k := j
		for k < len(have) && have[k] != line {
			k++
		}
		if k == len(have) {
			break
		}
		j = k + 1
		out = out[end+1:]
	}
	return out
}

// adoptDocker reconnects to a server container started by an earlier panel process.
func (m *Manager) adoptDocker(s *Server, i *instance, pf pidfile) {
	dc, _ := m.dockerClient()
	if dc == nil {
		m.log.Warn("server runs in Docker but Docker is not available; cannot reconnect", "server", s.Name)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	info, err := dc.Inspect(ctx, pf.Container)
	if err != nil || !info.State.Running || info.Config.Labels[labelServer] != s.ID {
		if err == nil {
			_ = dc.Remove(ctx, pf.Container, true)
		}
		_ = os.Remove(m.pidPath(s.ID))
		return
	}

	// append what the server printed while the panel was away, then follow live
	logPath := m.logPath(s.ID)
	since := time.Time{}
	if fi, err := os.Stat(logPath); err == nil {
		since = fi.ModTime()
	}
	if f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o640); err == nil {
		// file times are coarse: ask for a little more and drop what is already there
		var missed bytes.Buffer
		_ = dc.Logs(ctx, pf.Container, since.Add(-logOverlap), &missed)
		have, _ := readTail(logPath, 500)
		_, _ = f.Write(skipLogged(have, missed.Bytes()))
		f.Close()
	}
	history, offset := readTail(logPath, historyLines)
	state := StateStarting
	for _, l := range history {
		if doneRe.MatchString(l) {
			state = StateRunning
		}
	}

	att, err := dc.Attach(ctx, pf.Container)
	copied := make(chan struct{})
	if err == nil {
		go func() {
			defer close(copied)
			f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o640)
			if err != nil {
				return
			}
			defer f.Close()
			_ = att.CopyOutput(f)
		}()
	} else {
		close(copied)
	}

	id := pf.Container
	i.mu.Lock()
	i.history = history
	i.state = state
	if att != nil {
		i.stdin = att
	}
	i.stopCmd = stopCommand(s.Kind)
	i.kill = func() error { return dc.Kill(context.Background(), id) }
	i.container = id
	i.heapMB = max(s.MemoryMB, 256)
	i.done = make(chan struct{})
	i.adopted = true
	i.startedAt = pf.StartedAt
	i.proxyProtocol = pf.ProxyProtocol
	if s.DockerNetwork == "" {
		i.containerIP = m.containerIP(ctx, id)
	}
	done := i.done
	i.mu.Unlock()
	if err != nil {
		i.note("Reconnected to the running container %s, but not to its console (%v).", id[:12], err)
	} else {
		i.note("Reconnected to the running container %s.", id[:12])
	}
	m.log.Info("reconnected to running container", "server", s.Name, "container", id[:12])

	tailed := make(chan struct{})
	go m.tail(s.ID, i, offset, done, tailed)
	go m.waitContainer(s, i, id, copied, tailed)
	if m.pluginPorts(s) {
		go m.watchPorts(s, i, id, done)
	}
}

// runOnce runs a command to completion in a fresh container (installers) and
// returns its output.
func (m *Manager) runOnce(ctx context.Context, s *Server, image string, ownImg bool, cmd []string) (string, int, error) {
	dc, _ := m.dockerClient()
	if dc == nil {
		return "", -1, errNoDocker
	}
	user, err := m.containerUser(m.Dir(s.ID))
	if err != nil {
		return "", -1, err
	}
	cfg := m.containerConfig(s, image, ownImg, user, cmd, false)
	cfg.OpenStdin, cfg.AttachStdin = false, false
	id, err := dc.Create(ctx, "", cfg)
	if err != nil {
		return "", -1, err
	}
	defer dc.Remove(context.Background(), id, true)
	if err := dc.Start(ctx, id); err != nil {
		return "", -1, err
	}
	code, err := dc.Wait(ctx, id)
	var out strings.Builder
	_ = dc.Logs(context.Background(), id, time.Time{}, &out)
	return out.String(), code, err
}

// removeContainer deletes a server's container if there is one.
func (m *Manager) removeContainer(id string) {
	if dc, _ := m.dockerClient(); dc != nil {
		_ = dc.Remove(context.Background(), containerName(id), true)
	}
}

var _ io.WriteCloser = (*dockerapi.Attachment)(nil)

// HasDocker reports whether the Docker runtime is available on this node.
func (m *Manager) HasDocker() bool {
	dc, _ := m.dockerClient()
	return dc != nil
}
