//go:build linux || darwin || freebsd

package importer

import (
	"os"
	"syscall"
)

// worldLocked reports whether another process holds the lock a running
// Minecraft server keeps on <world>/session.lock (FileChannel.tryLock, an
// fcntl lock on Unix). F_GETLK only asks; the file is opened read-only and
// left as it is.
func worldLocked(r *os.Root, name string) bool {
	fi, err := r.Lstat(name)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	f, err := r.Open(name)
	if err != nil {
		return false
	}
	defer f.Close()
	lk := syscall.Flock_t{Type: syscall.F_WRLCK, Whence: 0, Start: 0, Len: 0}
	if err := syscall.FcntlFlock(f.Fd(), syscall.F_GETLK, &lk); err != nil {
		return false
	}
	return lk.Type != syscall.F_UNLCK
}
