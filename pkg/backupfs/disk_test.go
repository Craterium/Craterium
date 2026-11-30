package backupfs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

func newDisk(t *testing.T) (Disk, string) {
	data := t.TempDir()
	servers := filepath.Join(data, "servers")
	return Disk{Root: filepath.Join(data, "backups"), ServerDir: func(id string) string { return filepath.Join(servers, id) }}, servers
}

func TestDiskRefusesBadNames(t *testing.T) {
	d, servers := newDisk(t)
	write(t, servers, "s1/a.txt", "x", 0o644)
	ctx := context.Background()
	for _, c := range [][2]string{{"s1", "../x.tar.zst"}, {"s1", "x.zip"}, {"..", "x.tar.zst"}, {"s1", ".hidden.tar.zst"}, {"a/b", "x.tar.zst"}} {
		if _, err := d.BackupArchive(ctx, c[0], ArchiveRequest{File: c[1]}); err == nil {
			t.Errorf("archive %q/%q worked", c[0], c[1])
		}
		if err := d.BackupRemove(ctx, c[0], c[1]); err == nil {
			t.Errorf("remove %q/%q worked", c[0], c[1])
		}
	}
	if err := d.BackupRemove(ctx, "..", ""); err == nil {
		t.Error("removed the parent folder")
	}
	if _, err := d.BackupReplace(ctx, "../s1", Source{File: "x.tar.zst"}); err == nil {
		t.Error("replace outside the servers folder")
	}
}

func TestDiskArchiveOpenReplace(t *testing.T) {
	d, servers := newDisk(t)
	ctx := context.Background()
	write(t, servers, "s1/world/level.dat", "one", 0o644)
	res, err := d.BackupArchive(ctx, "s1", ArchiveRequest{File: "b1.tar.zst"})
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(d.Root, "s1"))
	if err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("backups folder: %v %v", fi, err)
	}
	r, size, err := d.BackupOpen(ctx, "s1", "b1.tar.zst")
	if err != nil || size != res.Size {
		t.Fatalf("open: %d %v", size, err)
	}
	io.Copy(io.Discard, r)
	r.Close()
	if _, _, err := d.BackupOpen(ctx, "s1", "nope.tar.zst"); !errors.Is(err, ErrMissing) {
		t.Fatalf("missing: %v", err)
	}
	write(t, servers, "s1/world/level.dat", "two", 0o644)
	if _, err := d.BackupReplace(ctx, "s1", Source{File: "b1.tar.zst", SHA256: res.SHA256}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(servers, "s1/world/level.dat")); string(b) != "one" {
		t.Fatalf("after replace: %q", b)
	}
	if _, err := d.BackupReplace(ctx, "s1", Source{File: "nope.tar.zst"}); !errors.Is(err, ErrMissing) {
		t.Fatalf("replace from a missing file: %v", err)
	}
}

func TestDiskRecover(t *testing.T) {
	d, servers := newDisk(t)
	write(t, servers, ".replaced-s1/world/level.dat", "one", 0o644) // swap interrupted: s1 is missing
	write(t, servers, ".restore-s1/x", "half", 0o644)
	write(t, servers, "s2/a", "a", 0o644)
	write(t, servers, ".replaced-s2/a", "old", 0o644) // swap done, cleanup was not
	write(t, d.Root, "s1/x.tar.zst.partial", "", 0o600)
	d.Recover(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if b, _ := os.ReadFile(filepath.Join(servers, "s1/world/level.dat")); string(b) != "one" {
		t.Errorf("not rolled back: %q", b)
	}
	if entries, _ := os.ReadDir(servers); len(entries) != 2 {
		t.Errorf("leftovers: %v", entries)
	}
	if p, _ := filepath.Glob(filepath.Join(d.Root, "*", "*.partial")); len(p) != 0 {
		t.Errorf("partials: %v", p)
	}
}
