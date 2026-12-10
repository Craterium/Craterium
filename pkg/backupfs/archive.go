// Package backupfs is the node side of backups: the tar.zst archive format,
// the safe extractor, the ignore list, and Disk, a node's folder of backup
// archives. The panel runs it in-process for its local node; the node agent
// runs the same code for servers on remote nodes. Deciding when to back up,
// pausing saves, retention and records stay in the panel (internal/backup).
package backupfs

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/Craterium/Craterium/pkg/progress"
)

// MetaDir is Craterium's own folder in a server (console log, pidfile, FIFO).
// It is never archived and never restored.
const MetaDir = ".craterium"

// DatabaseEntry is where an archive keeps the logical dump of the server's
// database (pkg/serverdb), if it has one. It sits below MetaDir so no server
// file can be confused with it: Write never archives MetaDir, and Extract
// hands this one entry to its caller instead of writing it into the folder.
// Extractors from before databases refuse it (as they refuse all of MetaDir).
const DatabaseEntry = MetaDir + "/database.sql"

// maxWindow bounds the decoder's memory for an archive that claims a huge window.
const maxWindow = 128 << 20

// Stats describe an archive that was written or extracted.
type Stats struct {
	Files    int
	Dirs     int
	Symlinks int
	Bytes    int64 // uncompressed file contents
	Warnings []string
}

func (s *Stats) warn(format string, a ...any) {
	// a broken world can produce thousands; keep the list readable
	const maxWarnings = 50
	switch {
	case len(s.Warnings) < maxWarnings:
		s.Warnings = append(s.Warnings, fmt.Sprintf(format, a...))
	case len(s.Warnings) == maxWarnings:
		s.Warnings = append(s.Warnings, "more warnings were left out")
	}
}

// encoderConcurrency leaves CPU for the game server that keeps running.
func encoderConcurrency() int { return max(1, min(4, runtime.NumCPU()/2)) }

// Write archives the folder dir as tar.zst to out, streaming: memory use does not
// depend on the size of the server. The .craterium folder and ignored paths are
// left out. Modes and modification times are kept. Symlinks are stored as links,
// never followed; links that point outside the folder are left out with a warning.
// Files are opened through os.Root, so a symlink swapped in while the archive is
// written cannot make it read anything outside the folder either.
func Write(dir string, ig *Ignore, out io.Writer) (Stats, error) {
	return WriteWithDatabase(dir, ig, out, "")
}

// WriteWithDatabase is Write that also stores the file dump (a database dump,
// read from the node's disk, never from the server folder) as DatabaseEntry.
// dump "" adds nothing.
func WriteWithDatabase(dir string, ig *Ignore, out io.Writer, dump string) (Stats, error) {
	return WriteProgress(dir, ig, out, dump, nil)
}

// WriteProgress is WriteWithDatabase that counts the bytes of the files it
// reads on m (nil: no counting).
func WriteProgress(dir string, ig *Ignore, out io.Writer, dump string, m *progress.Meter) (Stats, error) {
	return writeArchive(dir, ig, out, dump, m, nil)
}

// WriteIndexed is WriteProgress that also writes the archive's index to idx
// (see index.go) and starts a new zstd frame every frameSize bytes, at an
// entry boundary, so single files can be read without decompressing the
// archive from the start. The result is still one valid tar.zst stream.
func WriteIndexed(dir string, ig *Ignore, out io.Writer, dump string, m *progress.Meter, idx io.Writer) (Stats, error) {
	iw, err := newIndexWriter(idx)
	if err != nil {
		return Stats{}, err
	}
	st, err := writeArchive(dir, ig, out, dump, m, iw)
	if err != nil {
		return st, err
	}
	return st, iw.close()
}

// frameSize is how much (uncompressed) goes into one zstd frame of an
// indexed archive: reading one file decompresses at most about this much
// before it. Small enough for a quick preview, large enough that the
// compression ratio does not suffer (the default window is smaller).
var frameSize int64 = 16 << 20

// archiveWriter writes tar entries into zstd frames, counting where each
// entry's data starts for the index.
type archiveWriter struct {
	out   *countWriter // compressed bytes written so far
	zw    *zstd.Encoder
	plain *countWriter // uncompressed bytes in the current frame
	tw    *tar.Writer
	frame int64 // offset of the current frame in the archive
	idx   *indexWriter
}

func writeArchive(dir string, ig *Ignore, out io.Writer, dump string, m *progress.Meter, idx *indexWriter) (Stats, error) {
	var st Stats
	root, err := os.OpenRoot(dir)
	if err != nil {
		return st, err
	}
	defer root.Close()
	aw := &archiveWriter{out: &countWriter{w: out}, plain: &countWriter{}, idx: idx}
	aw.zw, err = zstd.NewWriter(aw.out, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(encoderConcurrency()))
	if err != nil {
		return st, err
	}
	aw.plain.w = aw.zw
	aw.tw = tar.NewWriter(aw.plain)
	walkErr := fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if rel == "." {
			return err
		}
		if err != nil {
			// a folder that vanished or cannot be read: keep going without it
			st.warn("%s: %v", rel, unwrapPath(err))
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if rel == MetaDir || ig.Match(rel, d.IsDir()) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		return addEntry(root, aw, rel, d, &st, m)
	})
	if walkErr != nil {
		aw.zw.Close()
		return st, walkErr
	}
	if dump != "" {
		if err := addDump(aw, dump); err != nil {
			aw.zw.Close()
			return st, fmt.Errorf("adding the database dump: %w", err)
		}
	}
	if err := aw.tw.Close(); err != nil {
		aw.zw.Close()
		return st, err
	}
	if err := aw.zw.Close(); err != nil {
		return st, err
	}
	if idx != nil {
		idx.size = aw.out.n
	}
	return st, nil
}

// header writes hdr, first closing the current zstd frame when it is full
// (indexed archives only), and records the entry in the index.
func (aw *archiveWriter) header(hdr *tar.Header) error {
	if aw.idx != nil && aw.plain.n >= frameSize {
		// the previous file's padding first: the new frame starts at a header
		if err := aw.tw.Flush(); err != nil {
			return err
		}
		if err := aw.zw.Close(); err != nil {
			return err
		}
		aw.zw.Reset(aw.out)
		aw.frame, aw.plain.n = aw.out.n, 0
	}
	if err := aw.tw.WriteHeader(hdr); err != nil {
		return err
	}
	if aw.idx != nil && hdr.Name != DatabaseEntry {
		return aw.idx.add(entryOf(hdr, strings.TrimSuffix(hdr.Name, "/"), aw.frame, aw.plain.n))
	}
	return nil
}

func addEntry(root *os.Root, aw *archiveWriter, rel string, d fs.DirEntry, st *Stats, m *progress.Meter) error {
	fi, err := d.Info()
	if err != nil {
		st.warn("%s: %v", rel, unwrapPath(err))
		return nil
	}
	hdr := &tar.Header{
		Name:    rel,
		Mode:    int64(fi.Mode().Perm()),
		ModTime: fi.ModTime(),
		Format:  tar.FormatPAX,
	}
	switch {
	case fi.IsDir():
		hdr.Typeflag, hdr.Name = tar.TypeDir, rel+"/"
		st.Dirs++
		return aw.header(hdr)
	case fi.Mode()&fs.ModeSymlink != 0:
		target, err := root.Readlink(rel)
		if err != nil {
			st.warn("%s: %v", rel, unwrapPath(err))
			return nil
		}
		if !linkInside(rel, target) {
			st.warn("%s: left out, the symlink points outside the server folder (%s)", rel, target)
			return nil
		}
		if !linkPlain(target) {
			st.warn("%s: left out, the symlink's target goes back up after going down (%s), so it could leave the server folder through another link", rel, target)
			return nil
		}
		hdr.Typeflag, hdr.Linkname = tar.TypeSymlink, target
		st.Symlinks++
		return aw.header(hdr)
	case fi.Mode().IsRegular():
		return addFile(root, aw, rel, hdr, st, m)
	default:
		st.warn("%s: left out, not a regular file (%s)", rel, fi.Mode().Type())
		return nil
	}
}

func addFile(root *os.Root, aw *archiveWriter, rel string, hdr *tar.Header, st *Stats, m *progress.Meter) error {
	f, err := root.Open(rel)
	if err != nil {
		// deleted since the listing (logs, temp files) or unreadable
		st.warn("%s: %v", rel, unwrapPath(err))
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		st.warn("%s: changed while the backup ran, left out", rel)
		return nil
	}
	hdr.Typeflag = tar.TypeReg
	hdr.Size = fi.Size()
	hdr.ModTime = fi.ModTime()
	if err := aw.header(hdr); err != nil {
		return err
	}
	tw := aw.tw
	var src io.Reader = f
	if m.Active() {
		src = m.Reader(f)
	}
	n, err := io.CopyN(tw, src, hdr.Size)
	if err != nil && !errors.Is(err, io.EOF) {
		var pe *fs.PathError
		if !errors.As(err, &pe) {
			return err // the archive itself failed
		}
	}
	if n < hdr.Size {
		// the file shrank while it was read: pad, so the archive stays valid
		st.warn("%s: changed while the backup ran, the copy may be incomplete", rel)
		if _, err := io.CopyN(tw, zeros{}, hdr.Size-n); err != nil {
			return err
		}
	}
	st.Files++
	st.Bytes += hdr.Size
	return nil
}

func addDump(aw *archiveWriter, p string) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	hdr := &tar.Header{Name: DatabaseEntry, Typeflag: tar.TypeReg, Mode: 0o600, Size: fi.Size(), ModTime: fi.ModTime(), Format: tar.FormatPAX}
	if err := aw.header(hdr); err != nil {
		return err
	}
	_, err = io.CopyN(aw.tw, f, fi.Size())
	return err
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

func unwrapPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// linkInside reports whether a symlink at name (slash separated, relative to the
// server folder) with this target stays inside the folder, judged by the path
// alone. Extract additionally refuses links below other links, so the path is
// also where the link really ends up.
func linkInside(name, target string) bool {
	if target == "" || path.IsAbs(target) || strings.ContainsAny(target, "\\\x00") || (runtime.GOOS == "windows" && strings.Contains(target, ":")) {
		return false
	}
	j := path.Join(path.Dir(name), target)
	if j == ".." || strings.HasPrefix(j, "../") {
		return false
	}
	first, _, _ := strings.Cut(j, "/")
	return first != MetaDir
}

// linkPlain reports whether a symlink target only goes up ("..") before it
// goes down. linkInside judges the path alone, so "a/b/.." counts as "a";
// but if a/b is itself a link (say to ".."), the real target is outside the
// folder. A target whose ".." all come first starts from the link's own
// folder, which Extract makes sure is a real folder (nothing lies below a
// link), and every link it then passes through is checked the same way.
func linkPlain(target string) bool {
	down := false
	for seg := range strings.SplitSeq(target, "/") {
		switch seg {
		case "", ".":
		case "..":
			if down {
				return false
			}
		default:
			down = true
		}
	}
	return true
}

// ErrUnsafeArchive is returned for archives with entries that would land outside
// the target folder or in .craterium.
var ErrUnsafeArchive = errors.New("the backup contains unsafe paths")

// cleanName validates a tar entry name and returns it without a trailing slash.
func cleanName(name string) (string, error) {
	n := strings.TrimSuffix(name, "/")
	bad := func() (string, error) { return "", fmt.Errorf("%w: %q", ErrUnsafeArchive, name) }
	if n == "" || strings.HasPrefix(n, "/") || strings.ContainsAny(n, "\\\x00") || (runtime.GOOS == "windows" && strings.Contains(n, ":")) {
		return bad()
	}
	for seg := range strings.SplitSeq(n, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return bad()
		}
	}
	if first, _, _ := strings.Cut(n, "/"); first == MetaDir {
		return bad()
	}
	return n, nil
}

type pendingLink struct{ name, target string }

type pendingDir struct {
	name  string
	mode  fs.FileMode
	mtime time.Time
}

// Extract unpacks a tar.zst stream into dest, which must be an empty folder.
// Every write goes through os.Root. Entries with absolute paths, ".." or a
// .craterium prefix make it fail with ErrUnsafeArchive; symlinks must point
// inside dest and are created last, and no entry may lie below a symlink, so a
// link cannot redirect a later entry. Symlinks whose target goes up after
// going down ("a/b/..") are skipped: through another link they could still
// lead outside. Hard links and devices are skipped.
func Extract(r io.Reader, dest string) (Stats, error) {
	return ExtractWithDatabase(r, dest, nil)
}

// ExtractWithDatabase is Extract that passes the DatabaseEntry, if the archive
// has one, to dump instead of refusing it. A nil dump refuses it like Extract.
func ExtractWithDatabase(r io.Reader, dest string, dump func(io.Reader) error) (Stats, error) {
	root, err := os.OpenRoot(dest)
	if err != nil {
		return Stats{}, err
	}
	defer root.Close()
	zr, err := zstd.NewReader(r, zstd.WithDecoderMaxWindow(maxWindow), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return Stats{}, err
	}
	defer zr.Close()
	tr := tar.NewReader(zr)

	x := newExtractor(root)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return x.st, fmt.Errorf("read the backup: %w", err)
		}
		if dump != nil && hdr.Name == DatabaseEntry && hdr.Typeflag == tar.TypeReg {
			if err := dump(io.LimitReader(tr, hdr.Size)); err != nil {
				return x.st, err
			}
			dump = nil // only one
			continue
		}
		name, err := cleanName(hdr.Name)
		if err != nil {
			return x.st, err
		}
		if err := x.entry(hdr, name, tr); err != nil {
			return x.st, err
		}
	}
	err = x.finish()
	return x.st, err
}

// extractor writes tar entries below a root: files and folders at once,
// symlinks last, and nothing below a symlink (see Extract).
type extractor struct {
	root    *os.Root
	st      Stats
	links   []pendingLink
	dirs    []pendingDir
	linkSet map[string]bool
	seen    map[string]bool
}

func newExtractor(root *os.Root) *extractor {
	return &extractor{root: root, linkSet: map[string]bool{}, seen: map[string]bool{}}
}

// entry writes one entry; name is hdr.Name checked by cleanName.
func (x *extractor) entry(hdr *tar.Header, name string, r io.Reader) error {
	if x.seen[name] && hdr.Typeflag != tar.TypeDir {
		return fmt.Errorf("%w: %q appears twice", ErrUnsafeArchive, name)
	}
	x.seen[name] = true
	mode := fs.FileMode(hdr.Mode).Perm()
	switch hdr.Typeflag {
	case tar.TypeDir:
		if err := x.root.MkdirAll(name, 0o750); err != nil {
			return err
		}
		x.dirs = append(x.dirs, pendingDir{name, mode, hdr.ModTime})
		x.st.Dirs++
	case tar.TypeReg:
		if err := extractFile(x.root, name, r, hdr.Size, mode, hdr.ModTime); err != nil {
			return err
		}
		x.st.Files++
		x.st.Bytes += hdr.Size
	case tar.TypeSymlink:
		if !linkInside(name, hdr.Linkname) {
			return fmt.Errorf("%w: the symlink %q points outside the server folder", ErrUnsafeArchive, name)
		}
		if !linkPlain(hdr.Linkname) {
			// could resolve outside through another link; Write leaves
			// such links out, older backups may still have them
			x.st.warn("%s: skipped, the symlink's target goes back up after going down (%s)", name, hdr.Linkname)
			return nil
		}
		x.links = append(x.links, pendingLink{name, hdr.Linkname})
		x.linkSet[name] = true
	default:
		x.st.warn("%s: skipped, unsupported entry type %q", name, hdr.Typeflag)
	}
	return nil
}

// finish checks that nothing lies below a symlink, creates the symlinks and
// sets the folders' modes and times.
func (x *extractor) finish() error {
	// nothing may sit below a symlink: it would have been written through the
	// link's target, not where the archive says
	for name := range x.seen {
		for p := path.Dir(name); p != "."; p = path.Dir(p) {
			if x.linkSet[p] {
				return fmt.Errorf("%w: %q lies below the symlink %q", ErrUnsafeArchive, name, p)
			}
		}
	}
	for _, l := range x.links {
		if err := x.root.MkdirAll(path.Dir(l.name), 0o750); err != nil {
			return err
		}
		if err := x.root.Symlink(l.target, l.name); err != nil {
			return err
		}
		x.st.Symlinks++
	}
	// deepest first: setting a folder's time after its contents keeps it
	sort.Slice(x.dirs, func(a, b int) bool { return x.dirs[a].name > x.dirs[b].name })
	for _, d := range x.dirs {
		_ = x.root.Chmod(d.name, d.mode|0o700) // the owner must keep access to restore into it
		_ = x.root.Chtimes(d.name, d.mtime, d.mtime)
	}
	return nil
}

func extractFile(root *os.Root, name string, r io.Reader, size int64, mode fs.FileMode, mtime time.Time) error {
	if dir := path.Dir(name); dir != "." {
		if err := root.MkdirAll(dir, 0o750); err != nil {
			return err
		}
	}
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(f, r, size); err != nil {
		f.Close()
		return fmt.Errorf("read the backup: %w", err)
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Chmod(name, mode); err != nil {
		return err
	}
	return root.Chtimes(name, mtime, mtime)
}
