// Package backup archives server folders as tar.zst on the node disk, optionally
// uploads them to S3-compatible storage, applies retention and restores them.
//
// One task runs per server at a time (a backup, a restore or a scheduled restart);
// see Lock. While a server runs, saving is paused around the archive (save-off,
// save-all flush, archive, save-on), so the world on disk is consistent.
package backup

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/s3"
	"github.com/Craterium/Craterium/internal/serverrt"
	"github.com/Craterium/Craterium/internal/store"
)

// Runtime is what the service needs from the process manager (serverrt.Manager).
type Runtime interface {
	Dir(id string) string
	Status(id string) (serverrt.State, time.Time)
	Subscribe(id string) (serverrt.Snapshot, <-chan serverrt.Event, func())
	Command(id, line string) error
	CanCommand(id string) bool
	Note(id, format string, a ...any)
	Stop(id string) error
	WaitStopped(id string, d time.Duration) bool
	Start(s *store.Server) error
	Hold(id, reason string) (release func(), err error)
}

var (
	// ErrBusy: another backup, restore or scheduled restart runs for the server.
	ErrBusy = errors.New("a backup, restore or scheduled restart is already running for this server")
	// ErrLimit: the server has as many manual backups as the per-server limit allows.
	ErrLimit = errors.New("the server has reached the backup limit")
)

// Refusal is an error meant for the person who asked (the server installs, the
// file is missing, ...); the HTTP API shows it as it is.
type Refusal string

func (r Refusal) Error() string { return string(r) }

const (
	// SafetyKeep is how many safety backups (taken before restores) are kept per server.
	SafetyKeep = 3
	// failedKeep is how many failed backups stay listed per server.
	failedKeep = 5
)

// Operation is the task currently running for a server.
type Operation struct {
	Kind      string    `json:"kind"` // backup, restore, restart
	BackupID  string    `json:"backup_id,omitempty"`
	Step      string    `json:"step"`
	StartedAt time.Time `json:"started_at"`
}

type Service struct {
	st  *store.Store
	rt  Runtime
	log *slog.Logger
	dir string // <data>/backups

	mu    sync.Mutex
	locks map[string]chan struct{}
	ops   map[string]*Operation

	// waits, shorter in tests
	saveTimeout   time.Duration // for "Saved the game" after save-all flush
	settleTimeout time.Duration // for a starting or stopping server to settle
	stopTimeout   time.Duration // for a server to stop before a restore
	now           func() time.Time
}

// New creates the service. Backups are stored in <dataDir>/backups/<server id>.
func New(st *store.Store, rt Runtime, log *slog.Logger, dataDir string) *Service {
	return &Service{
		st: st, rt: rt, log: log, dir: filepath.Join(dataDir, "backups"),
		locks: map[string]chan struct{}{}, ops: map[string]*Operation{},
		saveTimeout: 2 * time.Minute, settleTimeout: 3 * time.Minute, stopTimeout: 75 * time.Second, now: time.Now,
	}
}

// ---- one task per server ----

func (s *Service) lockChan(id string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.locks[id]
	if !ok {
		c = make(chan struct{}, 1)
		s.locks[id] = c
	}
	return c
}

func (s *Service) unlockFn(id string, c chan struct{}) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			delete(s.ops, id)
			s.mu.Unlock()
			<-c
		})
	}
}

// Lock waits until no other task runs for the server and registers op.
func (s *Service) Lock(ctx context.Context, id string, op Operation) (unlock func(), err error) {
	c := s.lockChan(id)
	select {
	case c <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	s.setOp(id, op)
	return s.unlockFn(id, c), nil
}

// TryLock is Lock without waiting; it fails with ErrBusy.
func (s *Service) TryLock(id string, op Operation) (unlock func(), err error) {
	c := s.lockChan(id)
	select {
	case c <- struct{}{}:
	default:
		return nil, ErrBusy
	}
	s.setOp(id, op)
	return s.unlockFn(id, c), nil
}

func (s *Service) setOp(id string, op Operation) {
	if op.StartedAt.IsZero() {
		op.StartedAt = time.Now().UTC()
	}
	s.mu.Lock()
	s.ops[id] = &op
	s.mu.Unlock()
}

// SetStep updates the step shown for the server's running task.
func (s *Service) SetStep(id, step string) {
	s.mu.Lock()
	if op := s.ops[id]; op != nil {
		op.Step = step
	}
	s.mu.Unlock()
}

// Current returns the task running for the server, or nil.
func (s *Service) Current(id string) *Operation {
	s.mu.Lock()
	defer s.mu.Unlock()
	if op := s.ops[id]; op != nil {
		c := *op
		return &c
	}
	return nil
}

// ---- settings ----

// S3Settings is the optional upload target, as stored in the panel settings.
type S3Settings struct {
	Enabled   bool
	Config    s3.Config
	Prefix    string
	KeepLocal bool
}

// LoadS3 reads the S3 settings.
func LoadS3(kv map[string]string) S3Settings {
	return S3Settings{
		Enabled: kv[store.SettingS3Enabled] == "true",
		Config: s3.Config{
			Endpoint:  kv[store.SettingS3Endpoint],
			Region:    kv[store.SettingS3Region],
			Bucket:    kv[store.SettingS3Bucket],
			AccessKey: kv[store.SettingS3AccessKey],
			SecretKey: kv[store.SettingS3SecretKey],
			PathStyle: kv[store.SettingS3PathStyle] == "true",
		},
		Prefix:    kv[store.SettingS3Prefix],
		KeepLocal: kv[store.SettingS3KeepLocal] != "false",
	}
}

// s3Client returns the configured S3 client, or nil when S3 is off.
func (s *Service) s3Client(ctx context.Context) (*s3.Client, S3Settings, error) {
	kv, err := s.st.Settings(ctx)
	if err != nil {
		return nil, S3Settings{}, err
	}
	cfg := LoadS3(kv)
	if !cfg.Enabled {
		return nil, cfg, nil
	}
	c, err := s3.New(cfg.Config)
	return c, cfg, err
}

// s3For returns a client for an object that is already in S3, whether or not
// uploads are still enabled.
func (s *Service) s3For(ctx context.Context) (*s3.Client, error) {
	kv, err := s.st.Settings(ctx)
	if err != nil {
		return nil, err
	}
	c, err := s3.New(LoadS3(kv).Config)
	if err != nil {
		return nil, Refusal("the backup is in S3, but the S3 settings are incomplete: " + err.Error())
	}
	return c, nil
}

// MaxPerServer is the global limit of backups per server (0 = no limit).
func (s *Service) MaxPerServer(ctx context.Context) int {
	kv, err := s.st.Settings(ctx)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(kv[store.SettingBackupMax])
	return max(n, 0)
}

func remoteKey(prefix, serverID, file string) string {
	return strings.TrimLeft(path.Join("/", prefix, serverID, file), "/")
}

// LocalPath is where a backup's file lives on the node disk ("" if it is not there).
func (s *Service) LocalPath(b *store.Backup) string {
	if b.File == "" {
		return ""
	}
	return filepath.Join(s.dir, b.ServerID, b.File)
}

// ---- creating backups ----

// Request describes a backup to take.
type Request struct {
	Server     *store.Server
	Kind       string // store.BackupManual, BackupScheduled, BackupSafety
	ScheduleID string
	Keep       int // scheduled: newest backups of the schedule to keep (0 = all)
	Note       string
	CreatedBy  string

	protect string // a backup retention must not delete (the one being restored)
}

// Start begins a backup in the background and returns its row (status running).
// It fails with ErrBusy while another task runs for the server.
func (s *Service) Start(req Request) (*store.Backup, error) {
	unlock, err := s.TryLock(req.Server.ID, Operation{Kind: "backup", Step: "preparing"})
	if err != nil {
		return nil, err
	}
	b, err := s.begin(context.Background(), req)
	if err != nil {
		unlock()
		return nil, err
	}
	out := *b // run updates b
	go func() {
		defer unlock()
		_ = s.run(context.Background(), req, b)
	}()
	return &out, nil
}

// Run takes a backup and waits for it; it waits for other tasks of the server first.
func (s *Service) Run(ctx context.Context, req Request) (*store.Backup, error) {
	unlock, err := s.Lock(ctx, req.Server.ID, Operation{Kind: "backup", Step: "preparing"})
	if err != nil {
		return nil, err
	}
	defer unlock()
	b, err := s.begin(ctx, req)
	if err != nil {
		return nil, err
	}
	return b, s.run(ctx, req, b)
}

// begin checks the limit and inserts the row. The caller holds the server lock.
func (s *Service) begin(ctx context.Context, req Request) (*store.Backup, error) {
	if st, _ := s.rt.Status(req.Server.ID); st == serverrt.StateInstalling {
		return nil, Refusal("the server is installing; back it up once the install finished")
	}
	if limit := s.MaxPerServer(ctx); limit > 0 && req.Kind == store.BackupManual {
		list, err := s.st.Backups(ctx, req.Server.ID)
		if err != nil {
			return nil, err
		}
		manual := 0
		for _, b := range list {
			if b.Kind == store.BackupManual && b.Status != store.BackupFailed {
				manual++
			}
		}
		if manual >= limit {
			return nil, fmt.Errorf("%w (%d); delete an older manual backup first", ErrLimit, limit)
		}
	}
	b := &store.Backup{ServerID: req.Server.ID, ScheduleID: req.ScheduleID, Kind: req.Kind, Note: req.Note, CreatedBy: req.CreatedBy,
		CreatedAt: s.now().UTC().Truncate(time.Second), Warnings: []string{}}
	if err := s.st.CreateBackup(ctx, b); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if op := s.ops[req.Server.ID]; op != nil && op.Kind == "backup" {
		op.BackupID = b.ID
	}
	s.mu.Unlock()
	return b, nil
}

// run archives, uploads and prunes; it records the outcome in b. The caller holds
// the server lock.
func (s *Service) run(ctx context.Context, req Request, b *store.Backup) error {
	id := req.Server.ID
	start := time.Now()
	s.rt.Note(id, "Backup started (%s).", b.Kind)
	err := s.archive(ctx, req.Server, b)
	if err == nil {
		s.upload(ctx, b)
	}
	if err != nil {
		b.Status, b.Error = store.BackupFailed, err.Error()
		s.rt.Note(id, "\x1b[31mBackup failed:\x1b[0m %v", err)
		s.log.Warn("backup failed", "server", id, "backup", b.ID, "err", err)
	} else {
		b.Status = store.BackupDone
		s.rt.Note(id, "Backup done: %s in %s.", humanBytes(b.Size), time.Since(start).Round(time.Second))
		s.log.Info("backup done", "server", id, "backup", b.ID, "size", b.Size, "took", time.Since(start).Round(time.Millisecond))
	}
	// the outcome must be stored even when ctx was cancelled
	fctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if ferr := s.st.FinishBackup(fctx, b); ferr != nil {
		s.log.Error("store backup result", "backup", b.ID, "err", ferr)
	}
	s.prune(fctx, id, b, req.Keep, req.protect)
	return err
}

func (s *Service) archive(ctx context.Context, srv *store.Server, b *store.Backup) error {
	state, err := s.settle(ctx, srv.ID)
	if err != nil {
		return err
	}
	// backups hold whole worlds and configs: only the panel user may read them
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	_ = os.Chmod(s.dir, 0o700)
	dir := filepath.Join(s.dir, srv.ID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	ignoreText, err := s.st.BackupIgnore(ctx, srv.ID)
	if err != nil {
		return err
	}
	ig, err := ParseIgnore(ignoreText)
	if err != nil {
		b.Warnings = append(b.Warnings, "The ignore list is invalid and was not used: "+err.Error())
		ig = nil
	}

	if state == serverrt.StateRunning && srv.Kind != "proxy" {
		s.SetStep(srv.ID, "saving")
		resume := s.pauseSaving(ctx, srv.ID, b)
		defer resume()
	}

	s.SetStep(srv.ID, "archiving")
	b.File = b.CreatedAt.Format("20060102-150405") + "-" + b.ID + ".tar.zst"
	final := filepath.Join(dir, b.File)
	partial := final + ".partial"
	f, err := os.OpenFile(partial, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			f.Close()
			os.Remove(partial)
			b.File = ""
		}
	}()
	h := sha256.New()
	cw := &countWriter{}
	bw := bufio.NewWriterSize(io.MultiWriter(f, h, cw), 1<<20)
	st, err := Write(s.rt.Dir(srv.ID), ig, &ctxWriter{ctx: ctx, w: bw})
	if err != nil {
		return err
	}
	if err := bw.Flush(); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(partial, final); err != nil {
		return err
	}
	ok = true
	b.Size, b.SHA256 = cw.n, hex.EncodeToString(h.Sum(nil))
	b.Warnings = append(b.Warnings, st.Warnings...)
	return nil
}

// settle waits while the server starts or stops, and refuses while it installs.
func (s *Service) settle(ctx context.Context, id string) (serverrt.State, error) {
	deadline := time.Now().Add(s.settleTimeout)
	for {
		st, _ := s.rt.Status(id)
		switch st {
		case serverrt.StateInstalling:
			return st, errors.New("the server is installing")
		case serverrt.StateStarting, serverrt.StateStopping:
			if time.Now().After(deadline) {
				return st, fmt.Errorf("the server is still %s after %s", st, s.settleTimeout)
			}
			select {
			case <-ctx.Done():
				return st, ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		default:
			return st, nil
		}
	}
}

var (
	ansiRe  = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	savedRe = regexp.MustCompile(`:\s*Saved the (game|world)\s*$`)
)

// pauseSaving turns off autosave and flushes the world, so the files do not change
// while they are archived. The returned func turns saving back on; it must be
// called whatever happens. Problems become warnings on b: a backup of a world
// that could not be flushed is still better than none.
func (s *Service) pauseSaving(ctx context.Context, id string, b *store.Backup) (resume func()) {
	if !s.rt.CanCommand(id) {
		b.Warnings = append(b.Warnings, "The server cannot receive console commands (reconnected after a panel restart on Windows), so saving was not paused; world files may be inconsistent.")
		return func() {}
	}
	_, events, cancel := s.rt.Subscribe(id)
	defer cancel()
	if err := s.rt.Command(id, "save-off"); err != nil {
		b.Warnings = append(b.Warnings, "Could not pause saving: "+err.Error())
		return func() {}
	}
	resume = func() {
		if err := s.rt.Command(id, "save-on"); err != nil && !errors.Is(err, serverrt.ErrNotRunning) {
			s.log.Warn("save-on after backup", "server", id, "err", err)
			s.rt.Note(id, "\x1b[31mCould not turn saving back on:\x1b[0m %v. Run save-on in the console.", err)
		}
	}
	if err := s.rt.Command(id, "save-all flush"); err != nil {
		b.Warnings = append(b.Warnings, "Could not flush the world: "+err.Error())
		return resume
	}
	timeout := time.After(s.saveTimeout)
	for {
		select {
		case ev := <-events:
			if ev.Type == "line" && savedRe.MatchString(ansiRe.ReplaceAllString(ev.Line, "")) {
				return resume
			}
			if ev.Type == "state" && ev.State != serverrt.StateRunning {
				b.Warnings = append(b.Warnings, "The server stopped while the world was being saved.")
				return resume
			}
		case <-timeout:
			b.Warnings = append(b.Warnings, fmt.Sprintf("The server did not confirm saving within %s; the backup was taken anyway.", s.saveTimeout))
			return resume
		case <-ctx.Done():
			return resume
		}
	}
}

// upload copies a finished archive to S3 when it is configured. Upload problems
// become warnings: the local archive is still a good backup.
func (s *Service) upload(ctx context.Context, b *store.Backup) {
	c, cfg, err := s.s3Client(ctx)
	if err != nil {
		b.Warnings = append(b.Warnings, "Not uploaded to S3: "+err.Error())
		return
	}
	if c == nil {
		return
	}
	s.SetStep(b.ServerID, "uploading")
	f, err := os.Open(s.LocalPath(b))
	if err != nil {
		b.Warnings = append(b.Warnings, "Not uploaded to S3: "+err.Error())
		return
	}
	defer f.Close()
	key := remoteKey(cfg.Prefix, b.ServerID, b.File)
	if err := c.Put(ctx, key, f, b.Size); err != nil {
		b.Warnings = append(b.Warnings, "Upload to S3 failed, the backup is only on the node disk: "+err.Error())
		return
	}
	b.RemoteKey = key
	if !cfg.KeepLocal {
		f.Close()
		if err := os.Remove(s.LocalPath(b)); err == nil {
			b.File = ""
		}
	}
}

// ---- retention ----

// prune applies retention after a backup: the schedule's keep count, SafetyKeep,
// failedKeep and the global per-server limit. Manual backups are only deleted by
// hand; the backup just made is never deleted.
func (s *Service) prune(ctx context.Context, serverID string, made *store.Backup, keep int, protect string) {
	list, err := s.st.Backups(ctx, serverID) // newest first
	if err != nil {
		s.log.Warn("prune backups", "server", serverID, "err", err)
		return
	}
	var drop []*store.Backup
	dropped := map[string]bool{}
	mark := func(b *store.Backup) {
		if b.ID != made.ID && b.ID != protect && !dropped[b.ID] {
			dropped[b.ID] = true
			drop = append(drop, b)
		}
	}
	nSched, nSafety, nFailed := 0, 0, 0
	for _, b := range list {
		switch {
		case b.Status == store.BackupRunning:
		case b.Status == store.BackupFailed:
			if nFailed++; nFailed > failedKeep {
				mark(b)
			}
		case b.Kind == store.BackupSafety:
			if nSafety++; nSafety > SafetyKeep {
				mark(b)
			}
		case keep > 0 && made.ScheduleID != "" && b.ScheduleID == made.ScheduleID:
			if nSched++; nSched > keep {
				mark(b)
			}
		}
	}
	if limit := s.MaxPerServer(ctx); limit > 0 {
		done := 0
		for _, b := range list {
			if b.Status == store.BackupDone && !dropped[b.ID] {
				done++
			}
		}
		for i := len(list) - 1; i >= 0 && done > limit; i-- {
			if b := list[i]; b.Status == store.BackupDone && b.Kind != store.BackupManual && !dropped[b.ID] && b.ID != made.ID && b.ID != protect {
				mark(b)
				done--
			}
		}
	}
	for _, b := range drop {
		if err := s.remove(ctx, b); err != nil {
			s.log.Warn("prune backup", "server", serverID, "backup", b.ID, "err", err)
		}
	}
}

// Delete removes a backup from the disk, from S3 and from the list.
func (s *Service) Delete(ctx context.Context, b *store.Backup) error {
	if b.Status == store.BackupRunning {
		return ErrBusy
	}
	if op := s.Current(b.ServerID); op != nil && op.BackupID == b.ID {
		return ErrBusy
	}
	return s.remove(ctx, b)
}

func (s *Service) remove(ctx context.Context, b *store.Backup) error {
	if p := s.LocalPath(b); p != "" {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if b.RemoteKey != "" {
		c, err := s.s3For(ctx)
		if err == nil {
			err = c.Delete(ctx, b.RemoteKey)
		}
		if err != nil {
			// keep the row so the object is not forgotten; a retry deletes it
			_ = s.st.SetBackupLocation(ctx, b.ID, "", b.RemoteKey)
			return Refusal("could not delete the copy in S3: " + err.Error())
		}
	}
	if err := s.st.DeleteBackup(ctx, b.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

// DeleteServer removes every backup of a server that is being deleted. It fails
// with ErrBusy while a task runs for the server. S3 objects that cannot be
// deleted are logged and left behind.
func (s *Service) DeleteServer(ctx context.Context, serverID string) error {
	unlock, err := s.TryLock(serverID, Operation{Kind: "delete"})
	if err != nil {
		return err
	}
	defer func() {
		unlock()
		s.mu.Lock()
		delete(s.locks, serverID)
		s.mu.Unlock()
	}()
	list, err := s.st.Backups(ctx, serverID)
	if err != nil {
		return err
	}
	for _, b := range list {
		if err := s.remove(ctx, b); err != nil {
			s.log.Warn("delete backup of deleted server", "server", serverID, "backup", b.ID, "key", b.RemoteKey, "err", err)
		}
	}
	return os.RemoveAll(filepath.Join(s.dir, serverID))
}

// Open returns a backup's archive for download, from the disk or else from S3.
// size is -1 when unknown; modTime is zero for S3.
func (s *Service) Open(ctx context.Context, b *store.Backup) (r io.ReadCloser, size int64, err error) {
	if p := s.LocalPath(b); p != "" {
		f, err := os.Open(p)
		if err == nil {
			fi, err := f.Stat()
			if err != nil {
				f.Close()
				return nil, 0, err
			}
			return f, fi.Size(), nil
		}
		if b.RemoteKey == "" {
			return nil, 0, Refusal("the backup file is missing from the node disk")
		}
	}
	if b.RemoteKey == "" {
		return nil, 0, Refusal("the backup has no file")
	}
	c, err := s.s3For(ctx)
	if err != nil {
		return nil, 0, err
	}
	return c.Get(ctx, b.RemoteKey)
}

// Recover cleans up after a panel that stopped in the middle of a task: running
// backups become failed and their partial files are removed.
func (s *Service) Recover(ctx context.Context) {
	list, err := s.st.RunningBackups(ctx)
	if err != nil {
		s.log.Warn("recover backups", "err", err)
		return
	}
	for _, b := range list {
		b.Status, b.Error = store.BackupFailed, "The panel stopped while this backup was running."
		b.File, b.RemoteKey = "", ""
		_ = s.st.FinishBackup(ctx, b)
	}
	partials, _ := filepath.Glob(filepath.Join(s.dir, "*", "*.partial"))
	for _, p := range partials {
		_ = os.Remove(p)
	}
	s.recoverSwaps()
}

// ---- helpers ----

type countWriter struct{ n int64 }

func (c *countWriter) Write(p []byte) (int, error) {
	c.n += int64(len(p))
	return len(p), nil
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

func humanBytes(n int64) string {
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
