package nodeapi

import (
	"context"
	"encoding/json"
	"errors"
	"net"

	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/protocol"
)

// BrowseHost is what an agent provides for browsing its backups and
// restoring single paths (FeatureBackupBrowse). HandleBackupBrowse and
// Stream answer the calls and stream kinds with it, so the agent and the
// panel's tests run the same code.
type BrowseHost struct {
	Disk backupfs.Disk
	// Known refuses servers the agent was never told about.
	Known func(id string) error
	// HoldStopped holds a server that must stay stopped while a world is
	// restored in place; it fails (CodeRunning) unless the server is stopped.
	HoldStopped func(id string) (release func(), err error)
	// Notify sends a notification to the panel (progress).
	Notify func(typ string, data any) bool
	// OpenStream dials the panel's stream endpoint for a stream.open token.
	OpenStream func(ctx context.Context, token string) (net.Conn, error)
}

// BrowseErr carries the errors the panel maps back as codes.
func BrowseErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, backupfs.ErrNoIndex):
		return &protocol.RemoteError{Code: CodeNoIndex, Message: err.Error()}
	case errors.Is(err, backupfs.ErrNotInBackup):
		return &protocol.RemoteError{Code: CodeNotInBackup, Message: err.Error()}
	case errors.Is(err, backupfs.ErrTooLarge):
		return &protocol.RemoteError{Code: CodeTooLarge, Message: err.Error()}
	case errors.Is(err, backupfs.ErrMissing):
		return &protocol.RemoteError{Code: CodeBackupMissing, Message: err.Error()}
	}
	return err
}

func (h BrowseHost) known(id string) error {
	if id == "" {
		return errors.New("bad call")
	}
	if h.Known != nil {
		return h.Known(id)
	}
	return nil
}

func (h BrowseHost) reporting(ctx context.Context, server, call string) context.Context {
	if h.Notify == nil {
		return ctx
	}
	return progress.With(ctx, ProgressReporter(h.Notify, server, call, ""))
}

// HandleBackupBrowse registers backup.index, backup.browse and
// backup.restorepaths on p.
func HandleBackupBrowse(p *protocol.Peer, h BrowseHost) {
	p.Handle(CallBackupIndex, func(ctx context.Context, data json.RawMessage) (any, error) {
		var in BackupIndex
		if err := json.Unmarshal(data, &in); err != nil {
			return nil, errors.New("bad call")
		}
		if err := h.known(in.Server); err != nil {
			return nil, err
		}
		res, err := h.Disk.BackupIndex(h.reporting(ctx, in.Server, CallBackupIndex), in.Server, in.Source)
		return res, BrowseErr(err)
	})
	p.Handle(CallBackupBrowse, func(ctx context.Context, data json.RawMessage) (any, error) {
		var in BackupBrowse
		if err := json.Unmarshal(data, &in); err != nil {
			return nil, errors.New("bad call")
		}
		if err := h.known(in.Server); err != nil {
			return nil, err
		}
		res, err := h.Disk.BackupBrowse(ctx, in.Server, in.BrowseRequest)
		return res, BrowseErr(err)
	})
	p.Handle(CallBackupRestorePaths, func(ctx context.Context, data json.RawMessage) (any, error) {
		var in BackupRestorePaths
		if err := json.Unmarshal(data, &in); err != nil {
			return nil, errors.New("bad call")
		}
		if err := h.known(in.Server); err != nil {
			return nil, err
		}
		if in.Stopped {
			// a world in place: like backup.replace, nothing on the node may
			// start the server meanwhile
			if h.HoldStopped == nil {
				return nil, &protocol.RemoteError{Code: CodeRunning, Message: "this node cannot hold the server"}
			}
			release, err := h.HoldStopped(in.Server)
			if err != nil {
				return nil, err
			}
			defer release()
		}
		res, err := h.Disk.BackupRestorePaths(h.reporting(ctx, in.Server, CallBackupRestorePaths), in.Server, in.RestorePathsRequest)
		return res, BrowseErr(err)
	})
}

// Stream answers the stream kinds StreamBackupRead and StreamBackupZip. The
// stream opens with the first byte, so a refusal (a path not in the backup,
// a file too large) fails the call before it.
func (h BrowseHost) Stream(ctx context.Context, in StreamOpen) error {
	if err := h.known(in.Server); err != nil {
		return err
	}
	if in.Source == nil {
		return errors.New("bad stream call: no backup")
	}
	w := &lazyStream{open: func() (net.Conn, error) { return h.OpenStream(ctx, in.Token) }}
	var err error
	switch in.Kind {
	case StreamBackupRead:
		if len(in.Paths) != 1 {
			return errors.New("bad stream call: one path")
		}
		err = h.Disk.BackupReadTo(ctx, in.Server, *in.Source, in.Paths[0], in.Size, w)
	case StreamBackupZip:
		err = h.Disk.BackupZipTo(ctx, in.Server, *in.Source, in.Paths, w)
	default:
		return errors.New("bad stream call: " + in.Kind)
	}
	if err == nil && w.c == nil {
		_, err = w.Write(nil) // an empty file still opens (and closes) the stream
	}
	if w.c != nil {
		if cerr := w.c.Close(); err == nil {
			err = cerr
		}
	}
	return BrowseErr(err)
}

// lazyStream opens the stream to the panel on the first write.
type lazyStream struct {
	open func() (net.Conn, error)
	c    net.Conn
}

func (s *lazyStream) Write(p []byte) (int, error) {
	if s.c == nil {
		c, err := s.open()
		if err != nil {
			return 0, err
		}
		s.c = c
	}
	if len(p) == 0 {
		return 0, nil
	}
	return s.c.Write(p)
}
