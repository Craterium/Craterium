package serverrt

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/Craterium/Craterium/internal/configedit"
	"github.com/Craterium/Craterium/internal/store"
)

// SetBehindProxy tells the manager that the built-in proxy fronts its servers:
// they then listen on 127.0.0.1 only (nobody can bypass the proxy's bans or forge
// a PROXY header) and get PROXY protocol turned on where the software supports it.
func (m *Manager) SetBehindProxy(on bool) {
	m.mu.Lock()
	m.behindProxy = on
	m.mu.Unlock()
}

func (m *Manager) isBehindProxy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.behindProxy
}

// ProxyProtocol reports whether the running server expects a PROXY v2 header.
// It is decided when the server starts and kept in the pidfile, so it is right
// for reconnected servers too.
func (m *Manager) ProxyProtocol(id string) bool {
	i := m.inst(id)
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.proxyProtocol
}

// bindLocal reports whether the server itself should listen on 127.0.0.1 only.
// In a container it listens on every interface of its own network namespace;
// Docker publishes the port on the host's 127.0.0.1 instead.
func (m *Manager) bindLocal(s *store.Server) bool {
	return m.isBehindProxy() && s.Runtime != "docker"
}

// managedProps are the server.properties values Craterium owns.
func (m *Manager) managedProps(dir string, port int, bindLocal bool) map[string]string {
	set := map[string]string{"server-port": fmt.Sprint(port)}
	if bindLocal {
		set["server-ip"] = "127.0.0.1"
	} else if cur := readProperty(dir, "server-ip"); cur == "127.0.0.1" {
		// the proxy was turned off, or the server moved into a container:
		// listen on every interface again
		set["server-ip"] = ""
	}
	return set
}

func readProperty(dir, key string) string {
	b, err := os.ReadFile(filepath.Join(dir, "server.properties"))
	if err != nil {
		return ""
	}
	for _, e := range configedit.ParseProperties(b) {
		if e.Key == key {
			return e.Value
		}
	}
	return ""
}

// prepareNetwork applies the managed network settings before a start and
// reports whether the server will expect a PROXY v2 header.
func (m *Manager) prepareNetwork(s *store.Server) (bool, error) {
	dir := m.Dir(s.ID)
	behind := m.isBehindProxy()
	if s.Kind != "proxy" {
		if err := ensureProperties(dir, m.managedProps(dir, s.Port, m.bindLocal(s))); err != nil {
			return false, fmt.Errorf("server.properties: %w", err)
		}
	}

	// Paper, Folia, Purpur and forks: config/paper-global.yml
	path := filepath.Join(dir, "config", "paper-global.yml")
	if fileExists(path) {
		return setPaperProxyProtocol(path, behind)
	}
	if behind && paperGlobalConfig(s) {
		// Paper writes the file on its first start; without it the first run would
		// see the proxy's address for every player. Paper fills in the rest of a
		// partial file ("didn't have a version set, assuming latest").
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			return false, err
		}
		if err := os.WriteFile(path, []byte("proxies:\n  proxy-protocol: true\n"), 0o640); err != nil {
			return false, err
		}
		return true, nil
	}
	if s.Software == "velocity" {
		if path := filepath.Join(dir, "velocity.toml"); fileExists(path) {
			return setVelocityNetwork(path, s.Port, behind, m.bindLocal(s))
		}
	}
	return false, nil
}

// paperFamily are the softwares that read config/paper-global.yml (Paper 1.19+).
var paperFamily = map[string]bool{"paper": true, "folia": true, "purpur": true, "pufferfish": true, "leaf": true}

func paperGlobalConfig(s *store.Server) bool {
	if !paperFamily[s.Software] {
		return false
	}
	var major, minor int
	if _, err := fmt.Sscanf(s.MCVersion, "%d.%d", &major, &minor); err != nil {
		return false // unknown version: let Paper write its own file
	}
	return major > 1 || minor >= 19
}

func fileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

func setPaperProxyProtocol(path string, want bool) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	vals, err := configedit.YAMLScalars(b)
	if err != nil {
		return false, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	cur, found, behindVelocity := false, false, false
	for _, v := range vals {
		switch v.Key {
		case "proxies.proxy-protocol":
			cur, _ = v.Value.(bool)
			found = true
		case "proxies.velocity.enabled":
			behindVelocity, _ = v.Value.(bool)
		}
	}
	if !found {
		return false, nil // an older Paper without the option
	}
	if behindVelocity {
		// players come in through the user's own Velocity, which connects straight
		// to this server without a PROXY header
		want = false
	}
	if cur != want {
		out, err := configedit.SetYAML(b, map[string]any{"proxies.proxy-protocol": want})
		if err != nil {
			return cur, err
		}
		if err := os.WriteFile(path, out, 0o640); err != nil {
			return cur, err
		}
	}
	return want, nil
}

func setVelocityNetwork(path string, port int, behind, bindLocal bool) (bool, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	vals, err := configedit.TOMLScalars(b)
	if err != nil {
		return false, fmt.Errorf("velocity.toml: %w", err)
	}
	have := map[string]any{}
	for _, v := range vals {
		have[v.Key] = v.Value
	}
	set := map[string]any{}
	host := "0.0.0.0"
	if bindLocal {
		host = "127.0.0.1"
	}
	if _, ok := have["bind"]; ok {
		set["bind"] = fmt.Sprintf("%s:%d", host, port)
	}
	_, hasHAProxy := have["advanced.haproxy-protocol"]
	if hasHAProxy {
		set["advanced.haproxy-protocol"] = behind
	}
	changed := false
	for k, v := range set {
		if have[k] != v {
			changed = true
		}
	}
	if changed {
		out, err := configedit.SetTOML(b, set)
		if err != nil {
			return false, err
		}
		if err := os.WriteFile(path, out, 0o640); err != nil {
			return false, err
		}
	}
	return behind && hasHAProxy, nil
}
