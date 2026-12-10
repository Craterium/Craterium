package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/files"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// The copy machinery shared by clone, refresh and move (transfer.go). A copy
// always starts from an archive of the source taken like a backup
// (backup.Service.Snapshot: save-off, flush, save-on while it runs). The
// archive then has to reach the backups folder of the target server on the
// target node, where the restore code unpacks it (backupfs.Disk.BackupReplace:
// extract next to the folder, check the SHA-256, swap by rename), so a copy
// that fails before the swap leaves the target as it was:
//
//   - the local node stores what the panel streams to it (Disk.BackupStore);
//   - an agent that announces backup.store receives it over a stream and keeps
//     it only when size and SHA-256 match (Remote.BackupReceive);
//   - an older agent gets it through S3, when S3 is set up: the source node
//     uploads it, the target node downloads it while it restores;
//   - otherwise the copy is refused before anything starts.
//
// Archives always pass through the panel between two folders, also on one
// remote node: no agent call copies an archive between two servers' folders.

// placer is a node that can be told about a server it does not run yet
// (agentlink.Remote.Register).
type placer interface {
	Register(ctx context.Context, s *serverrt.Server) error
}

// transferFile names the transient archive of a job.
func transferFile(jobID string) string {
	return time.Now().UTC().Format("20060102-150405") + "-copy-" + jobID + ".tar.zst"
}

// sendProblem says why an archive cannot reach a server's folder on the
// target node ("" = it can). srcRemote: the source node is an agent (an S3
// relay needs it to upload).
func (s *Server) sendProblem(ctx context.Context, dst nodes.Runtime, nodeName string) string {
	if _, ok := dst.(backup.StoreNode); ok {
		return ""
	}
	if rn, ok := dst.(backup.ReceiveNode); ok {
		can, online := rn.CanReceiveBackups()
		if !online {
			return "The node " + nodeName + " is offline: its agent is not connected."
		}
		if can {
			return ""
		}
	}
	if s.bk.RelayTarget(ctx, "check") != nil {
		return ""
	}
	return "The agent on " + nodeName + " is too old to receive copied files. Update it (Settings, Updates), or set up S3 storage (Settings, Backups) to copy through S3."
}

// sentArchive is where the archive is for the restore on the target node.
type sentArchive struct {
	src     backupfs.Source
	cleanup func(ctx context.Context) // removes the copy on the target or in S3
}

// sendArchive brings the archive file of srcID (size bytes, SHA-256 sha) on
// srcRT into the backups folder of dstID on dstRT, checking both on arrival.
// key names the S3 object of a relay.
func (s *Server) sendArchive(ctx context.Context, srcRT nodes.Runtime, srcID, file string, size int64, sha string, dstRT nodes.Runtime, dstID, key string, report progress.Func) (*sentArchive, error) {
	if srcRT == dstRT && srcID == dstID {
		return &sentArchive{src: backupfs.Source{File: file, SHA256: sha}, cleanup: func(context.Context) {}}, nil
	}
	removeDst := func(ctx context.Context) { _ = dstRT.BackupRemove(ctx, dstID, file) }
	if sn, ok := dstRT.(backup.StoreNode); ok {
		r, _, err := srcRT.BackupOpen(ctx, srcID, file)
		if err != nil {
			return nil, err
		}
		defer r.Close()
		m := progress.New(report, "Copying", progress.Bytes, size)
		n, sum, err := sn.BackupStore(progress.With(ctx, nil), dstID, file, m.Reader(r))
		if err != nil {
			removeDst(context.WithoutCancel(ctx))
			return nil, err
		}
		m.Finish()
		if n != size || sum != sha {
			removeDst(context.WithoutCancel(ctx))
			return nil, errors.New("the copy arrived incomplete or damaged (size or checksum mismatch)")
		}
		return &sentArchive{src: backupfs.Source{File: file, SHA256: sha}, cleanup: removeDst}, nil
	}
	if rn, ok := dstRT.(backup.ReceiveNode); ok {
		if can, _ := rn.CanReceiveBackups(); can {
			r, _, err := srcRT.BackupOpen(ctx, srcID, file)
			if err != nil {
				return nil, err
			}
			defer r.Close()
			// the node keeps it only when size and SHA-256 match
			if err := rn.BackupReceive(progress.With(ctx, report), dstID, file, r, size, sha); err != nil {
				return nil, err
			}
			return &sentArchive{src: backupfs.Source{File: file, SHA256: sha}, cleanup: removeDst}, nil
		}
	}
	t := s.bk.RelayTarget(ctx, key)
	if t == nil {
		return nil, errors.New("the target node's agent cannot receive files and S3 storage is not set up")
	}
	if err := srcRT.BackupUpload(progress.With(ctx, report), srcID, file, *t); err != nil {
		return nil, fmt.Errorf("upload to S3: %w", err)
	}
	return &sentArchive{src: backupfs.Source{S3: t, SHA256: sha}, cleanup: func(ctx context.Context) { s.bk.DeleteRelay(ctx, t) }}, nil
}

// register tells a remote target node about the server (installed, so the
// agent does not mark an install as interrupted).
func register(ctx context.Context, rt nodes.Runtime, v *store.Server) error {
	p, ok := rt.(placer)
	if !ok {
		return nil
	}
	spec := v.Spec()
	spec.InstallState = serverrt.InstallInstalled
	return p.Register(ctx, spec)
}

// ---- server.properties of a copy ----

// copyProperties is what a copy's server.properties gets: its own port, no
// old server-ip, an enabled query listener on its own port and, for copies
// (not moves), RCON off: the source's RCON password and port came along.
func (s *Server) fixCopyProperties(ctx context.Context, rt nodes.Runtime, v *store.Server, rconOff bool) error {
	if v.Kind == "proxy" {
		return nil
	}
	var f fileops.TextFile
	if err := rt.FileOp(ctx, v.ID, fileops.OpRead, fileops.PathParams{Path: "server.properties"}, &f); err != nil {
		var fe *fileops.Error
		if errors.As(err, &fe) && fe.Code == fileops.CodeNotFound {
			return nil
		}
		return err
	}
	set := map[string]string{"server-port": fmt.Sprint(v.Port)}
	props := rawProperties(f.Content)
	if props["server-ip"] != "" {
		set["server-ip"] = ""
	}
	if props["enable-query"] == "true" {
		set["query.port"] = fmt.Sprint(v.Port)
	}
	if rconOff && props["enable-rcon"] == "true" {
		set["enable-rcon"] = "false"
	}
	out := serverrt.SetProperties(f.Content, set)
	if out == f.Content {
		return nil
	}
	return rt.FileOp(ctx, v.ID, fileops.OpWrite, fileops.WriteParams{Path: "server.properties", Content: out, BaseSHA256: f.SHA256}, nil)
}

// ---- refresh of configs and plugins only ----

// Folders and files a "configs and plugins" refresh takes from the main
// server (see docs/decisions.md). Folders follow the main server exactly
// (one the main server lacks is removed from the test copy); files are
// replaced or added, never removed. server.properties is merged
// (keptProperties stay the test copy's).
var (
	refreshDirs = []string{"plugins", "mods", "config", "defaultconfigs"}
	refreshExts = []string{".yml", ".yaml", ".json", ".toml", ".properties", ".conf", ".cfg", ".txt"}
	// files with these names are the test copy's own, or player data
	refreshSkip = []string{"eula.txt", "usercache.json", "version_history.json", "server.properties", "help.txt"}
	// server.properties keys that stay the test copy's: its address, its
	// world, its RCON and its message of the day (players see it is a test)
	keptProperties = []string{"server-port", "server-ip", "query.port", "enable-rcon", "rcon.port", "rcon.password",
		"level-name", "level-seed", "level-type", "generator-settings", "motd"}
)

// refreshTakes reports whether a top-level entry of the main server is part
// of a configs and plugins refresh.
func refreshTakes(e files.Entry) bool {
	if strings.HasPrefix(e.Name, ".") {
		return false
	}
	if e.Type == "dir" {
		return slices.Contains(refreshDirs, e.Name)
	}
	if e.Type != "file" || slices.Contains(refreshSkip, e.Name) {
		return false
	}
	return slices.Contains(refreshExts, strings.ToLower(path.Ext(e.Name)))
}

// refreshIgnore leaves everything else out of the main server's archive:
// one anchored line per top-level entry that is not taken. Names with glob
// characters cannot be written as a line; they are archived and left out
// when the files are put in place. server.properties is archived for the
// merge.
func refreshIgnore(top []files.Entry) string {
	var b strings.Builder
	for _, e := range top {
		if refreshTakes(e) || e.Name == "server.properties" || strings.ContainsAny(e.Name, "*?[]\\\n\r") {
			continue
		}
		b.WriteString("/" + e.Name)
		if e.Type == "dir" {
			b.WriteString("/")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func listTop(ctx context.Context, rt nodes.Runtime, id string) ([]files.Entry, error) {
	var ls fileops.Listing
	if err := rt.FileOp(ctx, id, fileops.OpList, fileops.PathParams{Path: "."}, &ls); err != nil {
		return nil, err
	}
	return ls.Entries, nil
}

func randomTag() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// applyRefresh puts the main server's configs and plugins (archive file of
// mainID on mainRT, size bytes) in place in the stopped, held test copy: the
// archive is uploaded into the copy's folder, unpacked into a hidden staging
// folder, then each entry replaces the copy's own, whose old version is
// moved aside first; on a failure the moved ones come back. It returns how
// many entries were replaced.
func (s *Server) applyRefresh(ctx context.Context, mainRT nodes.Runtime, mainID, file string, size int64, rt nodes.Runtime, id string, report progress.Func) (int, error) {
	tag := randomTag()
	archive := ".refresh-" + tag + ".tar.zst"
	staging := ".refresh-" + tag
	aside := ".refresh-old-" + tag
	action := func(ctx context.Context, a fileops.ActionParams) error {
		return rt.FileOp(ctx, id, fileops.OpAction, a, nil)
	}
	del := func(paths ...string) {
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Minute)
		defer cancel()
		_ = action(dctx, fileops.ActionParams{Action: "delete", Paths: paths})
	}
	defer del(archive, staging)

	r, _, err := mainRT.BackupOpen(ctx, mainID, file)
	if err != nil {
		return 0, err
	}
	m := progress.New(report, "Copying", progress.Bytes, size)
	_, err = rt.Upload(ctx, id, archive, m.Reader(r))
	r.Close()
	if err != nil {
		return 0, fmt.Errorf("send the files: %w", err)
	}
	m.Finish()
	if err := action(ctx, fileops.ActionParams{Action: "extract", Path: archive, To: staging}); err != nil {
		return 0, fmt.Errorf("unpack the files: %w", err)
	}
	newTop, err := listDir(ctx, rt, id, staging)
	if err != nil {
		return 0, err
	}
	have, err := listTop(ctx, rt, id)
	if err != nil {
		return 0, err
	}
	in := map[string]files.Entry{}
	for _, e := range newTop {
		if refreshTakes(e) {
			in[e.Name] = e
		}
	}
	// what leaves: the copy's entry where the main server has one, and the
	// copy's refreshed folders the main server does not have
	var out []string
	for _, e := range have {
		if _, ok := in[e.Name]; ok || (e.Type == "dir" && slices.Contains(refreshDirs, e.Name)) {
			out = append(out, e.Name)
		}
	}
	sort.Strings(out)
	var moved, placed []string
	undo := func() {
		uctx := context.WithoutCancel(ctx)
		for _, p := range placed {
			_ = action(uctx, fileops.ActionParams{Action: "delete", Paths: []string{p}})
		}
		for _, p := range moved {
			_ = action(uctx, fileops.ActionParams{Action: "rename", Path: aside + "/" + p, To: p})
		}
	}
	for _, name := range out {
		if err := action(ctx, fileops.ActionParams{Action: "rename", Path: name, To: aside + "/" + name}); err != nil {
			undo()
			return 0, fmt.Errorf("move %s aside: %w", name, err)
		}
		moved = append(moved, name)
	}
	names := make([]string, 0, len(in))
	for n := range in {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := action(ctx, fileops.ActionParams{Action: "rename", Path: staging + "/" + name, To: name}); err != nil {
			undo()
			return 0, fmt.Errorf("put %s in place: %w", name, err)
		}
		placed = append(placed, name)
	}
	if err := mergeProperties(ctx, rt, id, staging); err != nil {
		undo()
		return 0, fmt.Errorf("server.properties: %w", err)
	}
	del(aside)
	return len(names), nil
}

func listDir(ctx context.Context, rt nodes.Runtime, id, dir string) ([]files.Entry, error) {
	var ls fileops.Listing
	err := rt.FileOp(ctx, id, fileops.OpList, fileops.PathParams{Path: dir}, &ls)
	var fe *fileops.Error
	if errors.As(err, &fe) && fe.Code == fileops.CodeNotFound {
		return nil, nil
	}
	return ls.Entries, err
}

// mergeProperties takes the main server's server.properties (in staging)
// and keeps the test copy's keptProperties.
func mergeProperties(ctx context.Context, rt nodes.Runtime, id, staging string) error {
	read := func(p string) (fileops.TextFile, bool, error) {
		var f fileops.TextFile
		err := rt.FileOp(ctx, id, fileops.OpRead, fileops.PathParams{Path: p}, &f)
		var fe *fileops.Error
		if errors.As(err, &fe) && fe.Code == fileops.CodeNotFound {
			return f, false, nil
		}
		return f, err == nil, err
	}
	main, ok, err := read(staging + "/server.properties")
	if err != nil || !ok {
		return err
	}
	own, hasOwn, err := read("server.properties")
	if err != nil {
		return err
	}
	keep := map[string]string{}
	if hasOwn {
		props := rawProperties(own.Content)
		for _, k := range keptProperties {
			if v, ok := props[k]; ok {
				keep[k] = v
			}
		}
	}
	out := serverrt.SetProperties(main.Content, keep)
	return rt.FileOp(ctx, id, fileops.OpWrite, fileops.WriteParams{Path: "server.properties", Content: out, BaseSHA256: own.SHA256}, nil)
}

// worldIgnore leaves the server's worlds out of an archive: every top-level
// folder with a level.dat, and the folder level-name points at.
func (s *Server) worldIgnore(ctx context.Context, rt nodes.Runtime, v *store.Server) (string, []string, error) {
	scan, err := s.scanWorlds(ctx, rt, v)
	if err != nil {
		return "", nil, err
	}
	names := []string{}
	for _, w := range scan.Worlds {
		for _, d := range append([]string{w.Name}, w.Companions...) {
			if !slices.Contains(names, d) {
				names = append(names, d)
			}
		}
	}
	var b strings.Builder
	for _, n := range names {
		if n == "" || strings.ContainsAny(n, "*?[]\\\n\r/") {
			continue
		}
		b.WriteString("/" + n + "/\n")
	}
	return b.String(), names, nil
}

// agentFeature reports whether the node's agent announced f; the local node
// has every feature.
func (s *Server) agentFeature(ctx context.Context, nodeID, f string) bool {
	if s.nodes.IsLocal(nodeID) {
		return true
	}
	n, err := s.store.Node(ctx, nodeID)
	if err != nil {
		return false
	}
	return nodeHasFeature(n, f)
}

func nodeHasFeature(n *store.Node, f string) bool {
	var info struct {
		Features []string `json:"features"`
	}
	_ = json.Unmarshal(n.Info, &info)
	return slices.Contains(info.Features, f)
}

// rawProperties reads key=value lines of a .properties file with the values
// as written (escapes kept), so they can be written back unchanged.
func rawProperties(text string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		l = strings.TrimLeft(l, " \t\f")
		if l == "" || l[0] == '#' || l[0] == '!' {
			continue
		}
		i := strings.IndexAny(l, "=:")
		if i < 0 {
			out[strings.TrimSpace(l)] = ""
			continue
		}
		out[strings.TrimSpace(l[:i])] = strings.TrimLeft(l[i+1:], " \t\f")
	}
	return out
}
