//go:build unix && !linux

package serverrt

import "syscall"

// procToken on BSD/macOS only checks that the process exists.
func procToken(pid int) (token string, alive bool) {
	return "", syscall.Kill(pid, 0) == nil
}
