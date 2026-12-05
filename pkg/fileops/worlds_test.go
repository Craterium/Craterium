package fileops

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func scanOf(t *testing.T, files map[string]int) (WorldScan, string) {
	t.Helper()
	root, dir := openRoot(t)
	for p, size := range files {
		full := filepath.Join(dir, p)
		if strings.HasSuffix(p, "/") {
			os.MkdirAll(full, 0o755)
			continue
		}
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, make([]byte, size), 0o644)
	}
	res, err := DoContext(context.Background(), root, OpWorldScan, nil)
	if err != nil {
		t.Fatal(err)
	}
	// as it crosses the agent connection
	b, _ := json.Marshal(res)
	var out WorldScan
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out, dir
}

func dims(w WorldFolder) string {
	var out []string
	for _, d := range w.Dimensions {
		s := d.ID + "=" + d.Path
		if d.Shared {
			s += "(shared)"
		}
		out = append(out, s)
	}
	return strings.Join(out, " ")
}

func byName(s WorldScan) map[string]WorldFolder {
	m := map[string]WorldFolder{}
	for _, w := range s.Worlds {
		m[w.Name] = w
	}
	return m
}

func TestScanWorldsVanillaLegacy(t *testing.T) {
	// vanilla, Fabric, Forge up to 1.21: one folder, DIM-1 and DIM1 inside
	s, _ := scanOf(t, map[string]int{
		"server.properties":                            0,
		"world/level.dat":                              100,
		"world/region/r.0.0.mca":                       1000,
		"world/playerdata/a.dat":                       10,
		"world/DIM-1/region/r.0.0.mca":                 200,
		"world/DIM1/region/r.0.0.mca":                  300,
		"world/dimensions/mypack/sky/region/r.0.0.mca": 50,
		"plugins/x.jar":                                5,
		"logs/":                                        0,
		".craterium/console.log":                       5,
		".world-upload-abc/level.dat":                  5,
	})
	if s.LevelName != "world" || len(s.Worlds) != 1 || !s.Sizes {
		t.Fatalf("%+v", s)
	}
	w := s.Worlds[0]
	if got := dims(w); got != "minecraft:overworld=world(shared) minecraft:the_nether=world/DIM-1 minecraft:the_end=world/DIM1 mypack:sky=world/dimensions/mypack/sky" {
		t.Fatalf("dims: %s", got)
	}
	if w.Size != 1660 || w.Dimensions[0].Size != 1110 || w.Dimensions[1].Size != 200 || w.Dimensions[3].Size != 50 {
		t.Fatalf("sizes: %d %+v", w.Size, w.Dimensions)
	}
	if len(w.LevelDat) != 100 || w.GenSettings != nil || w.ModTime.IsZero() {
		t.Fatalf("level.dat: %d %v", len(w.LevelDat), w.ModTime)
	}
}

func TestScanWorldsBukkit(t *testing.T) {
	// Paper, Purpur, Folia up to 1.21: the nether and the end in their own
	// folders; Multiverse adds more; level-name picks the main one
	s, _ := scanOf(t, map[string]int{
		"server.properties":                  0,
		"survival/level.dat":                 10,
		"survival/region/r.0.0.mca":          10,
		"survival_nether/level.dat":          10,
		"survival_nether/DIM-1/region/r.mca": 10,
		"survival_the_end/level.dat":         10,
		"survival_the_end/DIM1/region/r.mca": 10,
		"creative/level.dat":                 10,
		"creative/region/r.mca":              10,
		"not-a-world/region/r.mca":           10,
		"huge/level.dat":                     MaxLevelFile + 1,
	})
	m := byName(s)
	if len(m) != 5 {
		t.Fatalf("%v", s.Worlds)
	}
	if got := dims(m["survival_nether"]); got != "minecraft:the_nether=survival_nether/DIM-1" {
		t.Fatal(got)
	}
	if got := dims(m["survival_the_end"]); got != "minecraft:the_end=survival_the_end/DIM1" {
		t.Fatal(got)
	}
	if m["huge"].LevelDat != nil || m["huge"].Size != MaxLevelFile+1 {
		t.Fatal("a level.dat over the limit is not read")
	}
}

func TestScanWorlds26(t *testing.T) {
	// Minecraft 26.1 and later (vanilla and Paper): dimensions/minecraft/*,
	// the seed in data/minecraft/world_gen_settings.dat (Paper: per dimension)
	s, dir := scanOf(t, map[string]int{
		"world/level.dat": 10,
		"world/data/minecraft/world_gen_settings.dat":                                7,
		"world/dimensions/minecraft/overworld/region/r.mca":                          100,
		"world/dimensions/minecraft/the_nether/region/r.mca":                         20,
		"world/dimensions/minecraft/the_end/data/x.dat":                              3,
		"world/dimensions/mymod/deep/sky/entities/e.mca":                             4,
		"world/dimensions/mymod/empty/":                                              0,
		"paper/level.dat":                                                            10,
		"paper/dimensions/minecraft/overworld/data/minecraft/world_gen_settings.dat": 9,
	})
	m := byName(s)
	w := m["world"]
	if got := dims(w); got != "minecraft:overworld=world/dimensions/minecraft/overworld minecraft:the_end=world/dimensions/minecraft/the_end minecraft:the_nether=world/dimensions/minecraft/the_nether mymod:deep/sky=world/dimensions/mymod/deep/sky" {
		t.Fatal(got)
	}
	if len(w.GenSettings) != 7 || len(m["paper"].GenSettings) != 9 {
		t.Fatal("world_gen_settings.dat")
	}
	if w.Dimensions[0].Size != 100 || w.Size != 144 {
		t.Fatalf("%d %+v", w.Size, w.Dimensions)
	}
	// level-name and level-seed come from server.properties
	os.WriteFile(filepath.Join(dir, "server.properties"), []byte("level-name=paper\nlevel-seed=  -42 \n"), 0o644)
	root, _ := os.OpenRoot(dir)
	defer root.Close()
	got, err := ScanWorlds(rootFS{root})
	if err != nil || got.LevelName != "paper" || got.LevelSeed != "-42" {
		t.Fatalf("%+v %v", got, err)
	}
}
