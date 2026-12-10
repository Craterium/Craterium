package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"time"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Browsing a backup and restoring single files or folders from it. The node
// does the reading (pkg/backupfs: the archive's index, then only the frames
// that hold the chosen files); the panel decides who may, checks the
// server's state, the quota and the disk, takes the safety backup and keeps
// one task per server, as for a full restore.

// BrowseNode is a node that can browse backups: nodes.Local, and remote
// nodes whose agent announces it.
type BrowseNode interface {
	BackupIndex(ctx context.Context, serverID string, src backupfs.Source) (backupfs.IndexInfo, error)
	BackupBrowse(ctx context.Context, serverID string, req backupfs.BrowseRequest) (backupfs.BrowseResult, error)
	BackupRestorePaths(ctx context.Context, serverID string, req backupfs.RestorePathsRequest) (backupfs.RestorePathsResult, error)
	BackupReadTo(ctx context.Context, serverID string, src backupfs.Source, p string, limit int64, w io.Writer) error
	BackupZipTo(ctx context.Context, serverID string, src backupfs.Source, paths []string, w io.Writer) error
}

// browseChecker is a remote node, whose agent may be too old to browse.
type browseChecker interface{ CanBrowseBackups() bool }

// ErrBrowseTooOld: the node's agent cannot browse backups.
var ErrBrowseTooOld = Refusal("the agent on this server's node is too old to browse backups; update it (Settings, Updates)")

// ErrNotIndexed: a request that needs the backup's file list came before it
// was read (the browser lists a folder first, which starts reading it).
var ErrNotIndexed = Refusal("the file list of this backup has not been read yet; open the backup's file browser first")

// browseNode returns the server's node, if it can browse backups.
func (s *Service) browseNode(srv *store.Server, b *store.Backup) (Node, BrowseNode, error) {
	if b.ServerID != srv.ID {
		return nil, nil, Refusal("the backup belongs to another server")
	}
	if b.Status != store.BackupDone {
		return nil, nil, Refusal("only finished backups can be browsed")
	}
	n, err := s.node(srv.NodeID)
	if err != nil {
		return nil, nil, err
	}
	if st, _ := n.Status(srv.ID); st == serverrt.StateUnknown {
		return nil, nil, Refusal("the node is offline: its agent is not connected")
	}
	bn, ok := n.(BrowseNode)
	if !ok {
		return nil, nil, ErrBrowseTooOld
	}
	if c, ok := n.(browseChecker); ok && !c.CanBrowseBackups() {
		return nil, nil, ErrBrowseTooOld
	}
	return n, bn, nil
}

// source is where a backup's archive is: on the node, and/or in S3.
func (s *Service) source(ctx context.Context, b *store.Backup) backupfs.Source {
	src := backupfs.Source{File: b.File, SHA256: b.SHA256}
	if b.RemoteKey != "" {
		src.S3 = s.s3Target(ctx, b.RemoteKey)
	}
	return src
}

// ---- the index ----

// IndexStatus says that a backup's file list is being read.
type IndexStatus struct {
	StartedAt time.Time          `json:"started_at"`
	Progress  *progress.Progress `json:"progress,omitempty"`
}

type indexJob struct {
	status IndexStatus
	err    error
	done   bool
}

// maxIndexJobs bounds the backups read at the same time across all nodes:
// each one reads a whole archive.
const maxIndexJobs = 4

// indexState returns the running job for backup id, or the error of one
// that failed (once; the next request tries again).
func (s *Service) indexState(id string) (*IndexStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.indexJobs[id]
	switch {
	case j == nil:
		return nil, nil
	case !j.done:
		st := j.status
		return &st, nil
	}
	delete(s.indexJobs, id)
	return nil, j.err
}

// startIndex has the node read the backup's file list in the background.
func (s *Service) startIndex(srv *store.Server, b *store.Backup, bn BrowseNode, src backupfs.Source) (*IndexStatus, error) {
	s.mu.Lock()
	if s.indexJobs == nil {
		s.indexJobs = map[string]*indexJob{}
	}
	if j := s.indexJobs[b.ID]; j != nil && !j.done {
		st := j.status
		s.mu.Unlock()
		return &st, nil
	}
	running := 0
	for _, j := range s.indexJobs {
		if !j.done {
			running++
		}
	}
	if running >= maxIndexJobs {
		s.mu.Unlock()
		return nil, Refusal("other backups are being read right now; try again in a minute")
	}
	j := &indexJob{status: IndexStatus{StartedAt: time.Now().UTC()}}
	s.indexJobs[b.ID] = j
	st := j.status
	s.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
		defer cancel()
		ctx = progress.With(ctx, func(p progress.Progress) {
			s.mu.Lock()
			j.status.Progress = &p
			s.mu.Unlock()
		})
		info, err := bn.BackupIndex(ctx, srv.ID, src)
		if err != nil {
			s.log.Warn("read backup file list", "server", srv.ID, "backup", b.ID, "err", err)
		} else if info.Built {
			s.log.Info("read backup file list", "server", srv.ID, "backup", b.ID, "entries", info.Entries)
		}
		s.mu.Lock()
		j.done, j.err = true, browseError(err)
		s.mu.Unlock()
	}()
	return &st, nil
}

// browseError turns node errors into messages for the user.
func browseError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, backupfs.ErrUnsafeArchive):
		return Refusal("this backup cannot be browsed: " + err.Error() + ". Restoring it as a whole is refused as well")
	case errors.Is(err, backupfs.ErrMissing):
		return Refusal("the backup file is missing from the node disk")
	case strings.Contains(err.Error(), "too old"):
		return Refusal(err.Error()) // an agent without the calls
	}
	return err
}

// Browse answers req (a folder, a search or one entry) from the backup's
// file list. When the list has not been read yet, reading it starts and
// Browse returns its status instead (nil result).
func (s *Service) Browse(ctx context.Context, srv *store.Server, b *store.Backup, req backupfs.BrowseRequest) (*backupfs.BrowseResult, *IndexStatus, error) {
	_, bn, err := s.browseNode(srv, b)
	if err != nil {
		return nil, nil, err
	}
	if st, err := s.indexState(b.ID); st != nil || err != nil {
		return nil, st, err
	}
	src := s.source(ctx, b)
	req.Name = src.Name()
	req.Plan = nil
	res, err := bn.BackupBrowse(ctx, srv.ID, req)
	if errors.Is(err, backupfs.ErrNoIndex) {
		st, err := s.startIndex(srv, b, bn, src)
		return nil, st, err
	}
	if err != nil {
		return nil, nil, browseError(err)
	}
	return &res, nil, nil
}

// browse runs one request that needs the file list read already.
func (s *Service) browse(ctx context.Context, srv *store.Server, bn BrowseNode, src backupfs.Source, req backupfs.BrowseRequest) (backupfs.BrowseResult, error) {
	req.Name = src.Name()
	res, err := bn.BackupBrowse(ctx, srv.ID, req)
	if errors.Is(err, backupfs.ErrNoIndex) {
		return res, ErrNotIndexed
	}
	return res, browseError(err)
}

// ReadFile returns one file of the backup, at most limit bytes (larger ones
// fail with backupfs.ErrTooLarge), with its entry.
func (s *Service) ReadFile(ctx context.Context, srv *store.Server, b *store.Backup, p string, limit int64) (*backupfs.BrowseEntry, []byte, error) {
	_, bn, err := s.browseNode(srv, b)
	if err != nil {
		return nil, nil, err
	}
	src := s.source(ctx, b)
	st, err := s.browse(ctx, srv, bn, src, backupfs.BrowseRequest{Stat: p})
	if err != nil {
		return nil, nil, err
	}
	e := st.Entry
	switch {
	case e.Type != "file":
		return e, nil, Refusal(e.Path + " is not a file")
	case e.Size > limit:
		return e, nil, fmt.Errorf("%w: %s is %s; files up to %s open here, download it instead", backupfs.ErrTooLarge, e.Path, backupfs.HumanBytes(e.Size), backupfs.HumanBytes(limit))
	}
	var buf strings.Builder
	buf.Grow(int(e.Size))
	if err := bn.BackupReadTo(ctx, srv.ID, src, e.Path, limit, &buf); err != nil {
		return e, nil, browseError(err)
	}
	return e, []byte(buf.String()), nil
}

// Zip writes the selected paths of the backup to w as a zip. Nothing is
// written when the node refuses (a path is not in the backup).
func (s *Service) Zip(ctx context.Context, srv *store.Server, b *store.Backup, paths []string, w io.Writer) error {
	_, bn, err := s.browseNode(srv, b)
	if err != nil {
		return err
	}
	err = bn.BackupZipTo(ctx, srv.ID, s.source(ctx, b), paths, w)
	if errors.Is(err, backupfs.ErrNoIndex) {
		return ErrNotIndexed
	}
	return browseError(err)
}

// ---- restoring paths ----

// SideFolder is where files are restored next to the live ones:
// restored/<backup's date>/..., below the server folder.
func SideFolder(b *store.Backup) string {
	return "restored/" + b.CreatedAt.UTC().Format("2006-01-02_15-04-05")
}

// PathsSafetyNote is the note of the safety backup taken before files of b
// are restored in place.
func PathsSafetyNote(b *store.Backup) string {
	return "Before restoring files from the backup of " + b.CreatedAt.UTC().Format("2006-01-02 15:04 UTC")
}

// PathsRestore describes a restore of paths that was started.
type PathsRestore struct {
	Plan backupfs.Plan `json:"plan"`
	// Into is the side folder, or "" for in place.
	Into string `json:"into"`
	// SafetyNote names the safety backup taken first (in place only).
	SafetyNote string `json:"safety_note,omitempty"`
}

// quotaLeft is the part of internal/quota a side-folder restore needs.
type quotaLeft interface {
	Left(ctx context.Context, v *store.Server) (left int64, ok bool)
}

// StartRestorePaths restores the selected files and folders of backup b in
// the background: into the side folder (SideFolder; nothing is
// overwritten), or in place, replacing them, after a safety backup of the
// whole server. World folders are only restored in place while the server
// is stopped; other paths also while it runs. It fails at once with ErrBusy
// while another task runs for the server.
func (s *Service) StartRestorePaths(srv *store.Server, b *store.Backup, paths []string, inPlace bool, by string) (*PathsRestore, error) {
	ctx := context.Background()
	n, bn, err := s.browseNode(srv, b)
	if err != nil {
		return nil, err
	}
	src := s.source(ctx, b)
	pl, err := s.browse(ctx, srv, bn, src, backupfs.BrowseRequest{Plan: paths})
	if err != nil {
		return nil, err
	}
	plan := *pl.Plan
	state, _ := n.Status(srv.ID)
	if state == serverrt.StateInstalling {
		return nil, Refusal("the server is installing; restore once the install finished")
	}
	stoppedOnly := inPlace && len(plan.Worlds) > 0
	if stoppedOnly && !stoppedState(state) {
		return nil, Refusal(fmt.Sprintf("%s holds world files, which can only be restored in place while the server is stopped. Stop the server first, or restore into the side folder", quoteList(plan.Worlds)))
	}
	out := &PathsRestore{Plan: plan}
	if !inPlace {
		out.Into = SideFolder(b)
	} else {
		out.SafetyNote = PathsSafetyNote(b)
	}

	unlock, err := s.TryLock(srv.ID, Operation{Kind: "restore_paths", BackupID: b.ID, Step: "preparing"})
	if err != nil {
		return nil, err
	}
	var maxBytes int64
	if q, ok := s.Quota.(quotaLeft); ok && !inPlace {
		if left, ok := q.Left(ctx, srv); ok {
			if plan.Bytes > left {
				unlock()
				return nil, Refusal(fmt.Sprintf("the chosen files hold %s, but only %s are left in this server's disk quota", backupfs.HumanBytes(plan.Bytes), backupfs.HumanBytes(max(left, 0))))
			}
			maxBytes = left
		}
	}
	if inPlace && s.Quota != nil {
		// they replace what is there: only what they hold counts, as for a full restore
		if err := s.Quota.CheckRestore(ctx, srv, plan.Bytes, 0); err != nil {
			unlock()
			return nil, Refusal(err.Error())
		}
	}
	if err := s.checkPathsSpace(ctx, n, srv.ID, plan, inPlace); err != nil {
		unlock()
		return nil, err
	}
	release := func() {}
	if inPlace {
		if release, err = n.Hold(srv.ID, "files are being restored from a backup"); err != nil {
			unlock()
			if errors.Is(err, serverrt.ErrBusy) {
				return nil, Refusal("the server is installing; restore once the install finished")
			}
			return nil, Refusal(err.Error())
		}
	}
	req := backupfs.RestorePathsRequest{Source: src, Paths: plan.Paths, Into: out.Into, MaxBytes: maxBytes, Stopped: stoppedOnly}
	go func() {
		defer unlock()
		defer release()
		s.restorePaths(context.Background(), n, bn, srv, b, req, by)
	}()
	return out, nil
}

func stoppedState(st serverrt.State) bool {
	return st == serverrt.StateStopped || st == serverrt.StateCrashed || st == serverrt.StateFailed
}

func quoteList(ps []string) string {
	q := make([]string, 0, len(ps))
	for i, p := range ps {
		if i == 3 {
			q = append(q, fmt.Sprintf("and %d more", len(ps)-3))
			break
		}
		q = append(q, "“"+p+"”")
	}
	return strings.Join(q, ", ")
}

func (s *Service) restorePaths(ctx context.Context, n Node, bn BrowseNode, srv *store.Server, b *store.Backup, req backupfs.RestorePathsRequest, by string) {
	id := srv.ID
	when := b.CreatedAt.UTC().Format("2006-01-02 15:04 UTC")
	what := quoteList(req.Paths)
	if req.Into == "" {
		n.Note(id, "Restoring %s from the backup of %s in place.", what, when)
		s.SetStep(id, "safety")
		safety := Request{Server: srv, Kind: store.BackupSafety, Note: PathsSafetyNote(b), CreatedBy: by, protect: b.ID}
		sb, err := s.begin(ctx, n, safety)
		if err == nil {
			err = s.run(ctx, n, safety, sb)
		}
		if err != nil {
			s.log.Warn("restore files failed", "server", id, "backup", b.ID, "err", err)
			n.Note(id, "\x1b[31mRestore failed:\x1b[0m the safety backup failed, so nothing was restored: %v", err)
			return
		}
	} else {
		n.Note(id, "Restoring %s from the backup of %s into %s.", what, when, req.Into)
	}
	s.SetStep(id, "restoring")
	res, err := bn.BackupRestorePaths(s.tracked(ctx, id), id, req)
	if s.Quota != nil {
		s.Quota.Changed(id)
	}
	if err != nil {
		s.log.Warn("restore files failed", "server", id, "backup", b.ID, "err", err)
		n.Note(id, "\x1b[31mRestore failed:\x1b[0m %v", browseError(err))
		return
	}
	for _, w := range res.Warnings {
		n.Note(id, "Restore: %s", w)
	}
	where := "in place"
	if req.Into != "" {
		where = "into " + req.Into
	}
	s.log.Info("backup files restored", "server", id, "backup", b.ID, "paths", len(res.Paths), "files", res.Files, "bytes", res.Bytes)
	n.Note(id, "Restored %d %s (%s) %s.", res.Files, plural(res.Files, "file", "files"), backupfs.HumanBytes(res.Bytes), where)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// checkPathsSpace refuses a restore of paths that would not fit: the files
// unpacked, plus a safety backup of the server when they replace files in
// place.
func (s *Service) checkPathsSpace(ctx context.Context, n Node, serverID string, plan backupfs.Plan, inPlace bool) error {
	sn, ok := n.(SpaceNode)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, spaceTimeout)
	defer cancel()
	free, err := sn.FreeSpace(ctx)
	if err != nil {
		return nil
	}
	need, basis := plan.Bytes, "the chosen files hold "+backupfs.HumanBytes(plan.Bytes)
	if inPlace {
		if cur, b, ok := s.serverSize(ctx, sn, serverID); ok {
			need += cur
			basis = "a safety backup of the server (" + b + "), then " + basis
		}
	}
	if err := backupfs.CheckSpace("the restore", sn.DiskName(), need, free, basis); err != nil {
		return Refusal(err.Error())
	}
	return nil
}

// dropIndex removes the file list the node keeps for a backup that is only
// in S3 (built when someone browsed it). Best effort: it is small, and an
// offline node or an older agent keeps it.
func (s *Service) dropIndex(ctx context.Context, b *store.Backup) {
	if b.File != "" || b.RemoteKey == "" {
		return
	}
	n, err := s.nodeOf(ctx, b.ServerID)
	if err != nil {
		return
	}
	if _, ok := n.(BrowseNode); !ok {
		return
	}
	if st, _ := n.Status(b.ServerID); st == serverrt.StateUnknown {
		return
	}
	_ = n.BackupRemove(ctx, b.ServerID, path.Base(b.RemoteKey))
}
