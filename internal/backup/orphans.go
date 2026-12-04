package backup

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/Craterium/Craterium/pkg/backupfs"
)

// Orphaned archives: files in a node's backups folder that no backup record
// names. They appear when the panel stops after a node wrote an archive but
// before the record was stored (the record is then marked failed and the file
// forgotten), or when a server's backups outlived it (its node was offline
// when it was deleted). Admins see and delete them in Settings, Backups; an
// optional grace period deletes them automatically.

// SettingOrphanDays: orphaned archives older than this many days are deleted
// automatically; "" or 0 = never (the default).
const SettingOrphanDays = "backup_orphan_days"

// orphanMinAge: younger files are never orphans; a backup that is being
// recorded right now looks like one for a moment.
const orphanMinAge = time.Hour

// ListNode is a node that can list its backups folder (the local node, and
// agents built since backup.list).
type ListNode interface {
	BackupList(ctx context.Context) ([]backupfs.ArchiveFile, error)
}

// Orphan is an archive on a node without a backup record.
type Orphan struct {
	backupfs.ArchiveFile
	// ServerName is "" when the server no longer exists.
	ServerName string `json:"server_name"`
}

// ErrCannotList: the node cannot list its backups folder (an older agent).
var ErrCannotList = Refusal("this node cannot list its backups folder; update its agent")

// Orphans lists the archives on a node that the panel has no record of.
func (s *Service) Orphans(ctx context.Context, nodeID string) ([]Orphan, error) {
	n, err := s.node(nodeID)
	if err != nil {
		return nil, err
	}
	ln, ok := n.(ListNode)
	if !ok {
		return nil, ErrCannotList
	}
	files, err := ln.BackupList(ctx)
	if err != nil {
		return nil, err
	}
	known, err := s.st.BackupFiles(ctx)
	if err != nil {
		return nil, err
	}
	servers, err := s.st.Servers(ctx)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, v := range servers {
		names[v.ID] = v.Name
	}
	now := s.now()
	out := []Orphan{}
	for _, f := range files {
		if known[f.Server+"/"+f.File] || now.Sub(f.ModTime) < orphanMinAge || s.Current(f.Server) != nil {
			continue
		}
		out = append(out, Orphan{ArchiveFile: f, ServerName: names[f.Server]})
	}
	return out, nil
}

// DeleteOrphan removes one orphaned archive from a node, after checking
// again that no record names it.
func (s *Service) DeleteOrphan(ctx context.Context, nodeID, serverID, file string) error {
	list, err := s.Orphans(ctx, nodeID)
	if err != nil {
		return err
	}
	for _, o := range list {
		if o.Server == serverID && o.File == file {
			n, err := s.node(nodeID)
			if err != nil {
				return err
			}
			return n.BackupRemove(ctx, serverID, file)
		}
	}
	return Refusal("that archive is not an orphan (or no longer there)")
}

// OrphanDays reads the grace period (0 = no automatic deletion).
func (s *Service) OrphanDays(ctx context.Context) int {
	kv, err := s.st.Settings(ctx)
	if err != nil {
		return 0
	}
	d, _ := strconv.Atoi(kv[SettingOrphanDays])
	return max(d, 0)
}

// CleanOrphans deletes the orphaned archives older than the grace period on
// every node that can list them; it reports what it deleted. Nodes that are
// offline or cannot list are skipped.
func (s *Service) CleanOrphans(ctx context.Context) (deleted []Orphan) {
	days := s.OrphanDays(ctx)
	if days <= 0 {
		return nil
	}
	nodes, err := s.st.Nodes(ctx)
	if err != nil {
		return nil
	}
	cutoff := s.now().Add(-time.Duration(days) * 24 * time.Hour)
	for _, nd := range nodes {
		list, err := s.Orphans(ctx, nd.ID)
		if err != nil {
			if !errors.Is(err, ErrCannotList) && !errors.Is(err, ErrNoNode) {
				s.log.Debug("orphan cleanup: node skipped", "node", nd.ID, "err", err)
			}
			continue
		}
		n, err := s.node(nd.ID)
		if err != nil {
			continue
		}
		for _, o := range list {
			if o.ModTime.After(cutoff) {
				continue
			}
			if err := n.BackupRemove(ctx, o.Server, o.File); err != nil {
				s.log.Warn("orphan cleanup", "node", nd.ID, "server", o.Server, "file", o.File, "err", err)
				continue
			}
			s.log.Info("deleted an orphaned backup archive", "node", nd.ID, "server", o.Server, "file", o.File, "size", o.Size)
			s.st.Audit(ctx, "", "backup.orphan_deleted", o.Server, nd.Name+": "+o.File)
			deleted = append(deleted, o)
		}
	}
	return deleted
}

// RunOrphanCleanup runs CleanOrphans every few hours until ctx ends.
func (s *Service) RunOrphanCleanup(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.CleanOrphans(ctx)
		}
	}
}
