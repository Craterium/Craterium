package backupfs

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/Craterium/Craterium/pkg/s3"
)

// smallFrames makes indexed archives cut a frame every n bytes for a test.
func smallFrames(t *testing.T, n int64) {
	old := frameSize
	frameSize = n
	t.Cleanup(func() { frameSize = old })
}

func browseFixture(t *testing.T) (Disk, string, ArchiveResult) {
	t.Helper()
	smallFrames(t, 4<<10)
	d, servers := newDisk(t)
	write(t, servers, "s1/server.properties", "motd=hi\nrcon.password=hunter2\n", 0o644)
	write(t, servers, "s1/world/level.dat", "level", 0o644)
	write(t, servers, "s1/world/region/r.0.0.mca", strings.Repeat("chunk", 3000), 0o644)
	write(t, servers, "s1/world/playerdata/a.dat", "player a", 0o644)
	write(t, servers, "s1/plugins/Essentials/config.yml", "a: 1\n", 0o644)
	write(t, servers, "s1/plugins/Essentials/userdata/x.yml", "money: 5\n", 0o644)
	write(t, servers, "s1/plugins/Big.jar", strings.Repeat("jar!", 5000), 0o644)
	write(t, servers, "s1/tab\tname.txt", "odd name", 0o644)
	if runtime.GOOS != "windows" {
		os.Symlink("world/region", filepath.Join(servers, "s1/regions"))
	}
	res, err := d.BackupArchive(context.Background(), "s1", ArchiveRequest{File: "b1.tar.zst"})
	if err != nil {
		t.Fatal(err)
	}
	return d, servers, res
}

func readBack(t *testing.T, d Disk, src Source, p string) string {
	t.Helper()
	var buf bytes.Buffer
	if err := d.BackupReadTo(context.Background(), "s1", src, p, 1<<20, &buf); err != nil {
		t.Fatalf("read %s: %v", p, err)
	}
	return buf.String()
}

func TestIndexedArchive(t *testing.T) {
	d, servers, res := browseFixture(t)
	ctx := context.Background()
	if _, err := os.Stat(filepath.Join(d.Root, "s1", "b1.tar.zst.idx")); err != nil {
		t.Fatalf("no index next to the archive: %v", err)
	}
	// several frames, still one stream an older extractor reads
	f, _ := os.Open(filepath.Join(d.Root, "s1", "b1.tar.zst"))
	frames := 0
	raw, _ := io.ReadAll(f)
	f.Close()
	for i := 0; i+4 <= len(raw); i++ {
		if bytes.Equal(raw[i:i+4], []byte{0x28, 0xb5, 0x2f, 0xfd}) {
			frames++
		}
	}
	if frames < 3 {
		t.Errorf("%d zstd frames, want several", frames)
	}
	dest := t.TempDir()
	if _, err := Extract(bytes.NewReader(raw), dest); err != nil {
		t.Fatalf("extract a framed archive: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dest, "plugins/Big.jar")); len(b) != 20000 {
		t.Fatalf("extracted jar: %d bytes", len(b))
	}

	src := Source{File: "b1.tar.zst", SHA256: res.SHA256}
	info, err := d.BackupIndex(ctx, "s1", src)
	if err != nil || info.Built || info.Files != 8 {
		t.Fatalf("index: %+v %v", info, err)
	}
	for p, want := range map[string]string{
		"server.properties":                 "motd=hi\nrcon.password=hunter2\n",
		"plugins/Essentials/userdata/x.yml": "money: 5\n",
		"world/region/r.0.0.mca":            strings.Repeat("chunk", 3000),
		"plugins/Big.jar":                   strings.Repeat("jar!", 5000),
		"tab\tname.txt":                     "odd name",
		"world/playerdata/a.dat":            "player a",
		"/plugins/Essentials/config.yml":    "a: 1\n",
	} {
		if got := readBack(t, d, src, p); got != want {
			t.Errorf("%s: %q", p, got[:min(len(got), 40)])
		}
	}
	var buf bytes.Buffer
	if err := d.BackupReadTo(ctx, "s1", src, "plugins/Big.jar", 100, &buf); !errors.Is(err, ErrTooLarge) {
		t.Errorf("over the limit: %v", err)
	}
	if err := d.BackupReadTo(ctx, "s1", src, "world", 0, &buf); err == nil {
		t.Error("read a folder")
	}
	if err := d.BackupReadTo(ctx, "s1", src, "nope.txt", 0, &buf); !errors.Is(err, ErrNotInBackup) {
		t.Errorf("missing file: %v", err)
	}
	if err := d.BackupReadTo(ctx, "s1", src, "../s2/x", 0, &buf); !errors.Is(err, ErrBadPath) {
		t.Errorf("traversal: %v", err)
	}

	// the same index, built by a pass over the archive (an older backup)
	os.Remove(filepath.Join(d.Root, "s1", "b1.tar.zst.idx"))
	if _, err := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "b1.tar.zst"}); !errors.Is(err, ErrNoIndex) {
		t.Fatalf("without an index: %v", err)
	}
	info, err = d.BackupIndex(ctx, "s1", src)
	if err != nil || !info.Built || info.Files != 8 {
		t.Fatalf("built: %+v %v", info, err)
	}
	if got := readBack(t, d, src, "plugins/Big.jar"); got != strings.Repeat("jar!", 5000) {
		t.Error("read from a built index")
	}
	_ = servers
}

func TestBrowseList(t *testing.T) {
	d, _, _ := browseFixture(t)
	ctx := context.Background()
	top, err := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "b1.tar.zst"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range top.Entries {
		names = append(names, e.Name+":"+e.Type)
	}
	want := "plugins:dir world:dir regions:symlink server.properties:file tab\tname.txt:file"
	if runtime.GOOS == "windows" {
		want = "plugins:dir world:dir server.properties:file tab\tname.txt:file"
	}
	if strings.Join(names, " ") != want {
		t.Errorf("top: %q", names)
	}
	if top.Entries[1].Size != int64(len("level")+15000+len("player a")) || top.Entries[1].Items != 5 {
		t.Errorf("world folder: %+v", top.Entries[1])
	}
	sub, err := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "b1.tar.zst", Dir: "/plugins/Essentials/"})
	if err != nil || len(sub.Entries) != 2 || sub.Entries[0].Name != "userdata" || sub.Entries[1].Path != "plugins/Essentials/config.yml" {
		t.Fatalf("sub: %+v %v", sub, err)
	}
	for _, bad := range []string{"../", "nope", "server.properties", ".craterium"} {
		if _, err := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "b1.tar.zst", Dir: bad}); err == nil {
			t.Errorf("listed %q", bad)
		}
	}
	found, err := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "b1.tar.zst", Query: "YML"})
	if err != nil || len(found.Entries) != 2 {
		t.Fatalf("search: %+v %v", found, err)
	}
	found, _ = d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "b1.tar.zst", Query: "a", Limit: 2})
	if len(found.Entries) != 2 || !found.Truncated {
		t.Errorf("search limit: %+v", found)
	}
	st, err := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "b1.tar.zst", Stat: "world/region/r.0.0.mca"})
	if err != nil || st.Entry == nil || st.Entry.Size != 15000 {
		t.Fatalf("stat: %+v %v", st, err)
	}
	plan, err := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "b1.tar.zst", Plan: []string{"world/playerdata", "plugins/Essentials", "plugins/Essentials/config.yml", "server.properties"}})
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Plan
	if strings.Join(p.Paths, ",") != "plugins/Essentials,server.properties,world/playerdata" || p.Files != 4 || strings.Join(p.Worlds, ",") != "world/playerdata" {
		t.Errorf("plan: %+v", p)
	}
	if _, err := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "b1.tar.zst", Plan: []string{"nope"}}); !errors.Is(err, ErrNotInBackup) {
		t.Errorf("plan of a missing path: %v", err)
	}
	if _, err := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "../b1.tar.zst"}); err == nil {
		t.Error("index outside the backups folder")
	}
}

func TestRestorePathsSideFolder(t *testing.T) {
	d, servers, res := browseFixture(t)
	ctx := context.Background()
	src := Source{File: "b1.tar.zst", SHA256: res.SHA256}
	write(t, servers, "s1/server.properties", "motd=changed\n", 0o644)
	out, err := d.BackupRestorePaths(ctx, "s1", RestorePathsRequest{Source: src, Paths: []string{"server.properties", "world"}, Into: "restored/2026-12-10_12-00-00"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Files != 4 || out.Replaced != 0 {
		t.Errorf("result: %+v", out)
	}
	if b, _ := os.ReadFile(filepath.Join(servers, "s1/server.properties")); string(b) != "motd=changed\n" {
		t.Error("the live file was changed")
	}
	if b, _ := os.ReadFile(filepath.Join(servers, "s1/restored/2026-12-10_12-00-00/server.properties")); !strings.HasPrefix(string(b), "motd=hi") {
		t.Errorf("side copy: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(servers, "s1/restored/2026-12-10_12-00-00/world/region/r.0.0.mca")); len(b) != 15000 {
		t.Errorf("side world: %d", len(b))
	}
	// again into the same folder: replaces the side copy
	if out, err = d.BackupRestorePaths(ctx, "s1", RestorePathsRequest{Source: src, Paths: []string{"server.properties"}, Into: "restored/2026-12-10_12-00-00"}); err != nil || out.Replaced != 1 {
		t.Fatalf("again: %+v %v", out, err)
	}
	if ents, _ := os.ReadDir(filepath.Join(servers, "s1", MetaDir)); len(ents) != 0 {
		t.Errorf("leftovers in %s: %v", MetaDir, ents)
	}
	for _, into := range []string{"../x", ".craterium/x", "/abs/../.."} {
		if _, err := d.BackupRestorePaths(ctx, "s1", RestorePathsRequest{Source: src, Paths: []string{"server.properties"}, Into: into}); err == nil {
			t.Errorf("restored into %q", into)
		}
	}
}

func TestRestorePathsInPlace(t *testing.T) {
	d, servers, res := browseFixture(t)
	ctx := context.Background()
	src := Source{File: "b1.tar.zst", SHA256: res.SHA256}
	// changed since the backup: a file edited, one added, one deleted
	write(t, servers, "s1/plugins/Essentials/config.yml", "a: 2\n", 0o644)
	write(t, servers, "s1/plugins/Essentials/new.yml", "new", 0o644)
	os.Remove(filepath.Join(servers, "s1/plugins/Essentials/userdata/x.yml"))
	write(t, servers, "s1/plugins/Other/keep.yml", "other", 0o644)
	out, err := d.BackupRestorePaths(ctx, "s1", RestorePathsRequest{Source: src, Paths: []string{"plugins/Essentials"}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Replaced != 1 || out.Files != 2 {
		t.Errorf("result: %+v", out)
	}
	if b, _ := os.ReadFile(filepath.Join(servers, "s1/plugins/Essentials/config.yml")); string(b) != "a: 1\n" {
		t.Errorf("config: %q", b)
	}
	if _, err := os.Stat(filepath.Join(servers, "s1/plugins/Essentials/new.yml")); err == nil {
		t.Error("a file that was not in the backup survived the folder's restore")
	}
	if b, _ := os.ReadFile(filepath.Join(servers, "s1/plugins/Essentials/userdata/x.yml")); string(b) != "money: 5\n" {
		t.Errorf("userdata: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(servers, "s1/plugins/Other/keep.yml")); string(b) != "other" {
		t.Error("a folder next to it was touched")
	}
	// a single file in a folder that no longer exists
	os.RemoveAll(filepath.Join(servers, "s1/world"))
	if _, err := d.BackupRestorePaths(ctx, "s1", RestorePathsRequest{Source: src, Paths: []string{"world/playerdata/a.dat"}}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(servers, "s1/world/playerdata/a.dat")); string(b) != "player a" {
		t.Errorf("player: %q", b)
	}
	if runtime.GOOS != "windows" {
		os.Remove(filepath.Join(servers, "s1/regions"))
		if _, err := d.BackupRestorePaths(ctx, "s1", RestorePathsRequest{Source: src, Paths: []string{"regions"}}); err != nil {
			t.Fatal(err)
		}
		if l, _ := os.Readlink(filepath.Join(servers, "s1/regions")); l != "world/region" {
			t.Errorf("link: %q", l)
		}
	}
	// quota and missing paths are refused before anything is written
	if _, err := d.BackupRestorePaths(ctx, "s1", RestorePathsRequest{Source: src, Paths: []string{"plugins"}, MaxBytes: 10}); err == nil || !strings.Contains(err.Error(), "quota") {
		t.Errorf("quota: %v", err)
	}
	if _, err := d.BackupRestorePaths(ctx, "s1", RestorePathsRequest{Source: src, Paths: []string{"plugins", "gone"}}); !errors.Is(err, ErrNotInBackup) {
		t.Errorf("missing: %v", err)
	}
}

func TestBackupZip(t *testing.T) {
	d, _, res := browseFixture(t)
	var buf bytes.Buffer
	if err := d.BackupZipTo(context.Background(), "s1", Source{File: "b1.tar.zst", SHA256: res.SHA256}, []string{"plugins/Essentials", "server.properties"}, &buf); err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		names = append(names, f.Name)
	}
	if got := strings.Join(names, ","); got != "Essentials/,Essentials/config.yml,Essentials/userdata/,Essentials/userdata/x.yml,server.properties" {
		t.Errorf("zip: %s", got)
	}
}

// ---- archives the extractor refuses are refused for browsing too ----

func rawArchive(t *testing.T, entries ...tar.Header) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, h := range entries {
		h := h
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(h.Name))
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			tw.Write([]byte(h.Name))
		}
	}
	tw.Close()
	zw.Close()
	return buf.Bytes()
}

func putArchive(t *testing.T, d Disk, name string, data []byte) {
	t.Helper()
	os.MkdirAll(filepath.Join(d.Root, "s1"), 0o700)
	if err := os.WriteFile(filepath.Join(d.Root, "s1", name), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestIndexRefusesUnsafeArchives(t *testing.T) {
	d, _ := newDisk(t)
	ctx := context.Background()
	reg := func(n string) tar.Header { return tar.Header{Name: n, Typeflag: tar.TypeReg, Mode: 0o644} }
	link := func(n, to string) tar.Header {
		return tar.Header{Name: n, Typeflag: tar.TypeSymlink, Linkname: to, Mode: 0o777}
	}
	for i, c := range [][]tar.Header{
		{reg("ok.txt"), reg("../escape.txt")},
		{reg("a/../../escape.txt")},
		{reg("/etc/passwd")},
		{reg(".craterium/pid.json")},
		{link("out", "../../etc")},
		{link("abs", "/etc/passwd")},
	} {
		name := fmt.Sprintf("bad%d.tar.zst", i)
		putArchive(t, d, name, rawArchive(t, c...))
		if _, err := d.BackupIndex(ctx, "s1", Source{File: name}); !errors.Is(err, ErrUnsafeArchive) {
			t.Errorf("archive %d: %v", i, err)
		}
		if _, err := os.Stat(filepath.Join(d.Root, "s1", name+".idx")); err == nil {
			t.Errorf("archive %d: an index was kept", i)
		}
	}
	// a link whose target only stays inside by its path is left out, and
	// entries below a link cannot be restored
	putArchive(t, d, "links.tar.zst", rawArchive(t, link("a", "b/../c"), link("dir", "real"), reg("dir/x"), reg("real/y")))
	if _, err := d.BackupIndex(ctx, "s1", Source{File: "links.tar.zst"}); err != nil {
		t.Fatal(err)
	}
	top, _ := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "links.tar.zst"})
	for _, e := range top.Entries {
		if e.Name == "a" {
			t.Error("the up-after-down link is listed")
		}
	}
	os.MkdirAll(d.ServerDir("s1"), 0o750)
	if _, err := d.BackupRestorePaths(ctx, "s1", RestorePathsRequest{Source: Source{File: "links.tar.zst"}, Paths: []string{"dir"}}); !errors.Is(err, ErrUnsafeArchive) {
		t.Errorf("below a link: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(d.ServerDir("s1"), "dir")); err == nil {
		t.Error("something was restored from an unsafe selection")
	}
}

// ---- a large archive without an index (an older backup) ----

func TestLargeArchive(t *testing.T) {
	if testing.Short() {
		t.Skip("large archive")
	}
	const n = 120_000
	var buf bytes.Buffer
	zw, _ := zstd.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	mt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tw.WriteHeader(&tar.Header{Name: "world/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: mt})
	for i := range n {
		dir := "world/region"
		if i%3 == 0 {
			dir = "world/playerdata"
		}
		name := fmt.Sprintf("%s/f%06d.dat", dir, i)
		body := strconv.Itoa(i)
		tw.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body)), ModTime: mt})
		tw.Write([]byte(body))
	}
	tw.Close()
	zw.Close()
	d, _ := newDisk(t)
	putArchive(t, d, "big.tar.zst", buf.Bytes())
	ctx := context.Background()
	start := time.Now()
	info, err := d.BackupIndex(ctx, "s1", Source{File: "big.tar.zst"})
	if err != nil || info.Files != n {
		t.Fatalf("index: %+v %v", info, err)
	}
	t.Logf("indexed %d entries in %s", n, time.Since(start))
	start = time.Now()
	top, err := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "big.tar.zst", Dir: "world"})
	if err != nil || len(top.Entries) != 2 || top.Entries[0].Items != n/3 {
		t.Fatalf("list: %+v %v", top.Entries, err)
	}
	t.Logf("listed a folder in %s", time.Since(start))
	big, err := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "big.tar.zst", Dir: "world/region"})
	if err != nil || len(big.Entries) != MaxBrowseEntries || !big.Truncated {
		t.Fatalf("large folder: %d %v %v", len(big.Entries), big.Truncated, err)
	}
	found, _ := d.BackupBrowse(ctx, "s1", BrowseRequest{Name: "big.tar.zst", Query: "f119999"})
	if len(found.Entries) != 1 {
		t.Errorf("search: %+v", found.Entries)
	}
	if got := readBack(t, d, Source{File: "big.tar.zst"}, "world/region/f119999.dat"); got != "119999" {
		t.Errorf("last file: %q", got)
	}
}

// ---- S3-only backups: index and reads from S3, with range requests ----

type rangeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	ranges  int
	noRange bool
}

func (m *rangeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.objects[strings.TrimPrefix(r.URL.Path, "/bucket/")]
	if !ok {
		w.WriteHeader(404)
		return
	}
	if rg := r.Header.Get("Range"); rg != "" && !m.noRange {
		m.ranges++
		off, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(rg, "bytes="), "-"), 10, 64)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", off, len(b)-1, len(b)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(b[off:])
		return
	}
	w.Write(b)
}

func TestS3OnlyBackup(t *testing.T) {
	d, _, res := browseFixture(t)
	ctx := context.Background()
	raw, _ := os.ReadFile(filepath.Join(d.Root, "s1", "b1.tar.zst"))
	m := &rangeS3{objects: map[string][]byte{"p/s1/b1.tar.zst": raw}}
	ts := httptest.NewServer(m)
	defer ts.Close()
	// only in S3: no archive and no index on the node
	if err := d.BackupRemove(ctx, "s1", "b1.tar.zst"); err != nil {
		t.Fatal(err)
	}
	src := Source{S3: &S3Target{Config: s3.Config{Endpoint: ts.URL, Bucket: "bucket", AccessKey: "a", SecretKey: "b", PathStyle: true}, Key: "p/s1/b1.tar.zst"}, SHA256: res.SHA256}
	if src.Name() != "b1.tar.zst" {
		t.Fatal(src.Name())
	}
	if _, err := d.BackupIndex(ctx, "s1", src); err != nil {
		t.Fatal(err)
	}
	if got := readBack(t, d, src, "plugins/Essentials/config.yml"); got != "a: 1\n" {
		t.Errorf("from S3: %q", got)
	}
	m.noRange = true
	if got := readBack(t, d, src, "plugins/Big.jar"); got != strings.Repeat("jar!", 5000) {
		t.Error("from S3 without range support")
	}
	m.noRange = false
	if _, err := d.BackupRestorePaths(ctx, "s1", RestorePathsRequest{Source: src, Paths: []string{"world"}, Into: "restored/x"}); err != nil {
		t.Fatal(err)
	}
	// deleting the backup removes the index kept for it
	if err := d.BackupRemove(ctx, "s1", "b1.tar.zst"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.Root, "s1", "b1.tar.zst.idx")); err == nil {
		t.Error("index kept after the backup was removed")
	}
}

func TestRecoverRemovesStages(t *testing.T) {
	d, servers := newDisk(t)
	write(t, servers, "s1/"+MetaDir+"/"+stagePrefix+"abc/world/level.dat", "x", 0o644)
	write(t, servers, "s1/server.properties", "x", 0o644)
	d.Recover(slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := os.Stat(filepath.Join(servers, "s1", MetaDir, stagePrefix+"abc")); err == nil {
		t.Error("stage left after Recover")
	}
	if _, err := os.Stat(filepath.Join(servers, "s1/server.properties")); err != nil {
		t.Error(err)
	}
}
