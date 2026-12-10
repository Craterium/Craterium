package backupfs

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/s3"
)

// Browsing a backup and restoring single files or folders from it (the node
// side; the panel checks rights, quotas and the server's state). Everything
// here reads the archive's index (index.go) first; BackupIndex builds it for
// archives that have none.

var (
	// ErrNoIndex: the backup has no index yet; BackupIndex builds it.
	ErrNoIndex = errors.New("the backup's file list has not been read yet")
	// ErrNotInBackup: a path is not in the backup.
	ErrNotInBackup = errors.New("not in the backup")
	// ErrBadPath: a path asked for cannot be in any backup (absolute, "..",
	// .craterium).
	ErrBadPath = errors.New("invalid path")
)

// cleanUser checks a path asked for (a file, a folder, a selection).
func cleanUser(p string) (string, error) {
	c, err := cleanName(strings.Trim(p, "/"))
	if err != nil {
		return "", fmt.Errorf("%w: %q", ErrBadPath, p)
	}
	return c, nil
}

const (
	// MaxBrowseEntries bounds the entries of one folder in a listing.
	MaxBrowseEntries = 10000
	// MaxSearchResults bounds a search.
	MaxSearchResults = 1000
	// MaxSelected bounds the paths of one restore or download.
	MaxSelected = 1000
)

func indexPath(archive string) string { return archive + ".idx" }

// Name is the archive's file name, which also names its index: the file on
// the node, or else the S3 object's base name.
func (s Source) Name() string {
	if s.File != "" {
		return s.File
	}
	if s.S3 != nil {
		return path.Base(s.S3.Key)
	}
	return ""
}

func (d Disk) indexFile(serverID, name string) (string, error) {
	p, err := d.path(serverID, name)
	if err != nil {
		return "", err
	}
	return indexPath(p), nil
}

// one index build per archive at a time
var indexLocks sync.Map // index path → *sync.Mutex

func lockIndex(p string) func() {
	v, _ := indexLocks.LoadOrStore(p, &sync.Mutex{})
	mu := v.(*sync.Mutex)
	mu.Lock()
	return mu.Unlock
}

// IndexInfo describes a backup's index.
type IndexInfo struct {
	Entries int   `json:"entries"`
	Files   int   `json:"files"`
	Bytes   int64 `json:"bytes"`
	// Built: it was built now (one pass over the archive).
	Built bool `json:"built"`
}

// BackupIndex makes sure the backup has an index: one written with the
// archive, or else built now by reading the whole archive once (from S3 for a
// backup that is only there; nothing is stored but the index). The
// compressed bytes read go to the context's progress reporter.
func (d Disk) BackupIndex(ctx context.Context, serverID string, src Source) (IndexInfo, error) {
	ip, err := d.indexFile(serverID, src.Name())
	if err != nil {
		return IndexInfo{}, err
	}
	defer lockIndex(ip)()
	if f, err := os.Open(ip); err == nil {
		sum, err := readIndex(bufio.NewReaderSize(f, 64<<10), func(*IndexEntry) error { return nil })
		f.Close()
		if err == nil {
			return IndexInfo{Entries: sum.Entries, Files: sum.Files, Bytes: sum.Bytes}, nil
		}
		_ = os.Remove(ip) // damaged: build it again
	}
	r, size, fromS3, err := d.open(ctx, serverID, src)
	if err != nil {
		return IndexInfo{}, err
	}
	defer r.Close()
	label := "Reading the backup"
	if fromS3 {
		label = "Reading the backup from S3"
	}
	m := progress.FromContext(ctx, label, progress.Bytes, max(size, 0))
	m.Flush()
	if err := os.MkdirAll(filepath.Dir(ip), 0o700); err != nil {
		return IndexInfo{}, err
	}
	partial := ip + ".partial"
	f, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return IndexInfo{}, err
	}
	defer os.Remove(partial)
	bw := bufio.NewWriterSize(f, 256<<10)
	sum, err := buildIndex(&ctxReader{ctx: ctx, r: r}, bw, m)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return IndexInfo{}, err
	}
	if err := os.Rename(partial, ip); err != nil {
		return IndexInfo{}, err
	}
	return IndexInfo{Entries: sum.Entries, Files: sum.Files, Bytes: sum.Bytes, Built: true}, nil
}

// eachEntry calls fn for every entry of the backup's index. It fails with
// ErrNoIndex when there is none (a damaged one is removed).
func (d Disk) eachEntry(serverID, name string, fn func(*IndexEntry) error) (indexSummary, error) {
	ip, err := d.indexFile(serverID, name)
	if err != nil {
		return indexSummary{}, err
	}
	f, err := os.Open(ip)
	if errors.Is(err, fs.ErrNotExist) {
		return indexSummary{}, ErrNoIndex
	}
	if err != nil {
		return indexSummary{}, err
	}
	defer f.Close()
	sum, err := readIndex(bufio.NewReaderSize(f, 64<<10), fn)
	if errors.Is(err, errBadIndex) {
		_ = os.Remove(ip)
		return sum, ErrNoIndex
	}
	return sum, err
}

// ---- browsing ----

// BrowseRequest asks for one of: a folder's entries (Dir), a search below
// Dir (Query), one entry (Stat), or what a restore of some paths would
// write (Plan).
type BrowseRequest struct {
	// Name is the archive's file name (Source.Name).
	Name  string   `json:"name"`
	Dir   string   `json:"dir,omitempty"`
	Query string   `json:"query,omitempty"`
	Limit int      `json:"limit,omitempty"`
	Stat  string   `json:"stat,omitempty"`
	Plan  []string `json:"plan,omitempty"`
}

// BrowseEntry is one row of a listing. A folder's Size and Items count
// everything below it.
type BrowseEntry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Type    string    `json:"type"` // dir, file, symlink
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
	Items   int       `json:"items,omitempty"`
	Link    string    `json:"link,omitempty"`
}

type BrowseResult struct {
	Path      string        `json:"path"`
	Entries   []BrowseEntry `json:"entries"`
	Truncated bool          `json:"truncated,omitempty"`
	Entry     *BrowseEntry  `json:"entry,omitempty"`
	Plan      *Plan         `json:"plan,omitempty"`
	// the whole backup
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
}

// Plan is what restoring Paths writes.
type Plan struct {
	Paths    []string `json:"paths"` // cleaned, sorted, none inside another
	Files    int      `json:"files"`
	Dirs     int      `json:"dirs"`
	Symlinks int      `json:"symlinks"`
	Bytes    int64    `json:"bytes"`
	// Worlds are the selected paths that are a world folder (one holding
	// level.dat), lie inside one or hold one.
	Worlds []string `json:"worlds"`
}

// cleanDir turns a folder path from the panel into an archive path ("." for
// the top).
func cleanDir(p string) (string, error) {
	p = strings.Trim(p, "/")
	if p == "" || p == "." {
		return ".", nil
	}
	return cleanUser(p)
}

// BackupBrowse answers a BrowseRequest from the backup's index. It fails with
// ErrNoIndex when the backup has none yet.
func (d Disk) BackupBrowse(_ context.Context, serverID string, req BrowseRequest) (BrowseResult, error) {
	switch {
	case len(req.Plan) > 0:
		sel, err := d.plan(serverID, req.Name, req.Plan)
		if err != nil {
			return BrowseResult{}, err
		}
		return BrowseResult{Path: ".", Entries: []BrowseEntry{}, Plan: &sel.Plan, Files: sel.sum.Files, Bytes: sel.sum.Bytes}, nil
	case req.Stat != "":
		return d.stat(serverID, req.Name, req.Stat)
	case strings.TrimSpace(req.Query) != "":
		return d.search(serverID, req)
	}
	return d.list(serverID, req)
}

func (d Disk) list(serverID string, req BrowseRequest) (BrowseResult, error) {
	dir, err := cleanDir(req.Dir)
	if err != nil {
		return BrowseResult{}, err
	}
	prefix := ""
	if dir != "." {
		prefix = dir + "/"
	}
	children := map[string]*BrowseEntry{}
	var order []string
	found, isFile, truncated := dir == ".", false, false
	sum, err := d.eachEntry(serverID, req.Name, func(e *IndexEntry) error {
		if e.Path == dir {
			found = true
			isFile = e.Type != 'd'
			return nil
		}
		if !strings.HasPrefix(e.Path, prefix) {
			return nil
		}
		found = true
		rel := e.Path[len(prefix):]
		child, _, nested := strings.Cut(rel, "/")
		be := children[child]
		if be == nil {
			if len(children) >= MaxBrowseEntries {
				truncated = true
				return nil
			}
			be = &BrowseEntry{Name: child, Path: prefix + child, Type: "dir"}
			children[child] = be
			order = append(order, child)
		}
		if nested {
			be.Type = "dir"
			be.Items++
			if e.Type == 'f' {
				be.Size += e.Size
			}
			if be.ModTime.IsZero() {
				be.ModTime = e.Time() // a folder without its own entry
			}
			return nil
		}
		be.Type, be.ModTime, be.Link = e.TypeName(), e.Time(), e.Link
		if e.Type != 'd' {
			be.Size = e.Size
		}
		return nil
	})
	if err != nil {
		return BrowseResult{}, err
	}
	if !found {
		return BrowseResult{}, fmt.Errorf("%s: %w", dir, ErrNotInBackup)
	}
	if isFile {
		return BrowseResult{}, fmt.Errorf("%s is a file, not a folder", dir)
	}
	out := make([]BrowseEntry, 0, len(order))
	for _, n := range order {
		out = append(out, *children[n])
	}
	sort.Slice(out, func(a, b int) bool {
		if (out[a].Type == "dir") != (out[b].Type == "dir") {
			return out[a].Type == "dir"
		}
		return strings.ToLower(out[a].Name) < strings.ToLower(out[b].Name)
	})
	return BrowseResult{Path: dir, Entries: out, Truncated: truncated, Files: sum.Files, Bytes: sum.Bytes}, nil
}

func (d Disk) search(serverID string, req BrowseRequest) (BrowseResult, error) {
	dir, err := cleanDir(req.Dir)
	if err != nil {
		return BrowseResult{}, err
	}
	prefix := ""
	if dir != "." {
		prefix = dir + "/"
	}
	limit := req.Limit
	if limit <= 0 || limit > MaxSearchResults {
		limit = MaxSearchResults
	}
	q := strings.ToLower(strings.TrimSpace(req.Query))
	out := []BrowseEntry{}
	truncated := false
	sum, err := d.eachEntry(serverID, req.Name, func(e *IndexEntry) error {
		if !strings.HasPrefix(e.Path, prefix) || !strings.Contains(strings.ToLower(path.Base(e.Path)), q) {
			return nil
		}
		if len(out) >= limit {
			truncated = true
			return nil
		}
		out = append(out, browseEntry(e))
		return nil
	})
	if err != nil {
		return BrowseResult{}, err
	}
	return BrowseResult{Path: dir, Entries: out, Truncated: truncated, Files: sum.Files, Bytes: sum.Bytes}, nil
}

func browseEntry(e *IndexEntry) BrowseEntry {
	return BrowseEntry{Name: path.Base(e.Path), Path: e.Path, Type: e.TypeName(), Size: e.Size, ModTime: e.Time(), Link: e.Link}
}

func (d Disk) stat(serverID, name, p string) (BrowseResult, error) {
	c, err := cleanUser(p)
	if err != nil {
		return BrowseResult{}, err
	}
	var hit *BrowseEntry
	implied := false
	sum, err := d.eachEntry(serverID, name, func(e *IndexEntry) error {
		if e.Path == c {
			be := browseEntry(e)
			hit = &be
			return errStop
		}
		if !implied && strings.HasPrefix(e.Path, c+"/") {
			implied = true
		}
		return nil
	})
	if err != nil {
		return BrowseResult{}, err
	}
	if hit == nil && implied {
		hit = &BrowseEntry{Name: path.Base(c), Path: c, Type: "dir"}
	}
	if hit == nil {
		return BrowseResult{}, fmt.Errorf("%s: %w", c, ErrNotInBackup)
	}
	return BrowseResult{Path: path.Dir(c), Entries: []BrowseEntry{}, Entry: hit, Files: sum.Files, Bytes: sum.Bytes}, nil
}

// selection is a planned restore or download: the paths, what they hold,
// and where in the archive reading starts.
type selection struct {
	Plan
	set      map[string]bool
	entries  int   // index entries inside the selection
	minFrame int64 // the first frame holding one of them
	sum      indexSummary
}

// cleanSelection checks paths, drops duplicates and paths inside others,
// and sorts them.
func cleanSelection(paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, errors.New("choose at least one file or folder")
	}
	if len(paths) > MaxSelected {
		return nil, fmt.Errorf("at most %d paths at once; choose their folder instead", MaxSelected)
	}
	set := map[string]bool{}
	for _, p := range paths {
		c, err := cleanUser(p)
		if err != nil {
			return nil, err
		}
		set[c] = true
	}
	out := make([]string, 0, len(set))
	for p := range set {
		inside := false
		for q := path.Dir(p); q != "."; q = path.Dir(q) {
			if set[q] {
				inside = true
				break
			}
		}
		if !inside {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out, nil
}

// selected returns the selected path that p is or lies below, or "".
func (sel *selection) selected(p string) string {
	for q := p; q != "."; q = path.Dir(q) {
		if sel.set[q] {
			return q
		}
	}
	return ""
}

// plan reads the index once for a selection.
func (d Disk) plan(serverID, name string, paths []string) (*selection, error) {
	clean, err := cleanSelection(paths)
	if err != nil {
		return nil, err
	}
	sel := &selection{Plan: Plan{Paths: clean, Worlds: []string{}}, set: map[string]bool{}, minFrame: -1}
	for _, p := range clean {
		sel.set[p] = true
	}
	found := map[string]bool{}
	var worlds []string
	sel.sum, err = d.eachEntry(serverID, name, func(e *IndexEntry) error {
		if e.Type == 'f' && path.Base(e.Path) == "level.dat" {
			worlds = append(worlds, path.Dir(e.Path))
		}
		s := sel.selected(e.Path)
		if s == "" {
			return nil
		}
		found[s] = true
		sel.entries++
		if sel.minFrame < 0 || e.Frame < sel.minFrame {
			sel.minFrame = e.Frame
		}
		switch e.Type {
		case 'f':
			sel.Files++
			sel.Bytes += e.Size
		case 'd':
			sel.Dirs++
		case 'l':
			sel.Symlinks++
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var missing []string
	for _, p := range clean {
		if !found[p] {
			missing = append(missing, p)
		}
	}
	if len(missing) > 0 {
		if len(missing) > 5 {
			missing = append(missing[:5], "…")
		}
		return nil, fmt.Errorf("%s: %w", strings.Join(missing, ", "), ErrNotInBackup)
	}
	for _, p := range clean {
		for _, w := range worlds {
			if w == "." || w == p || strings.HasPrefix(w, p+"/") || strings.HasPrefix(p, w+"/") {
				sel.Worlds = append(sel.Worlds, p)
				break
			}
		}
	}
	return sel, nil
}

// ---- reading the archive ----

// openAt opens the source's archive at byte off: a seek in the file on this
// disk, or a range request to S3.
func (d Disk) openAt(ctx context.Context, serverID string, src Source, off int64) (io.ReadCloser, error) {
	if src.File != "" {
		r, _, err := d.BackupOpen(ctx, serverID, src.File)
		if err == nil {
			if f, ok := r.(*os.File); ok {
				if _, err := f.Seek(off, io.SeekStart); err != nil {
					f.Close()
					return nil, err
				}
				return f, nil
			}
			r.Close()
			return nil, errors.New("the backup file cannot be read at an offset")
		}
		if !errors.Is(err, ErrMissing) || src.S3 == nil {
			return nil, err
		}
	}
	if src.S3 == nil {
		return nil, errors.New("the backup has no file")
	}
	c, err := s3.New(src.S3.Config)
	if err != nil {
		return nil, fmt.Errorf("the backup is in S3, but the S3 settings are incomplete: %w", err)
	}
	return c.GetRange(ctx, src.S3.Key, off)
}

// BackupReadTo writes one file of the backup to w. It refuses files larger
// than limit (limit <= 0: no limit), folders and links.
func (d Disk) BackupReadTo(ctx context.Context, serverID string, src Source, p string, limit int64, w io.Writer) error {
	c, err := cleanUser(p)
	if err != nil {
		return err
	}
	var hit *IndexEntry
	if _, err := d.eachEntry(serverID, src.Name(), func(e *IndexEntry) error {
		if e.Path == c {
			cp := *e
			hit = &cp
			return errStop
		}
		return nil
	}); err != nil {
		return err
	}
	switch {
	case hit == nil:
		return fmt.Errorf("%s: %w", c, ErrNotInBackup)
	case hit.Type != 'f':
		return fmt.Errorf("%s is not a file", c)
	case limit > 0 && hit.Size > limit:
		return fmt.Errorf("%w: %s is %s, at most %s can be opened here; download it instead", ErrTooLarge, c, HumanBytes(hit.Size), HumanBytes(limit))
	}
	r, err := d.openAt(ctx, serverID, src, hit.Frame)
	if err != nil {
		return err
	}
	defer r.Close()
	zr, err := zstd.NewReader(&ctxReader{ctx: ctx, r: r}, zstd.WithDecoderMaxWindow(maxWindow), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer zr.Close()
	if _, err := io.CopyN(io.Discard, zr, hit.Offset); err != nil {
		return fmt.Errorf("read the backup: %w", err)
	}
	if _, err := io.CopyN(w, zr, hit.Size); err != nil {
		return fmt.Errorf("read the backup: %w", err)
	}
	return nil
}

// ErrTooLarge: a file is too large to be read for a preview.
var ErrTooLarge = errors.New("the file is too large")

// eachSelected reads the archive from the selection's first frame and calls
// fn for every entry inside it (names checked like Extract checks them),
// until all of them were seen.
func (d Disk) eachSelected(ctx context.Context, serverID string, src Source, sel *selection, fn func(hdr *tar.Header, name string, r io.Reader) error) error {
	if sel.entries == 0 {
		return nil
	}
	r, err := d.openAt(ctx, serverID, src, max(sel.minFrame, 0))
	if err != nil {
		return err
	}
	defer r.Close()
	zr, err := zstd.NewReader(&ctxReader{ctx: ctx, r: r}, zstd.WithDecoderMaxWindow(maxWindow), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return err
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	seen := 0
	for seen < sel.entries {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read the backup: %w", err)
		}
		if hdr.Name == DatabaseEntry {
			continue
		}
		name, err := cleanName(hdr.Name)
		if err != nil {
			return err
		}
		if sel.selected(name) == "" {
			continue
		}
		// the same entries the index lists (buildIndex)
		switch hdr.Typeflag {
		case tar.TypeDir, tar.TypeReg:
		case tar.TypeSymlink:
			if !linkInside(name, hdr.Linkname) {
				return fmt.Errorf("%w: the symlink %q points outside the server folder", ErrUnsafeArchive, name)
			}
			if !linkPlain(hdr.Linkname) {
				continue
			}
		default:
			continue
		}
		seen++
		if err := fn(hdr, name, tr); err != nil {
			return err
		}
	}
	if seen < sel.entries {
		return errors.New("the backup file is damaged: some of the chosen files are missing from it")
	}
	return nil
}

// BackupZipTo writes the selected paths of the backup to w as a zip, each
// below its own name (a folder's contents below the folder's name).
// Symlinks are left out.
func (d Disk) BackupZipTo(ctx context.Context, serverID string, src Source, paths []string, w io.Writer) error {
	sel, err := d.plan(serverID, src.Name(), paths)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(w)
	m := progress.FromContext(ctx, "Packing", progress.Bytes, sel.Bytes)
	err = d.eachSelected(ctx, serverID, src, sel, func(hdr *tar.Header, name string, r io.Reader) error {
		base := path.Dir(sel.selected(name))
		rel := name
		if base != "." {
			rel = strings.TrimPrefix(name, base+"/")
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			_, err := zw.CreateHeader(&zip.FileHeader{Name: rel + "/", Modified: hdr.ModTime})
			return err
		case tar.TypeReg:
			h := &zip.FileHeader{Name: rel, Method: zip.Deflate, Modified: hdr.ModTime}
			h.SetMode(fs.FileMode(hdr.Mode).Perm())
			fw, err := zw.CreateHeader(h)
			if err != nil {
				return err
			}
			if m.Active() {
				r = m.Reader(r)
			}
			_, err = io.CopyN(fw, r, hdr.Size)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	m.Finish()
	return zw.Close()
}

// ---- restoring paths ----

// RestorePathsRequest restores some files and folders of a backup into the
// server's folder.
type RestorePathsRequest struct {
	Source Source   `json:"source"`
	Paths  []string `json:"paths"`
	// Into is the folder below the server folder the paths are restored
	// into, keeping their own paths below it (restored/<date>/...); "" puts
	// them back where they were, replacing what is there.
	Into string `json:"into,omitempty"`
	// MaxBytes bounds what may be written (the space left in the server's
	// disk quota); 0 = no bound.
	MaxBytes int64 `json:"max_bytes,omitempty"`
	// Stopped: the server must be stopped (a world is replaced in place).
	// The node runtime checks it and holds the server; Disk ignores it.
	Stopped bool `json:"stopped,omitempty"`
}

type RestorePathsResult struct {
	Paths    []string `json:"paths"`
	Files    int      `json:"files"`
	Dirs     int      `json:"dirs"`
	Symlinks int      `json:"symlinks"`
	Bytes    int64    `json:"bytes"`
	// Replaced counts the paths that existed and were replaced.
	Replaced int      `json:"replaced"`
	Warnings []string `json:"warnings"`
}

// stagePrefix names the folders a restore of paths unpacks into, below the
// server's MetaDir: inside the server folder (so the final move is a rename
// through os.Root that cannot leave it), hidden from the file manager, SFTP
// and backups. Recover removes leftovers.
const stagePrefix = "restore-"

// BackupRestorePaths unpacks the selected paths of the backup into a hidden
// folder inside the server folder, and only when all of them are there and
// checked moves each one into place (the old one aside first, removed at
// the end). If anything fails before the moves, the server's files are
// untouched; a failure during the moves (rare: renames on one disk) leaves
// the paths moved so far restored and the rest as they were. Every write
// goes through os.Root. The bytes unpacked go to the context's reporter.
func (d Disk) BackupRestorePaths(ctx context.Context, serverID string, req RestorePathsRequest) (RestorePathsResult, error) {
	res := RestorePathsResult{Warnings: []string{}}
	if !validName(serverID) {
		return res, fmt.Errorf("invalid server id %q", serverID)
	}
	into := ""
	if req.Into != "" {
		c, err := cleanUser(req.Into)
		if err != nil {
			return res, err
		}
		into = c
	}
	sel, err := d.plan(serverID, req.Source.Name(), req.Paths)
	if err != nil {
		return res, err
	}
	res.Paths = sel.Paths
	if req.MaxBytes > 0 && sel.Bytes > req.MaxBytes {
		return res, fmt.Errorf("the chosen files need %s, but only %s are left in the server's disk quota", HumanBytes(sel.Bytes), HumanBytes(req.MaxBytes))
	}
	dir := d.ServerDir(serverID)
	if free, err := FreeSpace(filepath.Dir(dir)); err == nil {
		if err := CheckSpace("the restore", "this node", sel.Bytes, free, "the chosen files hold "+HumanBytes(sel.Bytes)); err != nil {
			return res, err
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return res, errors.New("the server has no files yet; install it first")
		}
		return res, err
	}
	defer root.Close()

	var rnd [6]byte
	_, _ = rand.Read(rnd[:])
	stage := MetaDir + "/" + stagePrefix + hex.EncodeToString(rnd[:])
	trash := stage + "-old"
	if err := root.MkdirAll(MetaDir, 0o700); err != nil {
		return res, err
	}
	if err := root.Mkdir(stage, 0o700); err != nil {
		return res, err
	}
	defer func() {
		_ = root.RemoveAll(trash)
		_ = root.RemoveAll(stage)
	}()
	sub, err := root.OpenRoot(stage)
	if err != nil {
		return res, err
	}
	defer sub.Close()

	label := "Restoring files"
	m := progress.FromContext(ctx, label, progress.Bytes, sel.Bytes)
	m.Flush()
	x := newExtractor(sub)
	err = d.eachSelected(ctx, serverID, req.Source, sel, func(hdr *tar.Header, name string, r io.Reader) error {
		if m.Active() && hdr.Typeflag == tar.TypeReg {
			r = m.Reader(r)
		}
		return x.entry(hdr, name, r)
	})
	if err == nil {
		err = x.finish()
	}
	if err != nil {
		return res, fmt.Errorf("extract: %w", err)
	}
	m.Finish()
	res.Files, res.Dirs, res.Symlinks, res.Bytes = x.st.Files, x.st.Dirs, x.st.Symlinks, x.st.Bytes
	res.Warnings = append(res.Warnings, x.st.Warnings...)
	if err := matchOwnerRoot(root, stage, dir); err != nil {
		return res, fmt.Errorf("set the owner of the restored files: %w", err)
	}

	// move each path into place, the old one aside first
	for i, p := range sel.Paths {
		staged := stage + "/" + p
		if _, err := root.Lstat(staged); err != nil {
			res.Warnings = append(res.Warnings, p+": nothing to restore (left out of the backup)")
			continue
		}
		target := p
		if into != "" {
			target = into + "/" + p
		}
		if parent := path.Dir(target); parent != "." {
			if err := root.MkdirAll(parent, 0o750); err != nil {
				return res, fmt.Errorf("restore %s: %w", p, err)
			}
		}
		old := ""
		if _, err := root.Lstat(target); err == nil {
			if err := root.MkdirAll(trash, 0o700); err != nil {
				return res, err
			}
			old = trash + "/" + strconv.Itoa(i)
			if err := root.Rename(target, old); err != nil {
				return res, fmt.Errorf("move %s aside: %w", target, err)
			}
		}
		if err := root.Rename(staged, target); err != nil {
			if old != "" {
				_ = root.Rename(old, target)
			}
			return res, fmt.Errorf("move %s in place: %w", target, err)
		}
		if old != "" {
			res.Replaced++
		}
	}
	return res, nil
}

// recoverStages removes restore folders a crash left in the server folders
// below parent.
func recoverStages(parent string) {
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		root, err := os.OpenRoot(filepath.Join(parent, e.Name()))
		if err != nil {
			continue
		}
		if f, err := root.Open(MetaDir); err == nil {
			names, _ := f.Readdirnames(-1)
			f.Close()
			for _, n := range names {
				if strings.HasPrefix(n, stagePrefix) {
					_ = root.RemoveAll(MetaDir + "/" + n)
				}
			}
		}
		root.Close()
	}
}

// ctxReader stops a long read when ctx is cancelled.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
