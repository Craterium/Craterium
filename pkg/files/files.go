// Package files is the file manager backend. Every operation goes through os.Root,
// so paths cannot escape a server's folder, not via "..", absolute paths or symlinks.
// Craterium's own ".craterium" folder (console log, pidfile, FIFO) is hidden.
package files

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxEditSize is the largest file the editor opens.
	MaxEditSize = 5 << 20
	metaDir     = ".craterium"
)

var (
	ErrHidden    = errors.New("this path is reserved for Craterium")
	ErrTooLarge  = errors.New("the file is too large to edit in the browser (5 MB max); download it instead")
	ErrBinary    = errors.New("this looks like a binary file; download it instead")
	ErrBadPath   = errors.New("invalid path")
	ErrExists    = errors.New("something with that name already exists")
	ErrNotFound  = errors.New("not found")
	ErrRootTouch = errors.New("the server folder itself cannot be changed")
)

// Clean turns a user path ("/plugins/x.yml", "plugins\\x.yml") into a root-relative
// path ("plugins/x.yml"), or "." for the root.
func Clean(p string) (string, error) {
	if strings.ContainsRune(p, 0) {
		return "", ErrBadPath
	}
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean("/" + p)[1:]
	if p == "" {
		return ".", nil
	}
	if first, _, _ := strings.Cut(p, "/"); strings.EqualFold(first, metaDir) {
		return "", ErrHidden
	}
	return p, nil
}

func cleanNonRoot(p string) (string, error) {
	c, err := Clean(p)
	if err == nil && c == "." {
		return "", ErrRootTouch
	}
	return c, err
}

// Entry is one row in a directory listing.
type Entry struct {
	Name    string    `json:"name"`
	Path    string    `json:"path"`
	Type    string    `json:"type"` // dir, file, symlink
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}

func entryOf(dir string, fi fs.FileInfo) Entry {
	t := "file"
	switch {
	case fi.IsDir():
		t = "dir"
	case fi.Mode()&fs.ModeSymlink != 0:
		t = "symlink"
	}
	p := fi.Name()
	if dir != "." {
		p = dir + "/" + fi.Name()
	}
	return Entry{Name: fi.Name(), Path: p, Type: t, Size: fi.Size(), ModTime: fi.ModTime().UTC()}
}

// List returns a directory's entries, folders first.
func List(root *os.Root, p string) ([]Entry, error) {
	p, err := Clean(p)
	if err != nil {
		return nil, err
	}
	f, err := root.Open(p)
	if err != nil {
		return nil, mapErr(err)
	}
	defer f.Close()
	infos, err := f.Readdir(-1)
	if err != nil {
		return nil, mapErr(err)
	}
	out := make([]Entry, 0, len(infos))
	for _, fi := range infos {
		if p == "." && strings.EqualFold(fi.Name(), metaDir) {
			continue
		}
		out = append(out, entryOf(p, fi))
	}
	sort.Slice(out, func(a, b int) bool {
		if (out[a].Type == "dir") != (out[b].Type == "dir") {
			return out[a].Type == "dir"
		}
		return strings.ToLower(out[a].Name) < strings.ToLower(out[b].Name)
	})
	return out, nil
}

// ReadText returns a text file for the editor.
func ReadText(root *os.Root, p string) (string, Entry, error) {
	p, err := cleanNonRoot(p)
	if err != nil {
		return "", Entry{}, err
	}
	fi, err := root.Stat(p)
	if err != nil {
		return "", Entry{}, mapErr(err)
	}
	if fi.IsDir() {
		return "", Entry{}, errors.New("that is a folder")
	}
	if fi.Size() > MaxEditSize {
		return "", Entry{}, ErrTooLarge
	}
	b, err := root.ReadFile(p)
	if err != nil {
		return "", Entry{}, mapErr(err)
	}
	if bytes.IndexByte(b, 0) >= 0 || !utf8.Valid(b) {
		return "", Entry{}, ErrBinary
	}
	return string(b), entryOf(path.Dir(p), fi), nil
}

// WriteText replaces a file atomically (temp file + rename) and keeps its mode.
func WriteText(root *os.Root, p, content string) error {
	p, err := cleanNonRoot(p)
	if err != nil {
		return err
	}
	if len(content) > MaxEditSize {
		return ErrTooLarge
	}
	mode := fs.FileMode(0o640)
	if fi, err := root.Stat(p); err == nil {
		if fi.IsDir() {
			return errors.New("that is a folder")
		}
		mode = fi.Mode().Perm()
	}
	if err := root.MkdirAll(path.Dir(p), 0o750); err != nil {
		return mapErr(err)
	}
	tmp := tempName(p)
	if err := root.WriteFile(tmp, []byte(content), mode); err != nil {
		return mapErr(err)
	}
	if err := root.Rename(tmp, p); err != nil {
		_ = root.Remove(tmp)
		return mapErr(err)
	}
	keepOwner(root, p)
	return nil
}

// Upload streams r into p, creating parent folders. Existing files are replaced.
func Upload(root *os.Root, p string, r io.Reader, max int64) (int64, error) {
	p, err := cleanNonRoot(p)
	if err != nil {
		return 0, err
	}
	if err := root.MkdirAll(path.Dir(p), 0o750); err != nil {
		return 0, mapErr(err)
	}
	tmp := tempName(p)
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	if err != nil {
		return 0, mapErr(err)
	}
	n, err := io.Copy(f, io.LimitReader(r, max+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > max {
		err = fmt.Errorf("upload is larger than %d GB", max>>30)
	}
	if err != nil {
		_ = root.Remove(tmp)
		return 0, err
	}
	if err := root.Rename(tmp, p); err != nil {
		_ = root.Remove(tmp)
		return 0, mapErr(err)
	}
	keepOwner(root, p)
	return n, nil
}

// Place streams r (at most max bytes) into a new file at p. check runs once
// every byte is written and before p appears; an error from it drops the file.
// With replace false, Place never overwrites: an existing p is ErrExists, also
// when it shows up while r is read. With replace true, p is swapped
// atomically. Parent folders are created.
func Place(root *os.Root, p string, r io.Reader, max int64, replace bool, check func() error) (int64, error) {
	p, err := cleanNonRoot(p)
	if err != nil {
		return 0, err
	}
	if !replace {
		if _, err := root.Lstat(p); err == nil {
			return 0, ErrExists
		}
	}
	if err := root.MkdirAll(path.Dir(p), 0o750); err != nil {
		return 0, mapErr(err)
	}
	tmp := tempName(p)
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return 0, mapErr(err)
	}
	n, err := io.Copy(f, io.LimitReader(r, max+1))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil && n > max {
		err = fmt.Errorf("the file is larger than %d MB", max>>20)
	}
	if err == nil && check != nil {
		err = check()
	}
	if err != nil {
		_ = root.Remove(tmp)
		return 0, err
	}
	if replace {
		err = root.Rename(tmp, p)
	} else {
		// a hard link fails when p exists, so nothing is ever overwritten
		err = root.Link(tmp, p)
	}
	_ = root.Remove(tmp) // after Rename it is gone already
	if err != nil {
		return 0, mapErr(err)
	}
	keepOwner(root, p)
	return n, nil
}

// tempName returns a unique sibling of p for write-then-rename, so concurrent
// writes to the same file never share a temp file.
func tempName(p string) string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return p + ".craterium-" + hex.EncodeToString(b[:]) + ".tmp"
}

func Mkdir(root *os.Root, p string) error {
	p, err := cleanNonRoot(p)
	if err != nil {
		return err
	}
	if _, err := root.Lstat(p); err == nil {
		return ErrExists
	}
	if err := root.MkdirAll(p, 0o750); err != nil {
		return mapErr(err)
	}
	keepOwner(root, p)
	return nil
}

// CreateFile makes an empty file; it fails if the name is taken.
func CreateFile(root *os.Root, p string) error {
	p, err := cleanNonRoot(p)
	if err != nil {
		return err
	}
	if err := root.MkdirAll(path.Dir(p), 0o750); err != nil {
		return mapErr(err)
	}
	f, err := root.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if errors.Is(err, fs.ErrExist) {
		return ErrExists
	}
	if err != nil {
		return mapErr(err)
	}
	keepOwner(root, p)
	return f.Close()
}

// Rename moves from to to. It refuses to overwrite.
func Rename(root *os.Root, from, to string) error {
	from, err := cleanNonRoot(from)
	if err != nil {
		return err
	}
	to, err = cleanNonRoot(to)
	if err != nil {
		return err
	}
	if _, err := root.Lstat(to); err == nil {
		return ErrExists
	}
	if strings.HasPrefix(to+"/", from+"/") {
		return errors.New("cannot move a folder into itself")
	}
	if err := root.MkdirAll(path.Dir(to), 0o750); err != nil {
		return mapErr(err)
	}
	if err := root.Rename(from, to); err != nil {
		return mapErr(err)
	}
	keepOwner(root, path.Dir(to)) // folders created for the move
	return nil
}

// Delete removes files and folders (recursively).
func Delete(root *os.Root, paths []string) error {
	for _, p := range paths {
		c, err := cleanNonRoot(p)
		if err != nil {
			return err
		}
		if err := root.RemoveAll(c); err != nil {
			return mapErr(err)
		}
	}
	return nil
}

// Search finds names containing q (case-insensitive), up to limit results.
func Search(root *os.Root, q string, limit int) ([]Entry, error) {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" {
		return []Entry{}, nil
	}
	out := []Entry{}
	err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable folder: skip
		}
		if strings.EqualFold(p, metaDir) {
			return fs.SkipDir
		}
		if p != "." && strings.Contains(strings.ToLower(d.Name()), q) {
			if fi, err := d.Info(); err == nil {
				out = append(out, entryOf(path.Dir(p), fi))
			}
			if len(out) >= limit {
				return fs.SkipAll
			}
		}
		return nil
	})
	return out, err
}

func mapErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return ErrNotFound
	case errors.Is(err, fs.ErrExist):
		return ErrExists
	}
	var pe *fs.PathError
	if errors.As(err, &pe) && strings.Contains(pe.Err.Error(), "escapes") {
		return ErrBadPath
	}
	return err
}

// KeepOwner gives p, and parent folders created along with it, to the owner
// of the folder when the process runs as root (see keepOwner). For writers
// outside this package, such as SFTP (pkg/sftpd).
func KeepOwner(root *os.Root, p string) { keepOwner(root, p) }
