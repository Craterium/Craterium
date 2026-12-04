package httpapi

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverdb"
)

func TestDatabaseAPIRights(t *testing.T) {
	fp := newFilesPanel(t)
	ctx := context.Background()
	base := "/api/v1/servers/" + fp.id + "/database"
	const secret = "AppSecretPassword0123456789abcd"
	if err := fp.st.SaveServerDatabase(ctx, &store.ServerDatabase{ServerID: fp.id, Enabled: true, HostPort: 30002, Name: "s_x", User: "s_x",
		Password: secret, RootPassword: "RootSecretPassword0123456789abcdef", Image: serverdb.DefaultImage, MemoryMB: 512, Backup: true}); err != nil {
		t.Fatal(err)
	}
	if c := fp.admin.do("POST", "/api/v1/users", map[string]string{
		"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create operator: %d", c)
	}
	op := newClientLike(fp.admin)
	if c := op.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil); c != 200 {
		t.Fatalf("operator login: %d", c)
	}

	body := func(p *testPanel) string {
		res := p.raw("GET", base, "", nil)
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != 200 {
			t.Fatalf("get: %d %s", res.StatusCode, b)
		}
		return string(b)
	}
	// viewers see that there is a database, never its credentials
	if b := body(fp.viewer); strings.Contains(b, secret) || strings.Contains(b, "RootSecret") || strings.Contains(b, `"connection"`) || !strings.Contains(b, `"enabled":true`) {
		t.Fatalf("viewer: %s", b)
	}
	// operators have the database right by default
	if b := body(op); !strings.Contains(b, secret) || strings.Contains(b, `"can_manage":true`) {
		t.Fatalf("operator, native: %s", b)
	}
	// admins do; the root password is never sent to anyone
	var v dbView
	if c := fp.admin.do("GET", base, nil, &v); c != 200 || v.Connection == nil || v.Connection.Password != secret || v.Connection.Via != "native" ||
		v.Connection.Host != "127.0.0.1" || v.Connection.Port != 30002 || v.Connection.JDBCURL != "jdbc:mysql://127.0.0.1:30002/s_x" {
		t.Fatalf("admin: %d %+v", c, v.Connection)
	}
	if b := body(fp.admin); strings.Contains(b, "RootSecret") {
		t.Fatal("root password in the answer")
	}
	// no Docker on this test node: the UI says so
	if v.Supported || !strings.Contains(v.Reason, "Docker") {
		t.Fatalf("supported %v %q", v.Supported, v.Reason)
	}

	// a viewer with a grant of the database right gets them too
	users, _ := fp.st.ListUsers(ctx)
	ids := map[string]string{}
	for _, u := range users {
		ids[u.Username] = u.ID
	}
	if c := fp.admin.do("PUT", "/api/v1/servers/"+fp.id+"/access/"+ids["victor"], map[string]any{"rights": []string{"database"}}, nil); c != 200 && c != 204 {
		t.Fatalf("grant: %d", c)
	}
	if b := body(fp.viewer); !strings.Contains(b, secret) {
		t.Fatalf("viewer with a grant: %s", b)
	}
	if _, err := fp.srv.PhpMyAdminLogin(ctx, ids["victor"], fp.id); err != nil {
		t.Fatalf("viewer with a grant: %v", err)
	}
	if c := fp.admin.do("DELETE", "/api/v1/servers/"+fp.id+"/access/"+ids["victor"], nil, nil); c != 200 && c != 204 {
		t.Fatalf("revoke: %d", c)
	}

	// a Docker server: reached by alias
	if err := fp.st.UpdateServerRuntime(ctx, fp.id, "docker", 0, "", false); err != nil {
		t.Fatal(err)
	}
	if c := op.do("GET", base, nil, &v); c != 200 || v.Connection == nil || v.Connection.Password != secret || v.Connection.Host != "database" || v.Connection.Port != 3306 {
		t.Fatalf("operator, docker: %+v", v.Connection)
	}
	if b := body(fp.viewer); strings.Contains(b, secret) {
		t.Fatal("viewer, docker: credentials")
	}

	// viewers: no logs, no restart, no phpMyAdmin token; nobody but admins turns it on or off
	for _, c := range []struct {
		p            *testPanel
		method, path string
		want         int
	}{
		{fp.viewer, "GET", base + "/logs", 403},
		{fp.viewer, "POST", base + "/restart", 403},
		{fp.viewer, "POST", base + "/phpmyadmin", 403},
		{fp.viewer, "PUT", base, 403},
		{op, "PUT", base, 403},
		{op, "DELETE", base, 403},
		{fp.viewer, "GET", "/api/v1/settings/phpmyadmin", 403},
		{op, "PUT", "/api/v1/settings/phpmyadmin", 403},
	} {
		if got := c.p.do(c.method, c.path, map[string]any{"enabled": true}, nil); got != c.want {
			t.Errorf("%s %s: %d, want %d", c.method, c.path, got, c.want)
		}
	}
	// admins: turning it on needs Docker; deleting needs the server's name
	if c := fp.admin.do("PUT", base, map[string]any{"enabled": true}, nil); c != 409 {
		t.Errorf("enable without Docker: %d", c)
	}
	if c := fp.admin.do("DELETE", base, map[string]any{"confirm": "wrong"}, nil); c != 400 {
		t.Errorf("delete without confirmation: %d", c)
	}

	// the gate's check: the server's own user, never root; viewers refused
	login, err := fp.srv.PhpMyAdminLogin(ctx, ids["olga"], fp.id)
	if err != nil || login.User != "s_x" || login.Password != secret || login.Host != serverdb.ContainerName(fp.id) || login.Database != "s_x" {
		t.Fatalf("operator login: %+v %v", login, err)
	}
	if _, err := fp.srv.PhpMyAdminLogin(ctx, ids["victor"], fp.id); err == nil {
		t.Fatal("viewer got a phpMyAdmin login")
	}
	if _, err := fp.srv.PhpMyAdminLogin(ctx, "nobody", fp.id); err == nil {
		t.Fatal("unknown user got a login")
	}
	d, _ := fp.st.ServerDatabase(ctx, fp.id)
	d.Enabled = false
	fp.st.SaveServerDatabase(ctx, d)
	if _, err := fp.srv.PhpMyAdminLogin(ctx, ids["alice"], fp.id); err == nil {
		t.Fatal("login to a database that is off")
	}

	// the database's port counts as used
	used, _ := fp.st.UsedPorts(ctx, mustServer(t, fp).NodeID)
	if !used[30002] {
		t.Fatal("database port not counted as used")
	}
	// deleting the server deletes the row
	if c := fp.admin.do("DELETE", "/api/v1/servers/"+fp.id, nil, nil); c != 204 {
		t.Fatalf("delete server: %d", c)
	}
	if _, err := fp.st.ServerDatabase(ctx, fp.id); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("row left: %v", err)
	}
}

func mustServer(t *testing.T, fp *filesPanel) *store.Server {
	v, err := fp.st.Server(context.Background(), fp.id)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestDBName(t *testing.T) {
	if n := dbName("abcdefghijklmnop"); n != "s_abcdefghijkl" {
		t.Fatal(n)
	}
	if p := randomAlnum(32); len(p) != 32 || strings.Trim(p, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789") != "" {
		t.Fatal(p)
	}
}
