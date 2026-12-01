package importer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// skipTop are top-level names that are never copied: Craterium's own state
// folder (a server folder must not bring one along) and Crafty's first-run
// marker (.crafty).
var skipTop = map[string]string{
	".craterium": "Craterium's own state folder",
	".crafty":    "Crafty's first-run marker",
}

// CopyReport says what a copy did.
type CopyReport struct {
	Files int   `json:"files"`
	Bytes int64 `json:"bytes"`
	// Skipped lists paths that were left out, with the reason (first 200).
	Skipped []string `json:"skipped"`
	// SkippedCount counts all of them.
	SkippedCount int `json:"skipped_count"`
}

func (r *CopyReport) skip(p, why string) {
	r.SkippedCount++
	if len(r.Skipped) < 200 {
		r.Skipped = append(r.Skipped, p+": "+why)
	}
}

// Progress is called while copying, at most a few times per second.
type Progress func(bytes int64, files int)

// Copy copies the folder src into dst (an empty server folder), keeping file
// modes (without setuid/setgid) and modification times. The source is opened
// as an os.Root and only read. Symlinks are recreated when they point inside
// the source (absolute ones are made relative), and skipped otherwise; FIFOs,
// sockets and devices are skipped.
func Copy(ctx context.Context, src string, dst *os.Root, progress Progress) (*CopyReport, error) {
	sr, err := os.OpenRoot(src)
	if err != nil {
		return nil, err
	}
	defer sr.Close()
	rep := &CopyReport{Skipped: []string{}}
	last := time.Now()
	buf := make([]byte, 1<<20)
	tick := func() {
		if progress != nil && time.Since(last) > 250*time.Millisecond {
			last = time.Now()
			progress(rep.Bytes, rep.Files)
		}
	}
	var dirs []struct {
		p    string
		mode fs.FileMode
		mt   time.Time
	}

	var walk func(dir string) error
	walk = func(dir string) error {
		f, err := sr.Open(dir)
		if err != nil {
			return err
		}
		list, err := f.ReadDir(-1)
		f.Close()
		if err != nil {
			return err
		}
		for _, e := range list {
			if err := ctx.Err(); err != nil {
				return err
			}
			p := path.Join(dir, e.Name())
			if dir == "." {
				if why, ok := skipTop[strings.ToLower(e.Name())]; ok {
					rep.skip(p, why)
					continue
				}
			}
			fi, err := sr.Lstat(p)
			if err != nil {
				return err
			}
			switch m := fi.Mode(); {
			case m.IsDir():
				if err := dst.Mkdir(p, 0o700); err != nil {
					return err
				}
				dirs = append(dirs, struct {
					p    string
					mode fs.FileMode
					mt   time.Time
				}{p, m.Perm(), fi.ModTime()})
				if err := walk(p); err != nil {
					return err
				}
			case m.IsRegular():
				n, err := copyFile(sr, dst, p, fi, buf)
				if err != nil {
					return fmt.Errorf("%s: %w", p, err)
				}
				rep.Files++
				rep.Bytes += n
				tick()
			case m&fs.ModeSymlink != 0:
				target, err := sr.Readlink(p)
				if err != nil {
					rep.skip(p, "unreadable symlink")
					continue
				}
				rel, ok := insideLink(sr, src, p, target)
				if !ok {
					rep.skip(p, "symlink to "+target+" points outside the server folder")
					continue
				}
				if err := dst.Symlink(rel, p); err != nil {
					return fmt.Errorf("%s: %w", p, err)
				}
				rep.Files++
			default:
				rep.skip(p, "not a regular file ("+m.Type().String()+")")
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return rep, err
	}
	// folders last, so their times are not changed by the files written into them
	for k := len(dirs) - 1; k >= 0; k-- {
		d := dirs[k]
		_ = dst.Chmod(d.p, d.mode|0o700)
		_ = dst.Chtimes(d.p, d.mt, d.mt)
	}
	if progress != nil {
		progress(rep.Bytes, rep.Files)
	}
	return rep, nil
}

func copyFile(sr, dst *os.Root, p string, fi fs.FileInfo, buf []byte) (int64, error) {
	in, err := sr.Open(p)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	// the file may have been swapped since Lstat; os.Root still keeps it inside
	if st, err := in.Stat(); err != nil || !st.Mode().IsRegular() {
		return 0, errors.New("changed while copying")
	}
	mode := fi.Mode().Perm() | 0o600 // the panel must be able to read and write what it imports
	out, err := dst.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return 0, err
	}
	n, err := io.CopyBuffer(out, in, buf)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return n, err
	}
	_ = dst.Chmod(p, mode) // umask may have narrowed it
	_ = dst.Chtimes(p, fi.ModTime(), fi.ModTime())
	return n, nil
}

// insideLink decides whether a symlink at p (relative to the source root sr
// at src) with the given target stays inside the source. It returns the
// target to write: relative, so it also works in the new folder. The target
// is walked component by component; a ".." after another symlink is refused,
// because the kernel would resolve it from wherever that link leads.
func insideLink(sr *os.Root, src, p, target string) (string, bool) {
	if target == "" || strings.ContainsRune(target, 0) || strings.Contains(target, "\\") {
		return "", false
	}
	var parts []string // where we are, relative to the source root
	if d := path.Dir(p); d != "." {
		parts = strings.Split(d, "/")
	}
	t := target
	if path.IsAbs(t) {
		s := filepath.ToSlash(src)
		ct := path.Clean(t)
		if !within(ct, s) {
			return "", false
		}
		t = strings.TrimPrefix(strings.TrimPrefix(ct, strings.TrimSuffix(s, "/")), "/")
		parts = nil
		if t == "" {
			t = "."
		}
	}
	viaLink := false
	for _, c := range strings.Split(t, "/") {
		switch c {
		case "", ".":
			continue
		case "..":
			if len(parts) == 0 || viaLink {
				return "", false
			}
			parts = parts[:len(parts)-1]
		default:
			if viaLink {
				// below a symlink: the kernel follows it, which is fine as long as
				// no ".." comes after
				parts = append(parts, c)
				continue
			}
			parts = append(parts, c)
			if fi, err := sr.Lstat(strings.Join(parts, "/")); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
				viaLink = true
			}
		}
	}
	return relPath(path.Dir(p), strings.Join(parts, "/")), true
}

// relPath is the path to "to" from the folder "from" (both relative to the
// same root, "" or "." for the root itself).
func relPath(from, to string) string {
	split := func(p string) []string {
		if p == "" || p == "." {
			return nil
		}
		return strings.Split(p, "/")
	}
	f, t := split(from), split(to)
	k := 0
	for k < len(f) && k < len(t) && f[k] == t[k] {
		k++
	}
	out := make([]string, 0, len(f)-k+len(t)-k)
	for range f[k:] {
		out = append(out, "..")
	}
	out = append(out, t[k:]...)
	if len(out) == 0 {
		return "."
	}
	return strings.Join(out, "/")
}
