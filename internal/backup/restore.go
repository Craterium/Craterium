package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Temporary folders next to the server folders (same file system, so the swap is
// a rename). Recover finishes or rolls back a swap a crash interrupted.
const (
	restorePrefix  = ".restore-"  // the archive is extracted here
	replacedPrefix = ".replaced-" // the old folder, until the new one is in place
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
	if b.ServerID != srv.ID {
		return Refusal("the backup belongs to another server")
	}
	if b.Status != store.BackupDone {
		return Refusal("only finished backups can be restored")
	}
	unlock, err := s.TryLock(srv.ID, Operation{Kind: "restore", BackupID: b.ID, Step: "stopping"})
	if err != nil {
		return err
	}
	release, err := s.rt.Hold(srv.ID, "a backup is being restored")
	if err != nil {
		unlock()
		if errors.Is(err, serverrt.ErrBusy) {
			return Refusal("the server is installing; restore once the install finished")
		}
		return Refusal(err.Error())
	}
	go func() {
		defer unlock()
		s.restore(context.Background(), srv, b, by, release)
	}()
	return nil
}

func (s *Service) restore(ctx context.Context, srv *store.Server, b *store.Backup, by string, release func()) {
	id := srv.ID
	released := false
	defer func() {
		if !released {
			release()
		}
	}()
	fail := func(wasRunning bool, err error) {
		s.log.Warn("restore failed", "server", id, "backup", b.ID, "err", err)
		s.rt.Note(id, "\x1b[31mRestore failed:\x1b[0m %v. The server files were not changed.", err)
		release()
		released = true
		if wasRunning {
			s.startAgain(ctx, id)
		}
	}

	s.rt.Note(id, "Restoring the backup from %s.", b.CreatedAt.UTC().Format("2006-01-02 15:04 UTC"))
	state, _ := s.rt.Status(id)
	wasRunning := state == serverrt.StateRunning || state == serverrt.StateStarting
	if wasRunning || state == serverrt.StateStopping {
		if state != serverrt.StateStopping {
			if err := s.rt.Stop(id); err != nil && !errors.Is(err, serverrt.ErrNotRunning) {
				fail(false, fmt.Errorf("stop the server: %w", err))
				return
			}
		}
		if !s.rt.WaitStopped(id, s.stopTimeout) {
			fail(false, fmt.Errorf("the server did not stop within %s", s.stopTimeout))
			return
		}
	}

	s.SetStep(id, "safety")
	safety := Request{Server: srv, Kind: store.BackupSafety, Note: SafetyNote(b), CreatedBy: by, protect: b.ID}
	sb, err := s.begin(ctx, safety)
	if err == nil {
		err = s.run(ctx, safety, sb)
	}
	if err != nil {
		fail(wasRunning, fmt.Errorf("the safety backup failed, so nothing was restored: %w", err))
		return
	}

	s.SetStep(id, "restoring")
	if err := s.replace(ctx, id, b); err != nil {
		fail(wasRunning, err)
		return
	}
	s.log.Info("backup restored", "server", id, "backup", b.ID, "safety", sb.ID)
	s.rt.Note(id, "Restored. The files from before are in the safety backup \"%s\".", sb.Note)
	release()
	released = true
	if wasRunning {
		s.SetStep(id, "starting")
		s.startAgain(ctx, id)
	}
}

func (s *Service) startAgain(ctx context.Context, id string) {
	srv, err := s.st.Server(ctx, id)
	if err == nil {
		err = s.rt.Start(srv.Spec())
	}
	if err != nil {
		s.rt.Note(id, "\x1b[31mCould not start the server again:\x1b[0m %v", err)
	}
}

// replace extracts b next to the server folder, checks its checksum and swaps it in.
func (s *Service) replace(ctx context.Context, id string, b *store.Backup) error {
	dir := s.rt.Dir(id)
	parent := filepath.Dir(dir)
	tmp := filepath.Join(parent, restorePrefix+id)
	old := filepath.Join(parent, replacedPrefix+id)
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(parent, 0o750); err != nil {
		return err
	}
	if err := os.Mkdir(tmp, 0o750); err != nil {
		return err
	}
	ok := false
	defer func() {
		if !ok {
			os.RemoveAll(tmp)
		}
	}()

	src, _, err := s.Open(ctx, b)
	if err != nil {
		return err
	}
	hr := &hashReader{r: src, h: sha256.New()}
	st, err := Extract(hr, tmp)
	if err == nil {
		_, err = io.Copy(io.Discard, hr) // the checksum covers the whole file
	}
	src.Close()
	if err != nil {
		return fmt.Errorf("extract: %w", err)
	}
	if b.SHA256 != "" && hex.EncodeToString(hr.h.Sum(nil)) != b.SHA256 {
		return errors.New("the backup file is damaged (checksum mismatch)")
	}
	for _, w := range st.Warnings {
		s.rt.Note(id, "Restore: %s", w)
	}
	if err := matchOwner(tmp, dir); err != nil {
		return fmt.Errorf("set the owner of the restored files: %w", err)
	}

	// swap: old folder aside, new one in place
	if err := os.RemoveAll(old); err != nil {
		return err
	}
	hadDir := true
	if err := os.Rename(dir, old); errors.Is(err, os.ErrNotExist) {
		hadDir = false
	} else if err != nil {
		return fmt.Errorf("move the old files aside: %w", err)
	}
	if err := os.Rename(tmp, dir); err != nil {
		if hadDir {
			_ = os.Rename(old, dir)
		}
		return fmt.Errorf("move the restored files in place: %w", err)
	}
	ok = true
	if hadDir {
		// a legacy .craterium folder (console log, pidfile) stays with the server
		if _, err := os.Lstat(filepath.Join(old, MetaDir)); err == nil {
			_ = os.Rename(filepath.Join(old, MetaDir), filepath.Join(dir, MetaDir))
		}
		if err := os.RemoveAll(old); err != nil {
			s.log.Warn("remove replaced server files", "path", old, "err", err)
		}
	}
	return nil
}

// recoverSwaps finishes restores a crash interrupted: if the server folder is
// missing but the replaced one exists, the swap is rolled back; leftovers are removed.
func (s *Service) recoverSwaps() {
	parent := filepath.Dir(s.rt.Dir("x"))
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		name := e.Name()
		p := filepath.Join(parent, name)
		switch {
		case strings.HasPrefix(name, replacedPrefix):
			dir := s.rt.Dir(strings.TrimPrefix(name, replacedPrefix))
			if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
				if err := os.Rename(p, dir); err == nil {
					s.log.Warn("rolled back an interrupted restore", "path", dir)
					continue
				}
			}
			_ = os.RemoveAll(p)
		case strings.HasPrefix(name, restorePrefix):
			_ = os.RemoveAll(p)
		}
	}
}
