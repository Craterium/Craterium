package serverrt

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Craterium/Craterium/pkg/craterapi"
	"github.com/Craterium/Craterium/pkg/protocol"
)

type resultStore struct {
	mu     sync.Mutex
	state  string
	errMsg string
}

func (r *resultStore) SetInstallResult(_ context.Context, _, state, errMsg, _, _ string, _ int, _ string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state, r.errMsg = state, errMsg
	return nil
}
func (r *resultStore) SetInstallState(context.Context, string, string) error { return nil }

func (r *resultStore) wait(t *testing.T) (string, string) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		r.mu.Lock()
		st, msg := r.state, r.errMsg
		r.mu.Unlock()
		if st == InstallInstalled || st == InstallFailed {
			return st, msg
		}
	}
	t.Fatal("the install did not finish")
	return "", ""
}

// A build without a sha256 is installed only when an admin confirmed it for
// this install (Server.AllowUnverified).
func TestInstallRefusesUnverifiedDownload(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/dl") {
			w.Write([]byte("proxy jar"))
			return
		}
		json.NewEncoder(w).Encode(craterapi.Build{Software: "velocity", Version: "3.4.0", ID: "500", JavaMin: 21,
			DefaultArtifact: "server", Artifacts: []craterapi.Artifact{{Name: "server", FileName: "velocity.jar", DownloadURL: "/dl"}}})
	}))
	defer ts.Close()
	st := &resultStore{}
	m := New(st, craterapi.New("test"), slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir(),
		[]protocol.JavaRuntime{{Path: "java", Major: 21}}, func(context.Context) string { return ts.URL })
	s := &Server{ID: "p1", Name: "Proxy", Runtime: "native", Software: "velocity", Kind: "proxy", MCVersion: "3.4.0", Build: "latest", Port: 30100}

	m.Install(s, false)
	if state, msg := st.wait(t); state != InstallFailed || !strings.Contains(msg, "no checksum") {
		t.Fatalf("unconfirmed: %s %q", state, msg)
	}
	if _, err := os.Stat(filepath.Join(m.Dir(s.ID), "velocity.jar")); err == nil {
		t.Fatal("the unverified jar was downloaded")
	}

	st.mu.Lock()
	st.state = ""
	st.mu.Unlock()
	for st, _ := m.Status(s.ID); st == StateInstalling; st, _ = m.Status(s.ID) {
		time.Sleep(5 * time.Millisecond)
	}
	confirmed := *s
	confirmed.AllowUnverified = true
	m.Install(&confirmed, false)
	if state, msg := st.wait(t); state != InstallInstalled {
		t.Fatalf("confirmed: %s %q", state, msg)
	}
	if b, _ := os.ReadFile(filepath.Join(m.Dir(s.ID), "velocity.jar")); string(b) != "proxy jar" {
		t.Fatalf("jar: %q", b)
	}
}
