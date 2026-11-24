package serverrt

import (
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

func TestPrepareNetworkLeavesUserVelocityAlone(t *testing.T) {
	m := testManager(t)
	m.SetBehindProxy(true)
	s := &store.Server{ID: "p2", Kind: "server", Software: "paper", Port: 30002}
	path := filepath.Join(m.Dir(s.ID), "config", "paper-global.yml")
	writeFile(t, path, strings.Replace(paperGlobal, "    enabled: false", "    enabled: true", 1))
	pp, err := m.prepareNetwork(s)
	if err != nil || pp {
		t.Fatalf("behind the user's Velocity: proxy protocol %v, err %v", pp, err)
	}
	if strings.Contains(read(t, path), "proxy-protocol: true") {
		t.Fatal("proxy-protocol forced on although the server sits behind the user's Velocity")
	}
}

func TestPrepareNetworkFirstStart(t *testing.T) {
	// first start: no paper-global.yml yet, so no PROXY header this run
	m := testManager(t)
	m.SetBehindProxy(true)
	s := &store.Server{ID: "p3", Kind: "server", Software: "paper", Port: 30003}
	os.MkdirAll(m.Dir(s.ID), 0o755) // the install created the folder
	pp, err := m.prepareNetwork(s)
	if err != nil || pp {
		t.Fatalf("%v %v", pp, err)
	}
	if props := read(t, filepath.Join(m.Dir(s.ID), "server.properties")); !strings.Contains(props, "server-ip=127.0.0.1") {
		t.Fatalf("not bound to localhost on first start:\n%s", props)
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
