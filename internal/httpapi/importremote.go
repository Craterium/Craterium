package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/importer"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Importing onto a remote node. The agent has no call that creates an empty
// server folder, but installing does: the agent installs a fresh jar of the
// server's software (folder, jar, eula.txt, server.properties), then the
// panel holds the server and sends the source's files through the agent's
// upload stream, the same path as uploads in the file manager. The panel
// reads the source (a folder on the panel host, Crafty's folder or an
// extracted zip) and the node writes; nothing on the node reads host paths.
// Keeping the source's own jar would need an agent call to create the folder.

type remoteImport struct {
	dir, uploadBase string
	total           int64
	acceptEULA      bool
}

// importInstallTimeout bounds the fresh install before the copy.
var importInstallTimeout = 35 * time.Minute

func (s *Server) importRemote(v *store.Server, spec *serverrt.Server, nrt nodes.Runtime, job remoteImport) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	defer cancel()
	id := v.ID
	fail := func(msg string) {
		nrt.Note(id, "\x1b[31mImport failed:\x1b[0m %s", msg)
		s.log.Warn("remote import failed", "server", id, "node", v.NodeID, "err", msg)
		if err := s.store.SetInstallResult(context.WithoutCancel(ctx), id, store.InstallFailed, "Import failed: "+msg, v.MCVersion, v.Build, v.JavaMajor, ""); err != nil {
			s.log.Warn("store import result", "server", id, "err", err)
		}
	}

	nrt.Install(spec, job.acceptEULA)
	cur, err := s.waitInstalled(ctx, id, importInstallTimeout)
	if err != nil {
		fail(err.Error())
		return
	}
	release, err := nrt.Hold(id, "its files are being imported")
	if err != nil {
		fail("could not hold the server: " + err.Error())
		return
	}
	defer release()

	// the fresh jar stays; the source's eula.txt does not override the one
	// the install wrote (the admin accepted the EULA for this server)
	var launch serverrt.Launch
	_ = json.Unmarshal([]byte(cur.Launch), &launch)
	skip := func(p string) bool {
		return p == "eula.txt" || (launch.Jar != "" && p == launch.Jar)
	}
	nrt.Note(id, "Copying the imported files to the node (%.1f MB)…", float64(job.total)/1e6)
	lastPct := -1
	rep, err := importer.Stream(ctx, job.dir, func(ctx context.Context, p string, r io.Reader) error {
		_, err := nrt.Upload(ctx, id, p, r)
		return err
	}, skip, func(n int64, files int) {
		if job.total > 0 {
			if pct := int(float64(n) / float64(job.total) * 100); pct/10 != lastPct/10 {
				lastPct = pct
				nrt.Note(id, "Copying… %d%% (%d files)", min(pct, 100), files)
			}
		}
	})
	if err != nil {
		fail(fmt.Sprintf("copying the files: %v. The node has a fresh install plus the files sent so far; delete the server and import again", err))
		return
	}
	if err := s.fixImportedProperties(ctx, nrt, v); err != nil {
		nrt.Note(id, "\x1b[33mCould not adjust server.properties:\x1b[0m %v", err)
	}
	sum := fmt.Sprintf("Imported %d files (%.1f MB)", rep.Files, float64(rep.Bytes)/1e6)
	if rep.SkippedCount > 0 {
		sum += fmt.Sprintf("; left out %d: %s", rep.SkippedCount, strings.Join(rep.Skipped[:min(5, len(rep.Skipped))], ", "))
	}
	nrt.Note(id, "%s. Press Start.", sum)
	s.log.Info("remote import done", "server", id, "node", v.NodeID, "files", rep.Files, "bytes", rep.Bytes)
	if job.uploadBase != "" {
		_ = os.RemoveAll(job.uploadBase)
	}
}

// waitInstalled waits until the server's install finished, as the agent
// reported it to the panel's database.
func (s *Server) waitInstalled(ctx context.Context, id string, d time.Duration) (*store.Server, error) {
	ctx, cancel := context.WithTimeout(ctx, d)
	defer cancel()
	for {
		v, err := s.store.Server(ctx, id)
		if err == nil {
			switch v.InstallState {
			case store.InstallInstalled:
				return v, nil
			case store.InstallFailed:
				return nil, fmt.Errorf("the fresh install failed: %s", v.InstallError)
			}
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("the fresh install did not finish within %s", d)
		case <-time.After(time.Second):
		}
	}
}

// fixImportedProperties clears the old host's server-ip (a LAN address means
// nothing on the node) and moves an enabled query listener off 25565, like
// an import onto the local node does. The port itself is set on every start.
func (s *Server) fixImportedProperties(ctx context.Context, nrt nodes.Runtime, v *store.Server) error {
	if v.Kind == "proxy" {
		return nil
	}
	var f fileops.TextFile
	if err := nrt.FileOp(ctx, v.ID, fileops.OpRead, fileops.PathParams{Path: "server.properties"}, &f); err != nil {
		return err
	}
	set := map[string]string{"server-ip": "", "server-port": fmt.Sprint(v.Port)}
	if strings.Contains(f.Content, "enable-query=true") {
		set["query.port"] = fmt.Sprint(v.Port)
	}
	out := serverrt.SetProperties(f.Content, set)
	if out == f.Content {
		return nil
	}
	return nrt.FileOp(ctx, v.ID, fileops.OpWrite, fileops.WriteParams{Path: "server.properties", Content: out, BaseSHA256: f.SHA256}, nil)
}
