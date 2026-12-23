package serverrt

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

func TestPublishedBy(t *testing.T) {
	var list []dockerapi.ContainerSummary
	if err := json.Unmarshal([]byte(`[
		{"Id":"a","Names":["/web"],"Ports":[{"PrivatePort":80,"Type":"tcp"},{"PrivatePort":19132,"PublicPort":19132,"Type":"tcp"}]},
		{"Id":"b","Names":["/craterium-x"],"Labels":{"app.craterium.server":"x"},"Ports":[{"IP":"0.0.0.0","PrivatePort":19000,"PublicPort":19132,"Type":"udp"}]}]`), &list); err != nil {
		t.Fatal(err)
	}
	c, private := publishedBy(list, 19132, "udp")
	if c == nil || c.Name() != "craterium-x" || private != 19000 || c.Labels[labelServer] != "x" {
		t.Fatalf("%+v %d", c, private)
	}
	if c, _ := publishedBy(list, 80, "tcp"); c != nil {
		t.Fatal("an unpublished port counted")
	}
}

func TestPortProcess(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("/proc")
	}
	pc, err := net.ListenPacket("udp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	port := pc.LocalAddr().(*net.UDPAddr).Port
	if HostPortFree(port, "udp") {
		t.Fatal("a busy port counts as free")
	}
	if pid, name := portProcess("/proc", port, "udp"); pid != os.Getpid() || name == "" {
		t.Fatalf("pid %d %q, want %d", pid, name, os.Getpid())
	}
	if pid, _ := portProcess("/proc", port, "tcp"); pid != 0 {
		t.Fatalf("tcp: %d", pid)
	}
}

func learnedManager(t *testing.T) *Manager {
	m := New(nil, nil, slog.New(slog.DiscardHandler), t.TempDir(), nil, nil)
	if err := os.MkdirAll(filepath.Dir(m.learnedPath("a")), 0o700); err != nil {
		t.Fatal(err)
	}
	return m
}

// A removed plugin's port must not stay published (and held) for two weeks.
func TestForgetPortsOfRemovedPlugins(t *testing.T) {
	m := learnedManager(t)
	old := time.Now().Add(-time.Hour)
	w := &portWatch{m: m, s: &Server{ID: "a"}, started: time.Now(),
		learned: []learnedPort{{19132, "udp", old}, {25574, "tcp", old}}}
	w.learn(Listener{Port: 25574, Protocol: "tcp"})
	w.forget()
	if len(w.learned) != 2 {
		t.Fatal("forgot a port while plugins still start")
	}
	w.started = time.Now().Add(-portScanFast - time.Second)
	w.forget()
	w.saveLearned()
	if got := m.loadLearned("a"); len(got) != 1 || got[0].Port != 25574 {
		t.Fatalf("%+v", got)
	}
}

func TestReservedPortsAreNotPublished(t *testing.T) {
	m := learnedManager(t)
	a, b := freePort(t), freePort(t)
	raw, _ := json.Marshal([]learnedPort{{a, "tcp", time.Now()}, {b, "tcp", time.Now()}})
	if err := os.WriteFile(m.learnedPath("a"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	m.SetReservedPorts(func(port int, _ string) string {
		if port == a {
			return "Geyser"
		}
		return ""
	})
	if got := m.learnedToPublish(&Server{ID: "a"}); len(got) != 1 || got[0].Port != b {
		t.Fatalf("%+v", got)
	}
}

func TestPortHolderForwarded(t *testing.T) {
	m := learnedManager(t)
	m.forwards.Store(portKey(19132, "udp"), "srv")
	if h := m.PortHolder(context.Background(), 19132, "udp"); h.Kind != HolderServer || h.ServerID != "srv" {
		t.Fatalf("%+v", h)
	}
}
