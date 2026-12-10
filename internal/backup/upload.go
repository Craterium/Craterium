package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"time"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/progress"
)

// StoreNode is a node that can store a backup archive the panel sends it
// while the panel converts it (backupfs.Disk.BackupStore): the local node.
type StoreNode interface {
	BackupStore(ctx context.Context, serverID, file string, r io.Reader) (size int64, sha string, err error)
}

// ReceiveNode is a remote node whose agent may receive a finished backup
// archive (agentlink.Remote, stream kind nodeapi.StreamBackupStore). Agents
// that cannot (too old) leave uploads for their servers to S3.
type ReceiveNode interface {
	// CanReceiveBackups: the agent is connected (online) and can receive (ok).
	CanReceiveBackups() (ok, online bool)
	BackupReceive(ctx context.Context, serverID, file string, r io.Reader, size int64, sha string) error
}

// ErrUploadNeedsS3: the server is on a node whose agent cannot receive backup
// archives, and there is no S3 storage to put the upload in.
var ErrUploadNeedsS3 = Refusal("backups of servers on remote nodes can only be uploaded when S3 storage is set up (Settings, Backups): the node's agent cannot receive backup files yet")

// errUploadOffline: the node of a remote server is offline and there is no S3
// storage to put the upload in meanwhile.
var errUploadOffline = Refusal("the server's node is offline, so the backup cannot be stored there; try again when its agent is connected, or set up S3 storage (Settings, Backups)")

// Upload is an archive a user uploaded, already checked by backupfs.ScanImport.
type Upload struct {
	Server *store.Server
	Plan   *backupfs.ImportPlan
	Size   int64  // of the uploaded file, for the free-space check
	Name   string // the uploaded file's name
	Note   string
	// TempDir holds the converted archive while it is sent to a remote node
	// or copied to S3; it should be on the panel's data disk.
	TempDir   string
	CreatedBy string
}

// where an upload goes
type uploadTarget int

const (
	toNode   uploadTarget = iota // converted straight into the local node's folder
	toRemote                     // converted on the panel, then sent to the agent
	toS3                         // converted on the panel, then put in S3 only
)

// uploadTarget decides where an upload for a server on nodeID is stored: on
// the node itself, or else in S3.
func (s *Service) uploadTarget(ctx context.Context, nodeID string) (uploadTarget, error) {
	n, err := s.node(nodeID)
	online := true
	if err == nil {
		if _, ok := n.(StoreNode); ok {
			return toNode, nil
		}
		if rn, ok := n.(ReceiveNode); ok {
			var can bool
			if can, online = rn.CanReceiveBackups(); can {
				return toRemote, nil
			}
		}
	}
	c, _, err := s.s3Client(ctx)
	if err != nil || c == nil {
		if !online {
			return toS3, errUploadOffline
		}
		return toS3, ErrUploadNeedsS3
	}
	return toS3, nil
}

// UploadDestination names where an upload for a server on nodeID would go
// now: "node" (its own disk), "s3" (S3 only: the node's agent cannot receive
// it, or is offline) or "" (nowhere; CanStoreUpload says why).
func (s *Service) UploadDestination(ctx context.Context, nodeID string) string {
	t, err := s.uploadTarget(ctx, nodeID)
	switch {
	case err != nil:
		return ""
	case t == toS3:
		return "s3"
	}
	return "node"
}

// CanStoreUpload reports whether an upload for a server on this node can be
// stored: on the node itself, or else in S3.
func (s *Service) CanStoreUpload(ctx context.Context, nodeID string) error {
	_, err := s.uploadTarget(ctx, nodeID)
	return err
}

// Import stores an uploaded archive as a manual backup of the server, in the
// backup format: on the server's node (and in S3 when it is set up), or only
// in S3 when the node cannot receive it. Nothing in the server's folder
// changes; a restore of it later goes through the usual safe path. It fails
// with ErrBusy while another task runs for the server, and nothing is kept
// when it fails.
func (s *Service) Import(ctx context.Context, up Upload) (*store.Backup, error) {
	target, err := s.uploadTarget(ctx, up.Server.NodeID)
	if err != nil {
		return nil, err
	}
	n, _ := s.node(up.Server.NodeID) // nil: an S3-only upload works while the node is offline
	id := up.Server.ID
	unlock, err := s.TryLock(id, Operation{Kind: "upload", Step: "storing"})
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := s.checkManualLimit(ctx, id); err != nil {
		return nil, err
	}
	if target != toS3 {
		if err := s.checkUploadSpace(ctx, n, up.Size); err != nil {
			return nil, err
		}
	}
	b := &store.Backup{ServerID: id, Kind: store.BackupManual, Note: up.Note, UploadName: up.Name, CreatedBy: up.CreatedBy,
		CreatedAt: s.now().UTC().Truncate(time.Second), Warnings: []string{}}
	if err := s.st.CreateBackup(ctx, b); err != nil {
		return nil, err
	}
	s.mu.Lock()
	if op := s.ops[id]; op != nil {
		op.BackupID = b.ID
	}
	s.mu.Unlock()

	file := b.CreatedAt.Format("20060102-150405") + "-" + b.ID + ".tar.zst"
	var st backupfs.Stats
	switch target {
	case toNode:
		st, err = s.storeOnNode(ctx, n.(StoreNode), b, file, up.Plan)
	case toRemote:
		st, err = s.storeOnRemote(ctx, n.(ReceiveNode), b, file, up)
	default:
		st, err = s.storeInS3(ctx, b, file, up)
	}
	if err != nil {
		// an upload that failed leaves nothing behind, not even a failed row
		fctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if b.File != "" {
			_ = n.BackupRemove(fctx, id, b.File)
		}
		_ = s.st.DeleteBackup(fctx, b.ID)
		s.log.Warn("backup upload failed", "server", id, "err", err)
		return nil, err
	}
	b.Unpacked = st.Bytes
	b.Warnings = append(b.Warnings, up.Plan.Warnings...)
	if up.Plan.Database && up.Plan.SkipDatabase {
		b.Warnings = append(b.Warnings, "The archive's database dump was left out: uploading one needs the database right.")
	}
	if target != toS3 {
		s.SetStep(id, "uploading")
		s.upload(ctx, n, b)
	}
	b.Status = store.BackupDone
	fctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.st.FinishBackup(fctx, b); err != nil {
		return nil, err
	}
	s.log.Info("backup uploaded", "server", id, "backup", b.ID, "size", b.Size, "format", up.Plan.Format)
	if n != nil {
		n.Note(id, "Backup uploaded: %s (%s).", up.Name, humanBytes(b.Size))
	}
	return b, nil
}

// converting reports the conversion of an upload as the task's progress.
func (s *Service) converting(ctx context.Context, id string, plan *backupfs.ImportPlan) *progress.Meter {
	return progress.FromContext(s.tracked(ctx, id), "Converting", progress.Bytes, plan.Bytes)
}

// storeOnNode converts the upload straight into the node's backups folder.
func (s *Service) storeOnNode(ctx context.Context, sn StoreNode, b *store.Backup, file string, plan *backupfs.ImportPlan) (backupfs.Stats, error) {
	pr, pw := io.Pipe()
	done := make(chan backupfs.Stats, 1)
	var werr error
	m := s.converting(ctx, b.ServerID, plan)
	go func() {
		st, err := plan.WriteProgress(pw, m)
		werr = err
		pw.CloseWithError(err)
		done <- st
	}()
	size, sum, err := sn.BackupStore(ctx, b.ServerID, file, pr)
	pr.CloseWithError(errors.New("the node stopped reading"))
	st := <-done
	switch {
	case err != nil && werr != nil && errors.Is(err, werr):
		return st, werr // the archive failed; the node only passed it on
	case err != nil:
		return st, err // the node failed (then the writer did too)
	case werr != nil:
		return st, werr
	}
	b.File, b.Size, b.SHA256 = file, size, sum
	return st, nil
}

// convert writes the upload in the backup format to a temporary file on the
// panel, for a remote node or S3. The caller removes and closes the file.
func (s *Service) convert(ctx context.Context, b *store.Backup, up Upload) (*os.File, int64, string, backupfs.Stats, error) {
	if err := os.MkdirAll(up.TempDir, 0o700); err != nil {
		return nil, 0, "", backupfs.Stats{}, err
	}
	f, err := os.CreateTemp(up.TempDir, "upload-*.tar.zst")
	if err != nil {
		return nil, 0, "", backupfs.Stats{}, err
	}
	h := sha256.New()
	st, err := up.Plan.WriteProgress(io.MultiWriter(f, h), s.converting(ctx, b.ServerID, up.Plan))
	if err != nil {
		return f, 0, "", st, err
	}
	fi, err := f.Stat()
	if err != nil {
		return f, 0, "", st, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return f, 0, "", st, err
	}
	return f, fi.Size(), hex.EncodeToString(h.Sum(nil)), st, nil
}

// storeOnRemote converts the upload on the panel and sends the finished
// archive to the node's agent, which checks its size and checksum.
func (s *Service) storeOnRemote(ctx context.Context, rn ReceiveNode, b *store.Backup, file string, up Upload) (backupfs.Stats, error) {
	f, size, sum, st, err := s.convert(ctx, b, up)
	if f != nil {
		defer os.Remove(f.Name())
		defer f.Close()
	}
	if err != nil {
		return st, err
	}
	s.SetStep(b.ServerID, "sending")
	if err := rn.BackupReceive(s.tracked(ctx, b.ServerID), b.ServerID, file, f, size, sum); err != nil {
		return st, err
	}
	b.File, b.Size, b.SHA256 = file, size, sum
	return st, nil
}

// storeInS3 converts the upload into a file on the panel and puts it in S3.
func (s *Service) storeInS3(ctx context.Context, b *store.Backup, file string, up Upload) (backupfs.Stats, error) {
	c, cfg, err := s.s3Client(ctx)
	if err != nil {
		return backupfs.Stats{}, err
	}
	if c == nil {
		return backupfs.Stats{}, ErrUploadNeedsS3
	}
	f, size, sum, st, err := s.convert(ctx, b, up)
	if f != nil {
		defer os.Remove(f.Name())
		defer f.Close()
	}
	if err != nil {
		return st, err
	}
	s.SetStep(b.ServerID, "uploading")
	key := remoteKey(cfg.Prefix, b.ServerID, file)
	if err := c.Put(s.tracked(ctx, b.ServerID), key, f, size); err != nil {
		return st, Refusal("could not put the backup in S3: " + err.Error())
	}
	b.RemoteKey, b.Size, b.SHA256 = key, size, sum
	return st, nil
}

// checkUploadSpace refuses an upload the node's disk cannot hold. The
// converted archive is about as large as the upload (both are compressed;
// a plain tar shrinks).
func (s *Service) checkUploadSpace(ctx context.Context, n Node, size int64) error {
	sn, ok := n.(SpaceNode)
	if !ok || size <= 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, spaceTimeout)
	defer cancel()
	free, err := sn.FreeSpace(ctx)
	if err != nil {
		return nil
	}
	if err := backupfs.CheckSpace("the uploaded backup", sn.DiskName(), size, free, "the upload is "+backupfs.HumanBytes(size)); err != nil {
		return Refusal(err.Error())
	}
	return nil
}
