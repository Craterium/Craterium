//go:build !windows

package geyser

import (
	"os"
	"syscall"
)

// matchOwner gives file p the owner of folder dir when the panel runs as
// root and they differ.
func matchOwner(p, dir string) error {
	if os.Geteuid() != 0 {
		return nil
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid == 0 {
		return nil
	}
	return os.Lchown(p, int(st.Uid), int(st.Gid))
}
