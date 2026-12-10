package backupfs

import (
	"archive/tar"
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/klauspost/compress/zstd"

	"github.com/Craterium/Craterium/pkg/progress"
)

// An index lists the entries of a backup archive with where each one's data
// starts, so a backup can be browsed and single files read without
// unpacking it. A tar.zst has no table of contents: without an index,
// listing it means decompressing all of it once.
//
// Archives written by BackupArchive get one at once (WriteIndexed); for
// older, uploaded and S3-only backups it is built by one pass over the
// archive the first time someone browses it (buildIndex). Either way it is
// kept next to the archive as <archive>.idx, 0600, and removed with it.
//
// The file is zstd-compressed text, one line per entry, in archive order:
//
//	craterium-index	1
//	<type d|f|l>	<size>	<mtime unix>	<mode octal>	<frame>	<offset>	<path>	<link>
//	...
//	end	<entries>	<files>	<bytes>	<archive size>
//
// Paths and link targets escape \, tab, CR and LF. frame is the offset in the
// archive of the zstd frame to start decompressing at, offset the number of
// decompressed bytes from there to the entry's data. Indexed archives start
// a new frame every frameSize bytes, at an entry boundary; an index built
// by a pass over an older archive uses frame 0 and the offset from the start.
// A file without the end line is incomplete and rebuilt.

const indexMagic = "craterium-index\t1"

// IndexEntry is one entry of an archive.
type IndexEntry struct {
	Path    string
	Type    byte // 'd' folder, 'f' file, 'l' symlink
	Size    int64
	ModTime int64 // Unix seconds
	Mode    uint32
	Link    string // symlinks: the target
	Frame   int64
	Offset  int64
}

// Time is the entry's modification time.
func (e *IndexEntry) Time() time.Time { return time.Unix(e.ModTime, 0).UTC() }

// TypeName is "dir", "file" or "symlink", as in file listings.
func (e *IndexEntry) TypeName() string {
	switch e.Type {
	case 'd':
		return "dir"
	case 'l':
		return "symlink"
	}
	return "file"
}

func entryOf(hdr *tar.Header, name string, frame, off int64) IndexEntry {
	e := IndexEntry{Path: name, Size: hdr.Size, ModTime: hdr.ModTime.Unix(), Mode: uint32(hdr.Mode) & 0o7777, Frame: frame, Offset: off}
	switch hdr.Typeflag {
	case tar.TypeDir:
		e.Type, e.Size = 'd', 0
	case tar.TypeSymlink:
		e.Type, e.Size, e.Link = 'l', 0, hdr.Linkname
	default:
		e.Type = 'f'
	}
	return e
}

// indexSummary is the end line.
type indexSummary struct {
	Entries int
	Files   int
	Bytes   int64 // file contents
	Size    int64 // the archive's size
}

type indexWriter struct {
	zw  *zstd.Encoder
	bw  *bufio.Writer
	sum indexSummary
	// size is the archive's size, set once it is written
	size int64
}

func newIndexWriter(w io.Writer) (*indexWriter, error) {
	zw, err := zstd.NewWriter(w, zstd.WithEncoderLevel(zstd.SpeedDefault), zstd.WithEncoderConcurrency(1))
	if err != nil {
		return nil, err
	}
	iw := &indexWriter{zw: zw, bw: bufio.NewWriterSize(zw, 64<<10)}
	_, err = iw.bw.WriteString(indexMagic + "\n")
	return iw, err
}

func (iw *indexWriter) add(e IndexEntry) error {
	iw.sum.Entries++
	if e.Type == 'f' {
		iw.sum.Files++
		iw.sum.Bytes += e.Size
	}
	b := iw.bw
	b.WriteByte(e.Type)
	b.WriteByte('\t')
	b.WriteString(strconv.FormatInt(e.Size, 10))
	b.WriteByte('\t')
	b.WriteString(strconv.FormatInt(e.ModTime, 10))
	b.WriteByte('\t')
	b.WriteString(strconv.FormatUint(uint64(e.Mode), 8))
	b.WriteByte('\t')
	b.WriteString(strconv.FormatInt(e.Frame, 10))
	b.WriteByte('\t')
	b.WriteString(strconv.FormatInt(e.Offset, 10))
	b.WriteByte('\t')
	b.WriteString(escapeIndex(e.Path))
	b.WriteByte('\t')
	b.WriteString(escapeIndex(e.Link))
	return b.WriteByte('\n')
}

func (iw *indexWriter) close() error {
	iw.sum.Size = iw.size
	fmt.Fprintf(iw.bw, "end\t%d\t%d\t%d\t%d\n", iw.sum.Entries, iw.sum.Files, iw.sum.Bytes, iw.sum.Size)
	if err := iw.bw.Flush(); err != nil {
		iw.zw.Close()
		return err
	}
	return iw.zw.Close()
}

var indexEscaper = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`)

func escapeIndex(s string) string {
	if !strings.ContainsAny(s, "\\\t\n\r") {
		return s
	}
	return indexEscaper.Replace(s)
}

func unescapeIndex(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var sb strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			i++
			switch s[i] {
			case 't':
				c = '\t'
			case 'n':
				c = '\n'
			case 'r':
				c = '\r'
			default:
				c = s[i]
			}
		}
		sb.WriteByte(c)
	}
	return sb.String()
}

// errBadIndex: the index file is damaged or incomplete; it is rebuilt.
var errBadIndex = errors.New("the backup's index is damaged")

// readIndex calls fn for every entry of the index in r, in archive order. fn
// may return errStop to end early (the summary is then zero). A file that is
// not a complete index fails with errBadIndex, possibly after fn saw some
// entries.
func readIndex(r io.Reader, fn func(*IndexEntry) error) (indexSummary, error) {
	zr, err := zstd.NewReader(r, zstd.WithDecoderMaxWindow(maxWindow), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return indexSummary{}, err
	}
	defer zr.Close()
	sc := bufio.NewScanner(zr)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	if !sc.Scan() || sc.Text() != indexMagic {
		return indexSummary{}, errBadIndex
	}
	var e IndexEntry
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "end\t") {
			var sum indexSummary
			if _, err := fmt.Sscanf(line, "end\t%d\t%d\t%d\t%d", &sum.Entries, &sum.Files, &sum.Bytes, &sum.Size); err != nil {
				return sum, errBadIndex
			}
			return sum, nil
		}
		if !parseIndexLine(line, &e) {
			return indexSummary{}, errBadIndex
		}
		if err := fn(&e); err != nil {
			if errors.Is(err, errStop) {
				return indexSummary{}, nil
			}
			return indexSummary{}, err
		}
	}
	if err := sc.Err(); err != nil && !errors.Is(err, bufio.ErrTooLong) {
		return indexSummary{}, err
	}
	return indexSummary{}, errBadIndex
}

// errStop ends readIndex early without an error.
var errStop = errors.New("stop")

func parseIndexLine(line string, e *IndexEntry) bool {
	var f [8]string
	for i := range 7 {
		var ok bool
		f[i], line, ok = strings.Cut(line, "\t")
		if !ok {
			return false
		}
	}
	f[7] = line
	if len(f[0]) != 1 || !strings.Contains("dfl", f[0]) {
		return false
	}
	var err error
	nums := [5]int64{}
	for i, s := range []string{f[1], f[2], f[4], f[5]} {
		if nums[i], err = strconv.ParseInt(s, 10, 64); err != nil {
			return false
		}
	}
	mode, err := strconv.ParseUint(f[3], 8, 32)
	if err != nil {
		return false
	}
	*e = IndexEntry{Type: f[0][0], Size: nums[0], ModTime: nums[1], Mode: uint32(mode), Frame: nums[2], Offset: nums[3],
		Path: unescapeIndex(f[6]), Link: unescapeIndex(f[7])}
	return e.Path != "" && e.Size >= 0 && e.Frame >= 0 && e.Offset >= 0
}

// buildIndex reads a whole tar.zst archive from r and writes its index to w.
// It refuses archives that Extract would refuse (absolute paths, "..",
// .craterium, links that leave the folder), so nothing unsafe can be listed
// or picked for a restore. The compressed bytes read go to m.
func buildIndex(r io.Reader, w io.Writer, m *progress.Meter) (indexSummary, error) {
	raw := &countReader{r: r}
	var in io.Reader = raw
	if m.Active() {
		in = m.Reader(raw)
	}
	zr, err := zstd.NewReader(in, zstd.WithDecoderMaxWindow(maxWindow), zstd.WithDecoderConcurrency(1))
	if err != nil {
		return indexSummary{}, err
	}
	defer zr.Close()
	plain := &countReader{r: zr}
	tr := tar.NewReader(plain)
	iw, err := newIndexWriter(w)
	if err != nil {
		return indexSummary{}, err
	}
	fail := func(err error) (indexSummary, error) {
		iw.zw.Close()
		return indexSummary{}, err
	}
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fail(fmt.Errorf("read the backup: %w", err))
		}
		if hdr.Name == DatabaseEntry && hdr.Typeflag == tar.TypeReg {
			continue // never listed: it is not a server file
		}
		name, err := cleanName(hdr.Name)
		if err != nil {
			return fail(err)
		}
		switch hdr.Typeflag {
		case tar.TypeDir, tar.TypeReg:
		case tar.TypeSymlink:
			if !linkInside(name, hdr.Linkname) {
				return fail(fmt.Errorf("%w: the symlink %q points outside the server folder", ErrUnsafeArchive, name))
			}
			if !linkPlain(hdr.Linkname) {
				continue // Extract skips these too
			}
		default:
			continue // hard links, devices: Extract skips them
		}
		// the tar reader reads headers and skips data exactly, so the count
		// is where this entry's data starts
		if err := iw.add(entryOf(hdr, name, 0, plain.n)); err != nil {
			return fail(err)
		}
	}
	// the rest of the stream (padding, further frames) counts to the size
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return fail(fmt.Errorf("read the backup: %w", err))
	}
	iw.size = raw.n
	if err := iw.close(); err != nil {
		return indexSummary{}, err
	}
	m.Finish()
	return iw.sum, nil
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
