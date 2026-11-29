//go:build !windows

package files

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestKeepOwnerAsRoot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	dir := t.TempDir()
	if err := os.Chown(dir, 4242, 4343); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := WriteText(root, "plugins/X/config.yml", "a: 1\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := Upload(root, "up/load.bin", bytes.NewReader([]byte("x")), 10); err != nil {
		t.Fatal(err)
	}
	if err := Mkdir(root, "a/b"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"plugins", "plugins/X", "plugins/X/config.yml", "up", "up/load.bin", "a", "a/b"} {
		u, g, ok := lstatOwner(root, p)
		if !ok || u != 4242 || g != 4343 {
			t.Errorf("%s owned by %d:%d", p, u, g)
		}
	}
	// a root-owned folder (native server run by a root panel) is left alone
	dir2 := t.TempDir()
	root2, _ := os.OpenRoot(dir2)
	defer root2.Close()
	_ = WriteText(root2, "x.txt", "x")
	if fi, _ := os.Stat(filepath.Join(dir2, "x.txt")); fi == nil {
		t.Fatal("not written")
	}
	if u, _, _ := lstatOwner(root2, "x.txt"); u != 0 {
		t.Errorf("root folder: file owned by %d", u)
	}
}
