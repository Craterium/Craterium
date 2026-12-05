package httpapi

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"syscall"

	"github.com/Craterium/Craterium/internal/geyser"
	"github.com/Craterium/Craterium/internal/phpmyadmin"
	"github.com/Craterium/Craterium/internal/store"
)

// ProxyListener is the game proxy's public listener, whose port an admin can
// change while the panel runs.
type ProxyListener interface {
	Addr() string
	DefaultPort() int
	Warning() string
	Rebind(port int) error
}

func (s *Server) SetProxyListener(l ProxyListener) { s.proxyLn = l }

// proxyAddr is where the proxy listens now.
func (s *Server) proxyAddr() string {
	if s.proxyLn != nil {
		return s.proxyLn.Addr()
	}
	return s.cfg.Proxy.Addr
}

func (s *Server) proxyPort() int {
	_, p, err := net.SplitHostPort(s.proxyAddr())
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

func addrPort(addr string) int {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

// putProxyPort moves the game proxy to another port. 0 goes back to proxy.addr.
func (s *Server) putProxyPort(w http.ResponseWriter, r *http.Request) {
	if s.proxyLn == nil {
		problem(w, http.StatusConflict, "The built-in proxy is off (proxy.enabled = false).")
		return
	}
	var in struct {
		Port int `json:"port"`
	}
	if !decode(w, r, &in) {
		return
	}
	port := in.Port
	if port == 0 {
		port = s.proxyLn.DefaultPort()
	}
	if port < 1 || port > 65535 {
		problem(w, http.StatusUnprocessableEntity, "The port must be between 1 and 65535.")
		return
	}
	if msg := s.proxyPortTaken(r, port); msg != "" {
		problem(w, http.StatusConflict, msg)
		return
	}
	if err := s.proxyLn.Rebind(port); err != nil {
		switch {
		case errors.Is(err, syscall.EADDRINUSE):
			problem(w, http.StatusConflict, fmt.Sprintf("Port %d is in use by another program on this machine.", port))
		case errors.Is(err, syscall.EACCES):
			problem(w, http.StatusConflict, fmt.Sprintf("The panel may not use port %d: ports below 1024 need extra privileges. Pick 1024 or higher.", port))
		default:
			problem(w, http.StatusConflict, fmt.Sprintf("Could not listen on port %d: %v.", port, err))
		}
		return
	}
	saved := strconv.Itoa(port)
	if port == s.proxyLn.DefaultPort() {
		saved = "" // follow proxy.addr again
	}
	if err := s.store.SetSettings(r.Context(), map[string]string{store.SettingProxyPort: saved}); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "settings.proxy_port", "", strconv.Itoa(port))
	writeJSON(w, http.StatusOK, map[string]any{"listen": s.proxyAddr(), "port": port})
}

// proxyPortTaken names what else on the panel uses port, or "". Ports that
// only bind later (a stopped server, phpMyAdmin turned off) do not show up
// in a test bind, so they are checked here.
func (s *Server) proxyPortTaken(r *http.Request, port int) string {
	if port == s.proxyPort() {
		return ""
	}
	if port == addrPort(s.cfg.Server.Addr) {
		return fmt.Sprintf("Port %d is the web interface's port.", port)
	}
	if s.cfg.SFTP.Enabled && port == addrPort(s.cfg.SFTP.Addr) {
		return fmt.Sprintf("Port %d is the SFTP port.", port)
	}
	if set, err := geyser.LoadSettings(r.Context(), s.store); err == nil && set.Enabled && port == set.Port {
		return fmt.Sprintf("Port %d is the Bedrock (Geyser) port.", port)
	}
	if s.pma != nil {
		if set, err := phpmyadmin.LoadSettings(r.Context(), s.store); err == nil && set.Enabled && port == set.EffectivePort(s.cfg.Server.Addr) {
			return fmt.Sprintf("Port %d is phpMyAdmin's port.", port)
		}
	}
	if id := s.nodes.LocalID(); id != "" {
		used, err := s.store.UsedPorts(r.Context(), id)
		if err == nil && used[port] {
			return fmt.Sprintf("Port %d belongs to a server or database on this machine.", port)
		}
	}
	return ""
}
