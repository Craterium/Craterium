package fileops

import (
	"io/fs"
	"os"
	"strings"

	"github.com/Craterium/Craterium/pkg/hostinfo"
)

// OpDiskUsage measures the server folder and the free space on its disk, for
// the panel's free-space checks before backups and restores. Agents before
// this operation answer "No such file operation"; the panel then estimates
// from the last backup and the node's disk metrics.
const OpDiskUsage = "disk.usage"

type DiskUsage struct {
	// Size is the bytes of the regular files in the folder (symlinks not
	// followed, Craterium's legacy .craterium folder left out).
	Size int64 `json:"size"`
	// Free is the space available on the folder's disk; -1 when unknown.
	Free int64 `json:"free"`
}

func diskUsage(root *os.Root) (DiskUsage, error) {
	var u DiskUsage
	err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable: the size stays an estimate
		}
		if d.IsDir() && !strings.Contains(p, "/") && strings.EqualFold(p, ".craterium") {
			return fs.SkipDir
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				u.Size += fi.Size()
			}
		}
		return nil
	})
	u.Free = -1
	if free, _, ferr := hostinfo.FreeSpace(root.Name()); ferr == nil {
		u.Free = int64(min(free, 1<<62))
	}
	return u, err
}
