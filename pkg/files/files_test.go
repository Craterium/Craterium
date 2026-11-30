package files

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
)

// setup returns a server folder opened as a root, plus a sibling "outside" folder
// holding a secret that no operation may read, change or delete.
func setup(t *testing.T) (*os.Root, string, string) {
	t.Helper()
	base := t.TempDir()
	dir := filepath.Join(base, "server")
	outside := filepath.Join(base, "outside")
	for _, d := range []string{dir, outside, filepath.Join(dir, metaDir)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(outside, "secret.txt"), "secret")
	write(t, filepath.Join(dir, metaDir, "console.log"), "log")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root, dir, outside
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need privileges on Windows")
		}
		t.Fatal(err)
	}
}

func assertOutsideUntouched(t *testing.T, outside string) {
	t.Helper()
	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "secret.txt" {
		var names []string
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("outside folder changed: %v", names)
	}
	if b, _ := os.ReadFile(filepath.Join(outside, "secret.txt")); string(b) != "secret" {
		t.Fatalf("outside secret changed: %q", b)
	}
}

func TestClean(t *testing.T) {
	for in, want := range map[string]string{
		"":                  ".",
		"/":                 ".",
		"..":                ".",
		"../../etc/passwd":  "etc/passwd",
		"/plugins/x.yml":    "plugins/x.yml",
		`plugins\x.yml`:     "plugins/x.yml",
		`..\..\x`:           "x",
		"a/./b/../c":        "a/c",
		"world/../../world": "world",
	} {
		got, err := Clean(in)
		if err != nil || got != want {
			t.Errorf("Clean(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{".craterium", "/.craterium/pid", "a/../.craterium", `.craterium\x`, "a\x00b"} {
		if _, err := Clean(in); err == nil {
			t.Errorf("Clean(%q) accepted", in)
		}
	}
}

func TestMetaDirHidden(t *testing.T) {
	root, _, _ := setup(t)
	write(t, filepath.Join(root.Name(), "server.properties"), "motd=x")
	list, err := List(root, "/")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if e.Name == metaDir {
			t.Fatal(".craterium listed")
		}
	}
	if _, _, err := ReadText(root, ".craterium/console.log"); !errors.Is(err, ErrHidden) {
		t.Fatalf("read meta: %v", err)
	}
	if err := Delete(root, []string{".craterium"}); !errors.Is(err, ErrHidden) {
		t.Fatalf("delete meta: %v", err)
	}
	if res, _ := Search(root, "console", 10); len(res) != 0 {
		t.Fatalf("search found meta files: %v", res)
	}
	if err := Delete(root, []string{"/"}); !errors.Is(err, ErrRootTouch) {
		t.Fatalf("delete root: %v", err)
	}
}

func TestSymlinksCannotEscape(t *testing.T) {
	root, dir, outside := setup(t)
	symlink(t, outside, filepath.Join(dir, "out-dir"))
	symlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(dir, "out-file"))
	symlink(t, "../outside/secret.txt", filepath.Join(dir, "out-rel"))

	for _, p := range []string{"out-file", "out-rel", "out-dir/secret.txt"} {
		if _, _, err := ReadText(root, p); err == nil {
			t.Errorf("read %s through symlink", p)
		}
	}
	if err := WriteText(root, "out-dir/secret.txt", "pwned"); err == nil {
		t.Error("wrote through a folder link")
	}
	if _, err := Upload(root, "out-dir/secret.txt", strings.NewReader("pwned"), 1<<20); err == nil {
		t.Error("uploaded through a folder link")
	}
	if _, err := List(root, "out-dir"); err == nil {
		t.Error("listed outside folder")
	}
	if err := WriteText(root, "out-dir/new.txt", "x"); err == nil {
		t.Error("created file outside")
	}
	if err := Mkdir(root, "out-dir/sub"); err == nil {
		t.Error("created folder outside")
	}
	if err := Rename(root, "out-dir/secret.txt", "stolen.txt"); err == nil {
		t.Error("moved file from outside")
	}
	var buf bytes.Buffer
	if err := Zip(root, []string{"out-dir"}, &buf); err == nil && bytes.Contains(buf.Bytes(), []byte("secret")) {
		t.Error("zipped outside content")
	}
	// zipping the whole server must skip links, not follow them
	buf.Reset()
	if err := Zip(root, []string{"/"}, &buf); err != nil {
		t.Fatal(err)
	}
	zr, _ := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "out-") || strings.HasPrefix(f.Name, metaDir) {
			t.Errorf("zip contains %s", f.Name)
		}
	}
	// writing to a file link replaces the link (write + rename), it never writes the target
	if err := WriteText(root, "out-file", "mine"); err != nil {
		t.Fatal(err)
	}
	if _, err := Upload(root, "out-rel", strings.NewReader("mine"), 1<<20); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"out-file", "out-rel"} {
		if fi, err := os.Lstat(filepath.Join(dir, p)); err != nil || !fi.Mode().IsRegular() {
			t.Errorf("%s should now be a regular file inside the server folder", p)
		}
	}
	assertOutsideUntouched(t, outside)
	// deleting links removes the links, never their targets
	symlink(t, filepath.Join(outside, "secret.txt"), filepath.Join(dir, "out-file2"))
	if err := Delete(root, []string{"out-dir", "out-file2"}); err != nil {
		t.Fatal(err)
	}
	assertOutsideUntouched(t, outside)
}

func TestExtractZipSlip(t *testing.T) {
	root, dir, outside := setup(t)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{"../outside/evil.txt", "../../evil.txt", "/abs/evil.txt", `..\..\win.txt`, "ok/file.txt"} {
		w, _ := zw.Create(name)
		io.WriteString(w, "x")
	}
	// a symlink entry pointing outside must be skipped
	h := &zip.FileHeader{Name: "link"}
	h.SetMode(os.ModeSymlink | 0o777)
	w, _ := zw.CreateHeader(h)
	io.WriteString(w, "../outside")
	zw.Close()
	write(t, filepath.Join(dir, "a.zip"), buf.String())

	if _, err := Extract(root, "a.zip", "dest"); err != nil {
		t.Fatal(err)
	}
	assertOutsideUntouched(t, outside)
	var got []string
	filepath.WalkDir(filepath.Join(dir, "dest"), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			got = append(got, filepath.ToSlash(rel))
		}
		return nil
	})
	sort.Strings(got)
	want := []string{"dest/abs/evil.txt", "dest/evil.txt", "dest/ok/file.txt", "dest/outside/evil.txt", "dest/win.txt"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("extracted %v, want %v", got, want)
	}
	if _, err := os.Lstat(filepath.Join(dir, "dest", "link")); err == nil {
		t.Fatal("symlink entry was extracted")
	}
}

func TestExtractTarThroughExistingSymlink(t *testing.T) {
	root, dir, outside := setup(t)
	symlink(t, outside, filepath.Join(dir, "plugins"))
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	// symlink entry first, then a file written "through" it
	tw.WriteHeader(&tar.Header{Name: "evil", Typeflag: tar.TypeSymlink, Linkname: "../outside"})
	tw.WriteHeader(&tar.Header{Name: "evil/pwned.txt", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644})
	tw.Write([]byte("x"))
	tw.Close()
	gz.Close()
	write(t, filepath.Join(dir, "a.tar.gz"), buf.String())
	if _, err := Extract(root, "a.tar.gz", "."); err != nil {
		t.Fatal(err)
	}
	assertOutsideUntouched(t, outside)
	if fi, err := os.Lstat(filepath.Join(dir, "evil")); err != nil || !fi.IsDir() {
		t.Fatal("evil should be a plain folder, not a link")
	}

	// a pre-existing link in the server folder must not be followed
	buf.Reset()
	tw = tar.NewWriter(&buf)
	tw.WriteHeader(&tar.Header{Name: "plugins/pwned.jar", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644})
	tw.Write([]byte("x"))
	tw.Close()
	write(t, filepath.Join(dir, "b.tar"), buf.String())
	if _, err := Extract(root, "b.tar", "."); err == nil {
		t.Fatal("extract through an outside link succeeded")
	}
	assertOutsideUntouched(t, outside)
}

func TestExtractRefusesMetaDir(t *testing.T) {
	root, dir, _ := setup(t)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create(".craterium/server.pid")
	io.WriteString(w, "1")
	zw.Close()
	write(t, filepath.Join(dir, "a.zip"), buf.String())
	if _, err := Extract(root, "a.zip", "."); !errors.Is(err, ErrHidden) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, metaDir, "server.pid")); err == nil {
		t.Fatal("wrote into .craterium")
	}
}

func TestCompressExtractRoundTrip(t *testing.T) {
	root, dir, _ := setup(t)
	write(t, filepath.Join(dir, "world", "level.dat"), "level")
	write(t, filepath.Join(dir, "world", "region", "r.0.0.mca"), "region")
	if err := Compress(root, []string{"world"}, "backup"); err != nil {
		t.Fatal(err)
	}
	if err := Compress(root, []string{"world"}, "backup.zip"); !errors.Is(err, ErrExists) {
		t.Fatalf("overwrote backup: %v", err)
	}
	n, err := Extract(root, "backup.zip", "restored")
	if err != nil || n != 2 {
		t.Fatalf("extract: %d %v", n, err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "restored", "world", "region", "r.0.0.mca"))
	if string(b) != "region" {
		t.Fatalf("round trip: %q", b)
	}
	assertNoTempFiles(t, dir)
}

func TestTextEditing(t *testing.T) {
	root, dir, _ := setup(t)
	if err := WriteText(root, "plugins/x/config.yml", "a: 1\n"); err != nil {
		t.Fatal(err)
	}
	os.Chmod(filepath.Join(dir, "plugins", "x", "config.yml"), 0o600)
	if err := WriteText(root, "plugins/x/config.yml", "a: 2\n"); err != nil {
		t.Fatal(err)
	}
	s, e, err := ReadText(root, "/plugins/x/config.yml")
	if err != nil || s != "a: 2\n" || e.Path != "plugins/x/config.yml" {
		t.Fatalf("%q %+v %v", s, e, err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(filepath.Join(dir, "plugins", "x", "config.yml")); fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode not kept: %v", fi.Mode())
		}
	}
	write(t, filepath.Join(dir, "bin.dat"), "a\x00b")
	if _, _, err := ReadText(root, "bin.dat"); !errors.Is(err, ErrBinary) {
		t.Fatalf("binary: %v", err)
	}
	if err := WriteText(root, "big.txt", strings.Repeat("x", MaxEditSize+1)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	assertNoTempFiles(t, dir)
}

func TestConcurrentWritesNeverMix(t *testing.T) {
	root, dir, _ := setup(t)
	contents := []string{strings.Repeat("a", 2<<20), strings.Repeat("b", 1<<20), strings.Repeat("c", 3<<19)}
	var wg sync.WaitGroup
	errs := make(chan error, 60)
	for i := 0; i < 60; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				errs <- WriteText(root, "f.txt", contents[i%3])
			} else {
				_, err := Upload(root, "f.txt", strings.NewReader(contents[i%3]), 8<<20)
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent write failed: %v", err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "f.txt"))
	if len(b) == 0 || strings.Count(string(b), string(b[:1])) != len(b) {
		t.Fatalf("concurrent writes produced mixed content (%d bytes)", len(b))
	}
	assertNoTempFiles(t, dir)
}

func TestUploadLimit(t *testing.T) {
	root, dir, _ := setup(t)
	if _, err := Upload(root, "x.jar", strings.NewReader("12345"), 4); err == nil {
		t.Fatal("over-limit upload accepted")
	}
	if _, err := os.Stat(filepath.Join(dir, "x.jar")); err == nil {
		t.Fatal("partial upload left behind")
	}
	if n, err := Upload(root, "x.jar", strings.NewReader("1234"), 4); err != nil || n != 4 {
		t.Fatalf("%d %v", n, err)
	}
	assertNoTempFiles(t, dir)
}

func TestRename(t *testing.T) {
	root, dir, _ := setup(t)
	write(t, filepath.Join(dir, "a", "b.txt"), "b")
	write(t, filepath.Join(dir, "c.txt"), "c")
	if err := Rename(root, "a", "a/inner"); err == nil {
		t.Fatal("moved folder into itself")
	}
	if err := Rename(root, "c.txt", "a/b.txt"); !errors.Is(err, ErrExists) {
		t.Fatalf("overwrite: %v", err)
	}
	if err := Rename(root, "c.txt", "d/e.txt"); err != nil {
		t.Fatal(err)
	}
	if err := Rename(root, "x", ".craterium/x"); !errors.Is(err, ErrHidden) {
		t.Fatalf("into meta: %v", err)
	}
}

func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && strings.Contains(d.Name(), ".craterium-") {
			t.Errorf("temp file left behind: %s", p)
		}
		return nil
	})
}
