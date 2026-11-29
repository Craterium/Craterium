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
	archive, err := cleanNonRoot(archive)
	if err != nil {
		return 0, err
	}
	dest, err = Clean(dest)
	if err != nil {
		return 0, err
	}
	kind := archiveKind(archive)
	if kind == "" {
		return 0, errors.New("unsupported archive; use .zip, .tar, .tar.gz or .tar.zst")
	}
	f, err := root.Open(archive)
	if err != nil {
		return 0, mapErr(err)
	}
	defer f.Close()

	w := &extractor{root: root, dest: dest}
	switch kind {
	case "zip":
		fi, err := f.Stat()
		if err != nil {
			return 0, err
		}
		zr, err := zip.NewReader(f, fi.Size())
		if err != nil {
			return 0, fmt.Errorf("read zip: %w", err)
		}
		for _, zf := range zr.File {
			if zf.FileInfo().IsDir() {
				if err := w.dir(zf.Name); err != nil {
					return w.n, err
				}
				continue
			}
			if !zf.Mode().IsRegular() {
				continue
			}
			rc, err := zf.Open()
			if err != nil {
				return w.n, err
			}
			err = w.file(zf.Name, rc, zf.Mode())
			rc.Close()
			if err != nil {
				return w.n, err
			}
		}
		return w.n, nil
	case "tgz":
		gz, err := gzip.NewReader(f)
		if err != nil {
			return 0, err
		}
		defer gz.Close()
		return w.tar(gz)
	case "tzst":
		zd, err := zstd.NewReader(f)
		if err != nil {
			return 0, err
		}
		defer zd.Close()
		return w.tar(zd)
	default:
		return w.tar(f)
	}
}

type extractor struct {
	root  *os.Root
	dest  string
	n     int
	bytes int64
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
	n, err := io.Copy(out, io.LimitReader(r, maxExtractBytes-w.bytes+1))
	w.bytes += n
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil && w.bytes > maxExtractBytes {
		err = errors.New("archive unpacks to more than 64 GB")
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
	err = Zip(root, paths, f)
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
