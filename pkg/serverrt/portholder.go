package serverrt

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

// What can hold a host port.
const (
	HolderServer    = "server"    // a server of this node (its container, process or plugin port)
	HolderContainer = "container" // another Docker container
	HolderProcess   = "process"   // a program on the host
	HolderUnknown   = "unknown"   // taken, but the panel cannot see by what
)

// PortHolder is what keeps a host port busy, as far as this node can tell.
type PortHolder struct {
	Kind     string `json:"kind"`
	ServerID string `json:"server_id,omitempty"`
	// Name of the container or program ("" for servers: the caller knows it).
	Name string `json:"name,omitempty"`
	PID  int    `json:"pid,omitempty"`
	// Idle: Docker publishes the port for a container in which nothing
	// listens on it, so a restart (or removing the port) frees it.
	Idle bool `json:"idle,omitempty"`
	// Candidates are containers on the host's network, any of which could be
	// the holder; Docker does not say which ports those open.
	Candidates []string `json:"candidates,omitempty"`
}

// HostPortFree reports whether port can be opened on every address.
func HostPortFree(port int, proto string) bool { return hostPortFree(port, proto) }

// SetReservedPorts names the ports the panel keeps for itself (its Geyser):
// f returns what a port is for, or "". Plugin ports on them are neither
// published nor forwarded, so a plugin cannot take them at a server's start.
func (m *Manager) SetReservedPorts(f func(port int, proto string) string) {
	m.mu.Lock()
	m.reserved = f
	m.mu.Unlock()
}

func (m *Manager) reservedFor(port int, proto string) string {
	m.mu.Lock()
	f := m.reserved
	m.mu.Unlock()
	if f == nil {
		return ""
	}
	return f(port, proto)
}

// PortHolder finds what holds a busy host port. It looks at the plugin ports
// this manager forwards, the ports Docker publishes and the host's sockets.
func (m *Manager) PortHolder(ctx context.Context, port int, proto string) PortHolder {
	if id, ok := m.forwards.Load(portKey(port, proto)); ok {
		return PortHolder{Kind: HolderServer, ServerID: id.(string)}
	}
	var candidates []string
	dc, h := m.dockerClient()
	if dc != nil {
		ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		if list, err := dc.ListRunning(ctx); err == nil {
			c, private := publishedBy(list, port, proto)
			if c != nil {
				out := PortHolder{Kind: HolderContainer, Name: c.Name(), ServerID: c.Labels[labelServer]}
				if out.ServerID != "" {
					out.Kind = HolderServer
				}
				if ls, err := containerSockets(ctx, dc, c.ID); err == nil {
					out.Idle = !slices.ContainsFunc(ls, func(l Listener) bool { return l.Port == private && l.Protocol == proto })
				}
				return out
			}
			for _, c := range list {
				if c.HostConfig.NetworkMode == "host" && c.ID != h.Container {
					candidates = append(candidates, c.Name())
				}
			}
		}
	}
	if pid, name := portProcess("/proc", port, proto); pid > 0 {
		out := PortHolder{Kind: HolderProcess, Name: name, PID: pid}
		m.mu.Lock()
		insts := make([]*instance, 0, len(m.insts))
		for _, i := range m.insts {
			insts = append(insts, i)
		}
		m.mu.Unlock()
		for _, i := range insts {
			i.mu.Lock()
			if i.pid == pid {
				out.Kind, out.ServerID = HolderServer, i.id
			}
			i.mu.Unlock()
		}
		return out
	}
	slices.Sort(candidates)
	return PortHolder{Kind: HolderUnknown, Candidates: candidates}
}

// publishedBy is the running container Docker publishes port for, and the
// port inside it.
func publishedBy(list []dockerapi.ContainerSummary, port int, proto string) (*dockerapi.ContainerSummary, int) {
	for i := range list {
		for _, p := range list[i].Ports {
			if p.PublicPort == port && p.Type == proto {
				return &list[i], p.PrivatePort
			}
		}
	}
	return nil, 0
}

// portProcess finds the process that has a port open, through the socket's
// inode (Linux; 0 elsewhere, and for processes this one may not look into).
func portProcess(proc string, port int, proto string) (int, string) {
	inodes := map[string]bool{}
	for _, f := range []string{proto, proto + "6"} {
		b, err := os.ReadFile(filepath.Join(proc, "net", f))
		if err != nil {
			continue
		}
		suffix := fmt.Sprintf(":%04X", port)
		for line := range strings.Lines(string(b)) {
			c := strings.Fields(line)
			if len(c) < 10 || !strings.HasSuffix(c[1], suffix) || (proto == "tcp" && c[3] != "0A") {
				continue
			}
			inodes["socket:["+c[9]+"]"] = true
		}
	}
	if len(inodes) == 0 {
		return 0, ""
	}
	dirs, _ := filepath.Glob(filepath.Join(proc, "[0-9]*"))
	for _, d := range dirs {
		fds, err := os.ReadDir(filepath.Join(d, "fd"))
		if err != nil {
			continue
		}
		for _, fd := range fds {
			if l, err := os.Readlink(filepath.Join(d, "fd", fd.Name())); err == nil && inodes[l] {
				pid, _ := strconv.Atoi(filepath.Base(d))
				return pid, processName(d)
			}
		}
	}
	return 0, ""
}

// processName is a program's name, with the jar for Java. Other arguments
// stay out: they can hold passwords.
func processName(dir string) string {
	b, _ := os.ReadFile(filepath.Join(dir, "comm"))
	name := strings.TrimSpace(string(b))
	raw, _ := os.ReadFile(filepath.Join(dir, "cmdline"))
	args := strings.Split(string(raw), "\x00")
	if i := slices.Index(args, "-jar"); i >= 0 && i+1 < len(args) {
		name += " (" + filepath.Base(args[i+1]) + ")"
	}
	return name
}
