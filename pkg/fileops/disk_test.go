package fileops

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestDiskUsage(t *testing.T) {
	root, dir := openRoot(t)
	os.MkdirAll(filepath.Join(dir, "world"), 0o755)
	os.WriteFile(filepath.Join(dir, "world", "level.dat"), make([]byte, 1234), 0o644)
	os.MkdirAll(filepath.Join(dir, ".craterium"), 0o755)
	os.WriteFile(filepath.Join(dir, ".craterium", "console.log"), make([]byte, 999), 0o644)
	res, err := DoContext(context.Background(), root, OpDiskUsage, nil)
	if err != nil {
		t.Fatal(err)
	}
	u := res.(DiskUsage)
	if u.Size != 1234 || u.Free <= 0 {
		t.Fatalf("disk usage: %+v", u)
	}
}
