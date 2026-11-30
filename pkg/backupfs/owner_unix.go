//go:build !windows

package backupfs

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// matchOwner gives every entry below dir the owner of like, when the panel runs
// as root (restored files would otherwise belong to root and the server, which
// runs as the folder's owner, could not write them). Links are not followed.
func matchOwner(dir, like string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	fi, err := os.Lstat(like)
	if err != nil {
		return nil // nothing to match (a server that was never installed)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	uid, gid := int(st.Uid), int(st.Gid)
	return filepath.WalkDir(dir, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		return os.Lchown(p, uid, gid)
	})
}
