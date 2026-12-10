package backupfs

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/s3"
)

// ErrMissing: the backup's archive is not in the node's backups folder.
var ErrMissing = errors.New("the backup file is missing from the node disk")

// ArchiveRequest asks a node to archive a server folder into File.
type ArchiveRequest struct {
	File string `json:"file"`
	// Ignore is the server's ignore list as text (see ParseIgnore). An invalid
	// list is not used and becomes a warning.
	Ignore string `json:"ignore,omitempty"`
	// Database adds a dump of the server's database (Disk.DB) as
	// DatabaseEntry. Agents from before databases ignore it.
	Database bool `json:"database,omitempty"`
}

// ArchiveResult describes a finished archive.
type ArchiveResult struct {
	Size     int64    `json:"size"`
	SHA256   string   `json:"sha256"`
	Warnings []string `json:"warnings"`
	// Unpacked is the bytes of the archived files before compression, for the
	// free-space check of a restore. Agents before this field send 0.
	Unpacked int64 `json:"unpacked,omitempty"`
}

// S3Target is an object in S3-compatible storage, with the settings to reach
// it. The panel sends it with every call that needs it; a node never stores it
// (it holds the secret key).
type S3Target struct {
	Config s3.Config `json:"config"`
	Key    string    `json:"key"`
}

// Source is the backup a restore extracts: the archive in the node's backups
// folder, or else the copy in S3 (downloaded by the node itself).
type Source struct {
	File   string    `json:"file,omitempty"`
	S3     *S3Target `json:"s3,omitempty"`
	SHA256 string    `json:"sha256,omitempty"`
	// Database restores the archive's database dump, if it has one, into the
	// server's database after the files are in place. Without it a dump in the
	// archive is left out with a warning.
	Database bool `json:"database,omitempty"`
}

// Databases dumps and restores servers' databases (pkg/serverdb.Manager).
type Databases interface {
	DumpDatabase(ctx context.Context, serverID string, w io.Writer) error
	RestoreDatabase(ctx context.Context, serverID string, r io.Reader) error
}

// Temporary folders next to the server folders (same file system, so the swap
// is a rename). Recover finishes or rolls back a swap a crash interrupted.
const (
	restorePrefix  = ".restore-"  // the archive is extracted here
	replacedPrefix = ".replaced-" // the old folder, until the new one is in place
)

// Disk is a node's backups folder: <Root>/<server id>/<file>, folders 0700 and
// files 0600, outside every server folder. Its methods are the node side of
// every backup operation; the panel decides when they run.
type Disk struct {
	Root      string                 // <data>/backups
	ServerDir func(id string) string // a server's folder (serverrt.Manager.Dir)
	DB        Databases              // nil: this node has no databases
}

// names are server ids and archive file names; anything else could walk out of
// the folder, so the agent refuses it whatever the panel sends
var nameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func validName(s string) bool { return nameRe.MatchString(s) && !strings.Contains(s, "..") }

func (d Disk) path(serverID, file string) (string, error) {
	if !validName(serverID) || !validName(file) || !strings.HasSuffix(file, ".tar.zst") {
		return "", fmt.Errorf("invalid backup name %q/%q", serverID, file)
	}
	return filepath.Join(d.Root, serverID, file), nil
}

// BackupArchive writes the server's folder to <Root>/<serverID>/<req.File>,
// through a .partial file that is renamed when complete. The caller makes sure
// the server is not writing (save-off) while it runs.
func (d Disk) BackupArchive(ctx context.Context, serverID string, req ArchiveRequest) (ArchiveResult, error) {
	var res ArchiveResult
	final, err := d.path(serverID, req.File)
	if err != nil {
		return res, err
	}
	res.Warnings = []string{}
	ig, err := ParseIgnore(req.Ignore)
	if err != nil {
		res.Warnings = append(res.Warnings, "The ignore list is invalid and was not used: "+err.Error())
		ig = nil
	}
	// backups hold whole worlds and configs: only the node's user may read them
	if err := os.MkdirAll(d.Root, 0o700); err != nil {
		return res, err
	}
	_ = os.Chmod(d.Root, 0o700)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return res, err
	}
	partial := final + ".partial"
	f, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return res, err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(partial)
		}
	}()
	h := sha256.New()
	cw := &countWriter{}
	dump := ""
	if req.Database {
		var warn string
		dump, warn = d.dumpDatabase(ctx, serverID, final+".sql.partial")
		if dump != "" {
			defer os.Remove(dump)
		}
		if warn != "" {
			res.Warnings = append(res.Warnings, warn)
		}
	}
	bw := bufio.NewWriterSize(io.MultiWriter(f, h, cw), 1<<20)
	// progress: the files' bytes read, of the folder's size (one more walk,
	// only when someone listens)
	m := progress.FromContext(ctx, "Archiving", progress.Bytes, 0)
	if m.Active() {
		if n, err := DirSize(d.ServerDir(serverID)); err == nil {
			m.SetTotal(n)
		}
		m.Flush()
	}
	// the index is written alongside (index.go); without one the backup is
	// still complete, browsing it then reads it once
	idxPartial := indexPath(final) + ".partial"
	idx, ierr := os.OpenFile(idxPartial, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	var st Stats
	if ierr == nil {
		defer func() {
			idx.Close()
			os.Remove(idxPartial)
		}()
		st, err = WriteIndexed(d.ServerDir(serverID), ig, &ctxWriter{ctx: ctx, w: bw}, dump, m, idx)
	} else {
		st, err = WriteProgress(d.ServerDir(serverID), ig, &ctxWriter{ctx: ctx, w: bw}, dump, m)
	}
	if err != nil {
		return res, err
	}
	m.Finish()
	if err := bw.Flush(); err != nil {
		return res, err
	}
	if err := f.Sync(); err != nil {
		return res, err
	}
	if err := f.Close(); err != nil {
		return res, err
	}
	if err := os.Rename(partial, final); err != nil {
		return res, err
	}
	ok = true
	if ierr == nil && idx.Close() == nil {
		_ = os.Rename(idxPartial, indexPath(final))
	}
	res.Size, res.SHA256, res.Unpacked = cw.n, hex.EncodeToString(h.Sum(nil)), st.Bytes
	res.Warnings = append(res.Warnings, st.Warnings...)
	return res, nil
}

// BackupStore writes a backup archive the panel already has (an uploaded
// backup, converted by ImportPlan.Write) to <Root>/<serverID>/<file>, through
// a .partial file that is renamed when complete. It returns the archive's
// size and SHA-256.
func (d Disk) BackupStore(ctx context.Context, serverID, file string, r io.Reader) (int64, string, error) {
	return d.store(ctx, serverID, file, r, -1, "")
}

// ErrStoreMismatch: a received archive is not what the panel announced (size
// or SHA-256); nothing was kept.
var ErrStoreMismatch = errors.New("the backup file arrived incomplete or damaged (size or checksum mismatch); nothing was kept")

// BackupReceive is BackupStore for an archive whose size and SHA-256 the
// sender knows (an agent receiving an uploaded backup from the panel): it
// refuses at once when the disk cannot hold size bytes, and keeps the file
// only when exactly size bytes with that SHA-256 arrived.
func (d Disk) BackupReceive(ctx context.Context, serverID, file string, r io.Reader, size int64, sha string) error {
	if size < 0 || len(sha) != 64 {
		return errors.New("the backup's size and SHA-256 are required")
	}
	if err := d.ReceiveSpace(size); err != nil {
		return err
	}
	_, _, err := d.store(ctx, serverID, file, r, size, sha)
	return err
}

// ReceiveSpace refuses (a *SpaceError) when the backups folder's disk cannot
// hold an archive of size bytes, with the usual margin.
func (d Disk) ReceiveSpace(size int64) error {
	if err := os.MkdirAll(d.Root, 0o700); err != nil {
		return err
	}
	free, err := FreeSpace(d.Root)
	if err != nil {
		return nil // unknown: go ahead, a full disk fails the write
	}
	return CheckSpace("the uploaded backup", "this node", size, free, "the backup is "+HumanBytes(size))
}

// store writes r through a .partial file; with want >= 0 the file is kept
// only when it has exactly want bytes and the SHA-256 wantSHA.
func (d Disk) store(ctx context.Context, serverID, file string, r io.Reader, want int64, wantSHA string) (int64, string, error) {
	final, err := d.path(serverID, file)
	if err != nil {
		return 0, "", err
	}
	if err := os.MkdirAll(d.Root, 0o700); err != nil {
		return 0, "", err
	}
	_ = os.Chmod(d.Root, 0o700)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return 0, "", err
	}
	if _, err := os.Lstat(final); err == nil {
		return 0, "", fmt.Errorf("a backup named %s already exists", file)
	}
	partial := final + ".partial"
	f, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, "", err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(partial)
		}
	}()
	h := sha256.New()
	cw := &countWriter{}
	bw := bufio.NewWriterSize(io.MultiWriter(f, h, cw), 1<<20)
	src := r
	if want >= 0 {
		src = io.LimitReader(r, want+1) // more than announced is refused, not stored
	}
	m := progress.FromContext(ctx, "Storing", progress.Bytes, max(want, 0))
	if m.Active() {
		src = m.Reader(src)
	}
	if _, err := io.Copy(&ctxWriter{ctx: ctx, w: bw}, src); err != nil {
		return 0, "", err
	}
	if err := bw.Flush(); err != nil {
		return 0, "", err
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if want >= 0 && (cw.n != want || !strings.EqualFold(sum, wantSHA)) {
		return 0, "", ErrStoreMismatch
	}
	if err := f.Sync(); err != nil {
		return 0, "", err
	}
	if err := f.Close(); err != nil {
		return 0, "", err
	}
	if err := os.Rename(partial, final); err != nil {
		return 0, "", err
	}
	ok = true
	m.Finish()
	return cw.n, sum, nil
}

// dumpDatabase writes the server's database dump to p (0600, in the backups
// folder). A failed dump is a warning: the files are still worth a backup.
func (d Disk) dumpDatabase(ctx context.Context, serverID, p string) (string, string) {
	if d.DB == nil {
		return "", "The database was not backed up: this node cannot dump databases."
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return "", "The database was not backed up: " + err.Error()
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	err = d.DB.DumpDatabase(ctx, serverID, bw)
	if err == nil {
		err = bw.Flush()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(p)
		return "", "The database was not backed up: " + err.Error()
	}
	return p, ""
}

// BackupUpload copies an archive to S3.
func (d Disk) BackupUpload(ctx context.Context, serverID, file string, t S3Target) error {
	p, err := d.path(serverID, file)
	if err != nil {
		return err
	}
	c, err := s3.New(t.Config)
	if err != nil {
		return err
	}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return ErrMissing
	}
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	// pkg/s3 reports the bytes sent to the context's reporter
	return c.Put(ctx, t.Key, f, fi.Size())
}

// BackupRemove deletes an archive and its index; with file "" it deletes
// every archive of the server (the server is being deleted). A missing file
// is not an error, so it also removes the index of a backup that is only in
// S3.
func (d Disk) BackupRemove(_ context.Context, serverID, file string) error {
	if file == "" {
		if !validName(serverID) {
			return fmt.Errorf("invalid server id %q", serverID)
		}
		return os.RemoveAll(filepath.Join(d.Root, serverID))
	}
	p, err := d.path(serverID, file)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	// its index (also kept for a backup that is only in S3)
	if err := os.Remove(indexPath(p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	_ = os.Remove(filepath.Dir(p)) // the server's folder, once it is empty
	return nil
}

// BackupOpen opens an archive for download; it fails with ErrMissing when the
// file is not there.
func (d Disk) BackupOpen(_ context.Context, serverID, file string) (io.ReadCloser, int64, error) {
	p, err := d.path(serverID, file)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, ErrMissing
	}
	if err != nil {
		return nil, 0, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, fi.Size(), nil
}

// open returns the source's archive and its size (-1 if unknown): the file on
// this disk, or else the copy in S3. fromS3 tells which.
func (d Disk) open(ctx context.Context, serverID string, src Source) (r io.ReadCloser, size int64, fromS3 bool, err error) {
	if src.File != "" {
		r, size, err := d.BackupOpen(ctx, serverID, src.File)
		if err == nil || !errors.Is(err, ErrMissing) || src.S3 == nil {
			return r, size, false, err
		}
	}
	if src.S3 == nil {
		return nil, 0, false, errors.New("the backup has no file")
	}
	c, err := s3.New(src.S3.Config)
	if err != nil {
		return nil, 0, true, fmt.Errorf("the backup is in S3, but the S3 settings are incomplete: %w", err)
	}
	r, size, err = c.Get(ctx, src.S3.Key)
	return r, size, true, err
}

// BackupReplace extracts the source next to the server folder, checks its
// checksum and swaps it in. If anything fails before the swap, the server
// keeps its files. The caller makes sure the server is stopped and cannot be
// started meanwhile. It returns the extractor's warnings.
func (d Disk) BackupReplace(ctx context.Context, serverID string, src Source) ([]string, error) {
	if !validName(serverID) {
		return nil, fmt.Errorf("invalid server id %q", serverID)
	}
	dir := d.ServerDir(serverID)
	parent := filepath.Dir(dir)
	tmp := filepath.Join(parent, restorePrefix+serverID)
	old := filepath.Join(parent, replacedPrefix+serverID)
	if err := os.RemoveAll(tmp); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(parent, 0o750); err != nil {
		return nil, err
	}
	if err := os.Mkdir(tmp, 0o750); err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(tmp)
		}
	}()

	r, size, fromS3, err := d.open(ctx, serverID, src)
	if err != nil {
		return nil, err
	}
	// progress: the archive's bytes read (downloaded, for an S3 copy)
	label := "Restoring"
	if fromS3 {
		label = "Downloading from S3 and restoring"
	}
	m := progress.FromContext(ctx, label, progress.Bytes, max(size, 0))
	var in io.Reader = r
	if m.Active() {
		m.Flush()
		in = m.Reader(r)
	}
	hr := &hashReader{r: in, h: sha256.New()}
	// a database dump goes next to the archives, never into the server folder
	dumpPath := ""
	saveDump := func(dr io.Reader) error {
		if err := os.MkdirAll(filepath.Join(d.Root, serverID), 0o700); err != nil {
			return err
		}
		dumpPath = filepath.Join(d.Root, serverID, restorePrefix+"database.sql.partial")
		f, err := os.OpenFile(dumpPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, dr)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		return err
	}
	defer func() {
		if dumpPath != "" {
			os.Remove(dumpPath)
		}
	}()
	st, err := ExtractWithDatabase(hr, tmp, saveDump)
	if err == nil {
		_, err = io.Copy(io.Discard, hr) // the checksum covers the whole file
	}
	r.Close()
	if err != nil {
		return nil, fmt.Errorf("extract: %w", err)
	}
	if src.SHA256 != "" && hex.EncodeToString(hr.h.Sum(nil)) != src.SHA256 {
		return nil, errors.New("the backup file is damaged (checksum mismatch)")
	}
	m.Finish()
	if err := matchOwner(tmp, dir); err != nil {
		return nil, fmt.Errorf("set the owner of the restored files: %w", err)
	}

	// swap: old folder aside, new one in place
	if err := os.RemoveAll(old); err != nil {
		return nil, err
	}
	hadDir := true
	if err := os.Rename(dir, old); errors.Is(err, os.ErrNotExist) {
		hadDir = false
	} else if err != nil {
		return nil, fmt.Errorf("move the old files aside: %w", err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		if hadDir {
			_ = os.Rename(old, dir)
		}
		return nil, fmt.Errorf("move the restored files in place: %w", err)
	}
	ok = true
	if hadDir {
		// a legacy .craterium folder (console log, pidfile) stays with the server
		if _, err := os.Lstat(filepath.Join(old, MetaDir)); err == nil {
			_ = os.Rename(filepath.Join(old, MetaDir), filepath.Join(dir, MetaDir))
		}
		// the restore succeeded; a leftover is removed by the next Recover
		_ = os.RemoveAll(old)
	}
	if w := d.restoreDatabase(ctx, serverID, src.Database, dumpPath); w != "" {
		st.Warnings = append(st.Warnings, w)
	}
	return st.Warnings, nil
}

// restoreDatabase loads the archive's dump into the server's database. The
// files are already restored, so problems become a warning.
func (d Disk) restoreDatabase(ctx context.Context, serverID string, want bool, dump string) string {
	switch {
	case dump == "" && want:
		return "The backup has no database dump; the database was left as it is."
	case dump == "":
		return ""
	case !want:
		return "The backup holds a database dump, but the server's database is off; it was not restored."
	case d.DB == nil:
		return "The backup holds a database dump, but this node cannot restore databases."
	}
	f, err := os.Open(dump)
	if err != nil {
		return "The database was not restored: " + err.Error()
	}
	defer f.Close()
	if err := d.DB.RestoreDatabase(ctx, serverID, bufio.NewReaderSize(f, 1<<20)); err != nil {
		return "The database was not restored: " + err.Error()
	}
	return ""
}

// Recover cleans up after a crash, before servers are started again: partial
// archives are removed, and a restore interrupted in the middle of the swap is
// rolled back (the server folder is missing but the replaced one exists) or
// its leftovers removed.
func (d Disk) Recover(log *slog.Logger) {
	// archives and indexes
	partials, _ := filepath.Glob(filepath.Join(d.Root, "*", "*.partial"))
	for _, p := range partials {
		_ = os.Remove(p)
	}
	parent := filepath.Dir(d.ServerDir("x"))
	recoverStages(parent)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		p := filepath.Join(parent, name)
		switch {
		case strings.HasPrefix(name, replacedPrefix):
			dir := d.ServerDir(strings.TrimPrefix(name, replacedPrefix))
			if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
				if err := os.Rename(p, dir); err == nil {
					log.Warn("rolled back an interrupted restore", "path", dir)
					continue
				}
			}
			_ = os.RemoveAll(p)
		case strings.HasPrefix(name, restorePrefix):
			_ = os.RemoveAll(p)
		}
	}
}

// countWriter counts what is written through it to w (nil: discards).
type countWriter struct {
	w io.Writer
	n int64
}

func (c *countWriter) Write(p []byte) (int, error) {
	if c.w == nil {
		c.n += int64(len(p))
		return len(p), nil
	}
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// ctxWriter stops a long archive when ctx is cancelled.
type ctxWriter struct {
	ctx context.Context
	w   io.Writer
}

func (c *ctxWriter) Write(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.w.Write(p)
}

// hashReader hashes what is read through it.
type hashReader struct {
	r io.Reader
	h hash.Hash
}

func (h *hashReader) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	h.h.Write(p[:n])
	return n, err
}
