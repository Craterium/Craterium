package backupfs

import (
	"cmp"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/Craterium/Craterium/pkg/progress"
)

// Uploaded worlds: an archive (zip, tar.gz, tar.zst or tar) that holds one
// Minecraft world, a folder with level.dat, at its top or in any folder
// inside. ScanWorld checks it with the same rules as an uploaded backup (no
// absolute paths or "..", nothing below a symlink, no duplicates, size and
// entry limits before anything is unpacked) and finds the world's folder;
// WorldPlan.Write turns that folder alone into a clean tar.zst whose entries
// all sit below one folder name, ready to be unpacked in a server folder.

// MaxWorldLevelDat bounds the level.dat read from an uploaded archive.
const MaxWorldLevelDat = 1 << 20

// maxLevelCandidates bounds how many level.dat files are kept while scanning.
const maxLevelCandidates = 16

// WorldPlan is an uploaded world that ScanWorld accepted.
type WorldPlan struct {
	Format string `json:"format"`
	// Root is the folder in the archive that holds level.dat; "" = the top.
	Root  string `json:"root"`
	Files int    `json:"files"`
	Dirs  int    `json:"dirs"`
	Bytes int64  `json:"bytes"` // files unpacked
	// LevelDat is the world's level.dat, for the panel to read.
	LevelDat []byte `json:"-"`
	// Parts are the folder suffixes of the upload: "" for the world, plus
	// "_nether" and "_the_end" for a Bukkit world with its companions.
	Parts []string `json:"parts"`
	// GenSettings is data/minecraft/world_gen_settings.dat, if there is one.
	GenSettings []byte   `json:"-"`
	Warnings    []string `json:"warnings"`

	plan *ImportPlan // names "<part>/<name in the part>"; Write puts them below a folder
}

// bukkitParts are the folder suffixes of a Bukkit world (Paper and others
// before Minecraft 26.1): the world, its Nether and its End.
var bukkitParts = []string{"", "_nether", "_the_end"}

// bukkitSet accepts the world folders found at the same depth: one, or a
// Bukkit world with its _nether and/or _the_end next to it. It returns the
// world's folder and the suffixes present, in bukkitParts order.
func bukkitSet(roots []string) (string, []string, bool) {
	if len(roots) == 1 {
		return roots[0], []string{""}, true
	}
	for _, main := range roots {
		var parts []string
		for _, suf := range bukkitParts {
			for _, r := range roots {
				if r == main+suf {
					parts = append(parts, suf)
				}
			}
		}
		if len(parts) == len(roots) && main != "." {
			return main, parts, true
		}
	}
	return "", nil, false
}

func (p *WorldPlan) warn(format string, a ...any) {
	st := Stats{Warnings: p.Warnings}
	st.warn(format, a...)
	p.Warnings = st.Warnings
}

// ScanWorld reads an uploaded world archive (size bytes of src) and checks
// it without writing anything. The world is the shallowest folder with a
// level.dat; several at that depth (a whole Bukkit server, say) are refused,
// so it is clear which one is meant. Files outside the world's folder are
// left out with a warning, and so are symlinks. Refusals wrap ErrImport.
func ScanWorld(src io.ReaderAt, size int64, lim ImportLimits) (*WorldPlan, error) {
	levels := map[string][]byte{} // folder -> level.dat
	gens := map[string][]byte{}   // world folder -> world_gen_settings.dat
	read := func(open func() (io.ReadCloser, error), n int64) []byte {
		rc, err := open()
		if err != nil {
			return nil
		}
		defer rc.Close()
		b, err := io.ReadAll(io.LimitReader(rc, n))
		if err != nil {
			return nil
		}
		return b
	}
	peek := func(name string, n int64, open func() (io.ReadCloser, error)) error {
		switch {
		case path.Base(name) == "level.dat":
			if len(levels) >= maxLevelCandidates || n > MaxWorldLevelDat {
				return nil // too large to be a real one
			}
			if b := read(open, n); b != nil {
				levels[path.Dir(name)] = b
			}
		case strings.HasSuffix(name, "data/minecraft/world_gen_settings.dat") && n <= MaxWorldLevelDat && len(gens) < maxLevelCandidates:
			if b := read(open, n); b != nil {
				d := strings.TrimSuffix(strings.TrimSuffix(name, "data/minecraft/world_gen_settings.dat"), "/")
				gens[cmp.Or(d, ".")] = b
			}
		}
		return nil
	}
	format, list, skipped, err := scanEntries(src, size, lim, peek)
	if err != nil {
		return nil, err
	}
	if len(levels) == 0 {
		return nil, refuse("there is no level.dat in it, so it holds no Minecraft world")
	}
	// the shallowest level.dat is the world
	depth := func(d string) int {
		if d == "." {
			return 0
		}
		return strings.Count(d, "/") + 1
	}
	best := -1
	var roots []string
	for d := range levels {
		switch k := depth(d); {
		case best < 0 || k < best:
			best, roots = k, []string{d}
		case k == best:
			roots = append(roots, d)
		}
	}
	sort.Strings(roots)
	root, parts, ok := bukkitSet(roots)
	if !ok {
		return nil, refuse("it holds several worlds (%s); upload one world at a time", strings.Join(roots, ", "))
	}
	wp := &WorldPlan{Format: format, Warnings: []string{}, LevelDat: levels[root], Parts: parts}
	if root != "." {
		wp.Root = root
	}
	if g, ok := gens[root]; ok {
		wp.GenSettings = g
	} else if g, ok := gens[path.Join(root, "dimensions/minecraft/overworld")]; ok {
		wp.GenSettings = g
	}
	// the folder of each part in the archive
	partRoot := func(k int) string { return wp.Root + parts[k] }

	p := &ImportPlan{Format: format, Warnings: []string{}, src: src, size: size, lim: lim, entries: len(list), names: make([]string, len(list))}
	kinds := map[string]int{}
	outside, links := 0, 0
	for i, s := range list {
		if s.name == "" {
			continue
		}
		// the part (world, _nether, _the_end) the entry belongs to
		part, rel := -1, ""
		for k := range parts {
			if wp.Root == "" {
				part, rel = k, s.name
				break
			}
			if r, ok := strings.CutPrefix(s.name, partRoot(k)+"/"); ok {
				part, rel = k, r
				break
			}
			if s.name == partRoot(k) {
				part = k // the folder itself
				break
			}
		}
		switch {
		case part >= 0 && rel == "":
			continue
		case part < 0:
			// the folders around the world are not files left out
			if s.kind != kindDir {
				outside++
			}
			continue
		}
		// parts are kept apart as "<part>/<name>" until Write
		rel = strconv.Itoa(part) + "/" + rel
		if s.kind == kindLink {
			links++
			continue
		}
		if k, ok := kinds[rel]; ok {
			if k == kindDir && s.kind == kindDir {
				continue
			}
			return nil, refuse("%q is in the archive twice", s.name)
		}
		kinds[rel] = s.kind
		p.names[i] = rel
		switch s.kind {
		case kindDir:
			wp.Dirs++
		case kindFile:
			wp.Files++
			wp.Bytes += s.size
		}
	}
	for name := range kinds {
		for d := path.Dir(name); d != "."; d = path.Dir(d) {
			if k, ok := kinds[d]; ok && k != kindDir {
				_, n, _ := strings.Cut(name, "/")
				_, dn, _ := strings.Cut(d, "/")
				return nil, refuse("%q lies below %q, which is a file", n, dn)
			}
		}
	}
	if outside > 0 {
		wp.warn("%d files outside the world folder %s were left out", outside, wp.Root)
	}
	if links > 0 {
		wp.warn("%d symlinks were left out", links)
	}
	for what, n := range skipped {
		wp.warn("%d %s were left out", n, what)
	}
	wp.plan = p
	return wp, nil
}

// Write converts the world into a tar.zst on out with every entry below
// folder (a plain folder name), and a Bukkit world's companions below
// folder_nether and folder_the_end, streaming. It reads the archive again and
// holds it to what ScanWorld saw.
func (wp *WorldPlan) Write(out io.Writer, folder string) (Stats, error) {
	return wp.WriteProgress(out, folder, nil)
}

// WriteProgress is Write that counts the bytes it converts on m (nil: no
// counting); their total is wp.Bytes.
func (wp *WorldPlan) WriteProgress(out io.Writer, folder string, m *progress.Meter) (Stats, error) {
	if folder == "" || strings.ContainsAny(folder, "/\\") || folder == "." || folder == ".." {
		return Stats{}, refuse("bad folder name %q", folder)
	}
	p := *wp.plan
	p.names = make([]string, len(wp.plan.names))
	for i, n := range wp.plan.names {
		if n != "" {
			k, rel, _ := strings.Cut(n, "/")
			part, _ := strconv.Atoi(k)
			p.names[i] = folder + wp.Parts[part] + "/" + rel
		}
	}
	return p.WriteProgress(out, m)
}
