package worlds

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/pkg/fileops"
)

func sample(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The samples are level.dat files that real servers wrote (vanilla 1.20.6,
// 1.21.10 and 26.3, Paper 26.3), each run briefly on a flat world.
func TestParseLevelSamples(t *testing.T) {
	for _, c := range []struct {
		file, gen string
		want      Level
	}{
		{"vanilla-1.20.6.level.dat", "", Level{LevelName: "world", Version: "1.20.6", DataVersion: 3839, Seed: "525042830249771131",
			GameMode: "survival", Difficulty: "easy", Generator: "flat", Brands: []string{"vanilla"}}},
		{"vanilla-1.21.10.level.dat", "", Level{LevelName: "world", Version: "1.21.10", DataVersion: 4556, Seed: "-6680602083020619181",
			GameMode: "survival", Difficulty: "easy", Generator: "flat", Brands: []string{"vanilla"}}},
		// 26.1 and later: difficulty_settings, and the seed in world_gen_settings.dat
		{"vanilla-26.3.level.dat", "vanilla-26.3.world_gen_settings.dat", Level{LevelName: "world", Version: "26.3", DataVersion: 5023,
			Seed: "6087413455285586923", GameMode: "survival", Difficulty: "easy", Generator: "flat", Brands: []string{"vanilla"}}},
		{"vanilla-26.3.level.dat", "", Level{LevelName: "world", Version: "26.3", DataVersion: 5023, GameMode: "survival", Difficulty: "easy", Brands: []string{"vanilla"}}},
		{"paper-26.3.level.dat", "", Level{LevelName: "world", Version: "26.3", DataVersion: 5023, GameMode: "survival", Difficulty: "easy",
			Brands: []string{"Paper"}, Modded: true}},
	} {
		var gen []byte
		if c.gen != "" {
			gen = sample(t, c.gen)
		}
		got, err := ParseLevel(sample(t, c.file), gen)
		if err != nil {
			t.Fatalf("%s: %v", c.file, err)
		}
		if got.LastPlayed.Before(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
			t.Errorf("%s: last played %v", c.file, got.LastPlayed)
		}
		got.LastPlayed = time.Time{}
		if g, w := strings.Join(got.Brands, ","), strings.Join(c.want.Brands, ","); g != w {
			t.Errorf("%s: brands %q, want %q", c.file, g, w)
		}
		got.Brands, c.want.Brands = nil, nil
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s:\n got %+v\nwant %+v", c.file, got, c.want)
		}
	}
}

// ---- a tiny NBT writer for made-up files ----

type nbtW struct{ bytes.Buffer }

func (w *nbtW) name(t byte, n string) {
	w.WriteByte(t)
	binary.Write(w, binary.BigEndian, uint16(len(n)))
	w.WriteString(n)
}
func (w *nbtW) byteTag(n string, v int8) { w.name(tagByte, n); w.WriteByte(byte(v)) }
func (w *nbtW) intTag(n string, v int32) { w.name(tagInt, n); binary.Write(w, binary.BigEndian, v) }
func (w *nbtW) longTag(n string, v int64) {
	w.name(tagLong, n)
	binary.Write(w, binary.BigEndian, v)
}
func (w *nbtW) strTag(n, v string) {
	w.name(tagString, n)
	binary.Write(w, binary.BigEndian, uint16(len(v)))
	w.WriteString(v)
}
func (w *nbtW) end() { w.WriteByte(tagEnd) }

func gz(b []byte) []byte {
	var out bytes.Buffer
	z := gzip.NewWriter(&out)
	z.Write(b)
	z.Close()
	return out.Bytes()
}

func TestParseLevelOld(t *testing.T) {
	// before 1.16: RandomSeed and generatorName; hardcore, creative, hard
	var w nbtW
	w.name(tagCompound, "")
	w.name(tagCompound, "Data")
	w.longTag("RandomSeed", 42)
	w.strTag("generatorName", "amplified")
	w.intTag("GameType", 1)
	w.byteTag("Difficulty", 3)
	w.byteTag("hardcore", 1)
	w.strTag("LevelName", "Old world")
	w.name(tagCompound, "Version")
	w.strTag("Name", "1.12.2")
	w.end()
	w.name(tagIntArray, "ints")
	binary.Write(&w, binary.BigEndian, int32(2))
	binary.Write(&w, binary.BigEndian, [2]int32{1, 2})
	w.end()
	w.end()
	l, err := ParseLevel(gz(w.Bytes()), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := Level{LevelName: "Old world", Version: "1.12.2", Seed: "42", GameMode: "creative", Difficulty: "hard", Hardcore: true, Generator: "amplified"}
	if l.LastPlayed != (time.Time{}) || l.Brands != nil {
		t.Fatalf("%+v", l)
	}
	if !reflect.DeepEqual(l, want) {
		t.Fatalf("got %+v", l)
	}
	// uncompressed works too
	if _, err := ParseLevel(w.Bytes(), nil); err != nil {
		t.Fatal(err)
	}
}

func TestParseLevelBroken(t *testing.T) {
	good := sample(t, "vanilla-1.21.10.level.dat")
	raw := func(f func(w *nbtW)) []byte {
		var w nbtW
		f(&w)
		return gz(w.Bytes())
	}
	deep := raw(func(w *nbtW) {
		w.name(tagCompound, "")
		for range 100 {
			w.name(tagCompound, "x")
		}
	})
	hugeList := raw(func(w *nbtW) {
		w.name(tagCompound, "")
		w.name(tagList, "l")
		w.WriteByte(tagLong)
		binary.Write(w, binary.BigEndian, int32(1<<30))
	})
	negative := raw(func(w *nbtW) {
		w.name(tagCompound, "")
		w.name(tagByteArray, "a")
		binary.Write(w, binary.BigEndian, int32(-5))
	})
	noData := raw(func(w *nbtW) {
		w.name(tagCompound, "")
		w.end()
	})
	notCompound := raw(func(w *nbtW) { w.strTag("", "hello") })
	// a bomb: 64 MB of zeros packs into a few KB
	bomb := gz(make([]byte, 64<<20))
	for name, b := range map[string][]byte{
		"empty": nil, "garbage": []byte("not nbt at all"), "truncated": good[:len(good)/2],
		"deep": deep, "huge list": hugeList, "negative length": negative, "no Data": noData,
		"not a compound": notCompound, "bomb": bomb,
	} {
		if _, err := ParseLevel(b, nil); err == nil {
			t.Errorf("%s: parsed", name)
		}
	}
	// a broken world_gen_settings.dat only loses the seed
	l, err := ParseLevel(sample(t, "vanilla-26.3.level.dat"), []byte("junk"))
	if err != nil || l.Seed != "" || l.Version != "26.3" {
		t.Fatalf("%+v %v", l, err)
	}
}

func TestBuild(t *testing.T) {
	level := sample(t, "vanilla-1.21.10.level.dat")
	scan := fileops.WorldScan{LevelName: "world", Sizes: true, Worlds: []fileops.WorldFolder{
		{Name: "creative", Size: 10, LevelDat: level},
		{Name: "world", Size: 100, LevelDat: level, Dimensions: []fileops.WorldDim{{ID: fileops.DimOverworld, Path: "world", Shared: true, Size: 100}}},
		{Name: "world_nether", Size: 20, LevelDat: level, Dimensions: []fileops.WorldDim{{ID: fileops.DimNether, Path: "world_nether/DIM-1", Size: 20}}},
		{Name: "world_the_end", Size: 30, LevelDat: []byte("broken")},
		{Name: "creative_nether", Size: 5, LevelDat: nil},
		{Name: "lonely_nether", Size: 5, LevelDat: level},
	}}
	v := Build(scan, true)
	var order []string
	for _, w := range v.Worlds {
		order = append(order, w.Name)
	}
	if got := strings.Join(order, " "); got != "world world_nether world_the_end creative creative_nether lonely_nether" {
		t.Fatalf("order: %s", got)
	}
	w := v.Find("world")
	if !w.Active || !w.InUse || strings.Join(w.Companions, ",") != "world_nether,world_the_end" || w.Level == nil || w.Dimensions[0].Label != "Overworld" {
		t.Fatalf("world: %+v", w)
	}
	if n := v.Find("world_nether"); n.Parent != "world" || n.Role != "nether" || !n.InUse || n.Active || n.Dimensions[0].Label != "Nether" {
		t.Fatalf("nether: %+v", n)
	}
	if e := v.Find("world_the_end"); e.Role != "end" || e.Level != nil || !strings.Contains(e.LevelError, "cannot be read") {
		t.Fatalf("end: %+v", e)
	}
	if c := v.Find("creative_nether"); c.Parent != "creative" || c.InUse || c.LevelError == "" {
		t.Fatalf("creative nether: %+v", c)
	}
	if l := v.Find("lonely_nether"); l.Parent != "" || l.Role != "" {
		t.Fatalf("a _nether folder without its world: %+v", l)
	}
	if v.ActiveMissing || v.Find("nope") != nil {
		t.Fatal("missing")
	}
	scan.LevelName = "new"
	if v := Build(scan, true); !v.ActiveMissing || v.Find("world").InUse {
		t.Fatalf("level-name of a world not created yet: %+v", v)
	}
}

func TestBuildVanilla(t *testing.T) {
	// vanilla and the mod loaders have no companion folders: world_nether is a world of its own
	scan := fileops.WorldScan{LevelName: "world", Worlds: []fileops.WorldFolder{{Name: "world"}, {Name: "world_nether"}}}
	v := Build(scan, Bukkit("fabric"))
	if n := v.Find("world_nether"); n.Parent != "" || n.InUse || len(v.Find("world").Companions) != 0 {
		t.Fatalf("%+v", v)
	}
	if !Bukkit("purpur") || !Bukkit("folia") || !Bukkit("mohist") || Bukkit("vanilla") || Bukkit("NeoForge") {
		t.Fatal("Bukkit")
	}
}

func TestCheckName(t *testing.T) {
	for _, ok := range []string{"world", "Survival_2", "creative-1.21", "_tmp", "w+e"} {
		if err := CheckName(ok); err != nil {
			t.Errorf("%q: %v", ok, err)
		}
	}
	for _, bad := range []string{"", ".hidden", "a/b", "..", "a..b", "with space", "plugins", "MODS", "config", "x.jar", "x.", "server.properties",
		".craterium", strings.Repeat("a", 65), "a\\b", "ünïcode"} {
		if err := CheckName(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if !Protected("Plugins") || Protected("world") {
		t.Fatal("protected")
	}
	if got := AsideName("world", time.Date(2026, 12, 5, 17, 30, 1, 0, time.UTC)); got != "world.old-20261205-173001" {
		t.Fatal(got)
	}
}
