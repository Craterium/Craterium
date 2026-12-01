//go:build !(linux || darwin || freebsd)

package importer

import "os"

// worldLocked cannot ask for the lock on this system without opening
// session.lock for writing, which would change it; the other checks
// (port, Crafty's state) still run.
func worldLocked(r *os.Root, name string) bool { return false }
