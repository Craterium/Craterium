package fileops

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/configedit"
	"github.com/Craterium/Craterium/pkg/files"
)

// OpWorldScan finds the worlds in the server folder (the panel's Worlds
// tab): every top-level folder with a level.dat, its dimensions, sizes and
// the raw level.dat for the panel to read. Agents before this operation
// answer "No such file operation"; the panel then runs ScanWorlds itself
// through list and download calls, without sizes.
const OpWorldScan = "worlds.scan"

// MaxLevelFile bounds the level.dat (and world_gen_settings.dat) a scan
// returns; real ones are a few KB. A larger file is left out (nil).
const MaxLevelFile = 1 << 20

// maxDimDepth bounds how deep dimensions/<namespace>/... is searched.
const maxDimDepth = 4

// Dimension ids of the vanilla dimensions.
const (
	DimOverworld = "minecraft:overworld"
	DimNether    = "minecraft:the_nether"
	DimEnd       = "minecraft:the_end"
)

// WorldScan is what OpWorldScan returns.
type WorldScan struct {
	// LevelName is level-name from server.properties: "world" when the key
	// or the file is missing (Minecraft's default).
	LevelName string `json:"level_name"`
	// LevelSeed is level-seed from server.properties ("" = random).
	LevelSeed string        `json:"level_seed"`
	Worlds    []WorldFolder `json:"worlds"`
	// Sizes is false when sizes were not measured (Size is -1).
	Sizes bool `json:"sizes"`
}

// WorldFolder is one folder with a level.dat at the top of the server folder.
type WorldFolder struct {
	Name    string    `json:"name"`
	ModTime time.Time `json:"mod_time"` // of level.dat: the server rewrites it on every save
	Size    int64     `json:"size"`     // bytes of the whole folder; -1 = unknown
	// LevelDat is level.dat as on disk (gzip NBT); nil when it is larger
	// than MaxLevelFile or cannot be read.
	LevelDat []byte `json:"level_dat,omitempty"`
	// GenSettings is data/minecraft/world_gen_settings.dat (Minecraft 26.1
	// and later keep the seed there), nil when there is none.
	GenSettings []byte     `json:"gen_settings,omitempty"`
	Dimensions  []WorldDim `json:"dimensions"`
}

// WorldDim is a dimension stored in a world folder.
type WorldDim struct {
	ID string `json:"id"` // minecraft:the_end, or a datapack's namespace:name
	// Path is the dimension's folder, relative to the server folder. Before
	// Minecraft 26.1 the overworld has none of its own: its Path is the
	// world folder (Shared is true), its region files sit at the top.
	Path   string `json:"path"`
	Shared bool   `json:"shared,omitempty"`
	Size   int64  `json:"size"` // -1 = unknown
}

// WorldFS is what ScanWorlds needs of a server folder: the agent and the
// local node use the folder itself, the panel's fallback for older agents
// uses list and download calls.
type WorldFS interface {
	List(dir string) ([]files.Entry, error)
	// ReadFile returns the file at p; files.ErrNotFound when there is none,
	// files.ErrTooLarge when it is larger than max.
	ReadFile(p string, max int64) ([]byte, error)
	// Size is the bytes of the regular files below p; -1 when unknown.
	Size(p string) int64
}

// ScanWorlds finds the worlds of a server folder.
func ScanWorlds(fsys WorldFS) (WorldScan, error) {
	out := WorldScan{LevelName: "world", Worlds: []WorldFolder{}, Sizes: true}
	if props, err := fsys.ReadFile("server.properties", MaxLevelFile); err == nil {
		for _, e := range configedit.ParseProperties(props) {
			switch e.Key {
			case "level-name":
				if v := strings.TrimSpace(e.Value); v != "" {
					out.LevelName = v
				}
			case "level-seed":
				out.LevelSeed = strings.TrimSpace(e.Value)
			}
		}
	}
	top, err := fsys.List(".")
	if err != nil {
		return out, err
	}
	for _, d := range top {
		// hidden folders: Craterium's staging folders, editors' and tools' own
		if d.Type != "dir" || strings.HasPrefix(d.Name, ".") {
			continue
		}
		list, err := fsys.List(d.Name)
		if err != nil {
			continue // unreadable: not shown
		}
		w, ok := scanWorld(fsys, d.Name, list)
		if !ok {
			continue
		}
		if w.Size < 0 {
			out.Sizes = false
		}
		out.Worlds = append(out.Worlds, w)
	}
	return out, nil
}

func scanWorld(fsys WorldFS, name string, list []files.Entry) (WorldFolder, bool) {
	w := WorldFolder{Name: name, Size: -1, Dimensions: []WorldDim{}}
	has := map[string]string{} // name -> type
	for _, e := range list {
		has[e.Name] = e.Type
		if e.Name == "level.dat" && e.Type == "file" {
			w.ModTime = e.ModTime
		}
	}
	if has["level.dat"] != "file" {
		return w, false
	}
	if b, err := fsys.ReadFile(name+"/level.dat", MaxLevelFile); err == nil {
		w.LevelDat = b
	}
	if b, err := fsys.ReadFile(name+"/data/minecraft/world_gen_settings.dat", MaxLevelFile); err == nil {
		w.GenSettings = b
	} else if b, err := fsys.ReadFile(name+"/dimensions/minecraft/overworld/data/minecraft/world_gen_settings.dat", MaxLevelFile); err == nil {
		w.GenSettings = b // Paper keeps one per dimension
	}
	// before 26.1: the overworld at the top, the nether and the end in DIM-1 and DIM1
	if has["region"] == "dir" {
		w.Dimensions = append(w.Dimensions, WorldDim{ID: DimOverworld, Path: name, Shared: true, Size: -1})
	}
	if has["DIM-1"] == "dir" {
		w.Dimensions = append(w.Dimensions, WorldDim{ID: DimNether, Path: name + "/DIM-1", Size: -1})
	}
	if has["DIM1"] == "dir" {
		w.Dimensions = append(w.Dimensions, WorldDim{ID: DimEnd, Path: name + "/DIM1", Size: -1})
	}
	// 26.1 and later: dimensions/<namespace>/<path>; before, only datapack dimensions
	if has["dimensions"] == "dir" {
		if nss, err := fsys.List(name + "/dimensions"); err == nil {
			for _, ns := range nss {
				if ns.Type == "dir" {
					w.Dimensions = findDims(fsys, w.Dimensions, name+"/dimensions/"+ns.Name, ns.Name+":", 1)
				}
			}
		}
	}
	w.Size = fsys.Size(name)
	var nested int64
	known := w.Size >= 0
	for i := range w.Dimensions {
		d := &w.Dimensions[i]
		if d.Shared {
			continue
		}
		d.Size = fsys.Size(d.Path)
		if d.Size < 0 {
			known = false
		}
		nested += d.Size
	}
	for i := range w.Dimensions {
		if d := &w.Dimensions[i]; d.Shared && known {
			d.Size = w.Size - nested
		}
	}
	return w, true
}

// findDims adds the dimension folders below dir: a folder with region,
// entities, poi or data in it is a dimension; any other folder may hold
// dimensions with a longer path (namespace:a/b).
func findDims(fsys WorldFS, out []WorldDim, dir, id string, depth int) []WorldDim {
	if depth > maxDimDepth {
		return out
	}
	list, err := fsys.List(dir)
	if err != nil {
		return out
	}
	for _, e := range list {
		if e.Type != "dir" {
			continue
		}
		p := dir + "/" + e.Name
		sub, err := fsys.List(p)
		if err != nil {
			continue
		}
		isDim := false
		for _, s := range sub {
			if s.Type == "dir" && (s.Name == "region" || s.Name == "entities" || s.Name == "poi" || s.Name == "data") {
				isDim = true
				break
			}
		}
		if isDim {
			out = append(out, WorldDim{ID: id + e.Name, Path: p, Size: -1})
		} else {
			out = findDims(fsys, out, p, id+e.Name+"/", depth+1)
		}
	}
	return out
}

// rootFS is a WorldFS on the folder itself.
type rootFS struct{ root *os.Root }

func (r rootFS) List(dir string) ([]files.Entry, error) { return files.List(r.root, dir) }

func (r rootFS) ReadFile(p string, max int64) ([]byte, error) {
	c, err := files.Clean(p)
	if err != nil {
		return nil, err
	}
	f, err := r.root.Open(c)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, files.ErrNotFound
	} else if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, files.ErrNotFound
	}
	if fi.Size() > max {
		return nil, files.ErrTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err == nil && int64(len(b)) > max {
		return nil, files.ErrTooLarge
	}
	return b, err
}

func (r rootFS) Size(p string) int64 {
	c, err := files.Clean(p)
	if err != nil {
		return -1
	}
	var n int64
	_ = fs.WalkDir(r.root.FS(), c, func(q string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable: the size stays an estimate
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}
