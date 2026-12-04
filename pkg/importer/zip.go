package importer

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
)

// ZipLimits bound what an uploaded zip may unpack to.
type ZipLimits struct {
	MaxBytes int64 // all files together, counted while writing
	MaxFiles int
}

// DefaultZipLimits fit a large modded server with a big world.
var DefaultZipLimits = ZipLimits{MaxBytes: 64 << 30, MaxFiles: 1_000_000}

// ErrZip is wrapped by every refusal of ExtractZip.
var ErrZip = errors.New("zip refused")

// ExtractZip unpacks the zip at zipPath into dst (an empty folder). Entries
// with absolute paths, drive letters or ".." are refused (zip slip), symlinks
// and special files are skipped, and the totals are capped while writing, so
// sizes in the zip's headers are never trusted. It returns the folder inside
// dst that holds the server: dst itself, or its single top-level folder.
func ExtractZip(zipPath string, dst *os.Root, lim ZipLimits) (top string, rep *CopyReport, err error) {
	z, err := zip.OpenReader(zipPath)
	if err != nil {
		return "", nil, fmt.Errorf("%w: not a zip file (%v)", ErrZip, err)
	}
	defer z.Close()
	rep = &CopyReport{Skipped: []string{}}
	if len(z.File) > lim.MaxFiles {
		return "", rep, fmt.Errorf("%w: it has %d entries, the limit is %d", ErrZip, len(z.File), lim.MaxFiles)
	}
	var declared uint64
	for _, f := range z.File {
		declared += f.UncompressedSize64
	}
	if declared > uint64(lim.MaxBytes) {
		return "", rep, fmt.Errorf("%w: it unpacks to %d GB, the limit is %d GB", ErrZip, declared>>30, lim.MaxBytes>>30)
	}
	buf := make([]byte, 1<<20)
	left := lim.MaxBytes
	tops := map[string]bool{}
	for _, f := range z.File {
		name, err := zipName(f.Name)
		if err != nil {
			return "", rep, err
		}
		if name == "" {
			continue
		}
		first, _, _ := strings.Cut(name, "/")
		if first == "__MACOSX" || path.Base(name) == ".DS_Store" {
			continue
		}
		mode := f.Mode()
		switch {
		case mode.IsDir():
			tops[first] = true
			if err := dst.MkdirAll(name, 0o750); err != nil {
				return "", rep, err
			}
		case mode&fs.ModeSymlink != 0:
			rep.skip(name, "symlinks in zips are not unpacked")
		case !mode.IsRegular():
			rep.skip(name, "not a regular file")
		default:
			tops[first] = true
			if d := path.Dir(name); d != "." {
				if err := dst.MkdirAll(d, 0o750); err != nil {
					return "", rep, err
				}
			}
			n, err := extractFile(f, dst, name, mode.Perm()|0o600, left, buf)
			if err != nil {
				return "", rep, err
			}
			left -= n
			rep.Files++
			rep.Bytes += n
		}
	}
	if len(tops) == 1 {
		for t := range tops {
			if fi, err := dst.Lstat(t); err == nil && fi.IsDir() {
				return t, rep, nil
			}
		}
	}
	return ".", rep, nil
}

// zipName cleans an entry name, or refuses it.
func zipName(n string) (string, error) {
	if strings.ContainsRune(n, 0) {
		return "", fmt.Errorf("%w: an entry name contains a NUL byte", ErrZip)
	}
	n = strings.ReplaceAll(n, "\\", "/")
	if strings.HasPrefix(n, "/") || (len(n) > 1 && n[1] == ':') {
		return "", fmt.Errorf("%w: entry %q has an absolute path", ErrZip, n)
	}
	for _, c := range strings.Split(n, "/") {
		if c == ".." {
			return "", fmt.Errorf("%w: entry %q leaves the folder (..)", ErrZip, n)
		}
	}
	n = path.Clean(n)
	if n == "." {
		return "", nil
	}
	return n, nil
}

func extractFile(f *zip.File, dst *os.Root, name string, mode fs.FileMode, left int64, buf []byte) (int64, error) {
	rc, err := f.Open()
	if err != nil {
		return 0, fmt.Errorf("%w: %s: %v", ErrZip, name, err)
	}
	defer rc.Close()
	out, err := dst.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if errors.Is(err, fs.ErrExist) {
		return 0, fmt.Errorf("%w: %s is in the zip twice", ErrZip, name)
	} else if err != nil {
		return 0, err
	}
	n, err := io.CopyBuffer(out, io.LimitReader(rc, left+1), buf)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return n, fmt.Errorf("%w: %s: %v", ErrZip, name, err)
	}
	if n > left {
		return n, fmt.Errorf("%w: it unpacks to more than its headers say or than the limit allows", ErrZip)
	}
	_ = dst.Chtimes(name, f.Modified, f.Modified)
	return n, nil
}

// ZipSize adds up the uncompressed sizes the zip's directory lists, for a
// free-space check before extracting it.
func ZipSize(path string) (int64, error) {
	z, err := zip.OpenReader(path)
	if err != nil {
		return 0, err
	}
	defer z.Close()
	var n int64
	for _, f := range z.File {
		n += int64(min(f.UncompressedSize64, 1<<50))
	}
	return n, nil
}
