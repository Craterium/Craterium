// Package backup runs backups and restores of servers on every node: the
// records, one task per server, pausing saves, uploads to S3-compatible
// storage, retention and the steps of a restore. The archives themselves are
// written and extracted on the server's node (pkg/backupfs: in-process for the
// local node, by the agent for remote ones), so backup bytes never cross the
// panel except when a user downloads one.
//
// One task runs per server at a time (a backup, a restore or a scheduled restart);
// see Lock. While a server runs, saving is paused around the archive (save-off,
// save-all flush, archive, save-on), so the world on disk is consistent.
package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/s3"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Node is what the service needs from the node a server runs on: its runtime
// and its backups folder. nodes.Runtime (local or remote) provides it.
type Node interface {
	Status(id string) (serverrt.State, time.Time)
	Subscribe(id string) (serverrt.Snapshot, <-chan serverrt.Event, func())
	Command(id, line string) error
	CanCommand(id string) bool
	Note(id, format string, a ...any)
	Stop(id string) error
	WaitStopped(id string, d time.Duration) bool
	Start(s *serverrt.Server) error
	// Hold keeps the server from being started until release is called.
	Hold(id, reason string) (release func(), err error)

	// The node's backups folder; see backupfs.Disk for what each one does.
	BackupArchive(ctx context.Context, serverID string, req backupfs.ArchiveRequest) (backupfs.ArchiveResult, error)
	BackupUpload(ctx context.Context, serverID, file string, t backupfs.S3Target) error
	BackupRemove(ctx context.Context, serverID, file string) error
	BackupOpen(ctx context.Context, serverID, file string) (io.ReadCloser, int64, error)
	// BackupReplace swaps the server's folder for the source's contents. The
	// server must be stopped and held.
	BackupReplace(ctx context.Context, serverID string, src backupfs.Source) (warnings []string, err error)
}

// Nodes finds the node of a server; nil when the node has no runtime.
type Nodes func(nodeID string) Node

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
	// Progress of the current step where it can be measured (archive,
	// restore, S3 upload, an upload's conversion); reset by every new step.
	// Remote nodes report it with agents that send progress notifications.
	Progress *progress.Progress `json:"progress,omitempty"`
}

type Service struct {
	st    *store.Store
	nodes Nodes
	log   *slog.Logger

	mu    sync.Mutex
	locks map[string]chan struct{}
	ops   map[string]*Operation
	// backups whose file list a node is reading (paths.go)
	indexJobs map[string]*indexJob

	// waits, shorter in tests
	saveTimeout   time.Duration // for "Saved the game" after save-all flush
	settleTimeout time.Duration // for a starting or stopping server to settle
	stopTimeout   time.Duration // for a server to stop before a restore
	now           func() time.Time

	// Notify gets backup.failed and backup.done (nil: none).
	Notify *notify.Bus
	// Quota checks restores against the server's disk quota (nil: none).
	Quota Quota
}

// Quota is the part of internal/quota a restore needs.
type Quota interface {
	// CheckRestore refuses a backup that does not fit the server's quota:
	// unpacked is what it holds (0 = unknown), packed the archive's size.
	CheckRestore(ctx context.Context, srv *store.Server, unpacked, packed int64) error
	// Changed: the server's files were replaced; measure them again.
	Changed(serverID string)
}

// New creates the service. Each node stores the archives of its servers.
func New(st *store.Store, nodes Nodes, log *slog.Logger) *Service {
	return &Service{
		st: st, nodes: nodes, log: log,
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
		op.Step, op.Progress = step, nil
	}
	s.mu.Unlock()
}

// tracked returns ctx with a progress reporter that shows on the server's
// running task (Operation.Progress).
func (s *Service) tracked(ctx context.Context, id string) context.Context {
	return progress.With(ctx, func(p progress.Progress) {
		s.mu.Lock()
		if op := s.ops[id]; op != nil {
			op.Progress = &p
		}
		s.mu.Unlock()
	})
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

// ErrNoNode: the server's node has no runtime (the local node is turned off,
// or the node was deleted).
var ErrNoNode = Refusal("this server's node has no runtime")

// node returns the node a server runs on.
func (s *Service) node(nodeID string) (Node, error) {
	if s.nodes != nil {
		if n := s.nodes(nodeID); n != nil {
			return n, nil
		}
	}
	return nil, ErrNoNode
}

// nodeOf returns the node of the server with this id.
func (s *Service) nodeOf(ctx context.Context, serverID string) (Node, error) {
	srv, err := s.st.Server(ctx, serverID)
	if err != nil {
		return nil, err
	}
	return s.node(srv.NodeID)
}

// s3Target returns where an object in S3 is, with the current settings, or nil
// when they are incomplete.
func (s *Service) s3Target(ctx context.Context, key string) *backupfs.S3Target {
	kv, err := s.st.Settings(ctx)
	if err != nil {
		return nil
	}
	cfg := LoadS3(kv).Config
	if _, err := s3.New(cfg); err != nil {
		return nil
	}
	return &backupfs.S3Target{Config: cfg, Key: key}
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
	n, err := s.node(req.Server.NodeID)
	if err != nil {
		return nil, err
	}
	unlock, err := s.TryLock(req.Server.ID, Operation{Kind: "backup", Step: "preparing"})
	if err != nil {
		return nil, err
	}
	b, err := s.begin(context.Background(), n, req)
	if err != nil {
		unlock()
		return nil, err
	}
	out := *b // run updates b
	go func() {
		defer unlock()
		_ = s.run(context.Background(), n, req, b)
	}()
	return &out, nil
}

// Run takes a backup and waits for it; it waits for other tasks of the server first.
func (s *Service) Run(ctx context.Context, req Request) (*store.Backup, error) {
	n, err := s.node(req.Server.NodeID)
	if err != nil {
		return nil, err
	}
	unlock, err := s.Lock(ctx, req.Server.ID, Operation{Kind: "backup", Step: "preparing"})
	if err != nil {
		return nil, err
	}
	defer unlock()
	b, err := s.begin(ctx, n, req)
	if err != nil {
		return nil, err
	}
	return b, s.run(ctx, n, req, b)
}

// RunLocked takes a backup and waits for it, for a task that already holds the
// server's lock (TryLock or Lock), such as a software change that must back the
// server up before it touches its files. The task's step reads "backup".
func (s *Service) RunLocked(ctx context.Context, req Request) (*store.Backup, error) {
	n, err := s.node(req.Server.NodeID)
	if err != nil {
		return nil, err
	}
	s.SetStep(req.Server.ID, "backup")
	b, err := s.begin(ctx, n, req)
	if err != nil {
		return nil, err
	}
	return b, s.run(ctx, n, req, b)
}

// CheckSpace reports whether a backup of the server would fit on its node's
// disk (nil when it fits or nothing is known).
func (s *Service) CheckSpace(ctx context.Context, srv *store.Server) error {
	n, err := s.node(srv.NodeID)
	if err != nil {
		return err
	}
	return s.checkBackupSpace(ctx, n, srv.ID)
}

// begin checks the limit and inserts the row. The caller holds the server lock.
func (s *Service) begin(ctx context.Context, n Node, req Request) (*store.Backup, error) {
	switch st, _ := n.Status(req.Server.ID); st {
	case serverrt.StateInstalling:
		return nil, Refusal("the server is installing; back it up once the install finished")
	case serverrt.StateUnknown:
		return nil, Refusal("the node is offline: its agent is not connected")
	}
	if req.Kind == store.BackupManual {
		if err := s.checkManualLimit(ctx, req.Server.ID); err != nil {
			return nil, err
		}
	}
	if err := s.checkBackupSpace(ctx, n, req.Server.ID); err != nil {
		return nil, err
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

// checkManualLimit refuses another manual backup when the manual ones alone
// reach the per-server limit (retention never deletes them).
func (s *Service) checkManualLimit(ctx context.Context, serverID string) error {
	limit := s.MaxPerServer(ctx)
	if limit <= 0 {
		return nil
	}
	list, err := s.st.Backups(ctx, serverID)
	if err != nil {
		return err
	}
	manual := 0
	for _, b := range list {
		if b.Kind == store.BackupManual && b.Status != store.BackupFailed {
			manual++
		}
	}
	if manual >= limit {
		return fmt.Errorf("%w (%d); delete an older manual backup first", ErrLimit, limit)
	}
	return nil
}

// run archives, uploads and prunes; it records the outcome in b. The caller holds
// the server lock.
func (s *Service) run(ctx context.Context, n Node, req Request, b *store.Backup) error {
	id := req.Server.ID
	start := time.Now()
	n.Note(id, "Backup started (%s).", b.Kind)
	err := s.archive(ctx, n, req.Server, b)
	if err == nil {
		s.upload(ctx, n, b)
	}
	if err != nil {
		b.Status, b.Error = store.BackupFailed, err.Error()
		n.Note(id, "\x1b[31mBackup failed:\x1b[0m %v", err)
		s.log.Warn("backup failed", "server", id, "backup", b.ID, "err", err)
		s.Notify.Publish(notify.Event{Type: notify.BackupFailed, ServerID: id, Message: kindLabel(b.Kind) + " backup: " + err.Error()})
	} else {
		b.Status = store.BackupDone
		n.Note(id, "Backup done: %s in %s.", humanBytes(b.Size), time.Since(start).Round(time.Second))
		s.log.Info("backup done", "server", id, "backup", b.ID, "size", b.Size, "took", time.Since(start).Round(time.Millisecond))
		s.Notify.Publish(notify.Event{Type: notify.BackupDone, ServerID: id,
			Message: fmt.Sprintf("%s backup: %s in %s.", kindLabel(b.Kind), humanBytes(b.Size), time.Since(start).Round(time.Second))})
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

func (s *Service) archive(ctx context.Context, n Node, srv *store.Server, b *store.Backup) error {
	state, err := s.settle(ctx, n, srv.ID)
	if err != nil {
		return err
	}
	ignore, err := s.st.BackupIgnore(ctx, srv.ID)
	if err != nil {
		return err
	}
	if state == serverrt.StateRunning && srv.Kind != "proxy" {
		s.SetStep(srv.ID, "saving")
		resume := s.pauseSaving(ctx, n, srv.ID, b)
		defer resume()
	}

	s.SetStep(srv.ID, "archiving")
	file := b.CreatedAt.Format("20060102-150405") + "-" + b.ID + ".tar.zst"
	res, err := n.BackupArchive(s.tracked(ctx, srv.ID), srv.ID, backupfs.ArchiveRequest{File: file, Ignore: ignore, Database: s.withDatabase(ctx, srv.ID, true)})
	if err != nil {
		return err
	}
	b.File, b.Size, b.SHA256, b.Unpacked = file, res.Size, res.SHA256, res.Unpacked
	b.Warnings = append(b.Warnings, res.Warnings...)
	return nil
}

// settle waits while the server starts or stops, and refuses while it installs.
func (s *Service) settle(ctx context.Context, n Node, id string) (serverrt.State, error) {
	deadline := time.Now().Add(s.settleTimeout)
	for {
		st, _ := n.Status(id)
		switch st {
		case serverrt.StateInstalling:
			return st, errors.New("the server is installing")
		case serverrt.StateUnknown:
			return st, errors.New("the node is offline: its agent is not connected")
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
func (s *Service) pauseSaving(ctx context.Context, n Node, id string, b *store.Backup) (resume func()) {
	if !n.CanCommand(id) {
		b.Warnings = append(b.Warnings, "The server cannot receive console commands (reconnected after a panel restart on Windows), so saving was not paused; world files may be inconsistent.")
		return func() {}
	}
	_, events, cancel := n.Subscribe(id)
	defer cancel()
	if err := n.Command(id, "save-off"); err != nil {
		b.Warnings = append(b.Warnings, "Could not pause saving: "+err.Error())
		return func() {}
	}
	resume = func() {
		if err := n.Command(id, "save-on"); err != nil && !errors.Is(err, serverrt.ErrNotRunning) {
			s.log.Warn("save-on after backup", "server", id, "err", err)
			n.Note(id, "\x1b[31mCould not turn saving back on:\x1b[0m %v. Run save-on in the console.", err)
		}
	}
	if err := n.Command(id, "save-all flush"); err != nil {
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

// upload has the node copy a finished archive to S3 when it is configured.
// Upload problems become warnings: the archive on the node is still a good backup.
func (s *Service) upload(ctx context.Context, n Node, b *store.Backup) {
	c, cfg, err := s.s3Client(ctx)
	if err != nil {
		b.Warnings = append(b.Warnings, "Not uploaded to S3: "+err.Error())
		return
	}
	if c == nil {
		return
	}
	s.SetStep(b.ServerID, "uploading")
	key := remoteKey(cfg.Prefix, b.ServerID, b.File)
	if err := n.BackupUpload(s.tracked(ctx, b.ServerID), b.ServerID, b.File, backupfs.S3Target{Config: cfg.Config, Key: key}); err != nil {
		b.Warnings = append(b.Warnings, "Upload to S3 failed, the backup is only on the node disk: "+err.Error())
		return
	}
	b.RemoteKey = key
	if !cfg.KeepLocal {
		if err := n.BackupRemove(ctx, b.ServerID, b.File); err == nil {
			b.File = ""
		} else {
			b.Warnings = append(b.Warnings, "Uploaded to S3, but the copy on the node disk could not be removed: "+err.Error())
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
	if b.File != "" {
		n, err := s.nodeOf(ctx, b.ServerID)
		if err == nil {
			err = n.BackupRemove(ctx, b.ServerID, b.File)
		}
		if err != nil {
			return Refusal("could not delete the file on the node: " + err.Error())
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
		s.dropIndex(ctx, b)
	}
	if err := s.st.DeleteBackup(ctx, b.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		return err
	}
	return nil
}

// DeleteServer removes every backup of a server that is being deleted, on its
// node and in S3. It fails with ErrBusy while a task runs for the server.
// Files that cannot be deleted (the node is offline, S3 fails) are logged and
// left behind; the records go with the server either way.
func (s *Service) DeleteServer(ctx context.Context, srv *store.Server) error {
	unlock, err := s.TryLock(srv.ID, Operation{Kind: "delete"})
	if err != nil {
		return err
	}
	defer func() {
		unlock()
		s.mu.Lock()
		delete(s.locks, srv.ID)
		s.mu.Unlock()
	}()
	list, err := s.st.Backups(ctx, srv.ID)
	if err != nil {
		return err
	}
	for _, b := range list {
		if b.RemoteKey == "" {
			continue
		}
		c, err := s.s3For(ctx)
		if err == nil {
			err = c.Delete(ctx, b.RemoteKey)
		}
		if err != nil {
			s.log.Warn("delete backup of deleted server from S3", "server", srv.ID, "backup", b.ID, "key", b.RemoteKey, "err", err)
		}
	}
	n, err := s.node(srv.NodeID)
	if err == nil {
		err = n.BackupRemove(ctx, srv.ID, "")
	}
	if err != nil {
		return fmt.Errorf("delete the backups on the node: %w", err)
	}
	return nil
}

// Open returns a backup's archive for download: from the node, or else from
// S3. size is -1 when unknown.
func (s *Service) Open(ctx context.Context, b *store.Backup) (r io.ReadCloser, size int64, err error) {
	if b.File != "" {
		n, err := s.nodeOf(ctx, b.ServerID)
		if err != nil {
			return nil, 0, err
		}
		r, size, err := n.BackupOpen(ctx, b.ServerID, b.File)
		switch {
		case err == nil:
			return r, size, nil
		case !errors.Is(err, backupfs.ErrMissing):
			return nil, 0, err
		case b.RemoteKey == "":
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

// Recover marks backups that were running when the panel stopped as failed.
// Partial files and interrupted restores are cleaned up by each node
// (backupfs.Disk.Recover) before its servers start.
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
}

// ---- helpers ----

func kindLabel(kind string) string {
	switch kind {
	case store.BackupScheduled:
		return "Scheduled"
	case store.BackupSafety:
		return "Safety"
	}
	return "Manual"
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
