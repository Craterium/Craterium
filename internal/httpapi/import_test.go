package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/agentlink"
	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

type importPanel struct {
	admin, operator, viewer *testPanel
	st                      *store.Store
	rt                      *serverrt.Manager
	data, nodeID            string
}

func newImportPanel(t *testing.T) *importPanel {
	t.Helper()
	ctx := context.Background()
	data := t.TempDir()
	st, err := store.OpenSQLite(ctx, filepath.Join(data, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Defaults()
	cfg.Data.Dir = data
	cfg.CrateriumAPI.URL = "http://127.0.0.1:1" // never the network
	srv, err := New(cfg, st, agentlink.New(st, log, "test"), log, "test")
	if err != nil {
		t.Fatal(err)
	}
	node, err := st.EnsureLocalNode(ctx, "local", []byte("unused"))
	if err != nil {
		t.Fatal(err)
	}
	// a Java the tests never run: installs of proxies only download their jar
	rt := serverrt.New(st, srv.API(), log, data, []protocol.JavaRuntime{{Path: "java", Major: 25}}, srv.CrateriumAPIURL)
	srv.SetRuntime(rt, node.ID)
	code, _ := srv.SetupCode(ctx)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	client := func() *testPanel {
		jar, _ := cookiejar.New(nil)
		return &testPanel{t: t, url: ts.URL, code: code, c: &http.Client{Jar: jar}}
	}
	admin := client()
	if c := admin.do("POST", "/api/v1/setup", map[string]string{
		"code": code, "instance_name": "Test", "public_url": ts.URL,
		"username": "alice", "display_name": "Alice", "password": "a very good password",
	}, nil); c != 200 {
		t.Fatalf("setup: %d", c)
	}
	login := func(name, role string) *testPanel {
		if c := admin.do("POST", "/api/v1/users", map[string]string{
			"username": name, "display_name": name, "role": role, "password": "another good password",
		}, nil); c != 201 && c != 200 {
			t.Fatalf("create %s: %d", role, c)
		}
		p := client()
		if c := p.do("POST", "/api/v1/auth/login", map[string]string{"username": name, "password": "another good password"}, nil); c != 200 {
			t.Fatalf("%s login: %d", role, c)
		}
		return p
	}
	return &importPanel{admin: admin, operator: login("olga", "operator"), viewer: login("victor", "viewer"), st: st, rt: rt, data: data, nodeID: node.ID}
}

// vanillaServer writes a small but real-looking vanilla server folder.
func vanillaServer(t *testing.T, dir string, port int) {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, _ := z.Create("META-INF/MANIFEST.MF")
	io.WriteString(w, "Manifest-Version: 1.0\r\nMain-Class: net.minecraft.bundler.Main\r\n\r\n")
	w, _ = z.Create("version.json")
	io.WriteString(w, `{"id":"26.3","name":"26.3","java_version":25}`)
	z.Close()
	files := map[string]string{
		"server.jar":          buf.String(),
		"server.properties":   fmt.Sprintf("motd=Old server\nserver-port=%d\nserver-ip=192.168.1.20\nenable-query=true\nquery.port=25565\n", port),
		"eula.txt":            "eula=true\n",
		"world/level.dat":     "level",
		"world/region/r.mca":  strings.Repeat("r", 4096),
		"world/session.lock":  "☃",
		".crafty":             "Survival last started yesterday",
		"plugins/x/data.yml":  "a: 1",
		"logs/latest.log":     "Starting minecraft server version 26.3\n",
		"usercache.json":      "[]",
		"whitelist.json":      "[]",
		"banned-players.json": "[]",
	}
	for p, c := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, p), []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func (p *importPanel) waitInstalled(t *testing.T, id string) *store.Server {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		v, err := p.st.Server(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if v.InstallState == store.InstallInstalled {
			return v
		}
		if v.InstallState == store.InstallFailed {
			t.Fatalf("import failed: %s", v.InstallError)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("import did not finish")
	return nil
}

func TestImportRoles(t *testing.T) {
	p := newImportPanel(t)
	src := filepath.Join(t.TempDir(), "srv")
	vanillaServer(t, src, 25565)
	for _, c := range []*testPanel{p.operator, p.viewer} {
		if code := c.do("GET", "/api/v1/import", nil, nil); code != 403 {
			t.Errorf("GET /import: %d", code)
		}
		if code := c.do("POST", "/api/v1/import/scan", map[string]string{"path": src}, nil); code != 403 {
			t.Errorf("scan: %d", code)
		}
		if code := c.do("POST", "/api/v1/import", map[string]any{"path": src, "name": "x", "software": "vanilla", "version": "26.3", "memory_mb": 1024, "accept_eula": true}, nil); code != 403 {
			t.Errorf("import: %d", code)
		}
		res := c.raw("POST", "/api/v1/import/upload", "application/octet-stream", strings.NewReader("PK"))
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Errorf("upload: %d", res.StatusCode)
		}
	}
	var ov importOverview
	if code := p.admin.do("GET", "/api/v1/import", nil, &ov); code != 200 || !ov.Local || ov.LocalNodeID != p.nodeID {
		t.Fatalf("overview: %d %+v", code, ov)
	}
}

func TestImportRefusesPaths(t *testing.T) {
	p := newImportPanel(t)
	for _, path := range []string{"/", "/proc", "/etc", "/sys/kernel", "relative", p.data, filepath.Join(p.data, "servers"), filepath.Dir(p.data)} {
		var out map[string]any
		if code := p.admin.do("POST", "/api/v1/import/scan", map[string]string{"path": path}, &out); code != 422 {
			t.Errorf("scan %q: %d %v", path, code, out)
		}
		if code := p.admin.do("POST", "/api/v1/import", map[string]any{"path": path, "name": "x", "software": "vanilla", "version": "26.3", "memory_mb": 1024, "accept_eula": true}, nil); code != 422 {
			t.Errorf("import %q: %d", path, code)
		}
	}
	// a folder without a server
	if code := p.admin.do("POST", "/api/v1/import/scan", map[string]string{"path": t.TempDir()}, nil); code != 404 {
		t.Errorf("empty folder: %d", code)
	}
	// remote nodes are not supported yet
	src := filepath.Join(t.TempDir(), "srv")
	vanillaServer(t, src, 25565)
	if code := p.admin.do("POST", "/api/v1/import", map[string]any{"path": src, "node_id": "other", "name": "x", "software": "vanilla", "version": "26.3", "memory_mb": 1024, "accept_eula": true}, nil); code != 422 {
		t.Errorf("remote node: %d", code)
	}
}

func TestImportFromCrafty(t *testing.T) {
	p := newImportPanel(t)
	root := filepath.Join(t.TempDir(), "crafty")
	id := "7fbeceb0-f56f-4805-aa7f-e8dea8c9fa80"
	src := filepath.Join(root, "servers", id)
	vanillaServer(t, src, 25565)
	os.MkdirAll(filepath.Join(root, "app", "classes"), 0o755) // Crafty without a readable database

	var scan scanResult
	if code := p.admin.do("POST", "/api/v1/import/scan", map[string]string{"path": root}, &scan); code != 200 {
		t.Fatalf("scan: %d", code)
	}
	if scan.Kind != "crafty" || len(scan.Servers) != 1 || scan.Servers[0].Software != "vanilla" || scan.Servers[0].Version != "26.3" || scan.Servers[0].CraftyID != id {
		t.Fatalf("scan: %+v", scan)
	}

	// no EULA, unknown jar
	body := map[string]any{"path": src, "crafty_id": id, "name": "Survival", "software": "vanilla", "version": "26.3", "memory_mb": 1024, "jar": "server.jar", "runtime": "native"}
	if code := p.admin.do("POST", "/api/v1/import", body, nil); code != 422 {
		t.Fatalf("without EULA: %d", code)
	}
	body["accept_eula"] = true
	body["jar"] = "../../etc/passwd"
	if code := p.admin.do("POST", "/api/v1/import", body, nil); code != 422 {
		t.Fatalf("bad jar: %d", code)
	}
	body["jar"] = "server.jar"
	var v serverView
	if code := p.admin.do("POST", "/api/v1/import", body, &v); code != 201 {
		t.Fatalf("import: %d", code)
	}
	got := p.waitInstalled(t, v.ID)
	if got.JavaMajor != 25 || got.MCVersion != "26.3" || got.Kind != "server" || !strings.Contains(got.Launch, `"jar":"server.jar"`) {
		t.Fatalf("record: %+v", got)
	}
	dst := p.rt.Dir(v.ID)
	if b, _ := os.ReadFile(filepath.Join(dst, "world/region/r.mca")); len(b) != 4096 {
		t.Fatal("world not copied")
	}
	if _, err := os.Stat(filepath.Join(dst, ".crafty")); err == nil {
		t.Fatal(".crafty copied")
	}
	props, _ := os.ReadFile(filepath.Join(dst, "server.properties"))
	for _, want := range []string{fmt.Sprintf("server-port=%d", got.Port), "server-ip=\n", fmt.Sprintf("query.port=%d", got.Port), "motd=Old server"} {
		if !strings.Contains(string(props), want) {
			t.Errorf("server.properties lacks %q:\n%s", want, props)
		}
	}
	// the source is untouched
	if b, _ := os.ReadFile(filepath.Join(src, "server.properties")); !strings.Contains(string(b), "server-port=25565") {
		t.Fatal("source changed")
	}
	if _, err := os.Stat(filepath.Join(src, ".crafty")); err != nil {
		t.Fatal("source changed")
	}
	if st, _ := p.rt.Status(v.ID); st != serverrt.StateStopped {
		t.Fatalf("state %s", st)
	}
}

func TestImportRunning(t *testing.T) {
	p := newImportPanel(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	src := filepath.Join(t.TempDir(), "srv")
	vanillaServer(t, src, port)
	body := map[string]any{"path": src, "name": "Busy", "software": "vanilla", "version": "26.3", "memory_mb": 1024, "jar": "server.jar", "accept_eula": true}
	if code := p.admin.do("POST", "/api/v1/import", body, nil); code != 409 {
		t.Fatalf("port in use, not confirmed: %d", code)
	}
	body["confirm_stopped"] = true
	var v serverView
	if code := p.admin.do("POST", "/api/v1/import", body, &v); code != 201 {
		t.Fatalf("confirmed: %d", code)
	}
	p.waitInstalled(t, v.ID)
}

func TestImportUpload(t *testing.T) {
	p := newImportPanel(t)
	src := filepath.Join(t.TempDir(), "srv")
	vanillaServer(t, src, 25565)
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	filepath.Walk(src, func(path string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, path)
		w, _ := z.Create("MyServer/" + filepath.ToSlash(rel))
		b, _ := os.ReadFile(path)
		w.Write(b)
		return nil
	})
	z.Close()

	res := p.admin.raw("POST", "/api/v1/import/upload?name=backup.zip", "application/json", bytes.NewReader(buf.Bytes()))
	res.Body.Close()
	if res.StatusCode != 415 {
		t.Fatalf("json upload: %d", res.StatusCode)
	}
	res = p.admin.raw("POST", "/api/v1/import/upload?name=backup.zip", "application/octet-stream", bytes.NewReader(buf.Bytes()))
	var up struct {
		UploadID string `json:"upload_id"`
		Server   struct {
			Name, Software, Version, Path string
		} `json:"server"`
	}
	json.NewDecoder(res.Body).Decode(&up)
	res.Body.Close()
	if res.StatusCode != 201 || up.UploadID == "" || up.Server.Name != "MyServer" || up.Server.Software != "vanilla" || up.Server.Path != "" {
		t.Fatalf("upload: %d %+v", res.StatusCode, up)
	}
	var v serverView
	if code := p.admin.do("POST", "/api/v1/import", map[string]any{"upload_id": up.UploadID, "name": "From zip", "software": "vanilla", "version": "26.3", "memory_mb": 1024, "jar": "server.jar", "accept_eula": true}, &v); code != 201 {
		t.Fatalf("import: %d", code)
	}
	p.waitInstalled(t, v.ID)
	if b, _ := os.ReadFile(filepath.Join(p.rt.Dir(v.ID), "world/level.dat")); string(b) != "level" {
		t.Fatal("not copied")
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(p.data, "imports", up.UploadID)); os.IsNotExist(err) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("upload staging not removed")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// an upload id is not a path
	for _, id := range []string{"../../etc", up.UploadID, "aaaaaaaaaaaaaaaa"} {
		if code := p.admin.do("POST", "/api/v1/import", map[string]any{"upload_id": id, "name": "x", "software": "vanilla", "version": "26.3", "memory_mb": 1024, "jar": "server.jar", "accept_eula": true}, nil); code != 404 {
			t.Errorf("upload id %q: %d", id, code)
		}
	}

	// zip slip
	buf.Reset()
	z = zip.NewWriter(&buf)
	w, _ := z.Create("../../evil.txt")
	w.Write([]byte("x"))
	z.Close()
	res = p.admin.raw("POST", "/api/v1/import/upload", "application/octet-stream", bytes.NewReader(buf.Bytes()))
	res.Body.Close()
	if res.StatusCode != 422 {
		t.Fatalf("zip slip: %d", res.StatusCode)
	}
	if list, _ := os.ReadDir(filepath.Join(p.data, "imports")); len(list) != 0 {
		t.Fatalf("refused upload left %d folders", len(list))
	}
}
