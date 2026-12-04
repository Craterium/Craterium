package httpapi

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/sftpserver"
)

type sftpAnswer struct {
	Available      bool   `json:"available"`
	CanManage      bool   `json:"can_manage"`
	Reason         string `json:"reason"`
	NodeSupported  bool   `json:"node_supported"`
	Enabled        bool   `json:"enabled"`
	Username       string `json:"username"`
	Host           string `json:"host"`
	Port           int    `json:"port"`
	Fingerprint    string `json:"fingerprint"`
	Password       string `json:"password"`
	AuthorizedKeys string `json:"authorized_keys"`
	Keys           []struct {
		Type        string `json:"type"`
		Fingerprint string `json:"fingerprint"`
		Comment     string `json:"comment"`
	} `json:"keys"`
}

func TestSFTPAPI(t *testing.T) {
	fp := newFilesPanel(t) // a native server on the local node
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reg := fp.srv.Nodes()
	svc, err := sftpserver.New(fp.st, func(id string) nodes.Runtime { return reg.For(id) }, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go svc.Serve(ctx, ln)
	fp.srv.SetSFTP(svc)

	if c := fp.admin.do("POST", "/api/v1/users", map[string]string{
		"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create operator: %d", c)
	}
	op := newClientLike(fp.admin)
	if c := op.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil); c != 200 {
		t.Fatalf("operator login: %d", c)
	}
	base := "/api/v1/servers/" + fp.id + "/sftp"

	// viewers: nothing; operators on a native server: the reason, no changes
	var v sftpAnswer
	if c := fp.viewer.do("GET", base, nil, &v); c != 200 || v.CanManage || v.Reason != "" || v.Username != "" {
		t.Fatalf("viewer: %d %+v", c, v)
	}
	if c := fp.viewer.do("PUT", base, map[string]bool{"enabled": true}, nil); c != 403 {
		t.Errorf("viewer enable: %d", c)
	}
	if c := op.do("GET", base, nil, &v); c != 200 || v.CanManage || v.Reason == "" {
		t.Fatalf("operator on native: %d %+v", c, v)
	}
	if c := op.do("PUT", base, map[string]bool{"enabled": true}, nil); c != 403 {
		t.Errorf("operator enable on native: %d", c)
	}

	// admins: on, with a password shown once
	if c := fp.admin.do("GET", base, nil, &v); c != 200 || !v.CanManage || v.Enabled || !v.NodeSupported || !v.Available {
		t.Fatalf("admin: %d %+v", c, v)
	}
	if c := fp.admin.do("PUT", base, map[string]bool{"enabled": true}, &v); c != 200 || !v.Enabled || v.Password == "" || !strings.HasPrefix(v.Username, "survival.") {
		t.Fatalf("enable: %d %+v", c, v)
	}
	if v.Host != "127.0.0.1" || v.Port != svc.Port() || !strings.HasPrefix(v.Fingerprint, "SHA256:") {
		t.Errorf("connection info: %+v", v)
	}
	pw, user := v.Password, v.Username
	var again sftpAnswer
	if fp.admin.do("GET", base, nil, &again); again.Password != "" {
		t.Error("password shown twice")
	}

	// a real login through the local node
	dial := func(m ssh.AuthMethod) (*ssh.Client, error) {
		return ssh.Dial("tcp", ln.Addr().String(), &ssh.ClientConfig{User: user, Auth: []ssh.AuthMethod{m}, HostKeyCallback: ssh.InsecureIgnoreHostKey(), Timeout: 5 * time.Second})
	}
	c, err := dial(ssh.Password(pw))
	if err != nil {
		t.Fatal(err)
	}
	sc, err := sftp.NewClient(c)
	if err != nil {
		t.Fatal(err)
	}
	f, err := sc.Open("/server.properties")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(f)
	f.Close()
	if !strings.Contains(string(b), "motd=") {
		t.Errorf("read %q", b)
	}
	if _, err := sc.Open("/.craterium/console.log"); err == nil {
		t.Error(".craterium readable")
	}
	sc.Close()
	c.Close()

	// regenerate: the old password stops working
	if c := fp.admin.do("POST", base+"/password", nil, &v); c != 200 || v.Password == "" || v.Password == pw {
		t.Fatalf("regenerate: %d", c)
	}
	if _, err := dial(ssh.Password(pw)); err == nil {
		t.Error("old password works after regenerate")
	}
	pw = v.Password

	// keys
	pub, priv, _ := ed25519.GenerateKey(rand.Reader)
	sp, _ := ssh.NewPublicKey(pub)
	signer, _ := ssh.NewSignerFromKey(priv)
	if c := fp.admin.do("PUT", base+"/keys", map[string]string{"authorized_keys": "not a key"}, nil); c != 422 {
		t.Errorf("bad key: %d", c)
	}
	if c := fp.admin.do("PUT", base+"/keys", map[string]string{"authorized_keys": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(sp))) + " laptop"}, &v); c != 200 || len(v.Keys) != 1 || v.Keys[0].Comment != "laptop" {
		t.Fatalf("keys: %d %+v", c, v)
	}
	if c, err := dial(ssh.PublicKeys(signer)); err != nil {
		t.Errorf("key login: %v", err)
	} else {
		c.Close()
	}

	// off: logins stop
	if c := fp.admin.do("PUT", base, map[string]bool{"enabled": false}, &v); c != 200 || v.Enabled {
		t.Fatalf("disable: %d", c)
	}
	if _, err := dial(ssh.Password(pw)); err == nil {
		t.Error("login after disable")
	}

	// Docker: operators may
	if err := fp.st.UpdateServerRuntime(ctx, fp.id, "docker", 0, "", false); err != nil {
		t.Fatal(err)
	}
	if c := op.do("PUT", base, map[string]bool{"enabled": true}, &v); c != 200 || v.Password == "" {
		t.Fatalf("operator enable on docker: %d", c)
	}
	if c, err := dial(ssh.Password(v.Password)); err != nil {
		t.Errorf("login with the operator's password: %v", err)
	} else {
		c.Close()
	}
	// the audit log names the actions, never the password
	entries, _ := fp.st.AuditFor(ctx, fp.id, 50)
	acts := map[string]bool{}
	for _, e := range entries {
		acts[e.Action] = true
		if strings.Contains(e.Detail, v.Password) || strings.Contains(e.Detail, pw) {
			t.Error("password in the audit log")
		}
	}
	for _, a := range []string{"sftp.enabled", "sftp.disabled", "sftp.password_reset", "sftp.keys_changed", "sftp.login"} {
		if !acts[a] {
			t.Errorf("no %s in the audit log", a)
		}
	}

	// a viewer with the sftp right on this (Docker) server: may manage it;
	// the login ends when the grant goes
	victor, err := fp.st.UserByUsername(ctx, "victor")
	if err != nil {
		t.Fatal(err)
	}
	if err := fp.st.SetGrant(ctx, fp.id, victor.ID, []string{"sftp"}); err != nil {
		t.Fatal(err)
	}
	if c := fp.viewer.do("POST", base+"/password", nil, &v); c != 200 || v.Password == "" {
		t.Fatalf("granted viewer: %d", c)
	}
	if c, err := dial(ssh.Password(v.Password)); err != nil {
		t.Errorf("login made by the granted viewer: %v", err)
	} else {
		c.Close()
	}
	fp.st.SetGrant(ctx, fp.id, victor.ID, nil)
	var after sftpAnswer
	if c := fp.viewer.do("GET", base, nil, &after); c != 200 || after.CanManage || after.Username != "" {
		t.Errorf("viewer after the grant went: %d %+v", c, after)
	}
	if _, err := dial(ssh.Password(v.Password)); err == nil {
		t.Error("login works after the grant was removed")
	}
}
