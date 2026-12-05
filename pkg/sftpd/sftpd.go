// Package sftpd serves the SFTP subsystem (github.com/pkg/sftp) confined to
// one server's folder. The panel runs it in-process for servers on its own
// node; the agent runs the same code on remote nodes, behind a stream the
// panel opens for each SFTP session (nodeapi.StreamSFTP). SSH, logins and
// limits stay with the panel (internal/sftpserver): this package only sees an
// already authorised byte stream and a folder.
//
// Every path goes through os.Root, so nothing outside the folder is reachable,
// not via "..", absolute paths or symlinks. The rules of pkg/files apply:
// ".craterium" at the top is hidden, and the folder itself cannot be removed
// or renamed. Symlinks and hard links cannot be created (a native server
// would follow a symlink anywhere on the host), ownership cannot be changed,
// and modes are limited to the permission bits.
package sftpd

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/pkg/sftp"

	"github.com/Craterium/Craterium/pkg/files"
)

// Defaults for Options.
const (
	// DefaultMaxFileSize matches the largest upload through the file manager
	// (fileops.MaxUpload).
	DefaultMaxFileSize = 16 << 30
	// DefaultMaxHandles bounds open files and folder listings per session.
	DefaultMaxHandles = 64
)

// Options tune one session.
type Options struct {
	// MaxFileSize bounds a file written over SFTP (0: DefaultMaxFileSize).
	MaxFileSize int64
	// MaxHandles bounds open files per session (0: DefaultMaxHandles).
	MaxHandles int
	// NoRead are folder-relative paths ("plugins/floodgate/key.pem") that
	// cannot be opened for reading, also not through a link to the same file.
	NoRead []string
	// CanWrite is asked before every change; an error refuses it (the server
	// is installing, or a backup restore holds its folder). nil allows all.
	CanWrite func() error
	// Grow is asked before a write makes a file n bytes longer; an error
	// refuses the write (the server's disk quota). nil allows all.
	Grow func(n int64) error
}

var (
	errDenied   = sftp.ErrSSHFxPermissionDenied
	errNoLinks  = errors.New("links cannot be created over SFTP")
	errTooLarge = errors.New("the file is too large")
	errHandles  = errors.New("too many open files in this session")
)

// Serve runs the SFTP protocol on rwc, confined to root, until the client
// disconnects or rwc fails. It does not close root.
func Serve(rwc io.ReadWriteCloser, root *os.Root, o Options) error {
	h := New(root, o)
	srv := sftp.NewRequestServer(rwc, sftp.Handlers{FileGet: h, FilePut: h, FileCmd: h, FileList: h}, sftp.WithStartDirectory("/"))
	err := srv.Serve()
	srv.Close()
	if errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

// Handler implements the sftp.Handlers interfaces over an os.Root.
type Handler struct {
	root    *os.Root
	o       Options
	handles atomic.Int32
}

// New returns the handlers for root (see Serve).
func New(root *os.Root, o Options) *Handler {
	if o.MaxFileSize <= 0 {
		o.MaxFileSize = DefaultMaxFileSize
	}
	if o.MaxHandles <= 0 {
		o.MaxHandles = DefaultMaxHandles
	}
	return &Handler{root: root, o: o}
}

// rel maps an SFTP path ("/plugins/x.yml") to one inside the root.
func rel(p string) (string, error) {
	c, err := files.Clean(p)
	if err != nil {
		return "", errDenied
	}
	return c, nil
}

// relChange is rel for paths that are changed: never the folder itself.
func relChange(p string) (string, error) {
	c, err := rel(p)
	if err == nil && c == "." {
		return "", errDenied
	}
	return c, err
}

// osErr turns an os.Root error into one the client understands, without
// host paths: os.Root only ever names paths relative to the folder, and an
// attempt to leave it becomes "permission denied".
func osErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrNotExist) {
		return os.ErrNotExist
	}
	if errors.Is(err, fs.ErrPermission) {
		return errDenied
	}
	var pe *fs.PathError
	if errors.As(err, &pe) && strings.Contains(pe.Err.Error(), "escapes") {
		return errDenied
	}
	var le *os.LinkError
	if errors.As(err, &le) && strings.Contains(le.Err.Error(), "escapes") {
		return errDenied
	}
	return err
}

func (h *Handler) canWrite() error {
	if h.o.CanWrite != nil {
		if err := h.o.CanWrite(); err != nil {
			return err
		}
	}
	return nil
}

// readable refuses files on the NoRead list, by name and by identity (a
// symlink or hard link to the same file).
func (h *Handler) readable(p string, fi fs.FileInfo) error {
	for _, k := range h.o.NoRead {
		if strings.EqualFold(p, k) {
			return errDenied
		}
		if kfi, err := h.root.Stat(k); err == nil && os.SameFile(fi, kfi) {
			return errDenied
		}
	}
	return nil
}

func (h *Handler) takeHandle() error {
	if int(h.handles.Add(1)) > h.o.MaxHandles {
		h.handles.Add(-1)
		return errHandles
	}
	return nil
}

// Fileread opens a file for reading.
func (h *Handler) Fileread(r *sftp.Request) (io.ReaderAt, error) {
	p, err := rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	if err := h.takeHandle(); err != nil {
		return nil, err
	}
	f, err := h.openRead(p)
	if err != nil {
		h.handles.Add(-1)
		return nil, err
	}
	return &file{File: f, h: h}, nil
}

func (h *Handler) openRead(p string) (*os.File, error) {
	f, err := h.root.Open(p)
	if err != nil {
		return nil, osErr(err)
	}
	fi, err := f.Stat()
	if err == nil && fi.IsDir() {
		err = errors.New("that is a folder")
	}
	if err == nil {
		err = h.readable(p, fi)
	}
	if err != nil {
		f.Close()
		return nil, osErr(err)
	}
	return f, nil
}

// Filewrite opens a file for writing.
func (h *Handler) Filewrite(r *sftp.Request) (io.WriterAt, error) {
	return h.openWrite(r, false)
}

// OpenFile opens a file for reading and writing.
func (h *Handler) OpenFile(r *sftp.Request) (sftp.WriterAtReaderAt, error) {
	return h.openWrite(r, true)
}

func (h *Handler) openWrite(r *sftp.Request, read bool) (*file, error) {
	if err := h.canWrite(); err != nil {
		return nil, err
	}
	p, err := relChange(r.Filepath)
	if err != nil {
		return nil, err
	}
	pf := r.Pflags()
	flags := os.O_WRONLY
	if read {
		flags = os.O_RDWR
	}
	if pf.Creat {
		flags |= os.O_CREATE
	}
	if pf.Trunc {
		flags |= os.O_TRUNC
	}
	if pf.Excl {
		flags |= os.O_EXCL
	}
	// O_APPEND is left out on purpose: clients send offsets, and WriteAt
	// refuses files opened for appending
	_, statErr := h.root.Lstat(p)
	created := errors.Is(statErr, fs.ErrNotExist)
	if err := h.takeHandle(); err != nil {
		return nil, err
	}
	f, err := h.root.OpenFile(p, flags, 0o640)
	if err == nil {
		var fi fs.FileInfo
		if fi, err = f.Stat(); err == nil && fi.IsDir() {
			err = errors.New("that is a folder")
		}
		if err == nil && read {
			err = h.readable(p, fi)
		}
		if err != nil {
			f.Close()
		}
	}
	if err != nil {
		h.handles.Add(-1)
		return nil, osErr(err)
	}
	if created {
		files.KeepOwner(h.root, p)
	}
	out := &file{File: f, h: h, write: true}
	if fi, err := f.Stat(); err == nil {
		out.size = fi.Size()
	}
	return out, nil
}

// file is an open handle; it bounds writes and frees its slot on Close.
type file struct {
	*os.File
	h      *Handler
	write  bool
	closed atomic.Bool

	mu   sync.Mutex
	size int64 // what Grow was told the file holds
}

func (f *file) WriteAt(b []byte, off int64) (int, error) {
	if !f.write {
		return 0, errDenied
	}
	if off < 0 || off+int64(len(b)) > f.h.o.MaxFileSize {
		return 0, fmt.Errorf("%w (%d GB max)", errTooLarge, f.h.o.MaxFileSize>>30)
	}
	if err := f.h.canWrite(); err != nil {
		return 0, err
	}
	if f.h.o.Grow != nil {
		f.mu.Lock()
		end := off + int64(len(b))
		if end > f.size {
			if err := f.h.o.Grow(end - f.size); err != nil {
				f.mu.Unlock()
				return 0, err
			}
			f.size = end
		}
		f.mu.Unlock()
	}
	return f.File.WriteAt(b, off)
}

func (f *file) Close() error {
	if f.closed.Swap(true) {
		return nil
	}
	f.h.handles.Add(-1)
	return f.File.Close()
}

// Filecmd changes files: Setstat, Rename, Rmdir, Mkdir, Remove (Symlink and
// Link are refused).
func (h *Handler) Filecmd(r *sftp.Request) error {
	switch r.Method {
	case "Symlink", "Link":
		return errNoLinks
	}
	if err := h.canWrite(); err != nil {
		return err
	}
	switch r.Method {
	case "Setstat":
		return h.setstat(r)
	case "Rename":
		return h.rename(r.Filepath, r.Target, false)
	case "Rmdir":
		p, err := relChange(r.Filepath)
		if err != nil {
			return err
		}
		fi, err := h.root.Lstat(p)
		if err != nil {
			return osErr(err)
		}
		if !fi.IsDir() {
			return errors.New("not a folder")
		}
		return osErr(h.root.Remove(p))
	case "Mkdir":
		p, err := relChange(r.Filepath)
		if err != nil {
			return err
		}
		if err := h.root.Mkdir(p, 0o750); err != nil {
			return osErr(err)
		}
		files.KeepOwner(h.root, p)
		return nil
	case "Remove":
		p, err := relChange(r.Filepath)
		if err != nil {
			return err
		}
		fi, err := h.root.Lstat(p)
		if err != nil {
			return osErr(err)
		}
		if fi.IsDir() {
			return errors.New("that is a folder; remove it as a folder")
		}
		return osErr(h.root.Remove(p))
	}
	return sftp.ErrSSHFxOpUnsupported
}

// PosixRename renames and replaces an existing target (posix-rename@openssh.com).
func (h *Handler) PosixRename(r *sftp.Request) error {
	if err := h.canWrite(); err != nil {
		return err
	}
	return h.rename(r.Filepath, r.Target, true)
}

func (h *Handler) rename(from, to string, replace bool) error {
	f, err := relChange(from)
	if err != nil {
		return err
	}
	t, err := relChange(to)
	if err != nil {
		return err
	}
	if strings.HasPrefix(t+"/", f+"/") {
		return errors.New("cannot move a folder into itself")
	}
	if !replace {
		// SFTP v3: a rename never replaces
		if _, err := h.root.Lstat(t); err == nil {
			return errors.New("something with that name already exists")
		}
	}
	return osErr(h.root.Rename(f, t))
}

func (h *Handler) setstat(r *sftp.Request) error {
	p, err := relChange(r.Filepath)
	if err != nil {
		return err
	}
	flags := r.AttrFlags()
	attrs := r.Attributes()
	// ownership is ignored: clients send it when they preserve attributes
	if flags.Size {
		if int64(attrs.Size) > h.o.MaxFileSize {
			return errTooLarge
		}
		f, err := h.root.OpenFile(p, os.O_WRONLY, 0)
		if err != nil {
			return osErr(err)
		}
		err = f.Truncate(int64(attrs.Size))
		f.Close()
		if err != nil {
			return osErr(err)
		}
	}
	if flags.Permissions {
		if err := h.root.Chmod(p, fs.FileMode(attrs.Mode)&fs.ModePerm); err != nil {
			return osErr(err)
		}
	}
	if flags.Acmodtime {
		if err := h.root.Chtimes(p, attrs.AccessTime(), attrs.ModTime()); err != nil {
			return osErr(err)
		}
	}
	return nil
}

// Filelist answers List and Stat.
func (h *Handler) Filelist(r *sftp.Request) (sftp.ListerAt, error) {
	p, err := rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	switch r.Method {
	case "List":
		f, err := h.root.Open(p)
		if err != nil {
			return nil, osErr(err)
		}
		defer f.Close()
		infos, err := f.Readdir(-1)
		if err != nil {
			return nil, osErr(err)
		}
		out := infos[:0]
		for _, fi := range infos {
			if p == "." && strings.EqualFold(fi.Name(), ".craterium") {
				continue
			}
			out = append(out, fi)
		}
		sort.Slice(out, func(a, b int) bool { return out[a].Name() < out[b].Name() })
		return lister(out), nil
	case "Stat":
		fi, err := h.root.Stat(p)
		if err != nil {
			return nil, osErr(err)
		}
		return lister{named(fi, p)}, nil
	}
	return nil, sftp.ErrSSHFxOpUnsupported
}

// Lstat answers lstat without following a symlink.
func (h *Handler) Lstat(r *sftp.Request) (sftp.ListerAt, error) {
	p, err := rel(r.Filepath)
	if err != nil {
		return nil, err
	}
	fi, err := h.root.Lstat(p)
	if err != nil {
		return nil, osErr(err)
	}
	return lister{named(fi, p)}, nil
}

// Readlink returns a symlink's target as stored.
func (h *Handler) Readlink(p string) (string, error) {
	c, err := rel(p)
	if err != nil {
		return "", err
	}
	t, err := h.root.Readlink(c)
	return t, osErr(err)
}

// named gives the folder itself the name "/" instead of its host name.
func named(fi fs.FileInfo, p string) fs.FileInfo {
	if p == "." {
		return renamed{fi, "/"}
	}
	return renamed{fi, path.Base(p)}
}

type renamed struct {
	fs.FileInfo
	name string
}

func (r renamed) Name() string { return r.name }

type lister []fs.FileInfo

func (l lister) ListAt(out []fs.FileInfo, off int64) (int, error) {
	if off >= int64(len(l)) {
		return 0, io.EOF
	}
	n := copy(out, l[off:])
	if n < len(out) {
		return n, io.EOF
	}
	return n, nil
}
