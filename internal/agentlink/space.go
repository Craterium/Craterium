package agentlink

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/fileops"
)

// Free space on a remote node, for the checks before backups, restores and
// imports (internal/backup.SpaceNode). The agent's data dir holds both the
// server folders and the backups folder, and its metrics report that disk
// every few seconds, so no extra call is needed. The size of a server folder
// comes from the disk.usage file operation of agents built since it exists.

// freshDisk is how old a metrics sample may be for the check to use it.
const freshDisk = 2 * time.Minute

func (r *Remote) setDisk(free int64, at time.Time) {
	r.mu.Lock()
	r.free, r.freeAt = free, at
	r.mu.Unlock()
}

// FreeSpace is the free space of the agent's data dir from its newest
// metrics sample.
func (r *Remote) FreeSpace(context.Context) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.peer == nil {
		return 0, errOffline
	}
	if r.freeAt.IsZero() || time.Since(r.freeAt) > freshDisk {
		return 0, errors.New("no recent disk sample from the node")
	}
	return r.free, nil
}

// ServerSize measures a server folder on the node; backupfs.ErrSizeUnknown
// from an agent without the disk.usage operation.
func (r *Remote) ServerSize(ctx context.Context, serverID string) (int64, error) {
	var u fileops.DiskUsage
	err := r.FileOp(ctx, serverID, fileops.OpDiskUsage, nil, &u)
	if err != nil {
		var fe *fileops.Error
		if errors.As(err, &fe) && strings.HasPrefix(fe.Message, "No such file operation") {
			return 0, backupfs.ErrSizeUnknown
		}
		return 0, err
	}
	if u.Free >= 0 {
		r.setDisk(u.Free, time.Now()) // fresher than the metrics
	}
	return u.Size, nil
}

func (r *Remote) DiskName() string { return "the node" }
