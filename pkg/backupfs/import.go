package backupfs

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/Craterium/Craterium/pkg/progress"
)

// Uploaded backups: an archive a user uploads (a Craterium backup, or a zip
// or tarball of a server folder from another host) is checked by ScanImport
// and rewritten by ImportPlan.Write into the backup format (tar.zst), with
// clean names, so a restore of it goes through Extract like any other backup.
// Nothing is ever unpacked to disk on the way.

// ImportLimits bound what an uploaded archive may hold; the sizes in its
// headers are checked before anything is written, and again while writing.
type ImportLimits struct {
	MaxBytes   int64 // all files together, unpacked
	MaxEntries int   // files, folders and links
}

// DefaultImportLimits fit a large modded server with a big world (the same
// as zip imports of servers).
var DefaultImportLimits = ImportLimits{MaxBytes: 64 << 30, MaxEntries: 1_000_000}

// ErrImport is wrapped by every refusal of an uploaded archive; the message
// after it is meant for the person who uploaded it.
var ErrImport = errors.New("the archive was refused")

func refuse(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrImport, fmt.Sprintf(format, a...))
}

// Archive formats ScanImport accepts.
const (
	FormatTarZst = "tar.zst"
	FormatTarGz  = "tar.gz"
	FormatTar    = "tar"
	FormatZip    = "zip"
)

// maxLinkTarget bounds a symlink target stored as a zip entry's contents.
const maxLinkTarget = 4096

// detectFormat looks at the first bytes of an archive.
func detectFormat(head []byte) (string, error) {
	switch {
	case bytes.HasPrefix(head, []byte("PK\x03\x04")), bytes.HasPrefix(head, []byte("PK\x05\x06")):
		return FormatZip, nil
	case bytes.HasPrefix(head, []byte{0x28, 0xb5, 0x2f, 0xfd}):
		return FormatTarZst, nil
	case bytes.HasPrefix(head, []byte{0x1f, 0x8b}):
		return FormatTarGz, nil
	case len(head) >= 262 && bytes.Equal(head[257:262], []byte("ustar")):
		return FormatTar, nil
	case bytes.HasPrefix(head, []byte{0xfd, '7', 'z', 'X', 'Z', 0}), bytes.HasPrefix(head, []byte("BZh")),
		bytes.HasPrefix(head, []byte("7z\xbc\xaf\x27\x1c")), bytes.HasPrefix(head, []byte("Rar!")):
		return "", refuse("this compression is not supported; use .zip, .tar.gz, .tar.zst or .tar")
	}
	return "", refuse("not a backup archive; use .zip, .tar.gz, .tar.zst or .tar")
}

// Entry kinds.
const (
	kindDir = iota
	kindFile
	kindLink
	kindHardLink
	kindOther
)

// importEntry is one entry of an uploaded archive, in either format.
type importEntry struct {
	name  string // as in the archive
	kind  int
	size  int64
	mode  fs.FileMode
	mtime time.Time
	link  string                        // symlink or hard link target
	open  func() (io.ReadCloser, error) // file contents (and a zip symlink's target)
}

// eachEntry calls fn for every entry of the archive, in order.
func eachEntry(src io.ReaderAt, size int64, format string, lim ImportLimits, fn func(*importEntry) error) error {
	if format == FormatZip {
		return eachZipEntry(src, size, lim, fn)
	}
	var r io.Reader = io.NewSectionReader(src, 0, size)
	switch format {
	case FormatTarZst:
		zr, err := zstd.NewReader(r, zstd.WithDecoderMaxWindow(maxWindow), zstd.WithDecoderConcurrency(1))
		if err != nil {
			return refuse("not a valid zstd file (%v)", err)
		}
		defer zr.Close()
		r = zr
	case FormatTarGz:
		gr, err := gzip.NewReader(r)
		if err != nil {
			return refuse("not a valid gzip file (%v)", err)
		}
		defer gr.Close()
		r = gr
	}
	tr := tar.NewReader(r)
	first := true
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if first {
				return refuse("the archive is empty")
			}
			return nil
		}
		if err != nil {
			if first {
				return refuse("not a tar archive (%v)", err)
			}
			return refuse("the archive is damaged (%v)", err)
		}
		first = false
		e := &importEntry{name: hdr.Name, size: hdr.Size, mode: fs.FileMode(hdr.Mode).Perm(), mtime: hdr.ModTime, link: hdr.Linkname,
			open: func() (io.ReadCloser, error) { return io.NopCloser(tr), nil }}
		switch hdr.Typeflag {
		case tar.TypeDir:
			e.kind = kindDir
		case tar.TypeReg:
			e.kind = kindFile
		case tar.TypeSymlink:
			e.kind = kindLink
		case tar.TypeLink:
			e.kind = kindHardLink
		default:
			e.kind = kindOther
		}
		if e.kind != kindFile {
			e.size = 0
		}
		if err := fn(e); err != nil {
			return err
		}
	}
}

// zipEntryCount reads the number of entries from a zip's end of central
// directory (zip64 included), so a zip with millions of tiny entries is
// refused before archive/zip reads them all into memory. ok is false when
// the record is not found; zip.NewReader then decides.
func zipEntryCount(src io.ReaderAt, size int64) (n uint64, ok bool) {
	const eocdLen, maxComment = 22, 65535
	tail := min(size, eocdLen+maxComment)
	buf := make([]byte, tail)
	if _, err := src.ReadAt(buf, size-tail); err != nil && !errors.Is(err, io.EOF) {
		return 0, false
	}
	i := bytes.LastIndex(buf, []byte("PK\x05\x06"))
	if i < 0 || len(buf)-i < eocdLen {
		return 0, false
	}
	le := func(b []byte) uint64 {
		var v uint64
		for k := len(b) - 1; k >= 0; k-- {
			v = v<<8 | uint64(b[k])
		}
		return v
	}
	n = le(buf[i+10 : i+12])
	if n != 0xffff {
		return n, true
	}
	// zip64: the locator sits right before the record and points at the zip64 record
	loc := size - tail + int64(i) - 20
	if loc < 0 {
		return 0, false
	}
	l := make([]byte, 20)
	if _, err := src.ReadAt(l, loc); err != nil || !bytes.HasPrefix(l, []byte("PK\x06\x07")) {
		return 0, false
	}
	off := le(l[8:16])
	if size < 56 || off > uint64(size-56) {
		return 0, false
	}
	r := make([]byte, 56)
	if _, err := src.ReadAt(r, int64(off)); err != nil || !bytes.HasPrefix(r, []byte("PK\x06\x06")) {
		return 0, false
	}
	return le(r[32:40]), true
}

func eachZipEntry(src io.ReaderAt, size int64, lim ImportLimits, fn func(*importEntry) error) error {
	if n, ok := zipEntryCount(src, size); ok && n > uint64(lim.MaxEntries) {
		return refuse("it has more than %d entries", lim.MaxEntries)
	}
	z, err := zip.NewReader(src, size)
	if err != nil {
		return refuse("not a valid zip file (%v)", err)
	}
	if len(z.File) == 0 {
		return refuse("the archive is empty")
	}
	for _, f := range z.File {
		m := f.Mode()
		e := &importEntry{name: f.Name, mode: m.Perm(), mtime: f.Modified, open: f.Open}
		switch {
		case m.IsDir() || strings.HasSuffix(f.Name, "/"):
			e.kind = kindDir
		case m&fs.ModeSymlink != 0:
			e.kind = kindLink
			target, err := zipLinkTarget(f)
			if err != nil {
				return err
			}
			e.link = target
		case m.IsRegular():
			e.kind = kindFile
			if f.UncompressedSize64 > 1<<62 {
				return refuse("%s: impossible size", f.Name)
			}
			e.size = int64(f.UncompressedSize64)
		default:
			e.kind = kindOther
		}
		if err := fn(e); err != nil {
			return err
		}
	}
	return nil
}

// zipLinkTarget reads a zip symlink's target, which is stored as its contents.
func zipLinkTarget(f *zip.File) (string, error) {
	if f.UncompressedSize64 > maxLinkTarget {
		return "", refuse("%s: the symlink target is too long", f.Name)
	}
	rc, err := f.Open()
	if err != nil {
		return "", refuse("%s: %v", f.Name, err)
	}
	defer rc.Close()
	b, err := io.ReadAll(io.LimitReader(rc, maxLinkTarget+1))
	if err != nil || len(b) > maxLinkTarget {
		return "", refuse("%s: the symlink target cannot be read", f.Name)
	}
	return string(b), nil
}

// importName cleans an entry name: "" means the archive's root folder. Zips
// from Windows may use backslashes; in a tar a backslash is refused (Extract
// refuses it too).
func importName(raw string, isZip bool) (string, error) {
	n := raw
	if strings.ContainsRune(n, 0) {
		return "", refuse("an entry name contains a NUL byte")
	}
	if isZip {
		n = strings.ReplaceAll(n, "\\", "/")
	} else if strings.Contains(n, "\\") {
		return "", refuse("%q has a backslash in its name", raw)
	}
	if strings.HasPrefix(n, "/") || (len(n) > 1 && n[1] == ':') {
		return "", refuse("%q has an absolute path", raw)
	}
	for seg := range strings.SplitSeq(n, "/") {
		if seg == ".." {
			return "", refuse("%q leaves the folder (..)", raw)
		}
	}
	n = path.Clean("/" + n)[1:] // drops "./", "//" and the trailing slash
	return n, nil
}

// serverMarkers are files at the top of a server folder; a single top
// folder holding one of them (or a jar) is a wrapper around the server
// ("myserver/server.properties") and is taken off. pkg/importer uses the
// same files.
var serverMarkers = []string{"server.properties", "velocity.toml", "eula.txt", "bukkit.yml", "fabric-server-launcher.properties", "config.yml"}

// junk reports whether an entry is left out silently: macOS metadata.
func junk(name string) bool {
	first, _, _ := strings.Cut(name, "/")
	return first == "__MACOSX" || path.Base(name) == ".DS_Store"
}

// ImportPlan is an uploaded archive that ScanImport accepted; Write turns it
// into a backup.
type ImportPlan struct {
	Format   string `json:"format"`
	Strip    string `json:"strip,omitempty"` // the wrapper folder taken off every name; "" = none
	Files    int    `json:"files"`
	Dirs     int    `json:"dirs"`
	Symlinks int    `json:"symlinks"`
	Bytes    int64  `json:"bytes"` // files unpacked
	// Database: the archive holds a database dump (a Craterium backup of a
	// server with a database). SkipDatabase leaves it out of Write.
	Database     bool     `json:"database"`
	SkipDatabase bool     `json:"-"`
	Warnings     []string `json:"warnings"`

	src     io.ReaderAt
	size    int64
	lim     ImportLimits
	entries int
	names   []string // per entry: the name in the backup, "" = left out
}

func (p *ImportPlan) warn(format string, a ...any) {
	st := Stats{Warnings: p.Warnings}
	st.warn(format, a...)
	p.Warnings = st.Warnings
}

type scanned struct {
	name string // cleaned, before the wrapper is taken off; "" = left out
	kind int
	size int64
	link string
}

// scanEntries reads every entry of an archive and checks its name, its kind
// and the limits. Entries that are left out (the root, macOS junk, hard
// links, devices) have name ""; skipped counts the ones worth a warning.
// peek, when set, sees each regular file (cleaned name, size, contents)
// while the archive is read.
func scanEntries(src io.ReaderAt, size int64, lim ImportLimits, peek func(name string, size int64, open func() (io.ReadCloser, error)) error) (string, []scanned, map[string]int, error) {
	head := make([]byte, 512)
	n, err := src.ReadAt(head, 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", nil, nil, err
	}
	format, err := detectFormat(head[:n])
	if err != nil {
		return "", nil, nil, err
	}
	isZip := format == FormatZip
	var list []scanned
	var total int64
	skipped := map[string]int{}
	err = eachEntry(src, size, format, lim, func(e *importEntry) error {
		if len(list) >= lim.MaxEntries {
			return refuse("it has more than %d entries", lim.MaxEntries)
		}
		name, err := importName(e.name, isZip)
		if err != nil {
			return err
		}
		s := scanned{name: name, kind: e.kind, size: e.size}
		switch {
		case name == "" || junk(name):
			s.name = ""
		case e.kind == kindFile:
			if e.size < 0 || e.size > lim.MaxBytes-total {
				return refuse("it unpacks to more than %s", HumanBytes(lim.MaxBytes))
			}
			total += e.size
			if peek != nil {
				if err := peek(name, e.size, e.open); err != nil {
					return err
				}
			}
		case e.kind == kindLink:
			s.link = e.link
		case e.kind == kindHardLink:
			// targets are names in the archive: one that leaves it is refused
			if _, err := importName(e.link, false); err != nil {
				return refuse("the hard link %q points outside the archive", e.name)
			}
			skipped["hard links"]++
			s.name = ""
		case e.kind == kindOther:
			skipped["special files (devices, pipes)"]++
			s.name = ""
		}
		list = append(list, s)
		return nil
	})
	if err != nil {
		return "", nil, nil, err
	}
	return format, list, skipped, nil
}

// ScanImport reads an uploaded archive (size bytes of src) and checks it
// without writing anything: the format, every name (no absolute paths, no
// "..", nothing below a symlink, no duplicates), symlinks (none that leave
// the folder), and the limits (so a zip bomb is refused before it is
// unpacked). Hard links, devices and Craterium's own .craterium folder are
// left out with a warning. A single top folder around a server is taken off.
// Refusals wrap ErrImport.
func ScanImport(src io.ReaderAt, size int64, lim ImportLimits) (*ImportPlan, error) {
	format, list, skipped, err := scanEntries(src, size, lim, nil)
	if err != nil {
		return nil, err
	}
	p := &ImportPlan{Format: format, Warnings: []string{}, src: src, size: size, lim: lim}
	p.entries = len(list)
	p.Strip = wrapper(list)

	p.names = make([]string, len(list))
	kinds := map[string]int{}
	meta := 0
	for i, s := range list {
		name := s.name
		if name == "" {
			continue
		}
		if p.Strip != "" {
			if name == p.Strip {
				continue
			}
			name = strings.TrimPrefix(name, p.Strip+"/")
		}
		if first, _, _ := strings.Cut(name, "/"); first == MetaDir {
			if name == DatabaseEntry && s.kind == kindFile && !p.Database {
				p.Database = true
				p.names[i] = name
			} else if s.kind != kindDir {
				meta++
			}
			continue
		}
		if k, ok := kinds[name]; ok {
			if k == kindDir && s.kind == kindDir {
				continue // a folder listed twice
			}
			return nil, refuse("%q is in the archive twice", name)
		}
		if s.kind == kindLink {
			if !linkInside(name, s.link) {
				return nil, refuse("the symlink %q points outside the server folder (%s)", name, s.link)
			}
			if !linkPlain(s.link) {
				p.warn("%s: left out, the symlink's target goes back up after going down (%s)", name, s.link)
				continue
			}
		}
		kinds[name] = s.kind
		p.names[i] = name
		switch s.kind {
		case kindDir:
			p.Dirs++
		case kindFile:
			p.Files++
		case kindLink:
			p.Symlinks++
		}
	}
	// a parent must be a real folder: not a file (the archive is broken),
	// not a symlink (the entry would be written through it)
	for name := range kinds {
		for d := path.Dir(name); d != "."; d = path.Dir(d) {
			switch k, ok := kinds[d]; {
			case !ok, k == kindDir:
				continue
			case k == kindLink:
				return nil, refuse("%q lies below the symlink %q", name, d)
			default:
				return nil, refuse("%q lies below %q, which is a file", name, d)
			}
		}
	}
	if p.Files == 0 {
		return nil, refuse("the archive holds no files")
	}
	for i, s := range list {
		if s.kind == kindFile && p.names[i] != "" && p.names[i] != DatabaseEntry {
			p.Bytes += s.size
		}
	}
	if meta > 0 {
		p.warn("%d of Craterium's own files (.craterium) were left out", meta)
	}
	for what, n := range skipped {
		p.warn("%d %s were left out", n, what)
	}
	if !looksLikeServer(kinds) {
		p.warn("There is no server.properties, velocity.toml or server jar at the top of the archive; check that it holds a server folder before you restore it")
	}
	return p, nil
}

// wrapper returns the single top folder around a server, or "".
func wrapper(list []scanned) string {
	top := ""
	for _, s := range list {
		if s.name == "" {
			continue
		}
		first, _, nested := strings.Cut(s.name, "/")
		switch {
		case top != "" && first != top:
			return ""
		case !nested && s.kind != kindDir:
			return "" // a file at the top
		}
		top = first
	}
	if top == "" || top == MetaDir {
		return ""
	}
	for _, s := range list {
		if s.kind != kindFile {
			continue
		}
		rest, ok := strings.CutPrefix(s.name, top+"/")
		if !ok || strings.Contains(rest, "/") {
			continue
		}
		for _, m := range serverMarkers {
			if rest == m {
				return top
			}
		}
		if strings.HasSuffix(strings.ToLower(rest), ".jar") {
			return top
		}
	}
	return ""
}

func looksLikeServer(kinds map[string]int) bool {
	for name, k := range kinds {
		if k != kindFile || strings.Contains(name, "/") {
			continue
		}
		for _, m := range serverMarkers {
			if name == m {
				return true
			}
		}
		if strings.HasSuffix(strings.ToLower(name), ".jar") {
			return true
		}
	}
	return false
}

// Write converts the scanned archive into a backup archive (tar.zst) on out,
// streaming. It reads the archive again and holds it to what ScanImport saw.
func (p *ImportPlan) Write(out io.Writer) (Stats, error) {
	return p.WriteProgress(out, nil)
}

// WriteProgress is Write that counts the bytes of the files it converts on m
// (nil: no counting); their total is p.Bytes.
func (p *ImportPlan) WriteProgress(out io.Writer, m *progress.Meter) (Stats, error) {
	var st Stats
	zw, err := zstd.NewWriter(out, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(encoderConcurrency()))
	if err != nil {
		return st, err
	}
	tw := tar.NewWriter(zw)
	i := 0
	left := p.lim.MaxBytes
	buf := make([]byte, 1<<20)
	err = eachEntry(p.src, p.size, p.Format, p.lim, func(e *importEntry) error {
		if i >= p.entries {
			return errors.New("the archive changed while it was converted")
		}
		name := p.names[i]
		i++
		if name == "" || (name == DatabaseEntry && p.SkipDatabase) {
			return nil
		}
		hdr := &tar.Header{Name: name, ModTime: e.mtime, Format: tar.FormatPAX}
		switch e.kind {
		case kindDir:
			hdr.Typeflag, hdr.Name, hdr.Mode = tar.TypeDir, name+"/", int64(e.mode|0o700)
			st.Dirs++
			return tw.WriteHeader(hdr)
		case kindLink:
			hdr.Typeflag, hdr.Linkname, hdr.Mode = tar.TypeSymlink, e.link, 0o777
			st.Symlinks++
			return tw.WriteHeader(hdr)
		case kindFile:
		default:
			return errors.New("the archive changed while it was converted")
		}
		if e.size > left {
			return refuse("it unpacks to more than %s", HumanBytes(p.lim.MaxBytes))
		}
		left -= e.size
		mode := e.mode | 0o600 // the server must be able to read and replace its files
		if name == DatabaseEntry {
			mode = 0o600
		}
		hdr.Typeflag, hdr.Size, hdr.Mode = tar.TypeReg, e.size, int64(mode)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		rc, err := e.open()
		if err != nil {
			return refuse("%s: %v", name, err)
		}
		defer rc.Close()
		var src io.Reader = io.LimitReader(rc, e.size)
		if m.Active() {
			src = m.Reader(src)
		}
		n, err := io.CopyBuffer(errWriter{tw}, src, buf)
		if err != nil {
			var we writeErr
			if errors.As(err, &we) {
				return we.err
			}
			return refuse("%s: %v", name, err)
		}
		if n < e.size {
			return refuse("%s is shorter than its header says", name)
		}
		// the contents must end where the header says (a zip also checks
		// its CRC at the end)
		if n, err := rc.Read(buf[:1]); n > 0 {
			return refuse("%s is larger than its header says", name)
		} else if err != nil && !errors.Is(err, io.EOF) {
			return refuse("%s: %v", name, err)
		}
		if name != DatabaseEntry {
			st.Files++
			st.Bytes += e.size
		}
		return nil
	})
	if err != nil {
		zw.Close()
		return st, err
	}
	if err := tw.Close(); err != nil {
		zw.Close()
		return st, err
	}
	return st, zw.Close()
}

// writeErr marks a failure of the output, not of the archive.
type writeErr struct{ err error }

func (w writeErr) Error() string { return w.err.Error() }

type errWriter struct{ w io.Writer }

func (e errWriter) Write(p []byte) (int, error) {
	n, err := e.w.Write(p)
	if err != nil {
		err = writeErr{err}
	}
	return n, err
}
