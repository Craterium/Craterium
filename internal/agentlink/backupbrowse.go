package agentlink

import (
	"context"
	"errors"
	"io"
	"strings"

	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/protocol"
)

// Browsing backups and restoring single paths on a remote node: the agent
// reads the archive it keeps (or the copy in S3) with pkg/backupfs. Agents
// that do not announce nodeapi.FeatureBackupBrowse are refused with
// ErrAgentTooOld before anything is sent.

// browseErr maps the agent's answer back to the errors the local node gives,
// keeping the agent's message.
func browseErr(err error) error {
	var re *protocol.RemoteError
	if errors.As(err, &re) {
		switch re.Code {
		case nodeapi.CodeNoIndex:
			return backupfs.ErrNoIndex
		case nodeapi.CodeNotInBackup:
			return &codedErr{msg: re.Message, err: backupfs.ErrNotInBackup}
		case nodeapi.CodeTooLarge:
			return &codedErr{msg: re.Message, err: backupfs.ErrTooLarge}
		case "unknown_call":
			return ErrAgentTooOld
		}
		if strings.Contains(re.Message, "unknown stream kind") {
			return ErrAgentTooOld
		}
	}
	return backupErr(err)
}

// codedErr is an agent's message that matches a local error with errors.Is.
type codedErr struct {
	msg string
	err error
}

func (e *codedErr) Error() string { return e.msg }
func (e *codedErr) Unwrap() error { return e.err }

// CanBrowseBackups reports whether the node's agent is connected and can
// browse backups (it announced nodeapi.FeatureBackupBrowse).
func (r *Remote) CanBrowseBackups() bool { return r.HasFeature(nodeapi.FeatureBackupBrowse) }

func (r *Remote) needBrowse() error {
	if _, err := r.peerOrErr(); err != nil {
		return err
	}
	if !r.CanBrowseBackups() {
		return ErrAgentTooOld
	}
	return nil
}

func (r *Remote) BackupIndex(ctx context.Context, serverID string, src backupfs.Source) (backupfs.IndexInfo, error) {
	var res backupfs.IndexInfo
	if err := r.needBrowse(); err != nil {
		return res, err
	}
	p, err := r.peerOrErr()
	if err != nil {
		return res, err
	}
	defer r.watchProgress(serverID, nodeapi.CallBackupIndex, "", progress.From(ctx))()
	cctx, cancel := context.WithTimeout(ctx, longCallTimeout)
	defer cancel()
	return res, browseErr(p.Call(cctx, nodeapi.CallBackupIndex, nodeapi.BackupIndex{Server: serverID, Source: src}, &res))
}

func (r *Remote) BackupBrowse(ctx context.Context, serverID string, req backupfs.BrowseRequest) (backupfs.BrowseResult, error) {
	var res backupfs.BrowseResult
	if err := r.needBrowse(); err != nil {
		return res, err
	}
	p, err := r.peerOrErr()
	if err != nil {
		return res, err
	}
	// one pass over the index: a second for most backups, longer for huge ones
	cctx, cancel := context.WithTimeout(ctx, 4*callTimeout)
	defer cancel()
	return res, browseErr(p.Call(cctx, nodeapi.CallBackupBrowse, nodeapi.BackupBrowse{Server: serverID, BrowseRequest: req}, &res))
}

func (r *Remote) BackupRestorePaths(ctx context.Context, serverID string, req backupfs.RestorePathsRequest) (backupfs.RestorePathsResult, error) {
	var res backupfs.RestorePathsResult
	if err := r.needBrowse(); err != nil {
		return res, err
	}
	p, err := r.peerOrErr()
	if err != nil {
		return res, err
	}
	defer r.watchProgress(serverID, nodeapi.CallBackupRestorePaths, "", progress.From(ctx))()
	cctx, cancel := context.WithTimeout(ctx, longCallTimeout)
	defer cancel()
	return res, browseErr(p.Call(cctx, nodeapi.CallBackupRestorePaths, nodeapi.BackupRestorePaths{Server: serverID, RestorePathsRequest: req}, &res))
}

// BackupReadTo copies one file of the backup to w (stream kind backup.read).
func (r *Remote) BackupReadTo(ctx context.Context, serverID string, src backupfs.Source, p string, limit int64, w io.Writer) error {
	return r.backupStream(ctx, nodeapi.StreamOpen{Kind: nodeapi.StreamBackupRead, Server: serverID, Paths: []string{p}, Size: limit, Source: &src}, w)
}

// BackupZipTo copies a zip of the selected paths of the backup to w (stream
// kind backup.zip). Nothing is written to w when the agent refuses.
func (r *Remote) BackupZipTo(ctx context.Context, serverID string, src backupfs.Source, paths []string, w io.Writer) error {
	return r.backupStream(ctx, nodeapi.StreamOpen{Kind: nodeapi.StreamBackupZip, Server: serverID, Paths: paths, Source: &src}, w)
}

func (r *Remote) backupStream(ctx context.Context, open nodeapi.StreamOpen, w io.Writer) error {
	if err := r.needBrowse(); err != nil {
		return err
	}
	c, reply, err := r.stream(ctx, open, nil)
	if err != nil {
		return browseErr(err)
	}
	_, cerr := io.Copy(w, c)
	c.Close()
	if err := <-reply; err != nil {
		return browseErr(err)
	}
	return cerr
}
