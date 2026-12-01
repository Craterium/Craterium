//go:build linux || darwin || freebsd

package importer

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func mkfifo(t *testing.T, p string) {
	t.Helper()
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}
}

// ---- running detection ----

// TestMain doubles as a helper process that holds the world lock, the way a
// running Minecraft server does (FileChannel.tryLock: an fcntl lock).
func TestMain(m *testing.M) {
	if p := os.Getenv("IMPORTER_HOLD_LOCK"); p != "" {
		f, err := os.OpenFile(p, os.O_RDWR, 0)
		if err != nil {
			os.Exit(2)
		}
		lk := syscall.Flock_t{Type: syscall.F_WRLCK}
		if err := syscall.FcntlFlock(f.Fd(), syscall.F_SETLK, &lk); err != nil {
			os.Exit(3)
		}
		fmt.Println("locked")
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestRunningServer(t *testing.T) {
	d := t.TempDir()
	jar(t, d, "server.jar", "net.minecraft.bundler.Main", "26.3", 25)
	write(t, d, "server.properties", props(25565)+"level-name=survival\n")
	write(t, d, "survival/session.lock", "☃")
	c, err := Inspect(d)
	if err != nil || c.Running {
		t.Fatalf("stopped server reads as running: %v", err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	cmd.Env = append(os.Environ(), "IMPORTER_HOLD_LOCK="+filepath.Join(d, "survival/session.lock"))
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	buf := make([]byte, 6)
	if _, err := out.Read(buf); err != nil || string(buf) != "locked" {
		t.Fatalf("helper: %q %v", buf, err)
	}
	c, err = Inspect(d)
	if err != nil || !c.Running {
		t.Fatalf("locked world not detected: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "survival/session.lock")); string(b) != "☃" {
		t.Fatal("session.lock changed")
	}
}
