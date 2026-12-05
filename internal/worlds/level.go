// Package worlds is the panel's side of the Worlds tab: it reads level.dat
// and turns a scan of the server folder (pkg/fileops.ScanWorlds, run on the
// server's node) into the list the UI shows, and it holds the rules for
// world folder names.
package worlds

import (
	"strconv"
	"strings"
	"time"
)

// Level is what level.dat says about a world. Fields the file does not have
// stay empty.
type Level struct {
	// LevelName is the name saved in the world (singleplayer shows it); the
	// server uses the folder name.
	LevelName string `json:"level_name,omitempty"`
	// Version is the Minecraft version that last saved the world (1.21.10, 26.3).
	Version     string `json:"version,omitempty"`
	DataVersion int    `json:"data_version,omitempty"`
	// Seed as text: a 64-bit number does not fit in a JavaScript number.
	Seed       string `json:"seed,omitempty"`
	GameMode   string `json:"game_mode,omitempty"`  // survival, creative, adventure, spectator
	Difficulty string `json:"difficulty,omitempty"` // peaceful, easy, normal, hard
	Hardcore   bool   `json:"hardcore"`
	// Generator is the overworld's generator when it is not the default:
	// flat, amplified, large_biomes, single_biome, or another mod's id.
	Generator  string    `json:"generator,omitempty"`
	LastPlayed time.Time `json:"last_played,omitzero"`
	// Brands are the server software that saved it (vanilla, Paper, fabric).
	Brands []string `json:"brands,omitempty"`
	// Modded: a modded server or client saved it at some point.
	Modded bool `json:"modded,omitempty"`
}

var gameModes = []string{"survival", "creative", "adventure", "spectator"}
var difficulties = []string{"peaceful", "easy", "normal", "hard"}

// ParseLevel reads level.dat and, for Minecraft 26.1 and later where the
// seed moved out of it, data/minecraft/world_gen_settings.dat (genSettings,
// may be nil).
func ParseLevel(levelDat, genSettings []byte) (Level, error) {
	var l Level
	root, err := decodeNBT(levelDat)
	if err != nil {
		return l, err
	}
	data := root.sub("Data")
	if data == nil {
		return l, errNBT
	}
	l.LevelName, _ = data.str("LevelName")
	if v := data.sub("Version"); v != nil {
		l.Version, _ = v.str("Name")
	}
	if n, ok := data.num("DataVersion"); ok {
		l.DataVersion = int(n)
	}
	if n, ok := data.num("GameType"); ok && n >= 0 && int(n) < len(gameModes) {
		l.GameMode = gameModes[n]
	}
	// before 26.1: Difficulty (a byte) and hardcore; then difficulty_settings
	if n, ok := data.num("Difficulty"); ok && n >= 0 && int(n) < len(difficulties) {
		l.Difficulty = difficulties[n]
	}
	if n, ok := data.num("hardcore"); ok {
		l.Hardcore = n != 0
	}
	if ds := data.sub("difficulty_settings"); ds != nil {
		if s, ok := ds.str("difficulty"); ok {
			l.Difficulty = strings.ToLower(s)
		}
		if n, ok := ds.num("hardcore"); ok {
			l.Hardcore = n != 0
		}
	}
	if n, ok := data.num("LastPlayed"); ok && n > 0 {
		l.LastPlayed = time.UnixMilli(n).UTC()
	}
	if n, ok := data.num("WasModded"); ok {
		l.Modded = n != 0
	}
	if list, ok := data["ServerBrands"].([]any); ok {
		for _, b := range list {
			if s, ok := b.(string); ok && s != "" && len(l.Brands) < 8 {
				l.Brands = append(l.Brands, s)
			}
		}
	}
	// the seed: WorldGenSettings (1.16 to 1.21), RandomSeed (before 1.16),
	// or world_gen_settings.dat (26.1 and later)
	gen := data.sub("WorldGenSettings")
	if gen == nil && len(genSettings) > 0 {
		if g, err := decodeNBT(genSettings); err == nil {
			gen = g.sub("data")
		}
	}
	if gen != nil {
		if n, ok := gen.num("seed"); ok {
			l.Seed = strconv.FormatInt(n, 10)
		}
		l.Generator = generator(gen)
	} else if n, ok := data.num("RandomSeed"); ok {
		l.Seed = strconv.FormatInt(n, 10)
		if s, ok := data.str("generatorName"); ok && s != "default" {
			l.Generator = strings.ToLower(s)
		}
	}
	return l, nil
}

// generator names the overworld's generator when it is not the default.
func generator(gen compound) string {
	g := gen.sub("dimensions").sub("minecraft:overworld").sub("generator")
	if g == nil {
		return ""
	}
	t, _ := g.str("type")
	switch t {
	case "minecraft:flat":
		return "flat"
	case "minecraft:noise":
		settings, _ := g.str("settings")
		switch settings {
		case "minecraft:amplified":
			return "amplified"
		case "minecraft:large_biomes":
			return "large_biomes"
		}
		if src := g.sub("biome_source"); src != nil {
			if st, _ := src.str("type"); st == "minecraft:fixed" {
				return "single_biome"
			}
		}
		return ""
	case "":
		return ""
	}
	return strings.TrimPrefix(t, "minecraft:")
}
