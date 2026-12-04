package backup

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/store"
)

func TestOrphans(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	real := e.backup(t, Request{})
	now := time.Now()
	e.svc.now = func() time.Time { return now }

	stray := func(server, file string, age time.Duration) string {
		p := filepath.Join(e.rt.Root, server, file)
		os.MkdirAll(filepath.Dir(p), 0o700)
		os.WriteFile(p, []byte("zst"), 0o600)
		at := now.Add(-age)
		os.Chtimes(p, at, at)
		return p
	}
	old := stray(e.srv.ID, "20261101-040000-lost.tar.zst", 48*time.Hour)         // the panel died before recording it
	gone := stray("deletedserver", "20261001-040000-x.tar.zst", 10*24*time.Hour) // a server deleted while its node was offline
	fresh := stray(e.srv.ID, "20261204-120000-new.tar.zst", 10*time.Minute)      // maybe being recorded right now
	stray(e.srv.ID, "20261204-120000-p.tar.zst.partial", 48*time.Hour)           // partial: the node cleans it

	nodeID := e.srv.NodeID
	list, err := e.svc.Orphans(ctx, nodeID)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for _, o := range list {
		files = append(files, o.File)
		if o.Server == e.srv.ID && o.ServerName != "Survival" {
			t.Errorf("server name: %+v", o)
		}
	}
	slices.Sort(files)
	if !slices.Equal(files, []string{"20261001-040000-x.tar.zst", "20261101-040000-lost.tar.zst"}) {
		t.Fatalf("orphans: %v", files)
	}

	// a recorded archive is never deleted as an orphan
	if err := e.svc.DeleteOrphan(ctx, nodeID, e.srv.ID, real.File); err == nil {
		t.Fatal("deleted a recorded backup")
	}
	if _, err := os.Stat(e.path(real)); err != nil {
		t.Fatal("the recorded archive is gone")
	}
	if err := e.svc.DeleteOrphan(ctx, nodeID, "deletedserver", "20261001-040000-x.tar.zst"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(gone); !os.IsNotExist(err) {
		t.Fatal("orphan not deleted")
	}
	if _, err := os.Stat(filepath.Dir(gone)); !os.IsNotExist(err) {
		t.Fatal("the empty folder of the deleted server stayed")
	}

	// automatic: off by default, then older than the grace period only
	if got := e.svc.CleanOrphans(ctx); len(got) != 0 {
		t.Fatalf("cleaned without a grace period: %+v", got)
	}
	e.st.SetSettings(ctx, map[string]string{SettingOrphanDays: "3"})
	if got := e.svc.CleanOrphans(ctx); len(got) != 0 {
		t.Fatalf("cleaned within the grace period: %+v", got)
	}
	e.st.SetSettings(ctx, map[string]string{SettingOrphanDays: "1"})
	if got := e.svc.CleanOrphans(ctx); len(got) != 1 || got[0].File != "20261101-040000-lost.tar.zst" {
		t.Fatalf("cleanup: %+v", got)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("old orphan not deleted")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a fresh archive was deleted")
	}
	if b, _ := e.st.Backup(ctx, real.ID); b == nil || b.Status != store.BackupDone {
		t.Fatal("the real backup changed")
	}
	if acts, _ := e.st.AuditActions(ctx, e.srv.ID); !slices.Contains(acts, "backup.orphan_deleted") {
		t.Errorf("not audited: %v", acts)
	}
}
