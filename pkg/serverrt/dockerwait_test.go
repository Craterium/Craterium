package serverrt

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
)

const testContainer = "0123456789abcdef"

func TestDockerAnswersLate(t *testing.T) {
	defer func(d time.Duration) { dockerRetryMin = d }(dockerRetryMin)
	dockerRetryMin = 10 * time.Millisecond
	dir, err := os.MkdirTemp("", "crtwait")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	sock := filepath.Join(dir, "d.sock")
	log := slog.New(slog.DiscardHandler)
	dc := dockerapi.New(sock)

	m := New(nil, nil, log, t.TempDir(), nil, nil)
	m.SetDockerPending()
	s := &Server{ID: "up", Name: "Up", Runtime: "docker", Kind: "server", InstallState: InstallInstalled, Autostart: true, MemoryMB: 1024}
	os.MkdirAll(m.meta(s.ID), 0o755)
	b, _ := json.Marshal(pidfile{Container: testContainer, StartedAt: time.Now()})
	os.WriteFile(m.pidPath(s.ID), b, 0o600)
	m.Restore([]*Server{s})
	if err := m.Start(s); !errors.Is(err, errDockerWait) {
		t.Fatalf("start while waiting: %v", err)
	}
	m.Autostart(t.Context(), []*Server{s}) // says that it waits, does not fail
	snap, _, cancel := m.Subscribe(s.ID)
	cancel()
	if h := strings.Join(snap.History, "\n"); !strings.Contains(h, "Waiting for Docker") || strings.Contains(h, "failed") {
		t.Fatalf("console: %s", h)
	}

	// Docker comes up later, with the server still running in it
	time.AfterFunc(60*time.Millisecond, func() {
		ln, err := net.Listen("unix", sock)
		if err != nil {
			return
		}
		go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/version"):
				w.Write([]byte(`{"Version":"29"}`))
			case strings.HasSuffix(r.URL.Path, "/containers/"+testContainer+"/json"):
				json.NewEncoder(w).Encode(map[string]any{"Id": testContainer, "State": map[string]any{"Running": true},
					"Config": map[string]any{"Labels": map[string]string{labelServer: "up"}}})
			case strings.HasSuffix(r.URL.Path, "/wait"):
				<-r.Context().Done()
			default:
				http.NotFound(w, r)
			}
		}))
	})
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	fails := 1
	h, ok := WaitDocker(ctx, dc, func(context.Context) (DockerHost, error) {
		if fails > 0 {
			fails--
			return DockerHost{}, errors.New("not yet")
		}
		return DockerHost{Network: "n"}, nil
	}, log)
	if !ok || h.Network != "n" {
		t.Fatalf("WaitDocker: %+v %v", h, ok)
	}
	m.ConnectDocker(dc, h, []*Server{s})
	if st, _ := m.Status(s.ID); st != StateStarting && st != StateRunning {
		t.Fatalf("not reconnected: %s", st)
	}
	if m.DockerPending() {
		t.Error("still pending")
	}
}
