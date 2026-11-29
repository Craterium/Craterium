//go:build !windows

package files

import (
	"os"
	"path"
	"syscall"
)

// keepOwner gives p, and parent folders created along with it, to the owner of
// the server folder when the panel runs as root. Servers run as that user (the
// Docker runtime never runs them as root), so they must be able to read and
// change what the panel wrote.
func keepOwner(root *os.Root, p string) {
	if os.Geteuid() != 0 {
		return // files are created as the panel user, who owns the folder
	}
	uid, gid, ok := lstatOwner(root, ".")
	if !ok || uid == 0 {
		return
	}
	for q := path.Clean(p); q != "." && q != "/" && q != ""; q = path.Dir(q) {
		u, g, ok := lstatOwner(root, q)
		if !ok || (u == uid && g == gid) {
			return // the rest of the chain is older and already fine
		}
		_ = root.Lchown(q, uid, gid)
	}
}

func lstatOwner(root *os.Root, p string) (int, int, bool) {
	fi, err := root.Lstat(p)
	if err != nil {
		return 0, 0, false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}
