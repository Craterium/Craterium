package backupfs

import (
	"archive/tar"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

func write(t *testing.T, dir, rel, content string, mode fs.FileMode) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveRoundTrip(t *testing.T) {
	src := t.TempDir()
	old := time.Date(2024, 3, 1, 12, 0, 0, 0, time.UTC)
	write(t, src, "server.properties", "motd=hi\n", 0o644)
	write(t, src, "start.sh", "#!/bin/sh\n", 0o755)
	write(t, src, "world/region/r.0.0.mca", strings.Repeat("\x00chunk", 50_000), 0o600)
	write(t, src, "logs/latest.log", "noise", 0o644)
	write(t, src, "plugins/dynmap/web/tiles/a.png", "png", 0o644)
	write(t, src, "plugins/dynmap/config.txt", "keep", 0o644)
	write(t, src, ".craterium/console.log", "secret", 0o600)
	write(t, src, ".craterium/pid.json", "{}", 0o600)
	os.MkdirAll(filepath.Join(src, "empty"), 0o750)
	os.Chtimes(filepath.Join(src, "world/region/r.0.0.mca"), old, old)
	if runtime.GOOS != "windows" {
		os.Symlink("world/region", filepath.Join(src, "regions"))
		os.Symlink("/etc/passwd", filepath.Join(src, "passwd"))
		os.Symlink("../../outside", filepath.Join(src, "world/escape"))
	}
	ig, err := ParseIgnore("# test\nlogs/\nplugins/dynmap/web/tiles/\n")
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	st, err := Write(src, ig, &buf)
	if err != nil {
		t.Fatal(err)
	}
	if st.Files != 4 {
		t.Errorf("archived %d files, want 4", st.Files)
	}
	if runtime.GOOS != "windows" && (st.Symlinks != 1 || len(st.Warnings) != 2) {
		t.Errorf("symlinks %d, warnings %q", st.Symlinks, st.Warnings)
	}

	dst := t.TempDir()
	if _, err := Extract(bytes.NewReader(buf.Bytes()), dst); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{"server.properties": "motd=hi\n", "plugins/dynmap/config.txt": "keep"} {
		if b, err := os.ReadFile(filepath.Join(dst, rel)); err != nil || string(b) != want {
			t.Errorf("%s: %q %v", rel, b, err)
		}
	}
	for _, rel := range []string{".craterium", "logs", "plugins/dynmap/web/tiles", "passwd", "world/escape"} {
		if _, err := os.Lstat(filepath.Join(dst, rel)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s should not be restored: %v", rel, err)
		}
	}
	if fi, err := os.Stat(filepath.Join(dst, "empty")); err != nil || !fi.IsDir() {
		t.Errorf("empty folder: %v", err)
	}
	fi, err := os.Stat(filepath.Join(dst, "world/region/r.0.0.mca"))
	if err != nil || fi.Size() != 300_000 || !fi.ModTime().Equal(old) {
		t.Errorf("region file: %v %v", fi, err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(filepath.Join(dst, "start.sh")); fi.Mode().Perm() != 0o755 {
			t.Errorf("start.sh mode %v", fi.Mode())
		}
		if fi, _ := os.Stat(filepath.Join(dst, "world/region/r.0.0.mca")); fi.Mode().Perm() != 0o600 {
			t.Errorf("region mode %v", fi.Mode())
		}
		if l, err := os.Readlink(filepath.Join(dst, "regions")); err != nil || l != "world/region" {
			t.Errorf("symlink: %q %v", l, err)
		}
	}
}

// tarZst builds an archive by hand, for entries Write would never produce.
func tarZst(t *testing.T, entries ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, h := range entries {
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = 1
		}
		h.Mode = 0o644
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write([]byte("x"))
		}
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func TestExtractRejectsTraversal(t *testing.T) {
	cases := map[string][]*tar.Header{
		"dotdot":         {{Name: "../evil"}},
		"nested dotdot":  {{Name: "world/../../evil"}},
		"absolute":       {{Name: "/etc/evil"}},
		"backslash":      {{Name: "..\\evil"}},
		"meta":           {{Name: ".craterium/pid.json"}},
		"meta dir":       {{Name: ".craterium/", Typeflag: tar.TypeDir}},
		"absolute link":  {{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "/etc"}},
		"escaping link":  {{Name: "a/l", Typeflag: tar.TypeSymlink, Linkname: "../../x"}},
		"link into meta": {{Name: "l", Typeflag: tar.TypeSymlink, Linkname: ".craterium"}},
		"below a link": {
			{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "world"},
			{Name: "l/x"},
		},
		"link below a link": {
			// s -> . would make s/s/t really sit at t, where ../x escapes
			{Name: "s", Typeflag: tar.TypeSymlink, Linkname: "."},
			{Name: "s/s/t", Typeflag: tar.TypeSymlink, Linkname: "../x"},
		},
		"duplicate": {{Name: "a"}, {Name: "a"}},
	}
	outside := t.TempDir()
	for name, entries := range cases {
		t.Run(name, func(t *testing.T) {
			dst := filepath.Join(outside, strings.ReplaceAll(name, " ", "-"))
			os.Mkdir(dst, 0o750)
			_, err := Extract(bytes.NewReader(tarZst(t, entries...)), dst)
			if !errors.Is(err, ErrUnsafeArchive) {
				t.Fatalf("got %v, want ErrUnsafeArchive", err)
			}
		})
	}
	for _, p := range []string{"evil", "x"} {
		if _, err := os.Lstat(filepath.Join(outside, p)); err == nil {
			t.Errorf("%s was written outside the target", p)
		}
	}
}

// A link whose target looks inside by its path alone, but resolves outside
// through another link: a/b -> .. makes c -> a/b/.. the folder's parent.
func TestExtractSkipsLinkChains(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	outer := t.TempDir()
	write(t, outer, "secret", "s", 0o600)
	dst := filepath.Join(outer, "srv")
	os.Mkdir(dst, 0o750)
	st, err := Extract(bytes.NewReader(tarZst(t,
		&tar.Header{Name: "a/", Typeflag: tar.TypeDir},
		&tar.Header{Name: "a/b", Typeflag: tar.TypeSymlink, Linkname: ".."},
		&tar.Header{Name: "c", Typeflag: tar.TypeSymlink, Linkname: "a/b/.."},
		&tar.Header{Name: "d", Typeflag: tar.TypeSymlink, Linkname: "a/./b/../b"},
	)), dst)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(filepath.Join(dst, "c", "secret")); err == nil {
		t.Fatal("a file outside the folder is reachable through the restored links")
	}
	for _, l := range []string{"c", "d"} {
		if _, err := os.Lstat(filepath.Join(dst, l)); err == nil {
			t.Errorf("%s was created", l)
		}
	}
	if st.Symlinks != 1 || len(st.Warnings) != 2 {
		t.Errorf("symlinks %d, warnings %q", st.Symlinks, st.Warnings)
	}
	// Write leaves such links out too
	src := t.TempDir()
	write(t, src, "server.properties", "x", 0o644)
	os.Mkdir(filepath.Join(src, "a"), 0o750)
	os.Symlink("..", filepath.Join(src, "a", "b"))
	os.Symlink("a/b/..", filepath.Join(src, "c"))
	var buf bytes.Buffer
	if st, err := Write(src, nil, &buf); err != nil || st.Symlinks != 1 || len(st.Warnings) != 1 {
		t.Errorf("write: %v, symlinks %d, warnings %q", err, st.Symlinks, st.Warnings)
	}
}

func TestExtractSkipsDevicesAndHardLinks(t *testing.T) {
	dst := t.TempDir()
	st, err := Extract(bytes.NewReader(tarZst(t,
		&tar.Header{Name: "ok"},
		&tar.Header{Name: "hard", Typeflag: tar.TypeLink, Linkname: "ok"},
		&tar.Header{Name: "dev", Typeflag: tar.TypeChar},
	)), dst)
	if err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dst)
	if len(entries) != 1 || len(st.Warnings) != 2 {
		t.Errorf("entries %v, warnings %q", entries, st.Warnings)
	}
}

func TestExtractCorruptArchive(t *testing.T) {
	good := tarZst(t, &tar.Header{Name: "a"})
	if _, err := Extract(bytes.NewReader(good[:len(good)/2]), t.TempDir()); err == nil {
		t.Error("truncated archive accepted")
	}
	if _, err := Extract(strings.NewReader("not zstd at all"), t.TempDir()); err == nil {
		t.Error("garbage accepted")
	}
}

func TestIgnore(t *testing.T) {
	ig, err := ParseIgnore("*.log\ncache/\nworld/*/old\n# comment\n\n/dynmap/\n")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		rel  string
		dir  bool
		want bool
	}{
		{"latest.log", false, true},
		{"logs/2024.log", false, true},
		{"cache", true, true},
		{"libraries/cache", true, true},
		{"cache", false, false}, // a file named cache: dirOnly
		{"world/a/old", true, true},
		{"world/a/b/old", true, false},
		{"dynmap", true, true},
		{"plugins/dynmap", true, false}, // a leading slash anchors
		{"server.properties", false, false},
	}
	for _, c := range cases {
		if got := ig.Match(c.rel, c.dir); got != c.want {
			t.Errorf("Match(%q, dir=%v) = %v, want %v", c.rel, c.dir, got, c.want)
		}
	}
	for _, bad := range []string{"!keep.log", "world/**/x", "/", "a/../b", "[", strings.Repeat("x", MaxIgnoreLen+1)} {
		if _, err := ParseIgnore(bad); err == nil {
			t.Errorf("ParseIgnore(%.20q) accepted", bad)
		}
	}
	var none *Ignore
	if none.Match("x", false) {
		t.Error("nil Ignore matched")
	}
}
