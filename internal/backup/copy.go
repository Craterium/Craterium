package backup

import (
	"context"
	"strings"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Copies of servers (clone, test-copy refresh, move; see internal/httpapi
// transfer.go) start from an archive taken like a backup: the same save-off,
// save-all flush, save-on around it while the server runs, the server's
// ignore list, the same free-space check. The archive is transient: it has
// no backup record, lives in the server's backups folder under a name the
// caller picks and is deleted by the caller when the copy is done. If the
// panel stops in the middle, the orphan cleanup (orphans.go) finds it.

// SnapshotRequest asks for a transient archive of a server.
type SnapshotRequest struct {
	Server *store.Server
	File   string // the archive's name in the server's backups folder
	// Ignore is added to the server's own ignore list (what the copy leaves
	// out, such as the worlds).
	Ignore string
	// Database adds the dump of the server's database (a move); copies never
	// carry it.
	Database bool
	// Progress gets the archive's progress (nil: the server's task shows it).
	Progress progress.Func
}

// Snapshot writes the archive and returns what it holds. The caller holds
// the server's lock (TryLock or Lock).
func (s *Service) Snapshot(ctx context.Context, req SnapshotRequest) (backupfs.ArchiveResult, error) {
	var res backupfs.ArchiveResult
	n, err := s.node(req.Server.NodeID)
	if err != nil {
		return res, err
	}
	id := req.Server.ID
	state, err := s.settle(ctx, n, id)
	if err != nil {
		return res, err
	}
	if err := s.checkBackupSpace(ctx, n, id); err != nil {
		return res, err
	}
	ignore, err := s.st.BackupIgnore(ctx, id)
	if err != nil {
		return res, err
	}
	if extra := strings.TrimSpace(req.Ignore); extra != "" {
		ignore = strings.TrimRight(ignore, "\n") + "\n" + extra + "\n"
	}
	// warnings of the pause land here, like on a backup
	tmp := &store.Backup{Warnings: []string{}}
	if state == serverrt.StateRunning && req.Server.Kind != "proxy" {
		s.SetStep(id, "saving")
		resume := s.pauseSaving(ctx, n, id, tmp)
		defer resume()
	}
	s.SetStep(id, "archiving")
	actx := s.tracked(ctx, id)
	if req.Progress != nil {
		actx = progress.With(ctx, req.Progress)
	}
	res, err = n.BackupArchive(actx, id, backupfs.ArchiveRequest{File: req.File, Ignore: ignore, Database: req.Database && s.withDatabase(ctx, id, false)})
	if err != nil {
		return res, err
	}
	res.Warnings = append(tmp.Warnings, res.Warnings...)
	return res, nil
}

// RelayTarget is where a copy between nodes can go through S3 when a node's
// agent cannot receive archives: an object named key below the configured
// prefix. nil when S3 is not set up.
func (s *Service) RelayTarget(ctx context.Context, key string) *backupfs.S3Target {
	_, cfg, err := s.s3Client(ctx)
	if err != nil || !cfg.Enabled {
		return nil
	}
	return s.s3Target(ctx, remoteKey(cfg.Prefix, "transfers", key))
}

// BackupTarget is where a backup's archive goes in S3 (the key an upload
// after the backup would use); nil when S3 is not set up.
func (s *Service) BackupTarget(ctx context.Context, serverID, file string) *backupfs.S3Target {
	_, cfg, err := s.s3Client(ctx)
	if err != nil || !cfg.Enabled {
		return nil
	}
	return s.s3Target(ctx, remoteKey(cfg.Prefix, serverID, file))
}

// DeleteRelay removes an object RelayTarget named (best effort).
func (s *Service) DeleteRelay(ctx context.Context, t *backupfs.S3Target) {
	if t == nil {
		return
	}
	c, err := s.s3For(ctx)
	if err == nil {
		err = c.Delete(ctx, t.Key)
	}
	if err != nil {
		s.log.Warn("delete a copy's archive from S3", "key", t.Key, "err", err)
	}
}

// HasDatabase reports whether the server's own database is turned on.
func (s *Service) HasDatabase(ctx context.Context, serverID string) bool {
	return s.withDatabase(ctx, serverID, false)
}
