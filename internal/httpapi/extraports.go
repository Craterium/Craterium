package httpapi

import (
	"context"
	"fmt"
	"net"
	"strings"
	"unicode/utf8"

	"github.com/Craterium/Craterium/internal/geyser"
	"github.com/Craterium/Craterium/internal/phpmyadmin"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

const maxExtraPorts = 16

// checkExtraPorts normalises ports in place and returns why they cannot be
// used, or "".
func (s *Server) checkExtraPorts(ctx context.Context, v *store.Server, ports []serverrt.Port) string {
	if len(ports) > maxExtraPorts {
		return fmt.Sprintf("A server has at most %d extra ports.", maxExtraPorts)
	}
	seen := map[string]bool{}
	for i := range ports {
		p := &ports[i]
		p.Protocol = strings.ToLower(strings.TrimSpace(p.Protocol))
		if p.Protocol == "" {
			p.Protocol = "tcp"
		}
		p.Name = strings.TrimSpace(p.Name)
		switch {
		case p.Protocol != "tcp" && p.Protocol != "udp":
			return "Protocol must be TCP or UDP."
		case p.Port < 1024 || p.Port > 65535:
			return fmt.Sprintf("Port %d: use 1024 to 65535.", p.Port)
		case utf8.RuneCountInString(p.Name) > 32:
			return "Port names are at most 32 characters."
		case p.Port == v.Port:
			return fmt.Sprintf("Port %d is the server's own game port.", p.Port)
		}
		key := fmt.Sprint(p.Port, p.Protocol)
		if seen[key] {
			return fmt.Sprintf("Port %d/%s is listed twice.", p.Port, p.Protocol)
		}
		seen[key] = true
	}

	// other servers and databases on the same node
	list, err := s.store.ServersOnNode(ctx, v.NodeID)
	if err != nil {
		return "Could not check the node's ports: " + err.Error()
	}
	for _, o := range list {
		if o.ID == v.ID {
			continue
		}
		for _, p := range ports {
			if p.Port == o.Port {
				return fmt.Sprintf("Port %d is the game port of %s.", p.Port, o.Name)
			}
			for _, q := range o.ExtraPorts {
				if q.Port == p.Port && q.Protocol == p.Protocol {
					return fmt.Sprintf("Port %d/%s is already an extra port of %s.", p.Port, p.Protocol, o.Name)
				}
			}
		}
	}
	if used, err := s.store.UsedPorts(ctx, v.NodeID); err == nil {
		// databases: UsedPorts has them, minus what was checked above
		for _, p := range ports {
			if used[p.Port] && !s.portOfServerOnNode(list, p.Port) {
				return fmt.Sprintf("Port %d belongs to a server's database on this node.", p.Port)
			}
		}
	}
	if !s.nodes.IsLocal(v.NodeID) {
		return ""
	}

	// the panel's own ports on this machine
	type owned struct {
		port  int
		proto string
		what  string
	}
	mine := []owned{{addrPort(s.cfg.Server.Addr), "tcp", "the web interface"}}
	if s.proxyLn != nil {
		mine = append(mine, owned{s.proxyPort(), "tcp", "the Minecraft proxy"})
	}
	if s.cfg.SFTP.Enabled {
		mine = append(mine, owned{addrPort(s.cfg.SFTP.Addr), "tcp", "SFTP"})
	}
	if set, err := geyser.LoadSettings(ctx, s.store); err == nil && set.Enabled {
		mine = append(mine, owned{set.Port, "tcp", "Bedrock (Geyser)"}, owned{set.Port, "udp", "Bedrock (Geyser)"}, owned{set.MediaPort(), "udp", "Bedrock (Geyser)"})
	}
	if s.pma != nil {
		if set, err := phpmyadmin.LoadSettings(ctx, s.store); err == nil && set.Enabled {
			mine = append(mine, owned{set.EffectivePort(s.cfg.Server.Addr), "tcp", "phpMyAdmin"})
		}
	}
	for _, p := range ports {
		for _, m := range mine {
			if m.port == p.Port && m.proto == p.Protocol {
				return fmt.Sprintf("Port %d/%s is used by %s.", p.Port, p.Protocol, m.what)
			}
		}
	}

	// Docker publishes the ports; one another program holds would only show
	// as a failed start. A native server opens them itself, possibly already.
	if v.Runtime != "docker" {
		return ""
	}
	old := map[string]bool{}
	for _, p := range v.ExtraPorts {
		old[fmt.Sprint(p.Port, p.Protocol)] = true
	}
	for _, p := range ports {
		if old[fmt.Sprint(p.Port, p.Protocol)] {
			continue
		}
		addr := fmt.Sprintf(":%d", p.Port)
		if p.Protocol == "tcp" {
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				return fmt.Sprintf("TCP port %d is in use on this machine.", p.Port)
			}
			ln.Close()
		} else {
			pc, err := net.ListenPacket("udp", addr)
			if err != nil {
				return fmt.Sprintf("UDP port %d is in use on this machine.", p.Port)
			}
			pc.Close()
		}
	}
	return ""
}

func (s *Server) portOfServerOnNode(list []*store.Server, port int) bool {
	for _, o := range list {
		if o.Port == port {
			return true
		}
		for _, q := range o.ExtraPorts {
			if q.Port == port {
				return true
			}
		}
	}
	return false
}
