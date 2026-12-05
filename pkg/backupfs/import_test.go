package backupfs

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// zipEntry is one entry of a test zip: a folder (trailing slash), a file, or
// a symlink (link != "").
type zipEntry struct{ name, body, link string }

func makeZip(t *testing.T, entries ...zipEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate, Modified: time.Date(2025, 5, 1, 0, 0, 0, 0, time.UTC)}
		switch {
		case e.link != "":
			h.SetMode(fs.ModeSymlink | 0o777)
		case strings.HasSuffix(e.name, "/"):
			h.SetMode(fs.ModeDir | 0o755)
		default:
			h.SetMode(0o644)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if e.link != "" {
			io.WriteString(w, e.link)
		} else {
			io.WriteString(w, e.body)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// makeTar builds a tar with hand-made headers; regular files get body as contents.
func makeTar(t *testing.T, body string, entries ...*tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range entries {
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(body))
		}
		if h.Mode == 0 {
			h.Mode = 0o644
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			io.WriteString(tw, body)
		}
	}
	tw.Close()
	return buf.Bytes()
}

func gz(t *testing.T, b []byte) []byte {
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	zw.Write(b)
	zw.Close()
	return buf.Bytes()
}

func zst(t *testing.T, b []byte) []byte {
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	zw.Write(b)
	zw.Close()
	return buf.Bytes()
}

var testLimits = ImportLimits{MaxBytes: 1 << 20, MaxEntries: 100}

func scan(t *testing.T, b []byte) (*ImportPlan, error) {
	t.Helper()
	return ScanImport(bytes.NewReader(b), int64(len(b)), testLimits)
}

// convert scans, writes and extracts an upload; it returns the folder.
func convert(t *testing.T, b []byte) (*ImportPlan, string) {
	t.Helper()
	p, err := scan(t, b)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	st, err := p.Write(&out)
	if err != nil {
		t.Fatal(err)
	}
	if st.Files != p.Files || st.Bytes != p.Bytes {
		t.Errorf("wrote %d files (%d bytes), scanned %d (%d)", st.Files, st.Bytes, p.Files, p.Bytes)
	}
	dst := t.TempDir()
	if _, err := Extract(&out, dst); err != nil {
		t.Fatalf("the converted archive does not extract: %v", err)
	}
	return p, dst
}

func readFile(t *testing.T, dir, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if err != nil {
		t.Errorf("%s: %v", rel, err)
	}
	return string(b)
}

func TestImportZipWithWrapper(t *testing.T) {
	p, dst := convert(t, makeZip(t,
		zipEntry{name: "myserver/"},
		zipEntry{name: "myserver/server.properties", body: "motd=zip\n"},
		zipEntry{name: "myserver/world/level.dat", body: "level"},
		zipEntry{name: "myserver\\plugins\\a.yml", body: "a: 1"}, // a zip from Windows
		zipEntry{name: "myserver/regions", link: "world"},
		zipEntry{name: "__MACOSX/myserver/._server.properties", body: "junk"},
		zipEntry{name: "myserver/.DS_Store", body: "junk"},
	))
	if p.Format != FormatZip || p.Strip != "myserver" || p.Files != 3 || p.Symlinks != 1 || p.Database {
		t.Errorf("plan %+v", p)
	}
	if got := readFile(t, dst, "server.properties"); got != "motd=zip\n" {
		t.Errorf("server.properties %q", got)
	}
	readFile(t, dst, "world/level.dat")
	readFile(t, dst, "plugins/a.yml")
	if runtime.GOOS != "windows" {
		if l, err := os.Readlink(filepath.Join(dst, "regions")); err != nil || l != "world" {
			t.Errorf("symlink %q %v", l, err)
		}
	}
	for _, junk := range []string{"__MACOSX", ".DS_Store", "myserver"} {
		if _, err := os.Lstat(filepath.Join(dst, junk)); err == nil {
			t.Errorf("%s was kept", junk)
		}
	}
}

func TestImportKeepsAFolderThatIsNotAWrapper(t *testing.T) {
	// a server whose backup only holds its world: "world" is not a wrapper
	p, dst := convert(t, makeTar(t, "x", &tar.Header{Name: "world/level.dat"}, &tar.Header{Name: "world/region/r.0.0.mca"}))
	if p.Strip != "" || p.Format != FormatTar {
		t.Errorf("plan %+v", p)
	}
	readFile(t, dst, "world/level.dat")
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "server.properties") {
		t.Errorf("warnings %q", p.Warnings)
	}
}

func TestImportTarGzWithDotSlash(t *testing.T) {
	// what `tar czf backup.tar.gz .` produces
	p, dst := convert(t, gz(t, makeTar(t, "motd=gz\n",
		&tar.Header{Name: "./", Typeflag: tar.TypeDir},
		&tar.Header{Name: "./server.properties"},
		&tar.Header{Name: "./world/", Typeflag: tar.TypeDir},
		&tar.Header{Name: "./world/level.dat"},
		&tar.Header{Name: "./hard", Typeflag: tar.TypeLink, Linkname: "./world/level.dat"},
		&tar.Header{Name: "./fifo", Typeflag: tar.TypeFifo},
		&tar.Header{Name: "./.craterium/console.log"},
	)))
	if p.Format != FormatTarGz || p.Strip != "" || p.Files != 2 {
		t.Errorf("plan %+v", p)
	}
	if got := readFile(t, dst, "server.properties"); got != "motd=gz\n" {
		t.Errorf("server.properties %q", got)
	}
	// hard link, special file and .craterium: each a warning
	if len(p.Warnings) != 3 {
		t.Errorf("warnings %q", p.Warnings)
	}
	for _, gone := range []string{"hard", "fifo", ".craterium"} {
		if _, err := os.Lstat(filepath.Join(dst, gone)); err == nil {
			t.Errorf("%s was kept", gone)
		}
	}
}

// A Craterium backup uploads unchanged, with its database dump.
func TestImportOwnBackup(t *testing.T) {
	src := t.TempDir()
	write(t, src, "server.properties", "motd=own\n", 0o644)
	write(t, src, "start.sh", "#!/bin/sh\n", 0o755)
	write(t, src, "world/level.dat", "level", 0o600)
	dump := filepath.Join(t.TempDir(), "dump.sql")
	os.WriteFile(dump, []byte("CREATE TABLE t;"), 0o600)
	var buf bytes.Buffer
	if _, err := WriteWithDatabase(src, nil, &buf, dump); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	p, err := scan(t, b)
	if err != nil {
		t.Fatal(err)
	}
	if p.Format != FormatTarZst || p.Strip != "" || !p.Database || p.Files != 3 || len(p.Warnings) != 0 {
		t.Fatalf("plan %+v", p)
	}
	for _, skip := range []bool{false, true} {
		p.SkipDatabase = skip
		var out bytes.Buffer
		if _, err := p.Write(&out); err != nil {
			t.Fatal(err)
		}
		dst := t.TempDir()
		got := ""
		if _, err := ExtractWithDatabase(&out, dst, func(r io.Reader) error {
			b, _ := io.ReadAll(r)
			got = string(b)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if want := map[bool]string{false: "CREATE TABLE t;", true: ""}[skip]; got != want {
			t.Errorf("skip %v: dump %q", skip, got)
		}
		if fi, err := os.Stat(filepath.Join(dst, "start.sh")); err != nil || fi.Mode().Perm() != 0o755 {
			t.Errorf("start.sh mode: %v %v", fi, err)
		}
	}
}

func TestImportRefuses(t *testing.T) {
	big := strings.Repeat("\x00", 2<<20)
	manyEntries := []*tar.Header{}
	for i := range 101 {
		manyEntries = append(manyEntries, &tar.Header{Name: "f" + strings.Repeat("x", i)})
	}
	var bomb bytes.Buffer
	zw := zip.NewWriter(&bomb)
	w, _ := zw.Create("server.properties")
	w.Write([]byte(big))
	zw.Close()

	cases := map[string][]byte{
		"zip dotdot":          makeZip(t, zipEntry{name: "../evil", body: "x"}),
		"zip backslash dots":  makeZip(t, zipEntry{name: "a\\..\\..\\evil", body: "x"}),
		"zip absolute":        makeZip(t, zipEntry{name: "/etc/evil", body: "x"}),
		"zip drive":           makeZip(t, zipEntry{name: "C:\\evil", body: "x"}),
		"zip escaping link":   makeZip(t, zipEntry{name: "server.properties", body: "x"}, zipEntry{name: "l", link: "../../etc"}),
		"zip absolute link":   makeZip(t, zipEntry{name: "server.properties", body: "x"}, zipEntry{name: "l", link: "/etc/passwd"}),
		"zip bomb":            bomb.Bytes(),
		"tar dotdot":          makeTar(t, "x", &tar.Header{Name: "world/../../evil"}),
		"tar absolute":        makeTar(t, "x", &tar.Header{Name: "/etc/evil"}),
		"tar link escapes":    makeTar(t, "x", &tar.Header{Name: "a"}, &tar.Header{Name: "w/l", Typeflag: tar.TypeSymlink, Linkname: "../../x"}),
		"tar link into meta":  makeTar(t, "x", &tar.Header{Name: "a"}, &tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: ".craterium"}),
		"tar hard link out":   makeTar(t, "x", &tar.Header{Name: "a"}, &tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "../../etc/shadow"}),
		"tar abs hard link":   makeTar(t, "x", &tar.Header{Name: "a"}, &tar.Header{Name: "h", Typeflag: tar.TypeLink, Linkname: "/etc/shadow"}),
		"below a link":        makeTar(t, "x", &tar.Header{Name: "l", Typeflag: tar.TypeSymlink, Linkname: "world"}, &tar.Header{Name: "l/x"}),
		"below a file":        makeTar(t, "x", &tar.Header{Name: "a"}, &tar.Header{Name: "a/b"}),
		"duplicate":           makeTar(t, "x", &tar.Header{Name: "a"}, &tar.Header{Name: "./a"}),
		"gz bomb":             gz(t, makeTar(t, big, &tar.Header{Name: "server.properties"})),
		"zst bomb":            zst(t, makeTar(t, big, &tar.Header{Name: "server.properties"})),
		"too many entries":    makeTar(t, "x", manyEntries...),
		"no files":            makeTar(t, "x", &tar.Header{Name: "world/", Typeflag: tar.TypeDir}),
		"empty zip":           makeZip(t),
		"garbage":             []byte(strings.Repeat("not an archive ", 100)),
		"xz":                  append([]byte{0xfd, '7', 'z', 'X', 'Z', 0}, make([]byte, 100)...),
		"gzip of a file":      gz(t, []byte("just some text, not a tar")),
		"zstd of a file":      zst(t, []byte("just some text, not a tar")),
		"truncated gzip":      gz(t, makeTar(t, "x", &tar.Header{Name: "a"}))[:30],
		"empty":               {},
		"zip with bad header": append([]byte("PK\x03\x04"), make([]byte, 100)...),
	}
	for name, b := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := scan(t, b)
			if !errors.Is(err, ErrImport) {
				t.Fatalf("got %v, want ErrImport", err)
			}
		})
	}
}

// The entry count of a zip is read from its end record, before archive/zip
// reads every entry into memory.
func TestZipEntryCount(t *testing.T) {
	entries := []zipEntry{}
	for i := range 150 {
		entries = append(entries, zipEntry{name: "f" + strings.Repeat("x", i), body: "x"})
	}
	b := makeZip(t, entries...)
	if n, ok := zipEntryCount(bytes.NewReader(b), int64(len(b))); !ok || n != 150 {
		t.Errorf("count %d %v", n, ok)
	}
	if _, err := scan(t, b); !errors.Is(err, ErrImport) || !strings.Contains(err.Error(), "entries") {
		t.Errorf("got %v", err)
	}
	// zip64: Go writes it above 65535 entries
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for i := range 70000 {
		zw.CreateHeader(&zip.FileHeader{Name: "d" + strconv.Itoa(i) + "/"})
	}
	zw.Close()
	if n, ok := zipEntryCount(bytes.NewReader(buf.Bytes()), int64(buf.Len())); !ok || n != 70000 {
		t.Errorf("zip64 count %d %v", n, ok)
	}
	if n, ok := zipEntryCount(strings.NewReader("tiny"), 4); ok {
		t.Errorf("garbage: %d", n)
	}
}

// A zip that lies about a file's size is caught while converting.
func TestImportZipSizeLie(t *testing.T) {
	b := makeZip(t, zipEntry{name: "server.properties", body: strings.Repeat("a", 1000)})
	p, err := scan(t, b)
	if err != nil {
		t.Fatal(err)
	}
	// the central directory says 1000 bytes: claim 10 in both headers
	lie := bytes.ReplaceAll(b, []byte{0xe8, 0x03, 0x00, 0x00}, []byte{0x0a, 0x00, 0x00, 0x00})
	if bytes.Equal(lie, b) {
		t.Skip("size not found in the zip")
	}
	p, err = scan(t, lie)
	if err != nil {
		return // refused while scanning: fine too
	}
	if _, err := p.Write(io.Discard); !errors.Is(err, ErrImport) {
		t.Errorf("got %v, want ErrImport", err)
	}
}

// Links whose target goes up after going down are left out: through another
// link they could lead outside (a/b -> .., c -> a/b/..).
func TestImportDropsLinkChains(t *testing.T) {
	p, dst := convert(t, makeTar(t, "x",
		&tar.Header{Name: "server.properties"},
		&tar.Header{Name: "a/", Typeflag: tar.TypeDir},
		&tar.Header{Name: "a/b", Typeflag: tar.TypeSymlink, Linkname: ".."},
		&tar.Header{Name: "c", Typeflag: tar.TypeSymlink, Linkname: "a/b/.."},
	))
	if p.Symlinks != 1 || len(p.Warnings) != 1 {
		t.Errorf("plan %+v", p)
	}
	if _, err := os.Lstat(filepath.Join(dst, "c")); err == nil {
		t.Error("the chained link was kept")
	}
}

func TestImportFormats(t *testing.T) {
	tarball := makeTar(t, "motd=x\n", &tar.Header{Name: "server.properties"})
	for format, b := range map[string][]byte{
		FormatTar: tarball, FormatTarGz: gz(t, tarball), FormatTarZst: zst(t, tarball),
		FormatZip: makeZip(t, zipEntry{name: "server.properties", body: "motd=x\n"}),
	} {
		p, dst := convert(t, b)
		if p.Format != format {
			t.Errorf("%s detected as %s", format, p.Format)
		}
		if got := readFile(t, dst, "server.properties"); got != "motd=x\n" {
			t.Errorf("%s: %q", format, got)
		}
	}
}
