package backup

import (
	"context"
	"fmt"
	"time"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
)

// SpaceNode is a node that can tell how much space a task would find:
// nodes.Local measures its own disk, a remote node asks its agent (and falls
// back to its disk metrics). A node without it is not checked.
type SpaceNode interface {
	// FreeSpace is the space available on the disk that holds the node's
	// servers and backups.
	FreeSpace(ctx context.Context) (int64, error)
	// ServerSize is the size of a server's folder; backupfs.ErrSizeUnknown
	// when the node cannot tell (an older agent).
	ServerSize(ctx context.Context, serverID string) (int64, error)
	// DiskName names the disk in messages ("the panel host", "the node").
	DiskName() string
}

// spaceTimeout bounds measuring a folder; a check that takes longer is skipped.
const spaceTimeout = 20 * time.Second

// serverSize measures a server folder, or estimates it from its newest
// finished backup when the node cannot measure it. ok is false when neither
// is known.
func (s *Service) serverSize(ctx context.Context, sn SpaceNode, serverID string) (size int64, basis string, ok bool) {
	size, err := sn.ServerSize(ctx, serverID)
	if err == nil {
		return size, "the server folder is " + backupfs.HumanBytes(size), true
	}
	list, lerr := s.st.Backups(ctx, serverID)
	if lerr != nil {
		return 0, "", false
	}
	for _, b := range list {
		if b.Status == store.BackupDone {
			if b.Unpacked > 0 {
				return b.Unpacked, "the last backup held " + backupfs.HumanBytes(b.Unpacked), true
			}
			return b.Size, "the last backup was " + backupfs.HumanBytes(b.Size), true
		}
	}
	return 0, "", false
}

// checkBackupSpace refuses a backup that would not fit: the archive is at
// most about the size of the server folder (compression only helps). When
// nothing is known about the disk or the folder the backup goes ahead.
func (s *Service) checkBackupSpace(ctx context.Context, n Node, serverID string) error {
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
	size, basis, ok := s.serverSize(ctx, sn, serverID)
	if !ok {
		return nil
	}
	if err := backupfs.CheckSpace("a backup", sn.DiskName(), size, free, basis); err != nil {
		return Refusal(err.Error())
	}
	return nil
}

// checkRestoreSpace refuses a restore that would not fit: a safety backup of
// the current folder, then the backup unpacked next to it before the swap.
func (s *Service) checkRestoreSpace(ctx context.Context, n Node, serverID string, b *store.Backup) error {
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
	unpacked, what := b.Unpacked, "the backup holds "+backupfs.HumanBytes(b.Unpacked)
	if unpacked <= 0 {
		// taken before the unpacked size was recorded: the archive, plus a quarter
		unpacked, what = b.Size+b.Size/4, "the backup is "+backupfs.HumanBytes(b.Size)+" packed"
	}
	cur, basis, ok := s.serverSize(ctx, sn, serverID)
	if !ok {
		cur, basis = 0, "the size of the current files is unknown"
	}
	need := unpacked + cur
	if err := backupfs.CheckSpace("the restore", sn.DiskName(), need, free,
		fmt.Sprintf("a safety backup of the current files, then the backup unpacked: %s, %s", basis, what)); err != nil {
		return Refusal(err.Error())
	}
	return nil
}
