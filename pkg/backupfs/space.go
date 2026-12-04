package backupfs

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/Craterium/Craterium/pkg/hostinfo"
)

// Free-space checks before a backup, a restore or an import: the panel
// estimates what the task writes and refuses early with a clear message,
// instead of failing half-way with a full disk.

// ErrSizeUnknown: the node cannot tell how big a server folder is (an agent
// built before the disk.usage file operation).
var ErrSizeUnknown = errors.New("the node cannot measure the folder")

// Margin is added to every estimate: file system overhead, logs the server
// writes meanwhile, and room left for everything else on the disk.
func Margin(n int64) int64 { return n/20 + 256<<20 }

// DirSize adds up the sizes of the regular files below dir, without following
// symlinks and without Craterium's legacy .craterium folder. A missing dir is 0.
func DirSize(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == dir && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return nil // unreadable: skip, the estimate stays an estimate
		}
		if d.IsDir() && p != dir && strings.EqualFold(d.Name(), MetaDir) && filepath.Dir(p) == dir {
			return fs.SkipDir
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return nil
	})
	return total, err
}

// FreeSpace is the space available to the node's user on the disk that holds
// path.
func FreeSpace(path string) (int64, error) {
	free, _, err := hostinfo.FreeSpace(path)
	return int64(min(free, 1<<62)), err
}

// HumanBytes formats a size: 1.5 GB, 300 MB.
func HumanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}

// SpaceError: a task needs more space than the disk has free.
type SpaceError struct {
	What  string // "a backup", "the restore", "the import"
	Where string // "the panel host", "the node node-1"
	Need  int64
	Free  int64
	Basis string // what the estimate is made of, e.g. "the server folder is 3.2 GB"
}

func (e *SpaceError) Error() string {
	msg := fmt.Sprintf("not enough free space on %s for %s: about %s needed, %s free", e.Where, e.What, HumanBytes(e.Need), HumanBytes(e.Free))
	if e.Basis != "" {
		msg += " (" + e.Basis + ")"
	}
	return msg + ". Free up space (delete old backups, logs or unused servers) and try again"
}

// CheckSpace returns a *SpaceError when need (before the margin) does not fit
// in free.
func CheckSpace(what, where string, need, free int64, basis string) error {
	if total := need + Margin(need); free < total {
		return &SpaceError{What: what, Where: where, Need: total, Free: free, Basis: basis}
	}
	return nil
}
