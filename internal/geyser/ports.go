package geyser

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// StateBlocked: Geyser is on but something else holds one of its ports.
const StateBlocked = "blocked"

// blockedRetry is how often a blocked Geyser looks at its ports again. It is
// cheap (no JVM starts), so Bedrock is back soon after the port is freed.
const blockedRetry = 15 * time.Second

// Conflict is a port Geyser needs that something else holds.
type Conflict struct {
	Port       int                 `json:"port"`
	Protocol   string              `json:"protocol"`
	Holder     serverrt.PortHolder `json:"holder"`
	ServerName string              `json:"server_name,omitempty"`
	Text       string              `json:"text"`          // what holds it
	Fix        string              `json:"fix,omitempty"` // how to free it
}

// HostPort is one port on the panel host.
type HostPort struct {
	Port     int
	Protocol string
}

// Ports are what Geyser opens for s.
func (s Settings) Ports() []HostPort {
	out := []HostPort{{s.Port, "tcp"}, {s.Port, "udp"}}
	if m := s.MediaPort(); m != s.Port {
		out = append(out, HostPort{m, "udp"})
	}
	return out
}

// Reserves says what a host port is for when it is one of Geyser's ("" if
// not), for serverrt.Manager.SetReservedPorts.
func (s *Service) Reserves(port int, proto string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	set, err := LoadSettings(ctx, s.st)
	if err != nil || !set.Enabled {
		return ""
	}
	for _, p := range set.Ports() {
		if p.Port == port && p.Protocol == proto {
			return "its own Geyser (Settings, Bedrock)"
		}
	}
	return ""
}

// CheckPorts returns the ports of set that something else holds. mine are
// settings the running Geyser has open itself (nil: none).
func (s *Service) CheckPorts(ctx context.Context, set Settings, mine *Settings) []Conflict {
	own := map[HostPort]bool{}
	if mine != nil {
		for _, p := range mine.Ports() {
			own[p] = true
		}
	}
	var out []Conflict
	for _, p := range set.Ports() {
		if own[p] || serverrt.HostPortFree(p.Port, p.Protocol) {
			continue
		}
		h := serverrt.PortHolder{Kind: serverrt.HolderUnknown}
		if s.Holder != nil {
			h = s.Holder(ctx, p.Port, p.Protocol)
		}
		if h.ServerID == ID {
			continue // a leftover container of our own: the start removes it
		}
		c := Conflict{Port: p.Port, Protocol: p.Protocol, Holder: h}
		if h.ServerID != "" {
			c.ServerName = h.ServerID
			if v, err := s.st.Server(ctx, h.ServerID); err == nil {
				c.ServerName = v.Name
			}
		}
		c.describe()
		out = append(out, c)
	}
	return out
}

func (c *Conflict) describe() {
	port := fmt.Sprintf("%s port %d", strings.ToUpper(c.Protocol), c.Port)
	h := c.Holder
	flag := "-lunp"
	if c.Protocol == "tcp" {
		flag = "-ltnp"
	}
	switch {
	case h.Kind == serverrt.HolderServer && h.Idle:
		c.Text = fmt.Sprintf("%s is held by the server %s, although nothing in it uses the port any more.", port, c.ServerName)
		c.Fix = fmt.Sprintf("Restart %s to free it. If the port is listed under its Settings, Extra ports, remove it there first.", c.ServerName)
	case h.Kind == serverrt.HolderServer:
		c.Text = fmt.Sprintf("%s is in use by the server %s.", port, c.ServerName)
		c.Fix = fmt.Sprintf("If %s has the Geyser plugin or mod, remove it (the panel's Geyser replaces it) and restart the server. Otherwise give it another port.", c.ServerName)
	case h.Kind == serverrt.HolderContainer:
		c.Text = fmt.Sprintf("%s is in use by the Docker container %s, which this panel does not manage.", port, h.Name)
		c.Fix = "Stop that container or give it another port."
	case h.Kind == serverrt.HolderProcess:
		c.Text = fmt.Sprintf("%s is in use by the program %s, process %d on this host.", port, h.Name, h.PID)
		c.Fix = "Stop that program or give it another port."
	default:
		c.Text = fmt.Sprintf("%s is in use on this host. The panel cannot see by what.", port)
		if len(h.Candidates) > 0 {
			c.Text += " These containers share the host's network and could be it: " + strings.Join(h.Candidates, ", ") + "."
		}
		c.Fix = fmt.Sprintf("Run this on the host to see it: sudo ss %s 'sport = :%d'", flag, c.Port)
	}
}

func (s *Service) setConflicts(c []Conflict) {
	s.mu.Lock()
	s.conflicts = c
	s.mu.Unlock()
}

// blocked records why Geyser is not started and looks again soon. Admins
// are told once per cause.
func (s *Service) blocked(c []Conflict) {
	why := c[0].Text
	s.mu.Lock()
	news := len(s.conflicts) == 0 || s.conflicts[0].Text != why
	s.conflicts = c
	s.lastErr = ""
	s.nextStart = time.Now().Add(blockedRetry)
	if s.timer != nil {
		s.timer.Stop()
	}
	s.timer = time.AfterFunc(blockedRetry, s.Kick)
	s.mu.Unlock()
	if news {
		s.log.Warn("Geyser not started: port in use", "port", c[0].Port, "protocol", c[0].Protocol, "holder", c[0].Holder.Kind, "name", c[0].Holder.Name, "server", c[0].Holder.ServerID)
		s.Notify.Publish(notify.Event{Type: notify.GeyserFailed,
			Message: why + " " + c[0].Fix + " Bedrock players cannot join until the port is free; Geyser then starts by itself."})
	}
}

// suggestPort is a Bedrock port near set's whose ports are all free, or 0.
func suggestPort(set Settings) int {
	for p := set.Port + 2; p < set.Port+60 && p < 65535; p += 2 {
		try := set
		try.Port, try.WebRTCPort = p, 0
		free := true
		for _, h := range try.Ports() {
			free = free && serverrt.HostPortFree(h.Port, h.Protocol)
		}
		if free {
			return p
		}
	}
	return 0
}
