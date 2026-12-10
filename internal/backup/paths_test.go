package backup

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

type leftQuota struct {
	fakeQuota
	left int64
}

func (q *leftQuota) Left(context.Context, *store.Server) (int64, bool) { return q.left, true }

// browseReady browses the top folder until the file list is read.
func browseReady(t *testing.T, e *env, b *store.Backup, req backupfs.BrowseRequest) *backupfs.BrowseResult {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		res, st, err := e.svc.Browse(context.Background(), e.srv, b, req)
		if err != nil {
			t.Fatal(err)
		}
		if res != nil {
			return res
		}
		if st == nil || time.Now().After(deadline) {
			t.Fatalf("still reading: %+v", st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestBrowseBuildsIndexOnce(t *testing.T) {
	e := newEnv(t)
	b := e.backup(t, Request{Note: "good state"})
	// an older backup: no index next to it
	os.Remove(e.path(b) + ".idx")
	res, st, err := e.svc.Browse(context.Background(), e.srv, b, backupfs.BrowseRequest{})
	if err != nil || res != nil || st == nil {
		t.Fatalf("first browse: %v %v %v", res, st, err)
	}
	res = browseReady(t, e, b, backupfs.BrowseRequest{})
	if len(res.Entries) != 2 || res.Entries[0].Name != "world" {
		t.Fatalf("entries: %+v", res.Entries)
	}
	if _, err := os.Stat(e.path(b) + ".idx"); err != nil {
		t.Fatal("no index kept")
	}
	e2, data, err := e.svc.ReadFile(context.Background(), e.srv, b, "server.properties", 1<<20)
	if err != nil || string(data) != "motd=one\n" || e2.Size != 9 {
		t.Fatalf("read: %+v %q %v", e2, data, err)
	}
	if _, _, err := e.svc.ReadFile(context.Background(), e.srv, b, "server.properties", 3); !errors.Is(err, backupfs.ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	if _, _, err := e.svc.ReadFile(context.Background(), e.srv, b, "world", 100); err == nil {
		t.Fatal("read a folder")
	}
	// deleting the backup removes the index with the archive
	if err := e.svc.Delete(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if left, _ := filepath.Glob(filepath.Join(e.rt.Root, e.srv.ID, "*")); len(left) != 0 {
		t.Fatalf("left after delete: %v", left)
	}
}

func TestRestorePathsSideFolder(t *testing.T) {
	e := newEnv(t)
	b := e.backup(t, Request{Note: "good state"})
	write(t, e.dir, "server.properties", "motd=two\n", 0o644)
	e.rt.state = serverrt.StateRunning
	q := &leftQuota{left: 1}
	e.svc.Quota = q
	if _, err := e.svc.StartRestorePaths(e.srv, b, []string{"server.properties", "world"}, false, ""); err == nil || !strings.Contains(err.Error(), "quota") {
		t.Fatalf("over the quota: %v", err)
	}
	q.left = 1 << 30
	pr, err := e.svc.StartRestorePaths(e.srv, b, []string{"server.properties", "world"}, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Into != SideFolder(b) || pr.SafetyNote != "" || len(pr.Plan.Worlds) != 1 {
		t.Fatalf("restore: %+v", pr)
	}
	waitIdle(t, e)
	if got, _ := os.ReadFile(filepath.Join(e.dir, "server.properties")); string(got) != "motd=two\n" {
		t.Fatalf("the live file changed: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(e.dir, pr.Into, "world/level.dat")); string(got) != "level one" {
		t.Fatalf("side copy: %q", got)
	}
	if _, _, s := kinds(t, e); s != 0 {
		t.Fatal("a side-folder restore took a safety backup")
	}
	if e.rt.held != "" || e.svc.Current(e.srv.ID) != nil {
		t.Fatal("left held or busy")
	}
}

func TestRestorePathsInPlace(t *testing.T) {
	e := newEnv(t)
	b := e.backup(t, Request{Note: "good state"})
	write(t, e.dir, "server.properties", "motd=two\n", 0o644)
	write(t, e.dir, "world/level.dat", "level two", 0o644)

	// a world in place needs the server stopped
	e.rt.state = serverrt.StateRunning
	if _, err := e.svc.StartRestorePaths(e.srv, b, []string{"world/level.dat"}, true, ""); err == nil || !strings.Contains(err.Error(), "stopped") {
		t.Fatalf("world while running: %v", err)
	}
	// other paths in place while it runs, after a safety backup
	pr, err := e.svc.StartRestorePaths(e.srv, b, []string{"server.properties"}, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Into != "" || pr.SafetyNote != PathsSafetyNote(b) {
		t.Fatalf("restore: %+v", pr)
	}
	waitIdle(t, e)
	if got, _ := os.ReadFile(filepath.Join(e.dir, "server.properties")); string(got) != "motd=one\n" {
		t.Fatalf("after restore: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(e.dir, "world/level.dat")); string(got) != "level two" {
		t.Fatal("the world was touched")
	}
	list, _ := e.st.Backups(context.Background(), e.srv.ID)
	if list[0].Kind != store.BackupSafety || list[0].Note != PathsSafetyNote(b) || list[0].Status != store.BackupDone {
		t.Fatalf("safety backup: %+v", list[0])
	}
	// the world once stopped
	e.rt.state = serverrt.StateStopped
	if _, err := e.svc.StartRestorePaths(e.srv, b, []string{"world"}, true, ""); err != nil {
		t.Fatal(err)
	}
	waitIdle(t, e)
	if got, _ := os.ReadFile(filepath.Join(e.dir, "world/level.dat")); string(got) != "level one" {
		t.Fatalf("world after restore: %q", got)
	}
	if e.rt.held != "" {
		t.Fatal("still held")
	}
	// paths that are not in the backup are refused before anything starts
	if _, err := e.svc.StartRestorePaths(e.srv, b, []string{"plugins"}, true, ""); !errors.Is(err, backupfs.ErrNotInBackup) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := e.svc.StartRestorePaths(e.srv, b, []string{"../x"}, false, ""); !errors.Is(err, backupfs.ErrBadPath) {
		t.Fatalf("traversal: %v", err)
	}
}
