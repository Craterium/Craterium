package backupfs

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ArchiveFile is one archive in a node's backups folder.
type ArchiveFile struct {
	Server  string    `json:"server"`
	File    string    `json:"file"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod_time"`
}

// MaxListed bounds BackupList.
const MaxListed = 20000

// BackupList lists every finished archive in the backups folder (partial
// ones are left out), for the panel to find archives it has no record of
// (orphans: the panel stopped between the archive and its record, or a
// server's folder outlived the server).
func (d Disk) BackupList(ctx context.Context) ([]ArchiveFile, error) {
	out := []ArchiveFile{}
	servers, err := os.ReadDir(d.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, sd := range servers {
		if !sd.IsDir() || !validName(sd.Name()) {
			continue
		}
		files, err := os.ReadDir(filepath.Join(d.Root, sd.Name()))
		if err != nil {
			continue
		}
		for _, f := range files {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if !f.Type().IsRegular() || !validName(f.Name()) || !strings.HasSuffix(f.Name(), ".tar.zst") {
				continue
			}
			fi, err := f.Info()
			if err != nil {
				continue
			}
			out = append(out, ArchiveFile{Server: sd.Name(), File: f.Name(), Size: fi.Size(), ModTime: fi.ModTime().UTC()})
			if len(out) >= MaxListed {
				return out, nil
			}
		}
	}
	return out, nil
}
