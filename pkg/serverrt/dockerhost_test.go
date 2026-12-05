package serverrt

import (
	"strings"
	"testing"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

func TestSelfContainerID(t *testing.T) {
	id := strings.Repeat("ab12", 16)
	mi := "1234 1200 0:52 /var/lib/docker/containers/" + id + "/hostname /etc/hostname rw,relatime - ext4 /dev/sda1 rw\n"
	if got := selfContainerID([]byte(mi), "eaa677127f78"); got != id {
		t.Fatalf("got %q", got)
	}
	// containerd snapshotter layouts keep the same path for /etc/hostname
	mi = "88 70 0:30 /docker/containers/" + id + "/resolv.conf /etc/resolv.conf rw - overlay overlay rw\n"
	if got := selfContainerID([]byte(mi), "x"); got != id {
		t.Fatalf("got %q", got)
	}
}

func TestHostPath(t *testing.T) {
	mounts := []dockerapi.Mount{
		{Type: "bind", Source: "/srv/craterium/data", Destination: "/data"},
		{Type: "bind", Source: "/var/run/docker.sock", Destination: "/var/run/docker.sock"},
		{Type: "volume", Source: "/var/lib/docker/volumes/big/_data", Destination: "/data/servers/big"},
	}
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"/data", "/srv/craterium/data", true},
		{"/data/", "/srv/craterium/data", true},
		{"/data/servers/abc", "/srv/craterium/data/servers/abc", true},
		{"/data/servers/big/world", "/var/lib/docker/volumes/big/_data/world", true}, // most specific mount
		{"/database", "", false},                                                     // a prefix of the name is not a parent folder
		{"/app", "", false},
	} {
		got, ok := hostPath(mounts, c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("hostPath(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
	// same path inside and outside
	if got, ok := hostPath([]dockerapi.Mount{{Source: "/opt/craterium", Destination: "/opt/craterium"}}, "/opt/craterium"); !ok || got != "/opt/craterium" {
		t.Fatal(got, ok)
	}
}

func TestContainerNetworking(t *testing.T) {
	s := &Server{ID: "abc", Runtime: "docker", Port: 30001, MemoryMB: 1024,
		ExtraPorts: []Port{{Port: 8123, Protocol: "tcp", Name: "map"}, {Port: 24454, Protocol: "udp"}}}
	isolated := DockerHost{Network: IsolatedNetwork}
	shared := DockerHost{Network: SharedNetwork, Shared: true}
	for _, c := range []struct {
		name        string
		host        DockerHost
		behind      bool
		wantHostIP  string // "" = not published
		wantBackend string
	}{
		{"host network, proxy on", isolated, true, "127.0.0.1", "127.0.0.1:30001"},
		{"host network, proxy off", isolated, false, "0.0.0.0", "127.0.0.1:30001"},
		{"default bridge, proxy on", DockerHost{}, true, "127.0.0.1", "127.0.0.1:30001"},
		{"shared network, proxy on", shared, true, "", "172.30.0.5:30001"},
		{"shared network, proxy off", shared, false, "0.0.0.0", "172.30.0.5:30001"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := testManager(t)
			m.SetBehindProxy(c.behind)
			m.SetDocker(dockerapi.New("/nonexistent.sock"), c.host)
			m.inst(s.ID).containerIP = "172.30.0.5"
			cfg := m.containerConfig(s, "img", false, "1000:1000", nil, true)
			if cfg.HostConfig.NetworkMode != c.host.Network {
				t.Errorf("network mode %q, want %q", cfg.HostConfig.NetworkMode, c.host.Network)
			}
			b := cfg.HostConfig.PortBindings["30001/tcp"]
			switch {
			case c.wantHostIP == "" && len(b) != 0:
				t.Errorf("published %+v, want nothing", b)
			case c.wantHostIP != "" && (len(b) != 1 || b[0].HostIP != c.wantHostIP || b[0].HostPort != "30001"):
				t.Errorf("published %+v, want %s:30001", b, c.wantHostIP)
			}
			// extra ports are public in every setup
			for _, k := range []string{"8123/tcp", "24454/udp"} {
				b := cfg.HostConfig.PortBindings[k]
				if _, exposed := cfg.ExposedPorts[k]; !exposed || len(b) != 1 || b[0].HostIP != "0.0.0.0" || b[0].HostPort != k[:strings.Index(k, "/")] {
					t.Errorf("extra port %s: %+v", k, b)
				}
			}
			if got := m.BackendAddr(s); got != c.wantBackend {
				t.Errorf("backend %q, want %q", got, c.wantBackend)
			}
			// installers never publish
			if cfg := m.containerConfig(s, "img", false, "1000:1000", nil, false); len(cfg.HostConfig.PortBindings) != 0 {
				t.Errorf("installer publishes %+v", cfg.HostConfig.PortBindings)
			}
		})
	}

	// shared network, no address known yet: Docker's DNS name
	m := testManager(t)
	m.SetBehindProxy(true)
	m.SetDocker(dockerapi.New("/nonexistent.sock"), shared)
	if got := m.BackendAddr(s); got != "craterium-abc:30001" {
		t.Fatal(got)
	}
	// native servers are always on the panel's loopback
	if got := m.BackendAddr(&Server{ID: "n", Runtime: "native", Port: 30002}); got != "127.0.0.1:30002" {
		t.Fatal(got)
	}
}

func TestHostDir(t *testing.T) {
	m := testManager(t)
	m.SetDocker(dockerapi.New("/nonexistent.sock"), DockerHost{DataDir: "/srv/craterium/data"})
	if got := m.hostDir("abc"); got != "/srv/craterium/data/servers/abc" {
		t.Fatal(got)
	}
}

func TestSkipLogged(t *testing.T) {
	have := []string{"[10:00:00] a", "[10:00:01] b", "\x1b[38m[craterium]\x1b[0m Stopping panel", "[10:00:02] c"}
	for _, c := range []struct{ out, want string }{
		{"[10:00:01] b\n[10:00:02] c\n[10:00:05] d\n", "[10:00:05] d\n"},
		{"[10:00:02] c\r\n[10:00:05] d\n", "[10:00:05] d\n"},
		{"[10:00:05] d\n[10:00:06] e\n", "[10:00:05] d\n[10:00:06] e\n"},
		{"[10:00:02] c\n", ""},
		{"", ""},
	} {
		if got := string(skipLogged(have, []byte(c.out))); got != c.want {
			t.Errorf("skipLogged(%q) = %q, want %q", c.out, got, c.want)
		}
	}
}
