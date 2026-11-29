//go:build unix

package serverrt

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
)

// A server can replace any file in its folder with a symlink. The panel must
// not follow one out of the folder (security review C1).
func TestServerFolderSymlinksStayInside(t *testing.T) {
	m := testManager(t)
	m.SetBehindProxy(true)
	outside := filepath.Join(t.TempDir(), "authorized_keys")
	writeFile(t, outside, "keep me\n")
	s := &store.Server{ID: "evil", Kind: "server", Software: "paper", MCVersion: "1.21.11", Port: 30001}
	dir := m.Dir(s.ID)
	os.MkdirAll(filepath.Join(dir, "config"), 0o755)
	for _, name := range []string{"server.properties", "config/paper-global.yml", "eula.txt"} {
		if err := os.Symlink(outside, filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = m.prepareNetwork(s)
	_ = writeEULA(dir, true)
	if got := read(t, outside); got != "keep me\n" {
		t.Fatalf("a file outside the server folder was changed: %q", got)
	}
}

func TestMigrateLegacyMeta(t *testing.T) {
	m := testManager(t)
	outside := filepath.Join(t.TempDir(), "target")
	writeFile(t, outside, "keep me\n")
	old := filepath.Join(m.Dir("s1"), legacyMeta)
	writeFile(t, filepath.Join(old, "pid.json"), `{"pid":1,"token":"x"}`)
	os.Symlink(outside, filepath.Join(old, "console.log"))
	if err := syscall.Mkfifo(filepath.Join(old, "stdin"), 0o600); err != nil {
		t.Fatal(err)
	}

	m.migrateLegacyMeta("s1")
	if _, err := os.Lstat(old); !os.IsNotExist(err) {
		t.Errorf("legacy folder still there: %v", err)
	}
	if read(t, m.pidPath("s1")) == "" {
		t.Error("pidfile not moved")
	}
	if fi, err := os.Lstat(filepath.Join(m.meta("s1"), "stdin")); err != nil || fi.Mode().Type() != os.ModeNamedPipe {
		t.Errorf("FIFO not moved: %v", err)
	}
	if _, err := os.Lstat(m.logPath("s1")); !os.IsNotExist(err) {
		t.Error("a symlinked console.log was moved into the run folder")
	}
	if read(t, outside) != "keep me\n" {
		t.Error("symlink target changed")
	}
	if fi, err := os.Stat(m.runDir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Errorf("run folder mode: %v %v", fi.Mode(), err)
	}

	// a whole symlinked .craterium is removed, its target left alone
	os.MkdirAll(m.Dir("s2"), 0o755)
	os.Symlink(filepath.Dir(outside), filepath.Join(m.Dir("s2"), legacyMeta))
	m.migrateLegacyMeta("s2")
	if read(t, outside) != "keep me\n" {
		t.Error("target of a symlinked .craterium changed")
	}
}

// A pidfile that does not match the server's runtime is not adopted.
func TestAdoptRuntimeMismatch(t *testing.T) {
	m := testManager(t)
	s := &store.Server{ID: "d1", Runtime: "docker", InstallState: store.InstallInstalled}
	b, _ := json.Marshal(pidfile{PID: os.Getpid(), Token: "x"})
	writeFile(t, m.pidPath(s.ID), string(b))
	m.adopt(s, m.inst(s.ID))
	if st, _ := m.Status(s.ID); st != StateStopped {
		t.Errorf("state %s", st)
	}
	if _, err := os.Stat(m.pidPath(s.ID)); !os.IsNotExist(err) {
		t.Error("mismatched pidfile kept")
	}
}
