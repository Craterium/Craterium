//go:build !windows

package geyser

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// The Geyser container runs as the folder's owner; a key written by a root
// panel must be readable by it, and an unchanged key must not be replaced.
func TestWriteFileOwnerAndUnchanged(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to hand files to another user")
	}
	dir := t.TempDir()
	if err := os.Chown(dir, 10001, 10001); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, KeyFile)
	if err := writeFile(p, []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	if st := fi.Sys().(*syscall.Stat_t); st.Uid != 10001 || st.Gid != 10001 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("key owned by %d:%d mode %v, want 10001:10001 0600", st.Uid, st.Gid, fi.Mode().Perm())
	}
	ino := fi.Sys().(*syscall.Stat_t).Ino
	if err := writeFile(p, []byte("0123456789abcdef"), 0o600); err != nil {
		t.Fatal(err)
	}
	fi, _ = os.Stat(p)
	if fi.Sys().(*syscall.Stat_t).Ino != ino {
		t.Fatal("an unchanged key was replaced")
	}
	if err := writeFile(p, []byte("fedcba9876543210"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "fedcba9876543210" {
		t.Fatalf("changed key not written: %q", b)
	}
}
