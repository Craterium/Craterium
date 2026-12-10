package backupfs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/pkg/progress"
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

func TestBackupReceive(t *testing.T) {
	dir := t.TempDir()
	d := Disk{Root: filepath.Join(dir, "backups"), ServerDir: func(id string) string { return filepath.Join(dir, "servers", id) }}
	body := []byte("an archive")
	sum := sha256.Sum256(body)
	sha := hex.EncodeToString(sum[:])
	ctx := context.Background()
	if err := d.BackupReceive(ctx, "s1", "a.tar.zst", bytes.NewReader(body), int64(len(body)), sha); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(d.Root, "s1", "a.tar.zst")); !bytes.Equal(got, body) {
		t.Fatalf("stored %q", got)
	}
	// existing names are never overwritten
	if err := d.BackupReceive(ctx, "s1", "a.tar.zst", bytes.NewReader(body), int64(len(body)), sha); err == nil {
		t.Fatal("overwrote an archive")
	}
	for name, c := range map[string]struct {
		body []byte
		size int64
		sha  string
	}{
		"short.tar.zst": {body[:4], int64(len(body)), sha},
		"long.tar.zst":  {append(append([]byte{}, body...), 'x'), int64(len(body)), sha},
		"bad.tar.zst":   {body, int64(len(body)), strings.Repeat("0", 64)},
	} {
		err := d.BackupReceive(ctx, "s1", name, bytes.NewReader(c.body), c.size, c.sha)
		if !errors.Is(err, ErrStoreMismatch) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(d.Root, "s1", name)); !os.IsNotExist(err) {
			t.Errorf("%s was kept", name)
		}
		if _, err := os.Stat(filepath.Join(d.Root, "s1", name+".partial")); !os.IsNotExist(err) {
			t.Errorf("%s.partial was left", name)
		}
	}
	if err := d.BackupReceive(ctx, "s1", "../x.tar.zst", bytes.NewReader(body), int64(len(body)), sha); err == nil {
		t.Fatal("bad name accepted")
	}
	if err := d.BackupReceive(ctx, "s1", "c.tar.zst", bytes.NewReader(body), 1<<62, sha); err == nil {
		t.Fatal("no free-space check")
	}
}

// Archive and restore report the bytes they read to the context's reporter.
func TestDiskProgress(t *testing.T) {
	d, servers := newDisk(t)
	write(t, servers, "s1/world/region.mca", strings.Repeat("r", 5000), 0o644)
	write(t, servers, "s1/server.properties", "motd=x\n", 0o644)
	var last progress.Progress
	n := 0
	ctx := progress.With(context.Background(), func(p progress.Progress) { last, n = p, n+1 })
	res, err := d.BackupArchive(ctx, "s1", ArchiveRequest{File: "a.tar.zst"})
	if err != nil {
		t.Fatal(err)
	}
	if n == 0 || last.Label != "Archiving" || last.Done != 5007 || last.Total != 5007 {
		t.Fatalf("archive progress %+v (%d reports)", last, n)
	}
	n = 0
	if _, err := d.BackupReplace(ctx, "s1", Source{File: "a.tar.zst", SHA256: res.SHA256}); err != nil {
		t.Fatal(err)
	}
	if n == 0 || last.Label != "Restoring" || last.Total != res.Size || last.Done != res.Size {
		t.Fatalf("restore progress %+v (%d reports)", last, n)
	}
}
