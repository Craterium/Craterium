package worlds

import (
	"cmp"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/fileops"
)

// View is the Worlds tab: the worlds of a server and which one it runs.
type View struct {
	// LevelName is level-name from server.properties: the world the server
	// loads (and creates when its folder is missing).
	LevelName string `json:"level_name"`
	// LevelSeed is level-seed from server.properties: used only when a world
	// is created.
	LevelSeed string `json:"level_seed"`
	// ActiveMissing: no folder of that name has a level.dat yet; the server
	// creates the world on its next start.
	ActiveMissing bool `json:"active_missing"`
	// Sizes is false when the node could not measure (an older agent).
	Sizes  bool    `json:"sizes"`
	Worlds []World `json:"worlds"`
}

// World is one world folder.
type World struct {
	Name    string    `json:"name"`
	Size    int64     `json:"size"` // -1 = unknown
	ModTime time.Time `json:"mod_time"`
	// Active: the world level-name points at.
	Active bool `json:"active"`
	// Parent is set on Bukkit-style companion folders (<name>_nether,
	// <name>_the_end): the world they belong to. Role says which.
	Parent string `json:"parent,omitempty"`
	Role   string `json:"role,omitempty"` // nether, end
	// Companions are this world's <name>_nether and <name>_the_end folders.
	Companions []string `json:"companions"`
	// InUse: the active world or one of its companions; it cannot be
	// deleted, only reset.
	InUse      bool   `json:"in_use"`
	Level      *Level `json:"level,omitempty"`
	LevelError string `json:"level_error,omitempty"`
	Dimensions []Dim  `json:"dimensions"`
}

// Dim is a dimension stored in a world folder.
type Dim struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Path  string `json:"path"`
	Size  int64  `json:"size"`
	// Shared: the overworld of a world from before Minecraft 26.1, whose
	// files sit at the top of the world folder; it cannot be reset alone.
	Shared bool `json:"shared,omitempty"`
}

// Suffixes of Bukkit's companion worlds (Paper, Purpur, Folia and Spigot up
// to Minecraft 1.21: Minecraft 26.1 keeps every dimension in one folder).
const (
	NetherSuffix = "_nether"
	EndSuffix    = "_the_end"
)

// DimLabel names a dimension for people.
func DimLabel(id string) string {
	switch id {
	case fileops.DimOverworld:
		return "Overworld"
	case fileops.DimNether:
		return "Nether"
	case fileops.DimEnd:
		return "End"
	}
	return id
}

// Bukkit reports whether a server software keeps the Nether and the End in
// <level-name>_nether and <level-name>_the_end (Bukkit and its forks up to
// Minecraft 1.21; 26.1 moved them into the world). Vanilla and the mod
// loaders never did; software the panel does not know is assumed to.
func Bukkit(software string) bool {
	switch strings.ToLower(software) {
	case "vanilla", "fabric", "quilt", "forge", "neoforge":
		return false
	}
	return true
}

// Build turns a scan of the server folder into the view. With bukkit set,
// <name>_nether and <name>_the_end are shown as part of <name>.
func Build(scan fileops.WorldScan, bukkit bool) View {
	v := View{LevelName: scan.LevelName, LevelSeed: scan.LevelSeed, Sizes: scan.Sizes, Worlds: []World{}}
	names := map[string]bool{}
	for _, f := range scan.Worlds {
		names[f.Name] = true
	}
	v.ActiveMissing = !names[scan.LevelName]
	for _, f := range scan.Worlds {
		w := World{Name: f.Name, Size: f.Size, ModTime: f.ModTime, Active: f.Name == scan.LevelName, Companions: []string{}, Dimensions: []Dim{}}
		for _, suf := range []string{NetherSuffix, EndSuffix} {
			if !bukkit {
				break
			}
			if names[f.Name+suf] {
				w.Companions = append(w.Companions, f.Name+suf)
			}
			if p, ok := strings.CutSuffix(f.Name, suf); ok && names[p] && w.Parent == "" {
				w.Parent = p
				w.Role = map[string]string{NetherSuffix: "nether", EndSuffix: "end"}[suf]
			}
		}
		w.InUse = w.Active || (w.Parent != "" && w.Parent == scan.LevelName)
		if f.LevelDat == nil {
			w.LevelError = "level.dat is too large to read"
		} else if l, err := ParseLevel(f.LevelDat, f.GenSettings); err != nil {
			w.LevelError = "level.dat cannot be read: " + err.Error()
		} else {
			w.Level = &l
		}
		for _, d := range f.Dimensions {
			w.Dimensions = append(w.Dimensions, Dim{ID: d.ID, Label: DimLabel(d.ID), Path: d.Path, Size: d.Size, Shared: d.Shared})
		}
		// the vanilla ones first, in the game's order, then datapacks' by id
		order := map[string]int{fileops.DimOverworld: 1, fileops.DimNether: 2, fileops.DimEnd: 3}
		slices.SortStableFunc(w.Dimensions, func(a, b Dim) int {
			oa, ob := cmp.Or(order[a.ID], 9), cmp.Or(order[b.ID], 9)
			if oa != ob {
				return oa - ob
			}
			return strings.Compare(a.ID, b.ID)
		})
		v.Worlds = append(v.Worlds, w)
	}
	// the active world first, its companions next, then by name
	rank := func(w World) int {
		switch {
		case w.Active:
			return 0
		case w.InUse:
			return 1
		}
		return 2
	}
	slices.SortStableFunc(v.Worlds, func(a, b World) int {
		if d := rank(a) - rank(b); d != 0 {
			return d
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return v
}

// Find returns the world named name.
func (v View) Find(name string) *World {
	for i := range v.Worlds {
		if v.Worlds[i].Name == name {
			return &v.Worlds[i]
		}
	}
	return nil
}

// ---- names ----

// nameRe: what a world folder chosen in the panel may be called. Minecraft
// takes more, but these names work in server.properties, on every file
// system and in commands (Multiverse).
var nameRe = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.+-]{0,63}$`)

// reserved are top-level folders of servers and their software that must
// never become (or be replaced by) a world.
var reserved = []string{
	"plugins", "mods", "config", "libraries", "versions", "logs", "cache", "crash-reports",
	"defaultconfigs", "kubejs", "packs", "resourcepacks", "datapacks", "bundler", "codeofconduct", "debug",
	"world-container", "bin", "lib", "jre", "java",
}

// ErrName refuses a world folder name; the message is for the user.
var ErrName = errors.New("use 1 to 64 letters, digits, _ - . or +, starting with a letter, digit or _")

// CheckName checks a world folder name chosen in the panel.
func CheckName(name string) error {
	if !nameRe.MatchString(name) || strings.HasSuffix(name, ".") || strings.Contains(name, "..") {
		return ErrName
	}
	lower := strings.ToLower(name)
	if slices.Contains(reserved, lower) || strings.HasPrefix(lower, ".craterium") {
		return errors.New("that name is reserved for the server's own files")
	}
	for _, ext := range []string{".jar", ".zip", ".gz", ".zst", ".tar", ".properties", ".yml", ".yaml", ".json", ".toml", ".txt"} {
		if strings.HasSuffix(lower, ext) {
			return errors.New("a world folder cannot end in " + ext)
		}
	}
	return nil
}

// AsideName is where a replaced world is moved: <name>.old-<date>.
func AsideName(name string, now time.Time) string {
	return name + ".old-" + now.UTC().Format("20060102-150405")
}

// Protected reports whether an existing folder must not be changed as a
// world even if it has a level.dat: the server's own folders.
func Protected(name string) bool {
	lower := strings.ToLower(name)
	return slices.Contains(reserved, lower) || strings.HasPrefix(lower, ".craterium")
}
