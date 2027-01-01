package serverrt

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

// fakeRegistry is a Docker Engine API with images and pulls that the test controls.
type fakeRegistry struct {
	mu      sync.Mutex
	local   map[string]bool
	pulls   map[string]int
	fail    bool          // pulls fail (registry unreachable)
	release chan struct{} // pulls wait for this when not nil
}

func (f *fakeRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/images/") && strings.HasSuffix(r.URL.Path, "/json"):
		ref := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/images/"), "/json")
		f.mu.Lock()
		ok := f.local[ref]
		f.mu.Unlock()
		if !ok {
			w.WriteHeader(404)
			json.NewEncoder(w).Encode(map[string]string{"message": "no such image"})
			return
		}
		w.Write([]byte(`{}`))
	case r.Method == "POST" && r.URL.Path == "/images/create":
		ref := r.URL.Query().Get("fromImage") + ":" + r.URL.Query().Get("tag")
		f.mu.Lock()
		f.pulls[ref]++
		fail, release := f.fail, f.release
		f.mu.Unlock()
		if release != nil {
			<-release
		}
		if fail {
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]string{"message": "registry unreachable"})
			return
		}
		f.mu.Lock()
		f.local[ref] = true
		f.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]string{"status": "Status: Downloaded newer image for " + ref})
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeRegistry) pullCount(ref string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pulls[ref]
}

func newImageManager(t *testing.T) (*Manager, *fakeRegistry, *time.Time, *sync.WaitGroup) {
	dir, err := os.MkdirTemp("", "crtimg")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	reg := &fakeRegistry{local: map[string]bool{}, pulls: map[string]int{}}
	srv := &http.Server{Handler: reg}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	m := New(nil, nil, slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir(), nil, nil)
	m.SetDocker(dockerapi.New(sock), DockerHost{})
	m.imageDelay = 0
	m.memFree = func() (uint64, error) { return 8 << 30, nil }
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	m.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	var wg sync.WaitGroup
	m.imageRefreshed = func(done <-chan struct{}) {
		wg.Add(1)
		go func() { <-done; wg.Done() }()
	}
	return m, reg, &now, &wg
}

// A start uses the local image at once and refreshes an old one in the
// background; a registry that cannot be reached never delays it.
func TestImageRefreshOnStart(t *testing.T) {
	m, reg, now, wg := newImageManager(t)
	ctx := context.Background()
	s := &Server{ID: "s1", JavaMajor: 21, DockerImage: "example/java:21"}
	reg.local["example/java:21"] = true
	i := m.inst(s.ID)

	// never pulled by Craterium (an older panel): refreshed once, in the background
	reg.release = make(chan struct{})
	start := time.Now()
	if ref, _, err := m.image(ctx, s, i, false); err != nil || ref != "example/java:21" {
		t.Fatalf("start: %q %v", ref, err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("the start waited for the pull")
	}
	// a second start meanwhile does not pull twice
	m.image(ctx, s, i, false)
	close(reg.release)
	wg.Wait()
	reg.release = nil
	if n := reg.pullCount("example/java:21"); n != 1 {
		t.Fatalf("pulls after the first starts: %d", n)
	}

	// fresh: no pull
	m.image(ctx, s, i, false)
	wg.Wait()
	if n := reg.pullCount("example/java:21"); n != 1 {
		t.Fatalf("a fresh image was pulled again: %d", n)
	}

	// the record survives a panel restart
	m2 := New(nil, nil, m.log, filepath.Dir(m.dir), nil, nil)
	m2.SetDocker(m.docker, DockerHost{})
	m2.now, m2.imageRefreshed = m.now, m.imageRefreshed
	if m2.imageStale("example/java:21") {
		t.Fatal("pull time not persisted")
	}

	// 8 days later: pulled again in the background
	*now = now.Add(8 * 24 * time.Hour)
	m.image(ctx, s, i, false)
	wg.Wait()
	if n := reg.pullCount("example/java:21"); n != 2 {
		t.Fatalf("old image not refreshed: %d", n)
	}

	// another 8 days, registry down: the start goes on, the next one does not ask again
	*now = now.Add(8 * 24 * time.Hour)
	reg.fail = true
	if _, _, err := m.image(ctx, s, i, false); err != nil {
		t.Fatalf("start with the registry down: %v", err)
	}
	wg.Wait()
	m.image(ctx, s, i, false)
	wg.Wait()
	if n := reg.pullCount("example/java:21"); n != 3 {
		t.Fatalf("pulls with the registry down: %d", n)
	}
	*now = now.Add(7 * time.Hour) // after imageRetry: tried again
	m.image(ctx, s, i, false)
	wg.Wait()
	if n := reg.pullCount("example/java:21"); n != 4 {
		t.Fatalf("no retry after the back-off: %d", n)
	}

	// refresh turned off
	reg.fail = false
	m.SetImageMaxAge(0)
	*now = now.Add(30 * 24 * time.Hour)
	m.image(ctx, s, i, false)
	wg.Wait()
	if n := reg.pullCount("example/java:21"); n != 4 {
		t.Fatalf("pulled with the refresh off: %d", n)
	}
}

// Our own image is not published yet: after one failed pull, starts within
// the back-off go straight to the fallback image.
func TestImageOwnMissingFallsBack(t *testing.T) {
	m, reg, _, wg := newImageManager(t)
	ctx := context.Background()
	s := &Server{ID: "s1", JavaMajor: 21}
	own, fallback := "ghcr.io/craterium/java:temurin-21", "eclipse-temurin:21-jre"
	reg.local[fallback] = true
	reg.fail = true
	i := m.inst(s.ID)
	for range 3 {
		ref, ownImg, err := m.image(ctx, s, i, false)
		if err != nil || ref != fallback || ownImg {
			t.Fatalf("start: %q %v %v", ref, ownImg, err)
		}
	}
	wg.Wait()
	if n := reg.pullCount(own); n != 1 {
		t.Fatalf("own image pulled %d times", n)
	}
}
