package serverrt

import (
	"context"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

func TestParseProcStat(t *testing.T) {
	// comm with spaces and a ')' of its own; utime 250, stime 50 ticks, starttime 98765
	line := "4242 (java (main) x) S 1 4242 4242 0 -1 4194560 1000 0 0 0 250 50 0 0 20 0 42 0 98765 7000000000 50000 18446744073709551615 0 0 0 0 0 0 0 4096 0 0 0 0 17 3 0 0 0 0 0\n"
	cpu, start, err := parseProcStat(line)
	if err != nil {
		t.Fatal(err)
	}
	if cpu != 3*time.Second || start != 98765 {
		t.Fatalf("cpu %v start %d", cpu, start)
	}
	for _, bad := range []string{"", "4242 (java", "4242 (java) S 1 2 3", "4242 (java) S 1 4242 4242 0 -1 4194560 1000 0 0 0 x 50 0 0 20 0 42 0 98765 7"} {
		if _, _, err := parseProcStat(bad); err == nil {
			t.Errorf("parsed %q", bad)
		}
	}

	pages, err := parseProcStatm("1700000 51200 3000 1 0 600000 0\n")
	if err != nil || pages != 51200 {
		t.Fatalf("statm: %d %v", pages, err)
	}
	if _, err := parseProcStatm("12"); err == nil {
		t.Error("parsed a short statm")
	}
}

func TestCPUPercent(t *testing.T) {
	t0 := time.Unix(1000, 0)
	p := cpuMark{cpu: 10 * time.Second, at: t0}
	// 15 s of CPU in 10 s of wall time: one and a half cores
	if got := cpuPercent(p, 25*time.Second, t0.Add(10*time.Second)); got != 150 {
		t.Fatalf("got %v", got)
	}
	if got := cpuPercent(p, 5*time.Second, t0.Add(10*time.Second)); got != 0 {
		t.Fatalf("counter went back: %v", got)
	}
	if got := cpuPercent(p, 20*time.Second, t0); got != 0 {
		t.Fatalf("no wall time: %v", got)
	}
}

// SampleUsage measures this test process as if it were a native server.
func TestSampleUsageNative(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("/proc is Linux only")
	}
	m := New(nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir(), nil, nil)
	i := m.inst("s1")
	i.mu.Lock()
	i.pid, i.heapMB, i.kill = os.Getpid(), 512, func() error { return nil }
	i.mu.Unlock()
	m.inst("stopped") // not running: never listed

	if got := m.SampleUsage(context.Background()); len(got) != 0 {
		t.Fatalf("first sample has no CPU average yet: %+v", got)
	}
	// keep a core busy for a moment
	for end := time.Now().Add(200 * time.Millisecond); time.Now().Before(end); {
	}
	got := m.SampleUsage(context.Background())
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	u := got[0]
	if u.ID != "s1" || u.CPU <= 10 || u.MemUsed == 0 || u.MemLimit != 512<<20 {
		t.Fatalf("got %+v", u)
	}

	// a stopped server drops out; a new process starts its average over
	i.mu.Lock()
	i.kill = nil
	i.mu.Unlock()
	if got := m.SampleUsage(context.Background()); len(got) != 0 {
		t.Fatalf("stopped: %+v", got)
	}
}

// SampleUsage measures a Docker container through the stats endpoint.
func TestSampleUsageDocker(t *testing.T) {
	sock := dockerapi.SocketPath("")
	if _, err := os.Stat(sock); err != nil {
		t.Skip("no Docker socket")
	}
	dc := dockerapi.New(sock)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := dc.Version(ctx); err != nil {
		t.Skip("Docker not answering:", err)
	}
	const img = "busybox:latest"
	if ok, _ := dc.ImageExists(ctx, img); !ok {
		t.Skip("no busybox image")
	}
	name := "craterium-test-usage-" + strings.ReplaceAll(time.Now().Format("150405.000000"), ".", "")
	id, err := dc.Create(ctx, name, dockerapi.ContainerConfig{Image: img, Cmd: []string{"sh", "-c", "while :; do :; done"},
		HostConfig: dockerapi.HostConfig{Memory: 64 << 20}})
	if err != nil {
		t.Fatal(err)
	}
	defer dc.Remove(context.Background(), id, true)
	if err := dc.Start(ctx, id); err != nil {
		t.Fatal(err)
	}

	m := New(nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir(), nil, nil)
	m.SetDocker(dc, DockerHost{})
	i := m.inst("d1")
	i.mu.Lock()
	i.container, i.heapMB, i.kill = id, 32, func() error { return nil }
	i.mu.Unlock()
	if got := m.SampleUsage(ctx); len(got) != 0 {
		t.Fatalf("first sample: %+v", got)
	}
	time.Sleep(1500 * time.Millisecond)
	got := m.SampleUsage(ctx)
	if len(got) != 1 {
		t.Fatalf("got %+v", got)
	}
	u := got[0]
	t.Logf("docker usage: %+v", u)
	// the busy loop keeps about one core busy; the limit is the container's
	if u.ID != "d1" || u.CPU < 30 || u.MemUsed == 0 || u.MemLimit != 64<<20 {
		t.Fatalf("got %+v", u)
	}
}
