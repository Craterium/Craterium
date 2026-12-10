package httpapi

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/agentlink"
	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/schedule"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// filesPanel is a panel with a local node, one installed server and two signed-in
// clients: an admin and a viewer.
type filesPanel struct {
	admin, viewer *testPanel
	id, dir       string
	st            *store.Store
	srv           *Server
}

func newFilesPanel(t *testing.T, javas ...protocol.JavaRuntime) *filesPanel {
	t.Helper()
	ctx := context.Background()
	dataDir := t.TempDir()
	st, err := store.OpenSQLite(ctx, filepath.Join(dataDir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv, err := New(config.Defaults(), st, agentlink.New(st, log, "test"), log, "test")
	if err != nil {
		t.Fatal(err)
	}
	node, err := st.EnsureLocalNode(ctx, "local", []byte("unused"))
	if err != nil {
		t.Fatal(err)
	}
	rt := serverrt.New(st, srv.API(), log, filepath.Join(dataDir, "servers"), javas, srv.CrateriumAPIURL)
	srv.SetRuntime(rt, node.ID)
	reg := srv.Nodes()
	bk := backup.New(st, func(id string) backup.Node { return reg.For(id) }, log)
	sched := schedule.New(st, func(id string) schedule.Runtime { return reg.For(id) }, bk, log)
	sched.Start(t.Context())
	srv.SetBackups(bk, sched)
	v := &store.Server{NodeID: node.ID, Name: "Survival", Runtime: "native", Software: "paper", Kind: "server",
		MCVersion: "1.21.10", Build: "1", MemoryMB: 1024, Port: 30001, InstallState: store.InstallInstalled}
	if err := st.CreateServer(ctx, v, ""); err != nil {
		t.Fatal(err)
	}
	dir := rt.Dir(v.ID)
	write := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644)
	}
	write("server.properties", "#Minecraft server properties\nmotd=A Minecraft Server\nmax-players=20\nserver-port=30001\nenable-code-of-conduct=false\n")
	write("config/paper-global.yml", "# Paper\nproxies:\n  proxy-protocol: false\n\n# blank line above stays\nwatchdog:\n  early-warning-delay: 10000\n")
	write("plugins/Essentials/config.yml", "heal-cooldown: 60\n")
	write("index.html", "<script>alert(1)</script>")
	write(".craterium/console.log", "secret log")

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
	if c := admin.do("POST", "/api/v1/users", map[string]string{
		"username": "victor", "display_name": "Victor", "role": "viewer", "password": "another good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create viewer: %d", c)
	}
	viewer := client()
	if c := viewer.do("POST", "/api/v1/auth/login", map[string]string{"username": "victor", "password": "another good password"}, nil); c != 200 {
		t.Fatalf("viewer login: %d", c)
	}
	return &filesPanel{admin: admin, viewer: viewer, id: v.ID, dir: dir, st: st, srv: srv}
}

// grantViewer gives the viewer rights on the server (viewers only see it
// without a grant).
func (fp *filesPanel) grantViewer(t *testing.T, rights ...string) {
	t.Helper()
	if err := fp.st.SetGrant(context.Background(), fp.id, fp.viewerID(t), rights); err != nil {
		t.Fatal(err)
	}
}

func (fp *filesPanel) viewerID(t *testing.T) string {
	t.Helper()
	u, err := fp.st.UserByUsername(context.Background(), "victor")
	if err != nil {
		t.Fatal(err)
	}
	return u.ID
}

func (p *testPanel) raw(method, path, contentType string, body io.Reader) *http.Response {
	p.t.Helper()
	req, _ := http.NewRequest(method, p.url+path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	req.Header.Set("Origin", p.url)
	res, err := p.c.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	return res
}

func TestFilesAPI(t *testing.T) {
	fp := newFilesPanel(t)
	fp.grantViewer(t, store.RightFilesRead)
	base := "/api/v1/servers/" + fp.id

	// listing hides .craterium
	var list struct {
		Entries []struct{ Name string }
	}
	if c := fp.viewer.do("GET", base+"/files?path=/", nil, &list); c != 200 {
		t.Fatalf("list: %d", c)
	}
	for _, e := range list.Entries {
		if e.Name == ".craterium" {
			t.Fatal(".craterium listed")
		}
	}
	if c := fp.viewer.do("GET", base+"/files/content?path=.craterium/console.log", nil, nil); c != 400 {
		t.Fatalf("meta read: %d", c)
	}
	if c := fp.viewer.do("GET", base+"/files/content?path=../../test.db", nil, nil); c != 404 {
		t.Fatalf("path escape: %d", c)
	}

	// viewers read but cannot write
	var file struct {
		Content string
		SHA256  string
	}
	if c := fp.viewer.do("GET", base+"/files/content?path=server.properties", nil, &file); c != 200 || !strings.Contains(file.Content, "motd=") {
		t.Fatalf("read: %d", c)
	}
	if c := fp.viewer.do("PUT", base+"/files/content", map[string]string{"path": "x.txt", "content": "x"}, nil); c != 403 {
		t.Fatalf("viewer write: %d", c)
	}
	if c := fp.viewer.do("POST", base+"/files/delete", map[string]any{"paths": []string{"server.properties"}}, nil); c != 403 {
		t.Fatalf("viewer delete: %d", c)
	}

	// stale editor saves are refused
	os.WriteFile(filepath.Join(fp.dir, "server.properties"), []byte(file.Content+"pvp=true\n"), 0o644)
	if c := fp.admin.do("PUT", base+"/files/content", map[string]string{"path": "server.properties", "content": "motd=mine\n", "base_sha256": file.SHA256}, nil); c != 409 {
		t.Fatalf("stale save: %d", c)
	}
	if c := fp.admin.do("PUT", base+"/files/content", map[string]string{"path": "notes.txt", "content": "hello"}, nil); c != 200 {
		t.Fatalf("save: %d", c)
	}

	// uploads: raw body only, and never through a cross-site form
	res := fp.admin.raw("POST", base+"/files/upload?path=plugins/x.jar", "application/octet-stream", strings.NewReader("jar"))
	res.Body.Close()
	if res.StatusCode != 201 {
		t.Fatalf("upload: %d", res.StatusCode)
	}
	if b, _ := os.ReadFile(filepath.Join(fp.dir, "plugins", "x.jar")); string(b) != "jar" {
		t.Fatalf("uploaded: %q", b)
	}
	res = fp.admin.raw("POST", base+"/files/upload?path=y.jar", "multipart/form-data; boundary=x", strings.NewReader("--x--"))
	res.Body.Close()
	if res.StatusCode != 415 {
		t.Fatalf("multipart upload: %d", res.StatusCode)
	}
	req, _ := http.NewRequest("POST", fp.admin.url+base+"/files/upload?path=evil.jar", strings.NewReader("x"))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Origin", "https://evil.example")
	if res, _ := fp.admin.c.Do(req); res.StatusCode != 403 {
		t.Fatalf("cross-site upload: %d", res.StatusCode)
	}
	// octet-stream is only accepted on the upload route
	res = fp.admin.raw("PUT", base+"/files/content", "application/octet-stream", strings.NewReader(`{"path":"a","content":"b"}`))
	res.Body.Close()
	if res.StatusCode != 415 {
		t.Fatalf("octet-stream on JSON route: %d", res.StatusCode)
	}

	// downloads never render in the panel origin
	res = fp.viewer.raw("GET", base+"/files/download?path=index.html", "", nil)
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/octet-stream" || !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") || string(body) != "<script>alert(1)</script>" {
		t.Fatalf("download: %d %v", res.StatusCode, res.Header)
	}
	// folders go as a zip, which can hold secret files: needs secrets
	res = fp.viewer.raw("GET", base+"/files/download?path=config&path=plugins", "", nil)
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatalf("zip without secrets: %d", res.StatusCode)
	}
	fp.grantViewer(t, store.RightFilesRead, store.RightSecrets)
	res = fp.viewer.raw("GET", base+"/files/download?path=config&path=plugins", "", nil)
	body, _ = io.ReadAll(res.Body)
	res.Body.Close()
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatalf("zip download: %v", err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if !strings.Contains(strings.Join(names, ","), "config/paper-global.yml") || !strings.Contains(strings.Join(names, ","), "plugins/x.jar") {
		t.Fatalf("zip: %v", names)
	}

	// actions
	for _, step := range []struct {
		action string
		body   map[string]any
		want   int
	}{
		{"mkdir", map[string]any{"path": "backups"}, 200},
		{"mkdir", map[string]any{"path": "backups"}, 409},
		{"compress", map[string]any{"paths": []string{"config"}, "to": "backups/config"}, 200},
		{"extract", map[string]any{"path": "backups/config.zip", "to": "restored"}, 200},
		{"rename", map[string]any{"path": "notes.txt", "to": "docs/notes.txt"}, 200},
		{"delete", map[string]any{"paths": []string{"restored"}}, 200},
		{"delete", map[string]any{"paths": []string{"/"}}, 400},
		{"rename", map[string]any{"path": "docs", "to": ".craterium/x"}, 400},
	} {
		if c := fp.admin.do("POST", base+"/files/"+step.action, step.body, nil); c != step.want {
			t.Errorf("%s %v: %d, want %d", step.action, step.body, c, step.want)
		}
	}
	var search struct{ Entries []struct{ Path string } }
	fp.viewer.do("GET", base+"/files/search?q=NOTES", nil, &search)
	if len(search.Entries) != 1 || search.Entries[0].Path != "docs/notes.txt" {
		t.Fatalf("search: %+v", search)
	}
}

func TestConfigAPI(t *testing.T) {
	fp := newFilesPanel(t)
	fp.grantViewer(t, store.RightFilesRead)
	base := "/api/v1/servers/" + fp.id

	var list struct {
		Files []struct {
			Path    string
			Curated bool
			Plugin  bool
		}
	}
	fp.viewer.do("GET", base+"/config", nil, &list)
	got := map[string]bool{}
	for _, f := range list.Files {
		got[f.Path] = true
	}
	for _, want := range []string{"server.properties", "config/paper-global.yml", "plugins/Essentials/config.yml"} {
		if !got[want] {
			t.Errorf("config list misses %s: %+v", want, list.Files)
		}
	}

	var doc map[string]any
	if c := fp.viewer.do("GET", base+"/config/doc?path=config/paper-global.yml", nil, &doc); c != 200 {
		t.Fatalf("doc: %d", c)
	}
	if c := fp.viewer.do("PUT", base+"/config/doc", map[string]any{"path": "config/paper-global.yml", "values": map[string]any{"watchdog.early-warning-delay": 15000}}, nil); c != 403 {
		t.Fatalf("viewer config write: %d", c)
	}
	if c := fp.admin.do("PUT", base+"/config/doc", map[string]any{"path": "config/paper-global.yml", "values": map[string]any{"watchdog.early-warning-delay": 15000}}, nil); c != 200 {
		t.Fatalf("config write: %d", c)
	}
	b, _ := os.ReadFile(filepath.Join(fp.dir, "config", "paper-global.yml"))
	if string(b) != "# Paper\nproxies:\n  proxy-protocol: false\n\n# blank line above stays\nwatchdog:\n  early-warning-delay: 15000\n" {
		t.Fatalf("config file:\n%s", b)
	}
	var prob struct{ Detail string }
	if c := fp.admin.do("PUT", base+"/config/doc", map[string]any{"path": "server.properties", "values": map[string]any{"server-port": 25565}}, &prob); c != 422 {
		t.Fatalf("managed key: %d %s", c, prob.Detail)
	}
	if c := fp.admin.do("PUT", base+"/config/doc", map[string]any{"path": "server.properties", "values": map[string]any{"max-players": 50}}, nil); c != 200 {
		t.Fatalf("properties write: %d", c)
	}
}

func TestCodeOfConductAPI(t *testing.T) {
	fp := newFilesPanel(t)
	base := "/api/v1/servers/" + fp.id

	var st struct {
		fileops.CoCState
		CanWrite bool `json:"can_write"`
	}
	if c := fp.viewer.do("GET", base+"/coc", nil, &st); c != 200 || !st.Supported || st.Enabled || len(st.Languages) != 0 || st.CanWrite {
		t.Fatalf("initial: %d %+v", c, st)
	}
	if c := fp.admin.do("PUT", base+"/coc", map[string]any{"enabled": true, "languages": map[string]string{}}, nil); c != 422 {
		t.Fatalf("enable without text: %d", c)
	}
	if c := fp.admin.do("PUT", base+"/coc", map[string]any{"enabled": true, "languages": map[string]string{"../evil": "x"}}, nil); c != 422 {
		t.Fatalf("bad language: %d", c)
	}
	in := map[string]any{"enabled": true, "languages": map[string]string{"en_us": "Be nice.", "de_de": "Sei nett."}}
	if c := fp.admin.do("PUT", base+"/coc", in, &st); c != 200 || !st.Enabled || st.Languages["de_de"] != "Sei nett." {
		t.Fatalf("save: %d %+v", c, st)
	}
	props, _ := os.ReadFile(filepath.Join(fp.dir, "server.properties"))
	if !strings.Contains(string(props), "enable-code-of-conduct=true") || !strings.Contains(string(props), "#Minecraft server properties") {
		t.Fatalf("properties:\n%s", props)
	}
	// dropping a language deletes its file
	in = map[string]any{"enabled": true, "languages": map[string]string{"en_us": "Be nice."}}
	fp.admin.do("PUT", base+"/coc", in, &st)
	if _, err := os.Stat(filepath.Join(fp.dir, "codeofconduct", "de_de.txt")); err == nil {
		t.Fatal("de_de.txt not deleted")
	}
	// older versions without the key are refused
	os.WriteFile(filepath.Join(fp.dir, "server.properties"), []byte("motd=x\n"), 0o644)
	var prob struct{ Detail string }
	if c := fp.admin.do("PUT", base+"/coc", in, &prob); c != 409 {
		t.Fatalf("unsupported version: %d %s", c, prob.Detail)
	}
}

// On a native server, files are admin-only: a jar placed there runs as the
// panel's own user (security review H1). In Docker, operators manage them.
func TestOperatorFilesNativeVsDocker(t *testing.T) {
	fp := newFilesPanel(t)
	if c := fp.admin.do("POST", "/api/v1/users", map[string]string{
		"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create operator: %d", c)
	}
	op := newClientLike(fp.admin)
	if c := op.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil); c != 200 {
		t.Fatalf("operator login: %d", c)
	}
	base := "/api/v1/servers/" + fp.id
	var l struct {
		CanWrite     bool `json:"can_write"`
		NativeLocked bool `json:"native_locked"`
	}
	if c := op.do("GET", base+"/files", nil, &l); c != 200 || l.CanWrite || !l.NativeLocked {
		t.Fatalf("native list: %d %+v", c, l)
	}
	if c := op.do("PUT", base+"/files/content", map[string]string{"path": "plugins/x.jar", "content": "x"}, nil); c != 403 {
		t.Errorf("native write by operator: %d", c)
	}
	if c := op.do("POST", base+"/files/mkdir", map[string]string{"path": "plugins/new"}, nil); c != 403 {
		t.Errorf("native mkdir by operator: %d", c)
	}
	if c := fp.admin.do("PUT", base+"/files/content", map[string]string{"path": "notes.txt", "content": "x"}, nil); c != 200 {
		t.Errorf("native write by admin: %d", c)
	}

	if err := fp.st.UpdateServerRuntime(context.Background(), fp.id, "docker", 0, "", false); err != nil {
		t.Fatal(err)
	}
	if c := op.do("GET", base+"/files", nil, &l); c != 200 || !l.CanWrite || l.NativeLocked {
		t.Fatalf("docker list: %d %+v", c, l)
	}
	if c := op.do("PUT", base+"/files/content", map[string]string{"path": "notes.txt", "content": "y"}, nil); c != 200 {
		t.Errorf("docker write by operator: %d", c)
	}
}
