package store

import (
	"context"
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
)

// 00035: servers restart after crashes by default; channels with crash
// events get the crash-loop event; down takes it out again.
func TestMigrationCrashRestart(t *testing.T) {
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
	got, _ := st.Server(ctx, v.ID)
	if !got.CrashRestart || got.CrashMax != 3 || got.CrashWindowMinutes != 10 || !v.CrashRestart {
		t.Fatalf("defaults: %+v", got)
	}
	if err := st.SetCrashRestart(ctx, v.ID, false, 5, 30); err != nil {
		t.Fatal(err)
	}
	if got, _ = st.Server(ctx, v.ID); got.CrashRestart || got.CrashMax != 5 || got.CrashWindowMinutes != 30 {
		t.Fatalf("saved: %+v", got)
	}
	st.Close()

	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sub, _ := fs.Sub(migrations, "migrations")
	p, err := goose.NewProvider(goose.DialectSQLite3, db, sub)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.DownTo(ctx, 30); err != nil {
		t.Fatal(err)
	}
	for id, events := range map[string]string{"a": `["server.crashed","backup.failed"]`, "b": `["backup.failed"]`, "c": `not json`} {
		if _, err := db.ExecContext(ctx, `INSERT INTO notify_channels (id, name, type, events, created_at, updated_at) VALUES (?, ?, 'discord', ?, 0, 0)`, id, id, events); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Up(ctx); err != nil {
		t.Fatal(err)
	}
	events := func(id string) string {
		var s string
		db.QueryRowContext(ctx, `SELECT events FROM notify_channels WHERE id = ?`, id).Scan(&s)
		return s
	}
	for id, want := range map[string]string{"a": `["server.crashed","backup.failed","server.crash_loop"]`, "b": `["backup.failed"]`, "c": `not json`} {
		if got := events(id); got != want {
			t.Errorf("up %s: %s, want %s", id, got, want)
		}
	}
	if _, err := p.DownTo(ctx, 30); err != nil {
		t.Fatal(err)
	}
	if got := events("a"); got != `["server.crashed","backup.failed"]` {
		t.Errorf("down: %s", got)
	}
}
