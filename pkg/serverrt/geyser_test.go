package serverrt

import (
	"os"
	"slices"
	"testing"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

// The panel's Geyser runs through the same runtime as servers, with its own
// stop command, no server.properties and its own network.
func TestGeyserKind(t *testing.T) {
	m := testManager(t)
	m.SetBehindProxy(true)
	s := &Server{ID: "geyser", Kind: KindGeyser, Software: "geyser", Runtime: "docker", MemoryMB: 512, Port: 19132,
		Launch: `{"jar":"Geyser-Standalone.jar"}`, DockerNetwork: "host"}
	if err := os.MkdirAll(m.Dir(s.ID), 0o755); err != nil {
		t.Fatal(err)
	}
	if pp, err := m.prepareNetwork(s); err != nil || pp {
		t.Fatalf("prepareNetwork: %v %v", pp, err)
	}
	if _, err := os.Stat(m.Dir(s.ID) + "/server.properties"); err == nil {
		t.Fatal("server.properties written for Geyser")
	}
	if got := stopCommand(KindGeyser); got != "geyser stop" {
		t.Fatalf("stop command %q", got)
	}
	args, err := javaArgs(s, true)
	if err != nil || !slices.Contains(args, "Geyser-Standalone.jar") || args[len(args)-1] != "nogui" {
		t.Fatalf("args %v %v", args, err)
	}

	m.SetDocker(dockerapi.New("/nonexistent.sock"), DockerHost{Network: IsolatedNetwork})
	cfg := m.containerConfig(s, "img", false, "1000:1000", nil, true)
	if cfg.HostConfig.NetworkMode != "host" || len(cfg.HostConfig.PortBindings) != 0 || len(cfg.ExposedPorts) != 0 {
		t.Fatalf("network %q, ports %v", cfg.HostConfig.NetworkMode, cfg.HostConfig.PortBindings)
	}
	s.DockerNetwork = "container:abc"
	if cfg := m.containerConfig(s, "img", false, "1000:1000", nil, true); cfg.HostConfig.NetworkMode != "container:abc" {
		t.Fatalf("network %q", cfg.HostConfig.NetworkMode)
	}
	// still hardened like a server
	if !cfg.HostConfig.ReadonlyRootfs || !slices.Contains(cfg.HostConfig.CapDrop, "ALL") {
		t.Fatal("Geyser container is not hardened")
	}
}
