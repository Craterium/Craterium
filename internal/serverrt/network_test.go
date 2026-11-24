package serverrt

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
)

func testManager(t *testing.T) *Manager {
	return New(nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir(), nil, nil)
}

func writeFile(t *testing.T, p, s string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	b, _ := os.ReadFile(p)
	return string(b)
}

const paperGlobal = "# Paper\nproxies:\n  bungee-cord:\n    online-mode: true\n  proxy-protocol: false\n  velocity:\n    enabled: false\n    secret: ''\n"

func TestPrepareNetworkBehindProxy(t *testing.T) {
	m := testManager(t)
	m.SetBehindProxy(true)
	s := &store.Server{ID: "p1", Kind: "server", Software: "paper", Port: 30001}
	dir := m.Dir(s.ID)
	writeFile(t, filepath.Join(dir, "server.properties"), "#Minecraft server properties\nserver-ip=\nserver-port=25565\nmotd=Hi\n")
	writeFile(t, filepath.Join(dir, "config", "paper-global.yml"), paperGlobal)

	pp, err := m.prepareNetwork(s)
	if err != nil || !pp {
		t.Fatalf("proxy protocol %v, err %v", pp, err)
	}
	props := read(t, filepath.Join(dir, "server.properties"))
	for _, want := range []string{"server-ip=127.0.0.1", "server-port=30001", "motd=Hi", "#Minecraft server properties"} {
		if !strings.Contains(props, want) {
			t.Errorf("server.properties misses %q:\n%s", want, props)
		}
	}
	if got := read(t, filepath.Join(dir, "config", "paper-global.yml")); got != strings.Replace(paperGlobal, "proxy-protocol: false", "proxy-protocol: true", 1) {
		t.Errorf("paper-global.yml:\n%s", got)
	}

	// proxy turned off again: listen everywhere, no PROXY header expected
	m.SetBehindProxy(false)
	pp, err = m.prepareNetwork(s)
	if err != nil || pp {
		t.Fatalf("after turning the proxy off: %v %v", pp, err)
	}
	if props := read(t, filepath.Join(dir, "server.properties")); !strings.Contains(props, "server-ip=\n") {
		t.Errorf("server-ip not reset:\n%s", props)
	}
	if got := read(t, filepath.Join(dir, "config", "paper-global.yml")); got != paperGlobal {
		t.Errorf("proxy-protocol not turned off:\n%s", got)
	}
}

func TestPrepareNetworkBehindUserVelocity(t *testing.T) {
	// the user's own Velocity connects straight to the server, without a PROXY header
	m := testManager(t)
	m.SetBehindProxy(true)
	s := &store.Server{ID: "p2", Kind: "server", Software: "paper", Port: 30002}
	path := filepath.Join(m.Dir(s.ID), "config", "paper-global.yml")
	cfg := strings.Replace(paperGlobal, "    enabled: false", "    enabled: true", 1)
	writeFile(t, path, strings.Replace(cfg, "proxy-protocol: false", "proxy-protocol: true", 1))
	pp, err := m.prepareNetwork(s)
	if err != nil || pp {
		t.Fatalf("behind the user's Velocity: proxy protocol %v, err %v", pp, err)
	}
	if got := read(t, path); got != cfg {
		t.Fatalf("proxy-protocol not turned off behind the user's Velocity:\n%s", got)
	}
}

func TestPrepareNetworkFirstStart(t *testing.T) {
	// first start: Paper has not written paper-global.yml yet, so we seed it
	cases := []struct {
		software, version string
		seeded            bool
	}{
		{"paper", "1.21.11", true},
		{"purpur", "26.3", true},
		{"paper", "1.18.2", false}, // paper.yml era
		{"paper", "latest", false}, // unknown version
		{"vanilla", "1.21.11", false},
	}
	for i, c := range cases {
		m := testManager(t)
		m.SetBehindProxy(true)
		s := &store.Server{ID: fmt.Sprint("f", i), Kind: "server", Software: c.software, MCVersion: c.version, Port: 30003}
		os.MkdirAll(m.Dir(s.ID), 0o755) // the install created the folder
		pp, err := m.prepareNetwork(s)
		if err != nil || pp != c.seeded {
			t.Errorf("%s %s: proxy protocol %v, err %v", c.software, c.version, pp, err)
		}
		got := read(t, filepath.Join(m.Dir(s.ID), "config", "paper-global.yml"))
		if c.seeded != (got == "proxies:\n  proxy-protocol: true\n") {
			t.Errorf("%s %s: paper-global.yml = %q", c.software, c.version, got)
		}
		if props := read(t, filepath.Join(m.Dir(s.ID), "server.properties")); !strings.Contains(props, "server-ip=127.0.0.1") {
			t.Errorf("not bound to localhost on first start:\n%s", props)
		}
	}
}

func TestPrepareNetworkVelocity(t *testing.T) {
	m := testManager(t)
	m.SetBehindProxy(true)
	s := &store.Server{ID: "v1", Kind: "proxy", Software: "velocity", Port: 30004}
	path := filepath.Join(m.Dir(s.ID), "velocity.toml")
	writeFile(t, path, "# Velocity\nbind = \"0.0.0.0:25577\"\nmotd = \"x\"\n\n[advanced]\n# PROXY protocol\nhaproxy-protocol = false\n")
	pp, err := m.prepareNetwork(s)
	if err != nil || !pp {
		t.Fatalf("%v %v", pp, err)
	}
	if got := read(t, path); got != "# Velocity\nbind = \"127.0.0.1:30004\"\nmotd = \"x\"\n\n[advanced]\n# PROXY protocol\nhaproxy-protocol = true\n" {
		t.Fatalf("velocity.toml:\n%s", got)
	}
	if _, err := os.Stat(filepath.Join(m.Dir(s.ID), "server.properties")); err == nil {
		t.Fatal("wrote server.properties for a proxy")
	}
}
