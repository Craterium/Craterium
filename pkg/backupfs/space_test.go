package backupfs

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDirSizeAndUnpacked(t *testing.T) {
	dir := t.TempDir()
	srv := filepath.Join(dir, "s1")
	os.MkdirAll(filepath.Join(srv, "world"), 0o755)
	os.MkdirAll(filepath.Join(srv, ".craterium"), 0o755)
	os.WriteFile(filepath.Join(srv, "world", "r.mca"), make([]byte, 3000), 0o644)
	os.WriteFile(filepath.Join(srv, "server.properties"), make([]byte, 100), 0o644)
	os.WriteFile(filepath.Join(srv, ".craterium", "console.log"), make([]byte, 9999), 0o644)
	outside := filepath.Join(dir, "big")
	os.WriteFile(outside, make([]byte, 50000), 0o644)
	os.Symlink(outside, filepath.Join(srv, "link"))

	if n, err := DirSize(srv); err != nil || n != 3100 {
		t.Fatalf("DirSize = %d, %v; want 3100 (no .craterium, links not followed)", n, err)
	}
	if n, err := DirSize(filepath.Join(dir, "missing")); err != nil || n != 0 {
		t.Fatalf("missing: %d %v", n, err)
	}

	d := Disk{Root: filepath.Join(dir, "backups"), ServerDir: func(id string) string { return filepath.Join(dir, id) }}
	res, err := d.BackupArchive(context.Background(), "s1", ArchiveRequest{File: "a.tar.zst"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Unpacked != 3100 {
		t.Fatalf("unpacked = %d, want 3100", res.Unpacked)
	}
	if free, err := FreeSpace(dir); err != nil || free <= 0 {
		t.Fatalf("free space: %d %v", free, err)
	}
}
