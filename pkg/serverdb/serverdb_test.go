package serverdb

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/pkg/dockerapi"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

func testSpec(id string, port int) Spec {
	return Spec{ServerID: id, Image: DefaultImage, MemoryMB: 512, HostPort: port, Database: "s_" + id, User: "s_" + id,
		Password: "AppPassword0123456789", RootPassword: "RootPassword0123456789xyz"}
}

func TestContainerConfig(t *testing.T) {
	data := t.TempDir()
	m := New(data, nil, nil)
	s := testSpec("abc123", 31234)
	hostDir := m.hostDir(s.ServerID, serverrt.DockerHost{})
	cfg := ContainerConfig(s, "10001:10001", hostDir)

	// 3306 only on the host's loopback
	if len(cfg.HostConfig.PortBindings) != 1 {
		t.Fatalf("port bindings: %+v", cfg.HostConfig.PortBindings)
	}
	for port, bs := range cfg.HostConfig.PortBindings {
		if port != "3306/tcp" {
			t.Fatalf("published %s", port)
		}
		for _, b := range bs {
			if b.HostIP != "127.0.0.1" || b.HostPort != "31234" {
				t.Fatalf("binding %+v: must be 127.0.0.1:31234", b)
			}
		}
	}
	// the data folder is <data>/databases/<id>, outside the server's folder
	if len(cfg.HostConfig.Binds) != 1 {
		t.Fatalf("binds: %v", cfg.HostConfig.Binds)
	}
	src, dst, _ := strings.Cut(cfg.HostConfig.Binds[0], ":")
	absData, _ := filepath.Abs(data)
	if src != filepath.Join(absData, "databases", "abc123") || dst != "/var/lib/mysql" {
		t.Fatalf("bind %q", cfg.HostConfig.Binds[0])
	}
	serverDir := filepath.Join(absData, "servers", "abc123")
	if rel, err := filepath.Rel(serverDir, src); err == nil && !strings.HasPrefix(rel, "..") {
		t.Fatalf("database folder %s is inside the server folder %s", src, serverDir)
	}
	if rel, err := filepath.Rel(src, serverDir); err == nil && !strings.HasPrefix(rel, "..") {
		t.Fatalf("server folder inside the database folder")
	}
	// hardening
	hc := cfg.HostConfig
	if cfg.User == "" || cfg.User == "0" || strings.HasPrefix(cfg.User, "0:") || !hc.ReadonlyRootfs || len(hc.CapDrop) != 1 || hc.CapDrop[0] != "ALL" ||
		len(hc.CapAdd) != 0 || hc.Memory != 512<<20 || hc.MemorySwap != hc.Memory || hc.PidsLimit == 0 || hc.RestartPolicy.Name != "unless-stopped" {
		t.Fatalf("hardening: user %q %+v", cfg.User, hc)
	}
	if !contains(hc.SecurityOpt, "no-new-privileges:true") {
		t.Fatal("no-new-privileges missing")
	}
	// root only from inside the container
	if !contains(cfg.Env, "MARIADB_ROOT_HOST=localhost") {
		t.Fatal("root is not limited to localhost")
	}
	// its own network, reachable as "database"
	if hc.NetworkMode != serverrt.DatabaseNetwork("abc123") || cfg.NetworkingConfig.EndpointsConfig[hc.NetworkMode].Aliases[0] != serverrt.DatabaseAlias {
		t.Fatalf("network %q %+v", hc.NetworkMode, cfg.NetworkingConfig)
	}
	if cfg.Healthcheck == nil || cfg.Healthcheck.Test[1] != "healthcheck.sh" {
		t.Fatal("no health check")
	}
	// a changed memory limit recreates the container
	s2 := s
	s2.MemoryMB = 1024
	if configHash(s, "10001:10001", hostDir) == configHash(s2, "10001:10001", hostDir) {
		t.Fatal("config hash ignores memory")
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestSpecValidate(t *testing.T) {
	ok := testSpec("abc", 31000)
	if err := ok.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(*Spec){
		"id traversal":  func(s *Spec) { s.ServerID = "../x" },
		"low port":      func(s *Spec) { s.HostPort = 80 },
		"memory":        func(s *Spec) { s.MemoryMB = 10 },
		"db name quote": func(s *Spec) { s.Database = "x`; DROP" },
		"user":          func(s *Spec) { s.User = "root@%" },
		"short pass":    func(s *Spec) { s.Password = "abc" },
		"shell pass":    func(s *Spec) { s.RootPassword = "abcdefghijklmnop$(id)" },
		"image":         func(s *Spec) { s.Image = "evil image" },
	} {
		s := ok
		mod(&s)
		if s.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// TestDocker runs a real database: needs a Docker daemon and the
// mariadb:11.4 image (not pulled by the test).
func TestDocker(t *testing.T) {
	sock := dockerapi.SocketPath("")
	if _, err := os.Stat(sock); err != nil {
		t.Skip("no Docker socket")
	}
	dc := dockerapi.New(sock)
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	if ok, err := dc.ImageExists(ctx, DefaultImage); err != nil || !ok {
		t.Skip("no Docker or no " + DefaultImage + " image")
	}
	data := t.TempDir()
	m := New(data, func() (*dockerapi.Client, serverrt.DockerHost) { return dc, serverrt.DockerHost{} }, nil)
	id := "t" + strings.ReplaceAll(time.Now().Format("150405.000"), ".", "")
	s := testSpec(id, 39871)
	t.Cleanup(func() { _ = m.Remove(context.Background(), id) })

	st, err := m.Ensure(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if st.State != "running" || st.Health != "healthy" || st.HostPort != 39871 || !strings.Contains(st.Digest, "sha256:") {
		t.Fatalf("status %+v", st)
	}
	// the app user over TCP; root over the network is refused
	sql := func(user, pass, q string) (string, error) {
		var out, errb bytes.Buffer
		code, err := dc.Exec(ctx, ContainerName(id), dockerapi.ExecConfig{Cmd: []string{"mariadb", "-h127.0.0.1", "-u" + user, "-p" + pass, "-N", "-e", q}}, nil, &out, &errb)
		if err == nil && code != 0 {
			return "", &execErr{errb.String()}
		}
		return out.String(), err
	}
	if _, err := sql(s.User, s.Password, "CREATE TABLE "+s.Database+".t (v INT); INSERT INTO "+s.Database+".t VALUES (42)"); err != nil {
		t.Fatal(err)
	}
	if _, err := sql("root", s.RootPassword, "SELECT 1"); err == nil {
		t.Fatal("root logged in over TCP")
	}
	out, err := sql(s.User, s.Password, "SHOW DATABASES")
	if err != nil || strings.Contains(out, "mysql") || !strings.Contains(out, s.Database) {
		t.Fatalf("app user sees %q (%v)", out, err)
	}

	// dump, change, restore
	var dump bytes.Buffer
	if err := m.DumpDatabase(ctx, id, &dump); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(dump.String(), "DROP DATABASE IF EXISTS `"+s.Database+"`") || !strings.Contains(dump.String(), "(42)") {
		t.Fatalf("dump: %.300s", dump.String())
	}
	if _, err := sql(s.User, s.Password, "UPDATE "+s.Database+".t SET v = 7"); err != nil {
		t.Fatal(err)
	}
	if err := m.RestoreDatabase(ctx, id, &dump); err != nil {
		t.Fatal(err)
	}
	if out, err := sql(s.User, s.Password, "SELECT v FROM "+s.Database+".t"); err != nil || strings.TrimSpace(out) != "42" {
		t.Fatalf("after restore: %q %v", out, err)
	}

	// off keeps the data; on again finds it
	if err := m.Stop(ctx, id); err != nil {
		t.Fatal(err)
	}
	if st, _ := m.Status(ctx, id); st.Exists {
		t.Fatal("container still there after Stop")
	}
	if err := m.BeforeStart(ctx, &serverrt.Server{ID: id}); err != nil {
		t.Fatal("BeforeStart without a container:", err)
	}
	if _, err := m.Ensure(ctx, s); err != nil {
		t.Fatal(err)
	}
	if out, err := sql(s.User, s.Password, "SELECT v FROM "+s.Database+".t"); err != nil || strings.TrimSpace(out) != "42" {
		t.Fatalf("after off/on: %q %v", out, err)
	}
	logs, err := m.Logs(ctx, id, 20)
	if err != nil || !strings.Contains(logs, "ready for connections") {
		t.Fatalf("logs %q %v", logs, err)
	}

	if err := m.Remove(ctx, id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.Dir(id)); !os.IsNotExist(err) {
		t.Fatal("data folder left after Remove")
	}
}

type execErr struct{ s string }

func (e *execErr) Error() string { return e.s }
