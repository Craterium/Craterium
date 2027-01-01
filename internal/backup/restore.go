package backup

import (
	"context"
	"errors"
	"fmt"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// SafetyNote is the note of the safety backup taken before restoring b.
func SafetyNote(b *store.Backup) string {
	return "Before restoring the backup from " + b.CreatedAt.UTC().Format("2006-01-02 15:04 UTC")
}

// StartRestore replaces the server's files with backup b in the background:
// stop the server, take a safety backup, extract into a temporary folder, swap
// the folders, start the server again if it was running. If any step before the
// swap fails, the server keeps its files. It fails at once with ErrBusy while
// another task runs for the server, or while it installs.
func (s *Service) StartRestore(srv *store.Server, b *store.Backup, by string) error {
	return s.StartRestoreThen(srv, b, by, nil)
}

// StartRestoreThen is StartRestore with done called once the restore finished
// (err nil: the files were replaced), before the server is started again.
func (s *Service) StartRestoreThen(srv *store.Server, b *store.Backup, by string, done func(err error)) error {
	if b.ServerID != srv.ID {
		return Refusal("the backup belongs to another server")
	}
	if b.Status != store.BackupDone {
		return Refusal("only finished backups can be restored")
	}
	n, err := s.node(srv.NodeID)
	if err != nil {
		return err
	}
	if st, _ := n.Status(srv.ID); st == serverrt.StateUnknown {
		return Refusal("the node is offline: its agent is not connected")
	}
	unlock, err := s.TryLock(srv.ID, Operation{Kind: "restore", BackupID: b.ID, Step: "stopping"})
	if err != nil {
		return err
	}
	if err := s.checkRestoreSpace(context.Background(), n, srv.ID, b); err != nil {
		unlock()
		return err
	}
	if s.Quota != nil {
		if err := s.Quota.CheckRestore(context.Background(), srv, b.Unpacked, b.Size); err != nil {
			unlock()
			return Refusal(err.Error())
		}
	}
	release, err := n.Hold(srv.ID, "a backup is being restored")
	if err != nil {
		unlock()
		if errors.Is(err, serverrt.ErrBusy) {
			return Refusal("the server is installing; restore once the install finished")
		}
		return Refusal(err.Error())
	}
	go func() {
		defer unlock()
		s.restore(context.Background(), n, srv, b, by, release, done)
	}()
	return nil
}

func (s *Service) restore(ctx context.Context, n Node, srv *store.Server, b *store.Backup, by string, release func(), done func(error)) {
	id := srv.ID
	released := false
	if done == nil {
		done = func(error) {}
	}
	defer func() {
		if !released {
			release()
		}
	}()
	fail := func(wasRunning bool, err error) {
		s.log.Warn("restore failed", "server", id, "backup", b.ID, "err", err)
		n.Note(id, "\x1b[31mRestore failed:\x1b[0m %v. The server files were not changed.", err)
		done(err)
		release()
		released = true
		if wasRunning {
			s.startAgain(ctx, n, id)
		}
	}

	n.Note(id, "Restoring the backup from %s.", b.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"))
	state, _ := n.Status(id)
	wasRunning := state == serverrt.StateRunning || state == serverrt.StateStarting
	if wasRunning || state == serverrt.StateStopping {
		if state != serverrt.StateStopping {
			if err := n.Stop(id); err != nil && !errors.Is(err, serverrt.ErrNotRunning) {
				fail(false, fmt.Errorf("stop the server: %w", err))
				return
			}
		}
		if !n.WaitStopped(id, s.stopTimeout) {
			fail(false, fmt.Errorf("the server did not stop within %s", s.stopTimeout))
			return
		}
	}

	s.SetStep(id, "safety")
	safety := Request{Server: srv, Kind: store.BackupSafety, Note: SafetyNote(b), CreatedBy: by, protect: b.ID}
	sb, err := s.begin(ctx, n, safety)
	if err == nil {
		err = s.run(ctx, n, safety, sb)
	}
	if err != nil {
		fail(wasRunning, fmt.Errorf("the safety backup failed, so nothing was restored: %w", err))
		return
	}

	s.SetStep(id, "restoring")
	src := backupfs.Source{File: b.File, SHA256: b.SHA256, Database: s.withDatabase(ctx, id, false)}
	if b.RemoteKey != "" {
		src.S3 = s.s3Target(ctx, b.RemoteKey)
	}
	warnings, err := n.BackupReplace(s.tracked(ctx, id), id, src)
	if s.Quota != nil {
		s.Quota.Changed(id)
	}
	if err != nil {
		fail(wasRunning, err)
		return
	}
	for _, w := range warnings {
		n.Note(id, "Restore: %s", w)
	}
	s.log.Info("backup restored", "server", id, "backup", b.ID, "safety", sb.ID)
	n.Note(id, "Restored. The files from before are in the safety backup \"%s\".", sb.Note)
	done(nil)
	release()
	released = true
	if wasRunning {
		s.SetStep(id, "starting")
		s.startAgain(ctx, n, id)
	}
}

func (s *Service) startAgain(ctx context.Context, n Node, id string) {
	srv, err := s.st.Server(ctx, id)
	if err == nil {
		spec := srv.Spec()
		spec.IgnoreMemory = true // it ran before the restore
		err = n.Start(spec)
	}
	if err != nil {
		n.Note(id, "\x1b[31mCould not start the server again:\x1b[0m %v", err)
	}
}
