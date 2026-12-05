package files

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/klauspost/compress/zstd"
)

const (
	maxExtractBytes   = 64 << 30 // 64 GB unpacked
	maxExtractEntries = 500_000
)

// IsArchive reports whether Extract understands the file name.
func IsArchive(name string) bool { return archiveKind(name) != "" }

func archiveKind(name string) string {
	n := strings.ToLower(name)
	switch {
	case strings.HasSuffix(n, ".zip"), strings.HasSuffix(n, ".mrpack"):
		return "zip"
	case strings.HasSuffix(n, ".tar.gz"), strings.HasSuffix(n, ".tgz"):
		return "tgz"
	case strings.HasSuffix(n, ".tar.zst"), strings.HasSuffix(n, ".tzst"):
		return "tzst"
	case strings.HasSuffix(n, ".tar"):
		return "tar"
	}
	return ""
}

// Extract unpacks an archive into dest (a folder). Entries are written through
// os.Root, so "zip slip" paths cannot escape; symlinks and devices are skipped.
func Extract(root *os.Root, archive, dest string) (int, error) {
	n, _, err := ExtractLimit(root, archive, dest, 0)
	return n, err
}

// LimitError: a write would add more bytes than allowed (a server's disk
// quota). Extract and Compress return it before anything stays on disk.
type LimitError struct {
	What  string // "the archive unpacks to", "the zip would be more than"
	Size  int64  // at least this many bytes
	Limit int64
}

func (e *LimitError) Error() string {
	return fmt.Sprintf("%s %s, more than the %s left in this server's disk quota", e.What, humanSize(e.Size), humanSize(max(e.Limit, 0)))
}

// ExtractLimit is Extract writing at most limit bytes of file content (0:
// only the built-in 64 GB bound). The archive is measured first (a zip's
// directory, or one pass over a tar's headers), so an archive that does not
// fit is refused with a *LimitError before anything is written. It returns
// the files and the bytes written.
func ExtractLimit(root *os.Root, archive, dest string, limit int64) (int, int64, error) {
	archive, err := cleanNonRoot(archive)
	if err != nil {
		return 0, 0, err
	}
	dest, err = Clean(dest)
	if err != nil {
		return 0, 0, err
	}
	kind := archiveKind(archive)
	if kind == "" {
		return 0, 0, errors.New("unsupported archive; use .zip, .tar, .tar.gz or .tar.zst")
	}
	f, err := root.Open(archive)
	if err != nil {
		return 0, 0, mapErr(err)
	}
	defer f.Close()

	w := &extractor{root: root, dest: dest, max: maxExtractBytes}
	if limit > 0 && limit < w.max {
		w.max = limit
	}
	if kind == "zip" {
		fi, err := f.Stat()
		if err != nil {
			return 0, 0, err
		}
		zr, err := zip.NewReader(f, fi.Size())
		if err != nil {
			return 0, 0, fmt.Errorf("read zip: %w", err)
		}
		if limit > 0 {
			var total uint64
			for _, zf := range zr.File {
				if zf.Mode().IsRegular() {
					total += zf.UncompressedSize64
				}
			}
			if total > uint64(limit) {
				return 0, 0, &LimitError{What: "the archive unpacks to", Size: int64(min(total, 1<<62)), Limit: limit}
			}
		}
		for _, zf := range zr.File {
			if zf.FileInfo().IsDir() {
				if err := w.dir(zf.Name); err != nil {
					return w.n, w.bytes, err
				}
				continue
			}
			if !zf.Mode().IsRegular() {
				continue
			}
			rc, err := zf.Open()
			if err != nil {
				return w.n, w.bytes, err
			}
			err = w.file(zf.Name, rc, zf.Mode())
			rc.Close()
			if err != nil {
				return w.n, w.bytes, err
			}
		}
		return w.n, w.bytes, nil
	}
	if limit > 0 {
		// a tar has no directory: read its headers once (decompressing it)
		total, err := tarSize(f, kind)
		if err != nil {
			return 0, 0, err
		}
		if total > limit {
			return 0, 0, &LimitError{What: "the archive unpacks to", Size: total, Limit: limit}
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return 0, 0, err
		}
	}
	r, closeR, err := tarReader(f, kind)
	if err != nil {
		return 0, 0, err
	}
	defer closeR()
	n, err := w.tar(r)
	return n, w.bytes, err
}

// tarReader decompresses a tar archive of the given kind.
func tarReader(f io.Reader, kind string) (io.Reader, func(), error) {
	switch kind {
	case "tgz":
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, nil, err
		}
		return gz, func() { gz.Close() }, nil
	case "tzst":
		zd, err := zstd.NewReader(f)
		if err != nil {
			return nil, nil, err
		}
		return zd, zd.Close, nil
	}
	return f, func() {}, nil
}

// tarSize adds up the sizes of a tar's regular files.
func tarSize(f io.Reader, kind string) (int64, error) {
	r, closeR, err := tarReader(f, kind)
	if err != nil {
		return 0, err
	}
	defer closeR()
	tr := tar.NewReader(r)
	var total int64
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return total, nil
		}
		if err != nil {
			return 0, err
		}
		if h.Typeflag == tar.TypeReg && h.Size > 0 {
			total += h.Size
			if total > maxExtractBytes {
				return total, nil
			}
		}
	}
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

type extractor struct {
	root  *os.Root
	dest  string
	n     int
	bytes int64
	max   int64 // bytes of file content at most
}

func (w *extractor) target(name string) (string, error) {
	name = strings.ReplaceAll(name, "\\", "/")
	c := path.Clean("/" + name)[1:]
	if c == "" || c == "." {
		return "", nil
	}
	if w.dest != "." {
		c = w.dest + "/" + c
	}
	if first, _, _ := strings.Cut(c, "/"); strings.EqualFold(first, metaDir) {
		return "", ErrHidden
	}
	return c, nil
}

func (w *extractor) dir(name string) error {
	t, err := w.target(name)
	if err != nil || t == "" {
		return err
	}
	if err := w.root.MkdirAll(t, 0o750); err != nil {
		return mapErr(err)
	}
	keepOwner(w.root, t)
	return nil
}

func (w *extractor) file(name string, r io.Reader, mode fs.FileMode) error {
	t, err := w.target(name)
	if err != nil || t == "" {
		return err
	}
	w.n++
	if w.n > maxExtractEntries {
		return errors.New("archive has too many files")
	}
	if err := w.root.MkdirAll(path.Dir(t), 0o750); err != nil {
		return mapErr(err)
	}
	out, err := w.root.OpenFile(t, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode.Perm()|0o600)
	if err != nil {
		return mapErr(err)
	}
	n, err := io.Copy(out, io.LimitReader(r, w.max-w.bytes+1))
	w.bytes += n
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && w.bytes > w.max {
		if w.max < maxExtractBytes {
			// the sizes measured before were wrong (a zip's directory can lie)
			err = &LimitError{What: "the archive unpacks to more than", Size: w.max, Limit: w.max}
		} else {
			err = errors.New("archive unpacks to more than 64 GB")
		}
	}
	keepOwner(w.root, t)
	return err
}

func (w *extractor) tar(r io.Reader) (int, error) {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return w.n, nil
		}
		if err != nil {
			return w.n, err
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = w.dir(h.Name)
		case tar.TypeReg:
			err = w.file(h.Name, tr, fs.FileMode(h.Mode))
		}
		if err != nil {
			return w.n, err
		}
	}
}

// Zip writes the given files and folders as a zip archive to out.
func Zip(root *os.Root, paths []string, out io.Writer) error {
	zw := zip.NewWriter(out)
	for _, p := range paths {
		c, err := Clean(p)
		if err != nil {
			return err
		}
		base := path.Dir(c)
		err = fs.WalkDir(root.FS(), c, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if strings.EqualFold(p, metaDir) {
				return fs.SkipDir
			}
			rel := strings.TrimPrefix(p, base+"/")
			if base == "." {
				rel = p
			}
			if d.IsDir() {
				if p != "." {
					_, err := zw.Create(rel + "/")
					return err
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			fi, err := d.Info()
			if err != nil {
				return err
			}
			h, err := zip.FileInfoHeader(fi)
			if err != nil {
				return err
			}
			h.Name = rel
			h.Method = zip.Deflate
			w, err := zw.CreateHeader(h)
			if err != nil {
				return err
			}
			f, err := root.Open(p)
			if err != nil {
				return err
			}
			_, err = io.Copy(w, f)
			f.Close()
			return err
		})
		if err != nil {
			return mapErr(err)
		}
	}
	return zw.Close()
}

// Compress writes a zip of paths to dest inside the root.
func Compress(root *os.Root, paths []string, dest string) error {
	return CompressLimit(root, paths, dest, 0)
}

// CompressLimit is Compress with the zip bounded to limit bytes (0: no
// bound); a larger zip is removed and a *LimitError returned.
func CompressLimit(root *os.Root, paths []string, dest string, limit int64) error {
	dest, err := cleanNonRoot(dest)
	if err != nil {
		return err
	}
	if !strings.HasSuffix(strings.ToLower(dest), ".zip") {
		dest += ".zip"
	}
	if _, err := root.Lstat(dest); err == nil {
		return ErrExists
	}
	tmp := tempName(dest)
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return mapErr(err)
	}
	var out io.Writer = f
	if limit > 0 {
		out = &limitWriter{w: f, left: limit}
	}
	err = Zip(root, paths, out)
	if errors.Is(err, errLimit) {
		err = &LimitError{What: "the zip would be more than", Size: limit, Limit: limit}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = root.Remove(tmp)
		return err
	}
	if err := root.Rename(tmp, dest); err != nil {
		return mapErr(err)
	}
	keepOwner(root, dest)
	return nil
}

var errLimit = errors.New("write limit reached")

// limitWriter fails once more than left bytes would be written.
type limitWriter struct {
	w    io.Writer
	left int64
}

func (l *limitWriter) Write(b []byte) (int, error) {
	if int64(len(b)) > l.left {
		return 0, errLimit
	}
	n, err := l.w.Write(b)
	l.left -= int64(n)
	return n, err
}
