package files

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestExtractLimitRefusesBeforeWriting(t *testing.T) {
	root, dir, _ := setup(t)
	var zbuf bytes.Buffer
	zw := zip.NewWriter(&zbuf)
	for _, name := range []string{"a.txt", "b.txt"} {
		w, _ := zw.Create(name)
		w.Write(bytes.Repeat([]byte("x"), 600))
	}
	zw.Close()
	write(t, filepath.Join(dir, "a.zip"), zbuf.String())

	var tbuf bytes.Buffer
	zs, _ := zstd.NewWriter(&tbuf)
	tw := tar.NewWriter(zs)
	for _, name := range []string{"c.txt", "d.txt"} {
		tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Size: 600, Mode: 0o644})
		tw.Write(bytes.Repeat([]byte("y"), 600))
	}
	tw.Close()
	zs.Close()
	write(t, filepath.Join(dir, "b.tar.zst"), tbuf.String())

	for _, a := range []string{"a.zip", "b.tar.zst"} {
		_, _, err := ExtractLimit(root, a, "out-"+a, 1000)
		var le *LimitError
		if !errors.As(err, &le) || le.Size != 1200 || le.Limit != 1000 {
			t.Fatalf("%s: %v", a, err)
		}
		if !strings.Contains(err.Error(), "unpacks to 1.2 KB, more than the 1000 B left") {
			t.Fatalf("%s: message %q", a, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "out-"+a)); err == nil {
			t.Fatalf("%s: something was written before the refusal", a)
		}
		n, b, err := ExtractLimit(root, a, "out-"+a, 1200)
		if err != nil || n != 2 || b != 1200 {
			t.Fatalf("%s within the limit: %d %d %v", a, n, b, err)
		}
	}
}

func TestExtractLimitCatchesLyingZipDirectory(t *testing.T) {
	root, dir, _ := setup(t)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.CreateHeader(&zip.FileHeader{Name: "big.txt", Method: zip.Store})
	w.Write(bytes.Repeat([]byte("z"), 5000))
	zw.Close()
	// claim a tiny uncompressed size in the central directory
	data := buf.Bytes()
	i := bytes.LastIndex(data, []byte("PK\x01\x02"))
	// uncompressed size field of the central directory header at offset 24
	copy(data[i+24:i+28], []byte{10, 0, 0, 0})
	write(t, filepath.Join(dir, "lie.zip"), string(data))
	_, _, err := ExtractLimit(root, "lie.zip", ".", 1000)
	if err == nil {
		t.Fatal("a zip that lies about its size was extracted past the limit")
	}
	if fi, err := os.Stat(filepath.Join(dir, "big.txt")); err == nil && fi.Size() > 1001 {
		t.Fatalf("wrote %d bytes", fi.Size())
	}
}

func TestCompressLimit(t *testing.T) {
	root, dir, _ := setup(t)
	// random-ish content that does not compress
	b := make([]byte, 64<<10)
	x := uint32(1)
	for i := range b {
		x ^= x << 13
		x ^= x >> 17
		x ^= x << 5
		b[i] = byte(x)
	}
	write(t, filepath.Join(dir, "world", "r.mca"), string(b))
	err := CompressLimit(root, []string{"world"}, "w.zip", 10<<10)
	var le *LimitError
	if !errors.As(err, &le) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "w.zip")); err == nil {
		t.Fatal("partial zip left behind")
	}
	assertNoTempFiles(t, dir)
	if err := CompressLimit(root, []string{"world"}, "w.zip", 1<<20); err != nil {
		t.Fatal(err)
	}
}
