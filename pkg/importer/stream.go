package importer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"
)

// Put stores one file of an import (a remote node's upload stream).
type Put func(ctx context.Context, p string, r io.Reader) error

// Stream copies the folder src file by file through put, for an import onto
// a remote node, where files arrive through the agent's upload path. Folders
// are created by the uploads; empty folders, symlinks, file modes and times
// are not carried over (the upload path does not keep them), and skip names
// paths (slash-separated, relative) to leave out. The source is only read,
// through an os.Root.
func Stream(ctx context.Context, src string, put Put, skip func(p string) bool, progress Progress) (*CopyReport, error) {
	sr, err := os.OpenRoot(src)
	if err != nil {
		return nil, err
	}
	defer sr.Close()
	rep := &CopyReport{Skipped: []string{}}
	last := time.Now()
	tick := func(force bool) {
		if progress != nil && (force || time.Since(last) > 250*time.Millisecond) {
			last = time.Now()
			progress(rep.Bytes, rep.Files)
		}
	}
	var walk func(dir string) error
	walk = func(dir string) error {
		f, err := sr.Open(dir)
		if err != nil {
			return err
		}
		list, err := f.ReadDir(-1)
		f.Close()
		if err != nil {
			return err
		}
		for _, e := range list {
			if err := ctx.Err(); err != nil {
				return err
			}
			p := path.Join(dir, e.Name())
			if dir == "." {
				if why, ok := skipTop[strings.ToLower(e.Name())]; ok {
					rep.skip(p, why)
					continue
				}
			}
			if skip != nil && skip(p) {
				continue
			}
			fi, err := sr.Lstat(p)
			if err != nil {
				return err
			}
			switch m := fi.Mode(); {
			case m.IsDir():
				if err := walk(p); err != nil {
					return err
				}
			case m.IsRegular():
				n, err := streamFile(ctx, sr, p, put)
				if err != nil {
					return fmt.Errorf("%s: %w", p, err)
				}
				rep.Files++
				rep.Bytes += n
				tick(false)
			case m&fs.ModeSymlink != 0:
				rep.skip(p, "symlinks are not copied to a remote node")
			default:
				rep.skip(p, "not a regular file ("+m.Type().String()+")")
			}
		}
		return nil
	}
	if err := walk("."); err != nil {
		return rep, err
	}
	tick(true)
	return rep, nil
}

func streamFile(ctx context.Context, sr *os.Root, p string, put Put) (int64, error) {
	in, err := sr.Open(p)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	if st, err := in.Stat(); err != nil || !st.Mode().IsRegular() {
		return 0, errors.New("changed while copying")
	}
	cr := &countReader{r: in}
	err = put(ctx, p, cr)
	return cr.n, err
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
