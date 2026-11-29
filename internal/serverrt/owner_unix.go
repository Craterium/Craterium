//go:build !windows

package serverrt

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// owner returns the UID and GID owning path.
func owner(path string) (int, int, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return 0, 0, err
	}
	st := fi.Sys().(*syscall.Stat_t)
	return int(st.Uid), int(st.Gid), nil
}

// chownTree gives every file under dir to uid:gid, touching only those that
// differ. Symlinks are changed themselves, never followed.
func chownTree(dir string, uid, gid int) error {
	return filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) == uid && int(st.Gid) == gid {
			return nil
		}
		return os.Lchown(p, uid, gid)
	})
}

// singleLink rejects hard links: a regular file with more than one name might
// be a link to something the panel should not take over.
func singleLink(fi fs.FileInfo) bool {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok {
		return st.Nlink == 1
	}
	return true
}
