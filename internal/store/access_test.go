package store

import (
	"context"
	"database/sql"
	"io/fs"
	"net/url"
	"path/filepath"
	"slices"
	"testing"

	"github.com/pressly/goose/v3"
)

// 00023: console grants get the new chat right; down removes it again.
func TestMigrationChatRight(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	st, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	node, _ := st.EnsureLocalNode(ctx, "local", []byte("x"))
	v := &Server{NodeID: node.ID, Name: "Survival", Runtime: "docker", Software: "paper", Kind: "server", MCVersion: "1.21.10", MemoryMB: 1024, Port: 30001}
	if err := st.CreateServer(ctx, v, ""); err != nil {
		t.Fatal(err)
	}
	perms := []string{"view,console,players", "power", "console,chat"}
	var users []*User
	for _, name := range []string{"ann", "bob", "cid"} {
		u := NewUser(name, "", RoleViewer, "x")
		if err := st.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
		users = append(users, u)
	}
	st.Close()

	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	sub, _ := fs.Sub(migrations, "migrations")
	p, err := goose.NewProvider(goose.DialectSQLite3, db, sub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 19); err != nil {
		t.Fatal(err)
	}
	for i := range users {
		if _, err := db.ExecContext(ctx, `INSERT INTO server_members (server_id, user_id, permissions) VALUES (?, ?, ?)`, v.ID, users[i].ID, perms[i]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	raw := func(i int) string {
		var s string
		db.QueryRowContext(ctx, `SELECT permissions FROM server_members WHERE user_id = ?`, users[i].ID).Scan(&s)
		return s
	}
	for i, want := range []string{"view,console,players,chat", "power", "console,chat"} {
		if got := raw(i); got != want {
			t.Errorf("up %d: %q, want %q", i, got, want)
		}
	}
	if got := parseRights(raw(0)); !slices.Equal(got, []string{RightView, RightConsole, RightChat, RightPlayers}) {
		t.Errorf("read back: %v", got)
	}
	if _, err := p.DownTo(ctx, 19); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"view,console,players", "power", "console"} {
		if got := raw(i); got != want {
			t.Errorf("down %d: %q, want %q", i, got, want)
		}
	}
	db.Close()
}

// server_members existed since 00001 but nothing wrote it. 00012 keeps rows
// with rights (normalising separators) and drops empty ones.
func TestMigrationServerAccess(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "test.db")
	st, err := OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	node, err := st.EnsureLocalNode(ctx, "local", []byte("x"))
	if err != nil {
		t.Fatal(err)
	}
	v := &Server{NodeID: node.ID, Name: "Survival", Runtime: "docker", Software: "paper", Kind: "server", MCVersion: "1.21.10", MemoryMB: 1024, Port: 30001}
	if err := st.CreateServer(ctx, v, ""); err != nil {
		t.Fatal(err)
	}
	var users []*User
	for _, name := range []string{"ann", "bob", "cid"} {
		u := NewUser(name, "", RoleViewer, "x")
		if err := st.CreateUser(ctx, u); err != nil {
			t.Fatal(err)
		}
		users = append(users, u)
	}
	st.Close()

	// back to 00011 and put rows in the old shape
	q := url.Values{}
	q.Add("_pragma", "foreign_keys(1)")
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?"+q.Encode())
	if err != nil {
		t.Fatal(err)
	}
	sub, _ := fs.Sub(migrations, "migrations")
	p, err := goose.NewProvider(goose.DialectSQLite3, db, sub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 11); err != nil {
		t.Fatal(err)
	}
	for i, perms := range []string{"console, power;bogus", "", "files.write"} {
		if _, err := db.ExecContext(ctx, `INSERT INTO server_members (server_id, user_id, permissions) VALUES (?, ?, ?)`, v.ID, users[i].ID, perms); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()

	st, err = OpenSQLite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	gs, err := st.Grants(ctx, v.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	// 00023 adds chat to console grants
	want := map[string][]string{users[0].ID: {RightConsole, RightChat, RightPower}, users[2].ID: {RightFilesWrite}}
	if len(gs) != 2 {
		t.Fatalf("grants: %+v", gs)
	}
	for _, g := range gs {
		if !slices.Equal(g.Rights, want[g.UserID]) {
			t.Errorf("%s: %v, want %v", g.UserID, g.Rights, want[g.UserID])
		}
	}
	var n int
	st.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM server_members`).Scan(&n)
	if n != 2 {
		t.Errorf("empty row kept: %d rows", n)
	}

	// set, replace, remove
	if err := st.SetGrant(ctx, v.ID, users[1].ID, []string{RightConsole}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetGrant(ctx, v.ID, users[1].ID, []string{RightConsole, RightPlayers}); err != nil {
		t.Fatal(err)
	}
	if g, _ := st.GrantFor(ctx, v.ID, users[1].ID); !slices.Equal(g, []string{RightConsole, RightPlayers}) {
		t.Errorf("replaced: %v", g)
	}
	if err := st.SetGrant(ctx, v.ID, users[1].ID, nil); err != nil {
		t.Fatal(err)
	}
	if g, _ := st.GrantFor(ctx, v.ID, users[1].ID); g != nil {
		t.Errorf("removed: %v", g)
	}

	// cascade
	if err := st.DeleteUser(ctx, users[0].ID); err != nil {
		t.Fatal(err)
	}
	if gs, _ := st.Grants(ctx, "", ""); len(gs) != 1 {
		t.Errorf("after user delete: %+v", gs)
	}
	if err := st.DeleteServer(ctx, v.ID); err != nil {
		t.Fatal(err)
	}
	if gs, _ := st.Grants(ctx, "", ""); len(gs) != 0 {
		t.Errorf("after server delete: %+v", gs)
	}
}
