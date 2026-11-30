package serverrt

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// A server's folder belongs to the server: a plugin, a mod or anything running
// in its container can put symlinks anywhere in it. The panel touches files in
// it only through os.Root, so a link cannot point the panel at a file outside
// the folder. Craterium's own state (console log, pidfile, FIFO) is kept out of
// the folder entirely, in <data>/run/<id> (see Manager.meta).

func readServerFile(dir, name string) ([]byte, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return r.ReadFile(filepath.ToSlash(name))
}

func writeServerFile(dir, name string, b []byte) error {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer r.Close()
	name = filepath.ToSlash(name)
	if d := filepath.Dir(name); d != "." {
		if err := r.MkdirAll(d, 0o750); err != nil {
			return err
		}
	}
	return r.WriteFile(name, b, 0o640)
}

// serverFileExists reports whether name is a regular file inside dir.
func serverFileExists(dir, name string) bool {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer r.Close()
	fi, err := r.Stat(filepath.ToSlash(name))
	return err == nil && fi.Mode().IsRegular()
}

func removeServerFile(dir, name string) error {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer r.Close()
	err = r.Remove(filepath.ToSlash(name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// legacyMeta is where Craterium kept its state before it moved out of the
// server folder (inside it, where the server could replace it with symlinks).
const legacyMeta = ".craterium"

// migrateLegacyMeta moves a pidfile, console log and FIFO left by an older
// panel from <server>/.craterium to the run folder, so a server that kept
// running through the update is reconnected. Only entries of the expected type
// are moved (a symlink planted by the server is not), and the old folder is
// removed. Renaming keeps open files working: the server keeps writing to the
// same log and reading the same FIFO.
func (m *Manager) migrateLegacyMeta(id string) {
	old := filepath.Join(m.Dir(id), legacyMeta)
	fi, err := os.Lstat(old)
	if err != nil {
		return
	}
	if fi.IsDir() {
		if err := os.MkdirAll(m.meta(id), 0o700); err != nil {
			m.log.Warn("cannot create the run folder", "server", id, "err", err)
			return
		}
		for name, want := range map[string]fs.FileMode{"pid.json": 0, "console.log": 0, "stdin": fs.ModeNamedPipe} {
			e, err := os.Lstat(filepath.Join(old, name))
			if err != nil || e.Mode().Type() != want || !singleLink(e) {
				continue
			}
			dst := filepath.Join(m.meta(id), name)
			if _, err := os.Lstat(dst); err == nil {
				continue
			}
			_ = os.Rename(filepath.Join(old, name), dst)
		}
	}
	// RemoveAll does not follow symlinks, so a planted link is removed, not its target
	_ = os.RemoveAll(old)
}
