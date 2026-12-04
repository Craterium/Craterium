package backup

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// spaceRT is fakeRT with a disk of a given free size.
type spaceRT struct {
	*fakeRT
	free    int64
	freeErr error
	size    int64 // -1: the node cannot measure (an older agent)
}

func (s *spaceRT) FreeSpace(context.Context) (int64, error) { return s.free, s.freeErr }
func (s *spaceRT) ServerSize(context.Context, string) (int64, error) {
	if s.size < 0 {
		return 0, backupfs.ErrSizeUnknown
	}
	return s.size, nil
}
func (s *spaceRT) DiskName() string { return "the test node" }

func useSpace(e *env, free, size int64) *spaceRT {
	sr := &spaceRT{fakeRT: e.rt, free: free, size: size}
	e.svc.nodes = func(string) Node { return sr }
	return sr
}

func TestBackupRefusedWithoutSpace(t *testing.T) {
	e := newEnv(t)
	const gb = 1 << 30
	sr := useSpace(e, 2*gb, 3*gb)

	// the API path: refused at once, nothing recorded
	_, err := e.svc.Start(Request{Server: e.srv, Kind: store.BackupManual})
	var r Refusal
	if !errors.As(err, &r) || !strings.Contains(err.Error(), "not enough free space on the test node for a backup") ||
		!strings.Contains(err.Error(), "the server folder is 3.0 GB") {
		t.Fatalf("start: %v", err)
	}
	if list, _ := e.st.Backups(context.Background(), e.srv.ID); len(list) != 0 {
		t.Fatalf("a refused backup was recorded: %+v", list)
	}
	if e.svc.Current(e.srv.ID) != nil {
		t.Fatal("the server stayed locked")
	}
	// a schedule gets the same answer
	if _, err := e.svc.Run(context.Background(), Request{Server: e.srv, Kind: store.BackupScheduled}); !errors.As(err, &r) {
		t.Fatalf("run: %v", err)
	}

	// enough space (the folder plus the margin): taken
	sr.free = 4 * gb
	b := e.backup(t, Request{})
	if b.Status != store.BackupDone || b.Unpacked == 0 {
		t.Fatalf("backup with space: %+v", b)
	}

	// an older agent cannot measure: the newest backup's unpacked size is the estimate
	sr.size, sr.free = -1, 10<<20
	if _, err := e.svc.Run(context.Background(), Request{Server: e.srv, Kind: store.BackupManual}); err == nil || !strings.Contains(err.Error(), "the last backup held") {
		t.Fatalf("older agent, 10 MB free: %v", err)
	}
	sr.free = gb
	if b := e.backup(t, Request{}); b.Status != store.BackupDone {
		t.Fatalf("older agent, 1 GB free: %+v", b)
	}
}

func TestSpaceUnknownDoesNotBlock(t *testing.T) {
	e := newEnv(t)
	sr := useSpace(e, 0, -1)
	sr.freeErr = errors.New("no sample")
	if b := e.backup(t, Request{}); b.Status != store.BackupDone {
		t.Fatalf("free space unknown: %+v", b)
	}
	// free space known, folder size unknown and no backup yet: goes ahead too
	e2 := newEnv(t)
	useSpace(e2, 1, -1)
	if b := e2.backup(t, Request{}); b.Status != store.BackupDone {
		t.Fatalf("size unknown: %+v", b)
	}
}

func TestRestoreRefusedWithoutSpace(t *testing.T) {
	e := newEnv(t)
	b := e.backup(t, Request{})
	const gb = 1 << 30
	sr := useSpace(e, gb, 0)
	// pretend the backup is big: 1 GB unpacked, the current folder 512 MB
	b.Unpacked, sr.size = gb, 512<<20
	err := e.svc.StartRestore(e.srv, b, "")
	if err == nil || !strings.Contains(err.Error(), "for the restore") || !strings.Contains(err.Error(), "the backup holds 1.0 GB") {
		t.Fatalf("restore: %v", err)
	}
	if e.svc.Current(e.srv.ID) != nil {
		t.Fatal("the server stayed locked")
	}
	if e.rt.held != "" || e.rt.state != serverrt.StateStopped {
		t.Fatal("the server was touched")
	}
	// enough space: the restore runs
	sr.free = 4 * gb
	if err := e.svc.StartRestore(e.srv, b, ""); err != nil {
		t.Fatalf("restore with space: %v", err)
	}
	for deadline := time.Now().Add(5 * time.Second); e.svc.Current(e.srv.ID) != nil && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
}

func TestCheckSpaceMessage(t *testing.T) {
	err := backupfs.CheckSpace("the import", "the panel host", 1<<30, 512<<20, "the server's files are 1.0 GB")
	var se *backupfs.SpaceError
	if !errors.As(err, &se) || se.Need != 1<<30+backupfs.Margin(1<<30) || !strings.Contains(err.Error(), "about 1.3 GB needed, 512.0 MB free") {
		t.Fatalf("%v", err)
	}
	if backupfs.CheckSpace("x", "y", 100, 1<<30, "") != nil {
		t.Fatal("refused with room to spare")
	}
}
