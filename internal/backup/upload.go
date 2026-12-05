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
)

// StoreNode is a node that can store a backup archive the panel sends it
// (backupfs.Disk.BackupStore). The local node can; agents cannot yet, so an
// upload for a server on a remote node goes to S3 instead.
type StoreNode interface {
	BackupStore(ctx context.Context, serverID, file string, r io.Reader) (size int64, sha string, err error)
}

// ErrUploadNeedsS3: the server is on a node whose agent cannot receive backup
// archives, and there is no S3 storage to put the upload in.
var ErrUploadNeedsS3 = Refusal("backups of servers on remote nodes can only be uploaded when S3 storage is set up (Settings, Backups): the node's agent cannot receive backup files yet")

// Upload is an archive a user uploaded, already checked by backupfs.ScanImport.
type Upload struct {
	Server *store.Server
	Plan   *backupfs.ImportPlan
	Size   int64  // of the uploaded file, for the free-space check
	Name   string // the uploaded file's name
	Note   string
	// TempDir holds the converted archive while it is copied to S3 (remote
	// nodes); it should be on the panel's data disk.
	TempDir   string
	CreatedBy string
}

// CanStoreUpload reports whether an upload for a server on this node can be
// stored: on the node itself, or else in S3.
func (s *Service) CanStoreUpload(ctx context.Context, nodeID string) error {
	n, err := s.node(nodeID)
	if err == nil {
		if _, ok := n.(StoreNode); ok {
			return nil
		}
	}
	c, _, err := s.s3Client(ctx)
	if err != nil || c == nil {
		return ErrUploadNeedsS3
	}
	return nil
}

// Import stores an uploaded archive as a manual backup of the server, in the
// backup format: on the server's node (and in S3 when it is set up), or only
// in S3 when the node cannot receive it. Nothing in the server's folder
// changes; a restore of it later goes through the usual safe path. It fails
// with ErrBusy while another task runs for the server, and nothing is kept
// when it fails.
func (s *Service) Import(ctx context.Context, up Upload) (*store.Backup, error) {
	if err := s.CanStoreUpload(ctx, up.Server.NodeID); err != nil {
		return nil, err
	}
	n, _ := s.node(up.Server.NodeID) // nil: an S3-only upload works while the node is offline
	sn, _ := n.(StoreNode)
	id := up.Server.ID
	unlock, err := s.TryLock(id, Operation{Kind: "upload", Step: "storing"})
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := s.checkManualLimit(ctx, id); err != nil {
		return nil, err
	}
	if sn != nil {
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
	if sn != nil {
		st, err = s.storeOnNode(ctx, sn, b, file, up.Plan)
	} else {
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
	if sn != nil {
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

// storeOnNode converts the upload straight into the node's backups folder.
func (s *Service) storeOnNode(ctx context.Context, sn StoreNode, b *store.Backup, file string, plan *backupfs.ImportPlan) (backupfs.Stats, error) {
	pr, pw := io.Pipe()
	done := make(chan backupfs.Stats, 1)
	var werr error
	go func() {
		st, err := plan.Write(pw)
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

// storeInS3 converts the upload into a file on the panel and puts it in S3.
func (s *Service) storeInS3(ctx context.Context, b *store.Backup, file string, up Upload) (backupfs.Stats, error) {
	c, cfg, err := s.s3Client(ctx)
	if err != nil {
		return backupfs.Stats{}, err
	}
	if c == nil {
		return backupfs.Stats{}, ErrUploadNeedsS3
	}
	if err := os.MkdirAll(up.TempDir, 0o700); err != nil {
		return backupfs.Stats{}, err
	}
	f, err := os.CreateTemp(up.TempDir, "upload-*.tar.zst")
	if err != nil {
		return backupfs.Stats{}, err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	h := sha256.New()
	st, err := up.Plan.Write(io.MultiWriter(f, h))
	if err != nil {
		return st, err
	}
	fi, err := f.Stat()
	if err != nil {
		return st, err
	}
	s.SetStep(b.ServerID, "uploading")
	key := remoteKey(cfg.Prefix, b.ServerID, file)
	if err := c.Put(ctx, key, f, fi.Size()); err != nil {
		return st, Refusal("could not put the backup in S3: " + err.Error())
	}
	b.RemoteKey, b.Size, b.SHA256 = key, fi.Size(), hex.EncodeToString(h.Sum(nil))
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
