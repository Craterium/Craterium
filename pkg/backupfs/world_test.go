package backupfs

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"sort"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func scanWorld(t *testing.T, b []byte, lim ImportLimits) (*WorldPlan, error) {
	t.Helper()
	return ScanWorld(bytes.NewReader(b), int64(len(b)), lim)
}

// worldEntries unpacks what Write made: name -> contents ("/" for folders).
func worldEntries(t *testing.T, p *WorldPlan, folder string) map[string]string {
	t.Helper()
	var buf bytes.Buffer
	if _, err := p.Write(&buf, folder); err != nil {
		t.Fatal(err)
	}
	zr, err := zstd.NewReader(&buf)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	out := map[string]string{}
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(tr)
		if h.Typeflag == tar.TypeDir {
			out[h.Name] = "/"
		} else {
			out[h.Name] = string(b)
		}
	}
}

func keys(m map[string]string) string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

func TestScanWorldTop(t *testing.T) {
	z := makeZip(t,
		zipEntry{name: "level.dat", body: "LEVEL"},
		zipEntry{name: "region/r.0.0.mca", body: "chunks"},
		zipEntry{name: "DIM1/region/"},
		zipEntry{name: "data/minecraft/world_gen_settings.dat", body: "GEN"},
		zipEntry{name: "__MACOSX/._level.dat", body: "junk"},
	)
	p, err := scanWorld(t, z, DefaultImportLimits)
	if err != nil {
		t.Fatal(err)
	}
	if p.Root != "" || p.Files != 3 || p.Bytes != 14 || string(p.LevelDat) != "LEVEL" || string(p.GenSettings) != "GEN" || p.Format != FormatZip {
		t.Fatalf("%+v", p)
	}
	got := worldEntries(t, p, ".world-upload-x")
	if k := keys(got); k != ".world-upload-x/DIM1/region/ .world-upload-x/data/minecraft/world_gen_settings.dat .world-upload-x/level.dat .world-upload-x/region/r.0.0.mca" {
		t.Fatal(k)
	}
	if got[".world-upload-x/region/r.0.0.mca"] != "chunks" {
		t.Fatal("contents")
	}
	if _, err := p.Write(io.Discard, "../x"); err == nil {
		t.Fatal("a folder with a slash")
	}
}

func TestScanWorldNested(t *testing.T) {
	// a world inside one folder, or a whole server: the shallowest level.dat wins
	var tb bytes.Buffer
	gw := gzip.NewWriter(&tb)
	tb2 := makeTar(t, "x",
		&tar.Header{Name: "MyServer/", Typeflag: tar.TypeDir},
		&tar.Header{Name: "MyServer/server.properties"},
		&tar.Header{Name: "MyServer/plugins/evil.jar"},
		&tar.Header{Name: "MyServer/survival/", Typeflag: tar.TypeDir},
		&tar.Header{Name: "MyServer/survival/level.dat"},
		&tar.Header{Name: "MyServer/survival/region/r.mca"},
		&tar.Header{Name: "MyServer/survival/link", Typeflag: tar.TypeSymlink, Linkname: "region"},
		&tar.Header{Name: "MyServer/survival/DIM-1/level.dat"}, // deeper: part of the world
	)
	gw.Write(tb2)
	gw.Close()
	p, err := scanWorld(t, tb.Bytes(), DefaultImportLimits)
	if err != nil {
		t.Fatal(err)
	}
	if p.Root != "MyServer/survival" || p.Format != FormatTarGz || p.Files != 3 {
		t.Fatalf("%+v", p)
	}
	w := strings.Join(p.Warnings, "; ")
	if !strings.Contains(w, "2 files outside the world folder MyServer/survival were left out") || !strings.Contains(w, "1 symlinks were left out") {
		t.Fatalf("warnings: %s", w)
	}
	if k := keys(worldEntries(t, p, "w")); k != "w/DIM-1/level.dat w/level.dat w/region/r.mca" {
		t.Fatal(k)
	}
}

func TestScanWorldRefused(t *testing.T) {
	small := ImportLimits{MaxBytes: 1 << 20, MaxEntries: 100}
	many := []zipEntry{{name: "level.dat", body: "x"}}
	for i := range 150 {
		many = append(many, zipEntry{name: "region/" + strings.Repeat("a", i+1), body: "x"})
	}
	for name, c := range map[string]struct {
		b    []byte
		want string
	}{
		"no world":     {makeZip(t, zipEntry{name: "server.properties", body: "x"}), "no level.dat"},
		"several":      {makeZip(t, zipEntry{name: "world/level.dat", body: "x"}, zipEntry{name: "creative_nether/level.dat", body: "x"}), "several worlds (creative_nether, world)"},
		"traversal":    {makeZip(t, zipEntry{name: "level.dat", body: "x"}, zipEntry{name: "../../evil", body: "x"}), "leaves the folder"},
		"absolute":     {makeZip(t, zipEntry{name: "/level.dat", body: "x"}), "absolute path"},
		"bomb":         {makeZip(t, zipEntry{name: "level.dat", body: "x"}, zipEntry{name: "region/r.mca", body: strings.Repeat("\x00", 2<<20)}), "unpacks to more than"},
		"entries":      {makeZip(t, many...), "more than 100 entries"},
		"twice":        {makeTar(t, "x", &tar.Header{Name: "level.dat"}, &tar.Header{Name: "a"}, &tar.Header{Name: "a"}), "twice"},
		"below a file": {makeTar(t, "x", &tar.Header{Name: "level.dat"}, &tar.Header{Name: "region"}, &tar.Header{Name: "region/r.mca"}), "which is a file"},
		"garbage":      {[]byte(strings.Repeat("garbage ", 100)), "not a backup archive"},
	} {
		_, err := scanWorld(t, c.b, small)
		if !errors.Is(err, ErrImport) || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// a symlink that leaves the folder is left out, not followed
	z := makeZip(t, zipEntry{name: "level.dat", body: "x"}, zipEntry{name: "region", link: "/etc"})
	p, err := scanWorld(t, z, small)
	if err != nil {
		t.Fatal(err)
	}
	if k := keys(worldEntries(t, p, "w")); k != "w/level.dat" {
		t.Fatal(k)
	}
}

func TestScanWorldBukkit(t *testing.T) {
	// a Bukkit world with its companions, as the Worlds tab downloads it
	z := makeZip(t,
		zipEntry{name: "world/level.dat", body: "MAIN"},
		zipEntry{name: "world/region/r.mca", body: "o"},
		zipEntry{name: "world_nether/level.dat", body: "N"},
		zipEntry{name: "world_nether/DIM-1/region/r.mca", body: "n"},
		zipEntry{name: "world_the_end/level.dat", body: "E"},
		zipEntry{name: "world_the_end/DIM1/region/r.mca", body: "e"},
		zipEntry{name: "world_the_end/level.dat_old", body: "E"},
	)
	p, err := scanWorld(t, z, DefaultImportLimits)
	if err != nil {
		t.Fatal(err)
	}
	if p.Root != "world" || strings.Join(p.Parts, ",") != ",_nether,_the_end" || string(p.LevelDat) != "MAIN" || p.Files != 7 {
		t.Fatalf("%+v", p)
	}
	got := worldEntries(t, p, "s")
	if k := keys(got); k != "s/level.dat s/region/r.mca s_nether/DIM-1/region/r.mca s_nether/level.dat s_the_end/DIM1/region/r.mca s_the_end/level.dat s_the_end/level.dat_old" {
		t.Fatal(k)
	}
	if got["s_nether/level.dat"] != "N" {
		t.Fatal("contents")
	}
	// only the end next to it, in a folder
	z = makeZip(t, zipEntry{name: "dl/w/level.dat", body: "x"}, zipEntry{name: "dl/w_the_end/level.dat", body: "x"})
	if p, err := scanWorld(t, z, DefaultImportLimits); err != nil || p.Root != "dl/w" || strings.Join(p.Parts, ",") != ",_the_end" {
		t.Fatalf("%+v %v", p, err)
	}
	// companions without their world are separate worlds
	z = makeZip(t, zipEntry{name: "w_nether/level.dat", body: "x"}, zipEntry{name: "w_the_end/level.dat", body: "x"})
	if _, err := scanWorld(t, z, DefaultImportLimits); err == nil || !strings.Contains(err.Error(), "several worlds") {
		t.Fatal(err)
	}
}
