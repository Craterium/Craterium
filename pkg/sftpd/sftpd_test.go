package sftpd

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/pkg/sftp"
)

func TestGrowHook(t *testing.T) {
	_, dir := setup(t)
	var mu sync.Mutex
	var grown int64
	const quota = 100
	c := pipe(t, dir, Options{Grow: func(n int64) error {
		mu.Lock()
		defer mu.Unlock()
		if grown+n > quota {
			return errors.New("this would exceed the server's disk quota")
		}
		grown += n
		return nil
	}})
	f, err := c.Create("/a.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 60)); err != nil {
		t.Fatal(err)
	}
	// rewriting bytes that are already there takes nothing more
	if _, err := f.WriteAt(make([]byte, 60), 0); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if grown != 60 {
		t.Fatalf("grown %d, want 60", grown)
	}
	g, err := c.Create("/b.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.Write(make([]byte, 50)); err == nil {
		t.Fatal("wrote past the quota")
	}
	g.Close()
	if grown != 60 {
		t.Fatalf("a refused write was counted: %d", grown)
	}
}

// pipe connects an SFTP client to Serve on dir.
func pipe(t *testing.T, dir string, o Options) *sftp.Client {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	cr, sw := io.Pipe()
	sr, cw := io.Pipe()
	done := make(chan error, 1)
	go func() { done <- Serve(rwc{sr, sw}, root, o) }()
	c, err := sftp.NewClientPipe(cr, cw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		c.Close()
		cw.Close()
		<-done
		root.Close()
	})
	return c
}

type rwc struct {
	io.Reader
	io.WriteCloser
}

func setup(t *testing.T) (outside, dir string) {
	base := t.TempDir()
	outside = filepath.Join(base, "outside")
	dir = filepath.Join(base, "server")
	for _, d := range []string{outside, dir, filepath.Join(dir, ".craterium"), filepath.Join(dir, "plugins", "floodgate")} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	write := func(p, s string) {
		if err := os.WriteFile(p, []byte(s), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(outside, "secret.txt"), "host secret")
	write(filepath.Join(dir, ".craterium", "console.log"), "meta")
	write(filepath.Join(dir, "server.properties"), "motd=hi\n")
	write(filepath.Join(dir, "plugins", "floodgate", "key.pem"), "KEY")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside", filepath.Join(dir, "escape-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("plugins/floodgate/key.pem", filepath.Join(dir, "key-link")); err != nil {
		t.Fatal(err)
	}
	return outside, dir
}

func readAll(c *sftp.Client, p string) (string, error) {
	f, err := c.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b, err := io.ReadAll(f)
	return string(b), err
}

func TestReadWriteList(t *testing.T) {
	_, dir := setup(t)
	c := pipe(t, dir, Options{NoRead: []string{"plugins/floodgate/key.pem"}})

	if s, err := readAll(c, "/server.properties"); err != nil || s != "motd=hi\n" {
		t.Fatalf("read: %q %v", s, err)
	}
	f, err := c.Create("/world/new.txt")
	if err == nil {
		f.Close()
		t.Fatal("create in a missing folder worked")
	}
	if err := c.Mkdir("/world"); err != nil {
		t.Fatal(err)
	}
	f, err = c.Create("/world/new.txt")
	if err != nil {
		t.Fatal(err)
	}
	f.Write([]byte("hello"))
	f.Close()
	if b, _ := os.ReadFile(filepath.Join(dir, "world", "new.txt")); string(b) != "hello" {
		t.Fatalf("on disk: %q", b)
	}
	if err := c.Rename("/world/new.txt", "/world/renamed.txt"); err != nil {
		t.Fatal(err)
	}
	if err := c.Rename("/world/renamed.txt", "/server.properties"); err == nil {
		t.Fatal("rename over an existing file worked")
	}
	if err := c.PosixRename("/world/renamed.txt", "/world/again.txt"); err != nil {
		t.Fatal(err)
	}
	if err := c.Chmod("/world/again.txt", 0o4755); err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "world", "again.txt")); fi.Mode()&os.ModeSetuid != 0 || fi.Mode().Perm() != 0o755 {
		t.Fatalf("mode: %v", fi.Mode())
	}
	list, err := c.ReadDir("/")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, fi := range list {
		names = append(names, fi.Name())
	}
	if slices.Contains(names, ".craterium") || !slices.Contains(names, "world") {
		t.Fatalf("listing: %v", names)
	}
	if err := c.Remove("/world/again.txt"); err != nil {
		t.Fatal(err)
	}
	if err := c.RemoveDirectory("/world"); err != nil {
		t.Fatal(err)
	}
	if wd, err := c.Getwd(); err != nil || wd != "/" {
		t.Fatalf("getwd: %q %v", wd, err)
	}
	fi, err := c.Stat("/")
	if err != nil || fi.Name() != "/" {
		t.Fatalf("stat /: %v %v", fi, err)
	}
}

func TestJail(t *testing.T) {
	outside, dir := setup(t)
	c := pipe(t, dir, Options{NoRead: []string{"plugins/floodgate/key.pem"}})

	// ".." and absolute paths stay inside: "/../../outside/secret.txt" is "/outside/secret.txt"
	for _, p := range []string{"../outside/secret.txt", "/../outside/secret.txt", "../../../../../" + outside + "/secret.txt", outside + "/secret.txt"} {
		if s, err := readAll(c, p); err == nil {
			t.Errorf("%s: read %q", p, s)
		}
	}
	// symlinks that leave the folder
	if s, err := readAll(c, "/escape"); err == nil {
		t.Errorf("symlink out: read %q", s)
	}
	if _, err := c.ReadDir("/escape-dir"); err == nil {
		t.Error("symlinked folder out: listed")
	}
	if f, err := c.Create("/escape-dir/planted.txt"); err == nil {
		f.Close()
		t.Error("write through a symlinked folder worked")
	}
	if _, err := os.Stat(filepath.Join(outside, "planted.txt")); err == nil {
		t.Error("file planted outside")
	}
	// .craterium is hidden
	for _, p := range []string{"/.craterium/console.log", "/.CRATERIUM/console.log", "/x/../.craterium/console.log"} {
		if s, err := readAll(c, p); err == nil {
			t.Errorf("%s: read %q", p, s)
		}
	}
	if _, err := c.ReadDir("/.craterium"); err == nil {
		t.Error(".craterium listed")
	}
	if err := c.Mkdir("/.craterium/x"); err == nil {
		t.Error("mkdir in .craterium worked")
	}
	// no links
	if err := c.Symlink("/etc/passwd", "/passwd"); err == nil {
		t.Error("symlink created")
	}
	if err := c.Link("/server.properties", "/hard"); err == nil {
		t.Error("hard link created")
	}
	// the folder itself cannot be removed or renamed
	if err := c.RemoveDirectory("/"); err == nil {
		t.Error("removed the folder")
	}
	if err := c.Rename("/", "/x"); err == nil {
		t.Error("renamed the folder")
	}
	// the Floodgate key: not by name, not through a symlink
	for _, p := range []string{"/plugins/floodgate/key.pem", "/PLUGINS/floodgate/key.pem", "/key-link"} {
		if s, err := readAll(c, p); err == nil {
			t.Errorf("%s: read %q", p, s)
		}
	}
	if _, err := c.OpenFile("/plugins/floodgate/key.pem", os.O_RDWR); err == nil {
		t.Error("key opened read-write")
	}
}

func TestLimits(t *testing.T) {
	_, dir := setup(t)
	blocked := errors.New("the server is installing")
	var refuse bool
	c := pipe(t, dir, Options{MaxFileSize: 10, MaxHandles: 2, CanWrite: func() error {
		if refuse {
			return blocked
		}
		return nil
	}})
	f, err := c.Create("/big.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("0123456789ABC")); err == nil {
		t.Error("wrote past the size limit")
	}
	f.Close()
	a, err1 := c.Open("/server.properties")
	b, err2 := c.Open("/server.properties")
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	if x, err := c.Open("/server.properties"); err == nil {
		x.Close()
		t.Error("third handle opened")
	}
	a.Close()
	b.Close()
	if x, err := c.Open("/server.properties"); err != nil {
		t.Errorf("handle not freed: %v", err)
	} else {
		x.Close()
	}
	refuse = true
	if err := c.Mkdir("/blocked"); err == nil || !strings.Contains(err.Error(), "installing") {
		t.Errorf("mkdir while refused: %v", err)
	}
	if _, err := c.Create("/blocked.txt"); err == nil {
		t.Error("create while refused worked")
	}
	if _, err := readAll(c, "/server.properties"); err != nil {
		t.Errorf("read while writes are refused: %v", err)
	}
}
