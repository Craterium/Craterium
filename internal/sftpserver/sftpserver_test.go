package sftpserver

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
	"github.com/Craterium/Craterium/pkg/sftpd"
)

// fakeNode serves SFTP from <dir>/<server id>, like nodes.Local.
type fakeNode struct {
	nodes.Runtime // the rest is not used
	dir           string
	mu            sync.Mutex
	held          string
}

func (f *fakeNode) Status(string) (serverrt.State, time.Time) {
	return serverrt.StateStopped, time.Time{}
}
func (f *fakeNode) Held(string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held
}

func (f *fakeNode) ServeSFTP(ctx context.Context, id string, rwc io.ReadWriteCloser, o sftpd.Options) error {
	root, err := os.OpenRoot(filepath.Join(f.dir, id))
	if err != nil {
		return err
	}
	defer root.Close()
	stop := context.AfterFunc(ctx, func() { rwc.Close() })
	defer stop()
	return sftpd.Serve(rwc, root, o)
}

type env struct {
	t       *testing.T
	ctx     context.Context
	st      *store.Store
	svc     *Service
	addr    string
	node    *fakeNode
	admin   *store.User
	op      *store.User
	docker  *store.Server
	native  *store.Server
	hostKey ssh.PublicKey
}

func newEnv(t *testing.T) *env {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	dir := t.TempDir()
	st, err := store.OpenSQLite(ctx, filepath.Join(dir, "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	e := &env{t: t, ctx: ctx, st: st, node: &fakeNode{dir: filepath.Join(dir, "servers")}}
	n, err := st.CreateNode(ctx, "local", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	mkUser := func(name, role string) *store.User {
		u := store.NewUser(name, name, role, "x")
		if err := st.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
		return u
	}
	e.admin, e.op = mkUser("admin", store.RoleAdmin), mkUser("op", store.RoleOperator)
	mkServer := func(name, runtime string) *store.Server {
		v := &store.Server{NodeID: n.ID, Name: name, Runtime: runtime, Software: "paper", Kind: "server", MemoryMB: 1024, Port: 30000 + len(name), InstallState: store.InstallInstalled}
		if err := st.CreateServer(ctx, v, ""); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(e.node.dir, v.ID), 0o750); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(e.node.dir, v.ID, "server.properties"), []byte("motd=hi\n"), 0o640)
		return v
	}
	e.docker, e.native = mkServer("My Survival!", "docker"), mkServer("Creative", "native")
	e.svc, err = New(st, func(string) nodes.Runtime { return e.node }, dir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.addr = ln.Addr().String()
	go e.svc.Serve(ctx, ln)
	e.hostKey = e.svc.signer.PublicKey()
	return e
}

func (e *env) dial(user string, methods ...ssh.AuthMethod) (*ssh.Client, error) {
	return ssh.Dial("tcp", e.addr, &ssh.ClientConfig{User: user, Auth: methods, HostKeyCallback: ssh.FixedHostKey(e.hostKey), Timeout: 5 * time.Second})
}

func (e *env) sftp(user string, methods ...ssh.AuthMethod) (*sftp.Client, *ssh.Client) {
	e.t.Helper()
	c, err := e.dial(user, methods...)
	if err != nil {
		e.t.Fatalf("login %s: %v", user, err)
	}
	sc, err := sftp.NewClient(c)
	if err != nil {
		c.Close()
		e.t.Fatalf("sftp: %v", err)
	}
	e.t.Cleanup(func() { sc.Close(); c.Close() })
	return sc, c
}

func (e *env) enable(v *store.Server, by *store.User) (*store.SFTPAccount, string) {
	e.t.Helper()
	a, pw, err := e.svc.SetEnabled(e.ctx, v, by.ID, true)
	if err != nil || pw == "" {
		e.t.Fatalf("enable: %v %q", err, pw)
	}
	return a, pw
}

func TestHostKey(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, HostKeyFile)
	a, err := LoadHostKey(p)
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 || a.PublicKey().Type() != ssh.KeyAlgoED25519 {
		t.Fatalf("mode %v type %s", fi.Mode(), a.PublicKey().Type())
	}
	b, err := LoadHostKey(p)
	if err != nil || ssh.FingerprintSHA256(a.PublicKey()) != ssh.FingerprintSHA256(b.PublicKey()) {
		t.Fatalf("reloaded key differs: %v", err)
	}
}

func TestUsernameAndKeys(t *testing.T) {
	if u := Username("My Survival! Server with a very long name", "abcdefghijk"); u != "my-survival-server-w.abcdef" {
		t.Errorf("username %q", u)
	}
	if u := Username("§§§", "ABCDEFG"); u != "server.abcdef" {
		t.Errorf("username %q", u)
	}
	if pw := NewPassword(); len(pw) != 24 || strings.ContainsAny(pw, "0O1lI") {
		t.Errorf("password %q", pw)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	sp, _ := ssh.NewPublicKey(pub)
	line := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp)))
	norm, keys, err := NormalizeKeys("# laptop\r\n" + line + "  me@laptop\n\n" + line + "\n")
	if err != nil || len(keys) != 1 || norm != line+" me@laptop" {
		t.Fatalf("normalize: %q %d %v", norm, len(keys), err)
	}
	rk, _ := rsa.GenerateKey(rand.Reader, 1024)
	rp, _ := ssh.NewPublicKey(&rk.PublicKey)
	for _, bad := range []string{"hello", `command="ls" ` + line, string(ssh.MarshalAuthorizedKey(rp))} {
		if _, _, err := NormalizeKeys(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestPasswordLogin(t *testing.T) {
	e := newEnv(t)
	a, pw := e.enable(e.docker, e.admin)
	if !strings.HasPrefix(a.Username, "my-survival.") {
		t.Fatalf("username %q", a.Username)
	}
	c, _ := e.sftp(a.Username, ssh.Password(pw))
	f, err := c.Create("/hello.txt")
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("hi"))
	f.Close()
	if b, _ := os.ReadFile(filepath.Join(e.node.dir, e.docker.ID, "hello.txt")); string(b) != "hi" {
		t.Fatalf("on disk %q", b)
	}
	// jailed to its own server: the other server's folder is not reachable
	if _, err := c.Stat("/../" + e.native.ID + "/server.properties"); err == nil {
		t.Error("reached another server's folder")
	}
	if n := e.svc.Sessions(e.docker.ID); n != 1 {
		t.Errorf("sessions %d", n)
	}
	if _, err := e.dial(a.Username, ssh.Password(pw+"x")); err == nil {
		t.Error("wrong password logged in")
	}
	if _, err := e.dial("nobody.abcdef", ssh.Password(pw)); err == nil {
		t.Error("unknown user logged in")
	}
	// audit: one success, one failure, no password
	entries, _ := e.st.AuditFor(e.ctx, e.docker.ID, 10)
	var acts []string
	for _, en := range entries {
		acts = append(acts, en.Action)
		if strings.Contains(en.Detail, pw) {
			t.Error("password in the audit log")
		}
	}
	if j := strings.Join(acts, ","); !strings.Contains(j, "sftp.login,") && !strings.HasSuffix(j, "sftp.login") || !strings.Contains(j, "sftp.login_failed") {
		t.Errorf("audit %v", acts)
	}
}

func TestNoShellNoForwarding(t *testing.T) {
	e := newEnv(t)
	a, pw := e.enable(e.docker, e.admin)
	c, err := e.dial(a.Username, ssh.Password(pw))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s, err := c.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.CombinedOutput("id"); err == nil {
		t.Errorf("exec worked: %s", out)
	}
	s, _ = c.NewSession()
	if err := s.Shell(); err == nil {
		t.Error("shell worked")
	}
	if _, err := c.Dial("tcp", e.addr); err == nil {
		t.Error("direct-tcpip worked")
	}
	if _, err := c.Listen("tcp", "127.0.0.1:0"); err == nil {
		t.Error("remote forwarding worked")
	}
}

func TestKeyLogin(t *testing.T) {
	e := newEnv(t)
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(priv)
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	otherSigner, _ := ssh.NewSignerFromKey(other)
	line := string(ssh.MarshalAuthorizedKey(signer.PublicKey()))
	if _, err := e.svc.SetKeys(e.ctx, e.docker, e.admin.ID, line); err != nil {
		t.Fatal(err)
	}
	a, _ := e.svc.Account(e.ctx, e.docker.ID)
	// keys alone do not log in while SFTP is off
	if _, err := e.dial(a.Username, ssh.PublicKeys(signer)); err == nil {
		t.Fatal("key login while off")
	}
	a, _ = e.enable(e.docker, e.admin)
	c, _ := e.sftp(a.Username, ssh.PublicKeys(signer))
	if _, err := c.Stat("/server.properties"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dial(a.Username, ssh.PublicKeys(otherSigner)); err == nil {
		t.Error("unknown key logged in")
	}
	// removing the key closes the session and refuses the key
	if _, err := e.svc.SetKeys(e.ctx, e.docker, e.admin.ID, ""); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, c)
	if _, err := e.dial(a.Username, ssh.PublicKeys(signer)); err == nil {
		t.Error("removed key logged in")
	}
}

func waitClosed(t *testing.T, c *sftp.Client) {
	t.Helper()
	for range 50 {
		if _, err := c.Getwd(); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("session still open")
}

func TestDisableAndRegenerate(t *testing.T) {
	e := newEnv(t)
	a, pw := e.enable(e.docker, e.admin)
	c, _ := e.sftp(a.Username, ssh.Password(pw))

	a2, pw2, err := e.svc.ResetPassword(e.ctx, e.docker, e.admin.ID)
	if err != nil || pw2 == pw || a2.Username != a.Username {
		t.Fatalf("reset: %v", err)
	}
	waitClosed(t, c)
	if _, err := e.dial(a.Username, ssh.Password(pw)); err == nil {
		t.Error("old password still works")
	}
	c, _ = e.sftp(a.Username, ssh.Password(pw2))

	if _, _, err := e.svc.SetEnabled(e.ctx, e.docker, e.admin.ID, false); err != nil {
		t.Fatal(err)
	}
	waitClosed(t, c)
	if _, err := e.dial(a.Username, ssh.Password(pw2)); err == nil {
		t.Error("disabled server accepted a login")
	}
	// on again: same username, new password
	a3, pw3 := e.enable(e.docker, e.admin)
	if a3.Username != a.Username || pw3 == pw2 {
		t.Errorf("re-enable: %q", a3.Username)
	}
	if _, err := e.dial(a.Username, ssh.Password(pw2)); err == nil {
		t.Error("password from before the toggle works")
	}
	e.sftp(a.Username, ssh.Password(pw3))
}

func TestRoles(t *testing.T) {
	e := newEnv(t)
	ok := func(role, runtime string) bool {
		return RoleDefault(e.ctx, &store.User{Role: role}, &store.Server{Runtime: runtime})
	}
	if !ok(store.RoleAdmin, "native") || !ok(store.RoleOperator, "docker") || ok(store.RoleOperator, "native") || ok(store.RoleViewer, "docker") {
		t.Fatal("RoleDefault")
	}
	// enabled by an operator on Docker: works
	a, pw := e.enable(e.docker, e.op)
	c, _ := e.sftp(a.Username, ssh.Password(pw))
	// the operator becomes a viewer: the login stops working, open sessions close
	if err := e.st.UpdateUserRole(e.ctx, e.op.ID, store.RoleViewer, false); err != nil {
		t.Fatal(err)
	}
	e.svc.check(e.ctx)
	waitClosed(t, c)
	if _, err := e.dial(a.Username, ssh.Password(pw)); err == nil {
		t.Error("login works after the operator lost the role")
	}
	e.st.UpdateUserRole(e.ctx, e.op.ID, store.RoleOperator, false)
	// a login an operator made, on a server that is now native: refused
	if err := e.st.UpdateServerRuntime(e.ctx, e.docker.ID, "native", 0, "", false); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dial(a.Username, ssh.Password(pw)); err == nil {
		t.Error("operator's login works on a native server")
	}
	// native, enabled by an admin: works
	a, pw = e.enable(e.native, e.admin)
	e.sftp(a.Username, ssh.Password(pw))
	// deleting the server ends its login
	if err := e.st.DeleteServer(e.ctx, e.native.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.dial(a.Username, ssh.Password(pw)); err == nil {
		t.Error("login of a deleted server works")
	}
}

func TestHeldClosesSessions(t *testing.T) {
	e := newEnv(t)
	a, pw := e.enable(e.docker, e.admin)
	c, _ := e.sftp(a.Username, ssh.Password(pw))
	e.node.mu.Lock()
	e.node.held = "a backup is being restored"
	e.node.mu.Unlock()
	if err := c.Mkdir("/x"); err == nil || !strings.Contains(err.Error(), "restored") {
		t.Errorf("mkdir while held: %v", err)
	}
	e.svc.check(e.ctx)
	waitClosed(t, c)
}

func TestLimits(t *testing.T) {
	e := newEnv(t)
	a, pw := e.enable(e.docker, e.admin)
	e.svc.MaxPerServer = 2
	e.sftp(a.Username, ssh.Password(pw))
	e.sftp(a.Username, ssh.Password(pw))
	if c, err := e.dial(a.Username, ssh.Password(pw)); err == nil {
		if _, err := sftp.NewClient(c); err == nil {
			t.Error("third session opened")
		}
		c.Close()
	}

	// idle sessions are closed
	e2 := newEnv(t)
	e2.svc.IdleTimeout = 200 * time.Millisecond
	a2, pw2 := e2.enable(e2.docker, e2.admin)
	c2, _ := e2.sftp(a2.Username, ssh.Password(pw2))
	time.Sleep(400 * time.Millisecond)
	waitClosed(t, c2)
}

func TestRateLimit(t *testing.T) {
	e := newEnv(t)
	a, pw := e.enable(e.docker, e.admin)
	for range 10 {
		if _, err := e.dial(a.Username, ssh.Password("wrong-password")); err == nil {
			t.Fatal("wrong password logged in")
		}
	}
	if _, err := e.dial(a.Username, ssh.Password(pw)); err == nil {
		t.Error("the right password worked right after 10 failures from one address")
	}
	// the limiter is auth.Limiter: other addresses are not affected
	if !e.svc.ipLimit.Allow("ip:192.0.2.0/24") {
		t.Error("another address is throttled")
	}
}
