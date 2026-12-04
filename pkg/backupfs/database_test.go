package backupfs

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeDB stands in for pkg/serverdb.
type fakeDB struct {
	data     string
	restored string
	fail     error
}

func (f *fakeDB) DumpDatabase(_ context.Context, _ string, w io.Writer) error {
	if f.fail != nil {
		return f.fail
	}
	_, err := io.WriteString(w, f.data)
	return err
}

func (f *fakeDB) RestoreDatabase(_ context.Context, _ string, r io.Reader) error {
	b, err := io.ReadAll(r)
	f.restored = string(b)
	return err
}

func TestDatabaseDumpRoundTrip(t *testing.T) {
	d, servers := newDisk(t)
	db := &fakeDB{data: "CREATE TABLE t (v INT); -- dump"}
	d.DB = db
	ctx := context.Background()
	write(t, servers, "s1/world/level.dat", "one", 0o644)
	res, err := d.BackupArchive(ctx, "s1", ArchiveRequest{File: "b1.tar.zst", Database: true})
	if err != nil || len(res.Warnings) != 0 {
		t.Fatalf("archive: %v %v", err, res.Warnings)
	}
	// the dump went into the archive, not next to it
	if left, _ := filepath.Glob(filepath.Join(d.Root, "s1", "*.sql*")); len(left) != 0 {
		t.Fatalf("dump file left: %v", left)
	}

	// an old extractor (no handler) refuses the entry like any .craterium path
	f, _ := os.Open(filepath.Join(d.Root, "s1", "b1.tar.zst"))
	_, err = Extract(f, t.TempDir())
	f.Close()
	if !errors.Is(err, ErrUnsafeArchive) {
		t.Fatalf("plain Extract: %v", err)
	}

	// restore with the database on: files and dump
	write(t, servers, "s1/world/level.dat", "two", 0o644)
	w, err := d.BackupReplace(ctx, "s1", Source{File: "b1.tar.zst", SHA256: res.SHA256, Database: true})
	if err != nil || len(w) != 0 {
		t.Fatalf("replace: %v %v", err, w)
	}
	if db.restored != db.data {
		t.Fatalf("restored %q", db.restored)
	}
	// the dump never lands in the server folder
	if _, err := os.Stat(filepath.Join(servers, "s1", ".craterium")); !os.IsNotExist(err) {
		t.Fatal(".craterium in the server folder")
	}
	if b, _ := os.ReadFile(filepath.Join(servers, "s1/world/level.dat")); string(b) != "one" {
		t.Fatalf("files: %q", b)
	}
	if left, _ := filepath.Glob(filepath.Join(d.Root, "s1", ".restore-*")); len(left) != 0 {
		t.Fatalf("restore dump left: %v", left)
	}

	// database off now: files only, with a warning
	db.restored = ""
	w, err = d.BackupReplace(ctx, "s1", Source{File: "b1.tar.zst", SHA256: res.SHA256})
	if err != nil || len(w) != 1 || !strings.Contains(w[0], "database is off") || db.restored != "" {
		t.Fatalf("off: %v %v %q", err, w, db.restored)
	}
}

func TestDatabaseDumpFailureIsAWarning(t *testing.T) {
	d, servers := newDisk(t)
	d.DB = &fakeDB{fail: errors.New("boom")}
	write(t, servers, "s1/a", "a", 0o644)
	res, err := d.BackupArchive(context.Background(), "s1", ArchiveRequest{File: "b.tar.zst", Database: true})
	if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "boom") {
		t.Fatalf("%v %v", err, res.Warnings)
	}
	// without a database the request is plain
	d.DB = nil
	res, err = d.BackupArchive(context.Background(), "s1", ArchiveRequest{File: "c.tar.zst"})
	if err != nil || len(res.Warnings) != 0 {
		t.Fatalf("%v %v", err, res.Warnings)
	}
	// a backup without a dump restored with the database on leaves it alone
	w, err := d.BackupReplace(context.Background(), "s1", Source{File: "c.tar.zst", Database: true})
	if err != nil || len(w) != 1 || !strings.Contains(w[0], "no database dump") {
		t.Fatalf("%v %v", err, w)
	}
}

func TestExtractOneDumpOnly(t *testing.T) {
	// a second database entry is refused like any .craterium path
	dir := t.TempDir()
	write(t, dir, "src/a", "a", 0o644)
	dump := filepath.Join(dir, "d.sql")
	os.WriteFile(dump, []byte("x"), 0o600)
	var one bytes.Buffer
	if _, err := WriteWithDatabase(filepath.Join(dir, "src"), nil, &one, dump); err != nil {
		t.Fatal(err)
	}
	n := 0
	if _, err := ExtractWithDatabase(bytes.NewReader(one.Bytes()), t.TempDir(), func(io.Reader) error { n++; return nil }); err != nil || n != 1 {
		t.Fatalf("%v %d", err, n)
	}
}
