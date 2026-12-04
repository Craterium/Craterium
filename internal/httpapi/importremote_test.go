package httpapi

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// fakeRemote is the part of a remote node's runtime an import uses: an
// install that reports like the agent, uploads, and the file editor.
type fakeRemote struct {
	nodes.Runtime // anything else panics
	st            *store.Store

	mu       sync.Mutex
	files    map[string]string
	held     bool
	released bool
	notes    []string
}

func (f *fakeRemote) Install(s *serverrt.Server, _ bool) {
	f.mu.Lock()
	f.files["paper-26.3-1.jar"] = "fresh jar"
	f.files["eula.txt"] = "eula=true\n"
	f.files["server.properties"] = "server-port=30005\n"
	f.mu.Unlock()
	launch, _ := json.Marshal(serverrt.Launch{Jar: "paper-26.3-1.jar"})
	go f.st.SetInstallResult(context.Background(), s.ID, store.InstallInstalled, "", s.MCVersion, "1", 25, string(launch))
}
func (f *fakeRemote) Hold(string, string) (func(), error) {
	f.held = true
	return func() { f.released = true }, nil
}
func (f *fakeRemote) Upload(_ context.Context, _, p string, r io.Reader) (int64, error) {
	b, err := io.ReadAll(r)
	f.mu.Lock()
	f.files[p] = string(b)
	f.mu.Unlock()
	return int64(len(b)), err
}
func (f *fakeRemote) Note(_, format string, a ...any) {
	f.mu.Lock()
	f.notes = append(f.notes, format)
	f.mu.Unlock()
}
func (f *fakeRemote) FileOp(_ context.Context, _, op string, params, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch op {
	case fileops.OpRead:
		c := f.files[params.(fileops.PathParams).Path]
		*out.(*fileops.TextFile) = fileops.TextFile{Content: c, SHA256: fileops.Hash(c)}
	case fileops.OpWrite:
		in := params.(fileops.WriteParams)
		f.files[in.Path] = in.Content
	}
	return nil
}

func TestImportRemote(t *testing.T) {
	fp := newFilesPanel(t)
	src := filepath.Join(t.TempDir(), "srv")
	vanillaServer(t, src, 25565)
	v := &store.Server{NodeID: fp.srv.localNode, Name: "Remote import", Runtime: "docker", Software: "paper", Kind: "server",
		MCVersion: "26.3", Build: "latest", MemoryMB: 1024, Port: 30005, InstallState: store.InstallInstalling}
	if err := fp.st.CreateServer(t.Context(), v, ""); err != nil {
		t.Fatal(err)
	}
	f := &fakeRemote{st: fp.st, files: map[string]string{}}
	fp.srv.importRemote(v, v.Spec(), f, remoteImport{dir: src, total: 10000, acceptEULA: true})

	if !f.held || !f.released {
		t.Errorf("hold: %v, released: %v", f.held, f.released)
	}
	if f.files["paper-26.3-1.jar"] != "fresh jar" || f.files["eula.txt"] != "eula=true\n" {
		t.Errorf("the fresh jar or the EULA was overwritten: %q %q", f.files["paper-26.3-1.jar"], f.files["eula.txt"])
	}
	if f.files["world/level.dat"] != "level" || !strings.Contains(f.files["server.jar"], "MANIFEST") {
		t.Errorf("files not sent: %v", len(f.files))
	}
	if _, ok := f.files[".crafty"]; ok {
		t.Error("Crafty's marker was sent")
	}
	props := f.files["server.properties"]
	if !strings.Contains(props, "server-ip=\n") || !strings.Contains(props, "query.port=30005") || !strings.Contains(props, "motd=Old server") {
		t.Errorf("server.properties: %q", props)
	}
	got, _ := fp.st.Server(t.Context(), v.ID)
	if got.InstallState != store.InstallInstalled {
		t.Errorf("state: %+v", got)
	}
	if last := f.notes[len(f.notes)-1]; !strings.Contains(last, "Press Start") {
		t.Errorf("last note: %q", last)
	}
}

func TestImportRemoteRefusals(t *testing.T) {
	p := newImportPanel(t)
	src := filepath.Join(t.TempDir(), "srv")
	vanillaServer(t, src, 25565)
	node, _ := p.st.CreateNode(t.Context(), "far", []byte("hash"))
	body := map[string]any{"path": src, "node_id": node.ID, "name": "X", "software": "vanilla", "version": "26.3", "memory_mb": 1024, "fresh": true, "accept_eula": true}
	var pr struct{ Detail string }
	if c := p.admin.do("POST", "/api/v1/import", body, &pr); c != 409 || !strings.Contains(pr.Detail, "offline") {
		t.Fatalf("offline node: %d %q", c, pr.Detail)
	}
	body["node_id"] = "nope"
	if c := p.admin.do("POST", "/api/v1/import", body, nil); c != 422 {
		t.Fatalf("unknown node: %d", c)
	}
}
