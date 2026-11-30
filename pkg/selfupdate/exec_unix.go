//go:build !windows

package selfupdate

import (
	"os"
	"syscall"
)

// Reexec replaces the running process with exe, keeping the process id, the
// arguments and the environment. A service manager (systemd) sees the same
// process continue; game servers, which are separate processes, keep running.
// The caller must have closed its listeners and files first.
func Reexec(exe string) error {
	return syscall.Exec(exe, os.Args, os.Environ())
}
