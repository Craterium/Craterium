package agentlink

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"strings"
	"time"

	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/nodeapi"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// longCallTimeout bounds archives, uploads and restores on a node. They end
// sooner when the agent disconnects (the call fails at once) or the caller's
// context ends; the bound only catches an agent that hangs.
const longCallTimeout = 12 * time.Hour

// Hold keeps a remote server from being started, restarted, reinstalled or
// deleted through the panel until release is called. The agent holds the
// server on its side too while backup.replace swaps the files, so nothing on
// the node (its autostart after a restart) can start it in the middle.
func (r *Remote) Hold(id, reason string) (func(), error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if why := r.held[id]; why != "" {
		return nil, fmt.Errorf("%w: %s", serverrt.ErrHeld, why)
	}
	if r.peer != nil {
		if i, ok := r.insts[id]; ok {
			i.mu.Lock()
			installing := i.state == serverrt.StateInstalling
			i.mu.Unlock()
			if installing {
				return nil, serverrt.ErrBusy
			}
		}
	}
	r.held[id] = reason
	return func() {
		r.mu.Lock()
		if r.held[id] == reason {
			delete(r.held, id)
		}
		r.mu.Unlock()
	}, nil
}

// Held returns why the server is held, or "".
func (r *Remote) Held(id string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.held[id]
}

func (r *Remote) heldErr(id string) error {
	if why := r.Held(id); why != "" {
		return fmt.Errorf("%w: %s", serverrt.ErrHeld, why)
	}
	return nil
}

// WaitStopped waits until the mirrored state says the server stopped. It
// returns false after d, or as soon as the agent disconnects (the state is
// then unknown, and a restore must not go on).
func (r *Remote) WaitStopped(id string, d time.Duration) bool {
	_, events, cancel := r.Subscribe(id)
	defer cancel()
	stopped := func() (bool, bool) {
		switch st, _ := r.Status(id); st {
		case serverrt.StateStopped, serverrt.StateCrashed, serverrt.StateFailed:
			return true, true
		case serverrt.StateUnknown:
			return false, true
		}
		return false, false
	}
	deadline := time.After(d)
	for {
		if ok, done := stopped(); done {
			return ok
		}
		select {
		case <-events:
		case <-time.After(time.Second): // a slow subscriber may miss the event
		case <-deadline:
			ok, _ := stopped()
			return ok
		}
	}
}

// backupErr turns the agent's answer into the errors the local node gives.
func backupErr(err error) error {
	var re *protocol.RemoteError
	switch {
	case err == nil:
		return nil
	case errors.Is(err, protocol.ErrClosed):
		return errOffline
	case errors.As(err, &re):
		switch re.Code {
		case nodeapi.CodeBackupMissing:
			return backupfs.ErrMissing
		case nodeapi.CodeBusy:
			return serverrt.ErrBusy
		}
		return errors.New(re.Message)
	}
	return err
}

// longCall runs a call on serverID that may take hours. The agent's
// progress notifications for it go to the context's reporter, if any.
func (r *Remote) longCall(ctx context.Context, serverID, typ string, params, out any) error {
	p, err := r.peerOrErr()
	if err != nil {
		return err
	}
	defer r.watchProgress(serverID, typ, "", progress.From(ctx))()
	cctx, cancel := context.WithTimeout(ctx, longCallTimeout)
	defer cancel()
	return backupErr(p.Call(cctx, typ, params, out))
}

func (r *Remote) BackupArchive(ctx context.Context, serverID string, req backupfs.ArchiveRequest) (backupfs.ArchiveResult, error) {
	var res backupfs.ArchiveResult
	err := r.longCall(ctx, serverID, nodeapi.CallBackupArchive, nodeapi.BackupArchive{Server: serverID, ArchiveRequest: req}, &res)
	return res, err
}

func (r *Remote) BackupUpload(ctx context.Context, serverID, file string, t backupfs.S3Target) error {
	return r.longCall(ctx, serverID, nodeapi.CallBackupUpload, nodeapi.BackupUpload{Server: serverID, File: file, Target: t}, nil)
}

func (r *Remote) BackupRemove(ctx context.Context, serverID, file string) error {
	cctx, cancel := context.WithTimeout(ctx, 2*callTimeout) // a whole folder of archives
	defer cancel()
	return r.longCall(progress.With(cctx, nil), serverID, nodeapi.CallBackupRemove, nodeapi.BackupRemove{Server: serverID, File: file}, nil)
}

func (r *Remote) BackupReplace(ctx context.Context, serverID string, src backupfs.Source) ([]string, error) {
	var res nodeapi.BackupReplaced
	err := r.longCall(ctx, serverID, nodeapi.CallBackupReplace, nodeapi.BackupReplace{Server: serverID, Source: src}, &res)
	return res.Warnings, err
}

// CanReceiveBackups reports whether the node's agent is connected (online)
// and can store a backup archive the panel sends (ok: it announced
// nodeapi.FeatureBackupStore).
func (r *Remote) CanReceiveBackups() (ok, online bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peer != nil && slices.Contains(r.features, nodeapi.FeatureBackupStore), r.peer != nil
}

// BackupReceive sends a finished backup archive of size bytes with the
// SHA-256 sha to the node (stream kind nodeapi.StreamBackupStore), which
// keeps it only when both match. The bytes sent go to the context's
// reporter (the node writes them as they come).
func (r *Remote) BackupReceive(ctx context.Context, serverID, file string, body io.Reader, size int64, sha string) error {
	m := progress.FromContext(ctx, "Sending to the node", progress.Bytes, size)
	c, reply, err := r.stream(ctx, nodeapi.StreamOpen{Kind: nodeapi.StreamBackupStore, Server: serverID, Path: file, Size: size, SHA256: sha}, nil)
	if err != nil {
		var re *protocol.RemoteError
		if errors.As(err, &re) && strings.Contains(re.Message, "unknown stream kind") {
			return ErrAgentTooOld
		}
		return backupErr(err)
	}
	if m.Active() {
		body = m.Reader(body)
	}
	_, cerr := io.Copy(c, body)
	c.Close()
	// the agent answers once the file is checked and in place (or refused)
	if err := <-reply; err != nil {
		return backupErr(err)
	}
	if cerr != nil {
		return cerr
	}
	m.Finish()
	return nil
}

// ErrAgentTooOld: the agent does not know the call; it needs an update.
var ErrAgentTooOld = errors.New("the agent on this node is too old for this; update it (Settings, Updates)")

// BackupList lists the archives in the node's backups folder.
func (r *Remote) BackupList(ctx context.Context) ([]backupfs.ArchiveFile, error) {
	p, err := r.peerOrErr()
	if err != nil {
		return nil, err
	}
	cctx, cancel := context.WithTimeout(ctx, 2*callTimeout)
	defer cancel()
	var res nodeapi.BackupList
	err = p.Call(cctx, nodeapi.CallBackupList, nil, &res)
	var re *protocol.RemoteError
	if errors.As(err, &re) && re.Code == "unknown_call" {
		return nil, ErrAgentTooOld
	}
	if err != nil {
		return nil, backupErr(err)
	}
	if res.Files == nil {
		res.Files = []backupfs.ArchiveFile{}
	}
	return res.Files, nil
}

// BackupOpen streams an archive from the node. The size is unknown (-1); the
// reader returns the agent's error, if any, instead of a clean end of file.
func (r *Remote) BackupOpen(ctx context.Context, serverID, file string) (io.ReadCloser, int64, error) {
	c, reply, err := r.stream(ctx, nodeapi.StreamOpen{Kind: nodeapi.StreamBackupDownload, Server: serverID, Path: file}, nil)
	if err != nil {
		return nil, 0, backupErr(err)
	}
	return &streamReader{c: c, reply: reply}, -1, nil
}

// streamReader reads a download stream and reports the agent's verdict at the end.
type streamReader struct {
	c     net.Conn
	reply <-chan error
	err   error
	done  bool
}

func (s *streamReader) Read(p []byte) (int, error) {
	if s.done {
		return 0, s.err
	}
	n, err := s.c.Read(p)
	if err != nil {
		s.done = true
		s.err = err
		if errors.Is(err, io.EOF) {
			// the agent closed the stream: did it send the whole file?
			if rerr := <-s.reply; rerr != nil {
				s.err = backupErr(rerr)
			}
		}
		return n, s.err
	}
	return n, nil
}

func (s *streamReader) Close() error { return s.c.Close() }
