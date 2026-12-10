package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/internal/worlds"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/configedit"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/files"
	"github.com/Craterium/Craterium/pkg/progress"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// The Worlds tab: the worlds in a server's folder (internal/worlds), found
// on its node (fileops.OpWorldScan) and changed with the file operations
// every node has, so it works on remote nodes too.
//
// Rights: everyone with view sees the list; downloading needs files.read or
// backups; changing needs files.write. Worlds are data, not code the panel
// runs, so on native servers (where files.write is admin-only, security
// review H1) operators may change worlds as on Docker: only world folders
// and level-name/level-seed in server.properties are written, never a
// folder the server loads code from (worlds.CheckName, worlds.Protected).

// worldUploadLimits bound an uploaded world (tests lower them).
var worldUploadLimits = backupfs.DefaultImportLimits

// worldsHold is the reason shown to whoever starts the server meanwhile.
const worldsHold = "a world is being changed"

// canWorlds reports whether the user may change v's worlds: files.write, or
// files.write as they would have it if v ran in Docker.
func (s *Server) canWorlds(r *http.Request, v *store.Server) bool {
	return s.can(r, v, store.RightFilesWrite) || s.nativeLocked(r, v, store.RightFilesWrite)
}

// worldTarget is fileTarget for changes to worlds.
func (s *Server) worldTarget(w http.ResponseWriter, r *http.Request) (*store.Server, nodes.Runtime) {
	v, rt := s.fileTarget(w, r, true)
	if rt == nil {
		return nil, nil
	}
	if !s.canWorlds(r, v) {
		problem(w, http.StatusForbidden, "You do not have permission to change worlds: it needs the Write files right.")
		return nil, nil
	}
	if v.Kind == "proxy" {
		problem(w, http.StatusConflict, "A proxy has no worlds.")
		return nil, nil
	}
	return v, rt
}

// isStopped: no process runs or is about to, so world folders may change.
func isStopped(rt nodes.Runtime, id string) bool {
	switch st, _ := rt.Status(id); st {
	case serverrt.StateStopped, serverrt.StateCrashed, serverrt.StateFailed:
		return true
	}
	return false
}

// serverStopped is isStopped; tests replace it.
var serverStopped = isStopped

const needStopped = "Stop the server first: the running server keeps its worlds open and would write them back."

// oldAgent reports whether err says the node does not know an operation.
func oldAgent(err error) bool {
	var fe *fileops.Error
	return errors.As(err, &fe) && strings.HasPrefix(fe.Message, "No such file operation")
}

// scanWorlds lists v's worlds. Agents without worlds.scan are scanned
// through list and download calls, without sizes.
func (s *Server) scanWorlds(ctx context.Context, rt nodes.Runtime, v *store.Server) (worlds.View, error) {
	var scan fileops.WorldScan
	err := rt.FileOp(ctx, v.ID, fileops.OpWorldScan, nil, &scan)
	if oldAgent(err) {
		scan, err = fileops.ScanWorlds(callWorldFS{ctx: ctx, rt: rt, id: v.ID})
	}
	if err != nil {
		return worlds.View{}, err
	}
	return worlds.Build(scan, worlds.Bukkit(v.Software)), nil
}

// callWorldFS is a fileops.WorldFS through a node's file operations.
type callWorldFS struct {
	ctx context.Context
	rt  nodes.Runtime
	id  string
}

func (f callWorldFS) List(dir string) ([]files.Entry, error) {
	var l fileops.Listing
	err := f.rt.FileOp(f.ctx, f.id, fileops.OpList, fileops.PathParams{Path: dir}, &l)
	return l.Entries, err
}

func (f callWorldFS) ReadFile(p string, max int64) ([]byte, error) {
	var st fileops.StatResult
	if err := f.rt.FileOp(f.ctx, f.id, fileops.OpStat, fileops.StatParams{Paths: []string{p}}, &st); err != nil {
		if fileops.Classify(err).Code == fileops.CodeNotFound {
			return nil, files.ErrNotFound
		}
		return nil, err
	}
	switch {
	case st.Zip:
		return nil, files.ErrNotFound // a folder
	case st.Size > max:
		return nil, files.ErrTooLarge
	}
	var buf bytes.Buffer
	if err := f.rt.Download(f.ctx, f.id, []string{p}, &capWriter{w: &buf, left: max}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (callWorldFS) Size(string) int64 { return -1 }

// capWriter fails once more than left bytes are written.
type capWriter struct {
	w    io.Writer
	left int64
}

func (c *capWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > c.left {
		return 0, files.ErrTooLarge
	}
	c.left -= int64(len(p))
	return c.w.Write(p)
}

// ---- reading ----

type worldsView struct {
	worlds.View
	Running bool `json:"running"`
	Stopped bool `json:"stopped"`
	// what the user may do
	CanModify   bool `json:"can_modify"`
	CanDownload bool `json:"can_download"`
	CanBackup   bool `json:"can_backup"`
	// Backups: a backup can be taken first (the panel has a backup service)
	Backups   bool              `json:"backups"`
	Operation *backup.Operation `json:"operation,omitempty"`
	MaxUpload int64             `json:"max_upload"`
}

// GET /servers/{id}/worlds
func (s *Server) listWorlds(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileTarget(w, r, false)
	if rt == nil {
		return
	}
	view, err := s.scanWorlds(r.Context(), rt, v)
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	st, _ := rt.Status(v.ID)
	out := worldsView{View: view, Running: st == serverrt.StateRunning || st == serverrt.StateStarting, Stopped: serverStopped(rt, v.ID),
		CanModify: s.canWorlds(r, v) && v.Kind != "proxy", CanDownload: s.can(r, v, store.RightFilesRead) || s.can(r, v, store.RightBackups),
		CanBackup: s.can(r, v, store.RightBackups), Backups: s.bk != nil, MaxUpload: worldUploadLimits.MaxBytes}
	if s.bk != nil {
		out.Operation = s.bk.Current(v.ID)
	}
	writeJSON(w, http.StatusOK, out)
}

// GET /servers/{id}/worlds/download?name=&companions=1 streams a world
// folder as a zip; with companions, its _nether and _the_end folders too.
func (s *Server) downloadWorld(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileTarget(w, r, false)
	if rt == nil {
		return
	}
	if !s.can(r, v, store.RightFilesRead) && !s.can(r, v, store.RightBackups) {
		s.deny(w, r, v, store.RightFilesRead)
		return
	}
	view, err := s.scanWorlds(r.Context(), rt, v)
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	name := r.URL.Query().Get("name")
	wd := view.Find(name)
	if wd == nil {
		problem(w, http.StatusNotFound, "There is no world with that name.")
		return
	}
	paths := []string{wd.Name}
	if r.URL.Query().Get("companions") == "1" {
		paths = append(paths, wd.Companions...)
	}
	for _, p := range paths {
		if s.hidesSecret(r, rt, v, p) {
			problem(w, http.StatusForbidden, "This contains the Floodgate key, which only admins can download.")
			return
		}
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": v.Name + "-" + wd.Name + ".zip"}))
	if err := rt.Download(r.Context(), v.ID, paths, w); err != nil {
		// headers are gone; a truncated zip fails on the client
		s.log.Warn("world download failed", "server", v.ID, "world", wd.Name, "err", err)
	}
}

// ---- changing ----

// worldChange runs fn while the server is held (it cannot start) and no
// backup or restore runs; with note set, a safety backup is taken first.
// It answers errors itself and reports whether fn ran without one.
func (s *Server) worldChange(w http.ResponseWriter, r *http.Request, v *store.Server, rt nodes.Runtime, stopped bool, note string, fn func(context.Context) error) (*store.Backup, bool) {
	// a closed browser tab must not stop the change half-way
	ctx := context.WithoutCancel(r.Context())
	release, err := rt.Hold(v.ID, worldsHold)
	if err != nil {
		if errors.Is(err, serverrt.ErrBusy) {
			problem(w, http.StatusConflict, "The server is installing. Wait for it to finish.")
		} else {
			problem(w, http.StatusConflict, capitalize(err.Error())+". Wait for it to finish.")
		}
		return nil, false
	}
	defer release()
	if stopped && !serverStopped(rt, v.ID) {
		problem(w, http.StatusConflict, needStopped)
		return nil, false
	}
	defer s.quota.Changed(v.ID)
	var fnErr error
	run := func(ctx context.Context) error {
		fnErr = fn(ctx)
		return fnErr
	}
	var b *store.Backup
	if s.bk != nil {
		b, err = s.bk.WorldTask(ctx, v, note, userFrom(r).ID, run)
	} else if note != "" {
		problem(w, http.StatusConflict, "Backups are not available on this panel; turn off the backup to go on without one.")
		return nil, false
	} else {
		err = run(ctx)
	}
	switch {
	case fnErr != nil:
		s.fileError(w, r, fnErr)
		return b, false
	case err != nil:
		s.backupError(w, r, err)
		return nil, false
	}
	return b, true
}

// worldFor scans v and returns world name; it answers errors itself.
func (s *Server) worldFor(w http.ResponseWriter, r *http.Request, rt nodes.Runtime, v *store.Server, name string) (worlds.View, *worlds.World, bool) {
	view, err := s.scanWorlds(r.Context(), rt, v)
	if err != nil {
		s.fileError(w, r, err)
		return view, nil, false
	}
	wd := view.Find(name)
	if wd == nil {
		problem(w, http.StatusNotFound, "There is no world with that name.")
		return view, nil, false
	}
	if worlds.Protected(wd.Name) {
		problem(w, http.StatusUnprocessableEntity, "This folder belongs to the server software; change it in the file manager.")
		return view, nil, false
	}
	return view, wd, true
}

// setProperties changes keys of server.properties, creating the file if
// there is none.
func setProperties(ctx context.Context, rt nodes.Runtime, id string, set map[string]string) error {
	var cur fileops.TextFile
	err := rt.FileOp(ctx, id, fileops.OpRead, fileops.PathParams{Path: "server.properties"}, &cur)
	if err != nil && fileops.Classify(err).Code != fileops.CodeNotFound {
		return err
	}
	base := cur.SHA256
	if err != nil {
		base = fileops.Hash("")
	}
	out := configedit.SetProperties([]byte(cur.Content), set)
	return rt.FileOp(ctx, id, fileops.OpWrite, fileops.WriteParams{Path: "server.properties", Content: string(out), BaseSHA256: base}, nil)
}

// checkSeed accepts a level-seed: a number or any short line of text
// (Minecraft hashes text seeds).
func checkSeed(seed string) error {
	if len(seed) > 64 || strings.IndexFunc(seed, unicode.IsControl) >= 0 {
		return errors.New("the seed must be one line of at most 64 characters")
	}
	return nil
}

func (s *Server) auditWorld(r *http.Request, v *store.Server, action, detail string) {
	s.store.Audit(r.Context(), userFrom(r).ID, "world."+action, v.ID, detail)
}

// POST /servers/{id}/worlds/activate {"name"} sets level-name. While the
// server runs, it applies on the next start.
func (s *Server) activateWorld(w http.ResponseWriter, r *http.Request) {
	v, rt := s.worldTarget(w, r)
	if rt == nil {
		return
	}
	var in struct {
		Name string `json:"name"`
	}
	if !decode(w, r, &in) {
		return
	}
	view, wd, ok := s.worldFor(w, r, rt, v, in.Name)
	if !ok {
		return
	}
	if wd.Parent != "" {
		problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("%s is the %s of %s: Bukkit-based servers load it with %s. Make %s active instead.", wd.Name, wd.Role, wd.Parent, wd.Parent, wd.Parent))
		return
	}
	if strings.ContainsAny(wd.Name, "\\\r\n") {
		problem(w, http.StatusUnprocessableEntity, "This folder name cannot be used as level-name; rename it in the file manager first.")
		return
	}
	running := !serverStopped(rt, v.ID)
	if wd.Name != view.LevelName {
		if err := setProperties(r.Context(), rt, v.ID, map[string]string{"level-name": wd.Name}); err != nil {
			s.fileError(w, r, err)
			return
		}
		s.auditWorld(r, v, "activate", view.LevelName+" -> "+wd.Name)
	}
	writeJSON(w, http.StatusOK, map[string]any{"level_name": wd.Name, "next_start": running})
}

type worldResetIn struct {
	Name string `json:"name"`
	// Dimension resets one dimension (its id); "" resets the whole folder.
	Dimension string `json:"dimension"`
	// Companions: also reset <name>_nether and <name>_the_end.
	Companions bool `json:"companions"`
	// Seed, when set, becomes level-seed (only for the active world: the
	// server makes the new world with it). "" means random.
	Seed    *string `json:"seed"`
	Backup  bool    `json:"backup"`
	Confirm string  `json:"confirm"`
}

// POST /servers/{id}/worlds/reset deletes a world (or one dimension of it)
// so the server generates it again on its next start.
func (s *Server) resetWorld(w http.ResponseWriter, r *http.Request) {
	v, rt := s.worldTarget(w, r)
	if rt == nil {
		return
	}
	var in worldResetIn
	if !decode(w, r, &in) {
		return
	}
	s.removeWorld(w, r, v, rt, in, true)
}

// POST /servers/{id}/worlds/delete {"name","backup","confirm"} deletes a
// world the server does not use.
func (s *Server) deleteWorld(w http.ResponseWriter, r *http.Request) {
	v, rt := s.worldTarget(w, r)
	if rt == nil {
		return
	}
	var in struct {
		Name    string `json:"name"`
		Backup  bool   `json:"backup"`
		Confirm string `json:"confirm"`
	}
	if !decode(w, r, &in) {
		return
	}
	s.removeWorld(w, r, v, rt, worldResetIn{Name: in.Name, Backup: in.Backup, Confirm: in.Confirm}, false)
}

func (s *Server) removeWorld(w http.ResponseWriter, r *http.Request, v *store.Server, rt nodes.Runtime, in worldResetIn, reset bool) {
	if in.Confirm != in.Name || in.Name == "" {
		problem(w, http.StatusUnprocessableEntity, "Type the world's name to confirm.")
		return
	}
	if in.Backup && !s.can(r, v, store.RightBackups) {
		problem(w, http.StatusForbidden, "Taking a backup needs the Backups right; turn the backup off or ask an admin.")
		return
	}
	if !serverStopped(rt, v.ID) {
		problem(w, http.StatusConflict, needStopped)
		return
	}
	view, wd, ok := s.worldFor(w, r, rt, v, in.Name)
	if !ok {
		return
	}
	paths := []string{wd.Name}
	what := "world " + wd.Name
	switch {
	case !reset && wd.InUse:
		problem(w, http.StatusConflict, "The server uses this world (level-name is "+view.LevelName+"). Reset it instead, or make another world active first.")
		return
	case in.Dimension != "":
		var dim *worlds.Dim
		for i := range wd.Dimensions {
			if wd.Dimensions[i].ID == in.Dimension {
				dim = &wd.Dimensions[i]
			}
		}
		if dim == nil {
			problem(w, http.StatusNotFound, "This world has no such dimension.")
			return
		}
		if dim.Shared {
			problem(w, http.StatusUnprocessableEntity, "Before Minecraft 26.1 the overworld's files sit at the top of the world folder, with the world's other data: reset the whole world instead.")
			return
		}
		paths = []string{dim.Path}
		what = dim.Label + " of " + wd.Name
	case in.Companions:
		paths = append(paths, wd.Companions...)
	}
	if in.Seed != nil {
		if !reset || in.Dimension != "" || !wd.Active {
			problem(w, http.StatusUnprocessableEntity, "A new seed only applies when the active world is generated again.")
			return
		}
		if err := checkSeed(*in.Seed); err != nil {
			problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
	}
	verb := map[bool]string{true: "resetting", false: "deleting"}[reset]
	note := ""
	if in.Backup {
		note = "Before " + verb + " the " + what
		if len(note) > maxBackupNote {
			note = note[:maxBackupNote]
		}
	}
	b, ok := s.worldChange(w, r, v, rt, true, note, func(ctx context.Context) error {
		if err := rt.FileOp(ctx, v.ID, fileops.OpAction, fileops.ActionParams{Action: "delete", Paths: paths}, nil); err != nil {
			return err
		}
		if in.Seed != nil {
			return setProperties(ctx, rt, v.ID, map[string]string{"level-seed": *in.Seed})
		}
		return nil
	})
	if !ok {
		return
	}
	detail := strings.Join(paths, ", ")
	if in.Seed != nil {
		detail += "; level-seed=" + *in.Seed
	}
	if b != nil {
		detail += "; backup " + b.ID
	}
	action := "delete"
	if reset {
		action = "reset"
	}
	s.auditWorld(r, v, action, detail)
	rt.Note(v.ID, "%s: %s.", map[bool]string{true: "World reset", false: "World deleted"}[reset], strings.Join(paths, ", "))
	out := map[string]any{"ok": true, "deleted": paths}
	if b != nil {
		out["backup"] = viewBackup(b)
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- upload ----

// worldUploadsDir stages uploaded worlds that did not come as a chunked
// upload (those are files already) on the panel's data disk.
func (s *Server) worldUploadsDir() string { return filepath.Join(s.cfg.Data.Dir, "world-uploads") }

// POST /servers/{id}/worlds/upload?name=&replace=1&old=keep|backup: a zip
// or tarball with one world as the raw body (application/octet-stream) or a
// chunked upload (?upload=). It is checked like an uploaded backup
// (backupfs.ScanWorld), its world folder found, and installed as <name>. An
// existing world is only replaced with replace=1 while the server is
// stopped: it is moved aside to <name>.old-<date> (old=keep) or deleted
// after a backup of the server (old=backup).
func (s *Server) uploadWorld(w http.ResponseWriter, r *http.Request) {
	v, rt := s.worldTarget(w, r)
	if rt == nil {
		return
	}
	q := r.URL.Query()
	name := q.Get("name")
	if err := worlds.CheckName(name); err != nil {
		problem(w, http.StatusUnprocessableEntity, "World name: "+err.Error()+".")
		return
	}
	replace := q.Get("replace") == "1"
	old := cmpOr(q.Get("old"), "keep")
	if old != "keep" && old != "backup" {
		problem(w, http.StatusBadRequest, "old must be keep or backup.")
		return
	}
	if replace && old == "backup" && !s.can(r, v, store.RightBackups) {
		problem(w, http.StatusForbidden, "Taking a backup needs the Backups right; keep the old world instead, or ask an admin.")
		return
	}
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/octet-stream" {
		problem(w, http.StatusUnsupportedMediaType, "Send the archive as application/octet-stream.")
		return
	}
	if r.ContentLength > fileops.MaxUpload {
		problem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Uploads are limited to %d GB.", fileops.MaxUpload>>30))
		return
	}

	// the name: free, or an existing world to replace
	view, err := s.scanWorlds(r.Context(), rt, v)
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	existing := view.Find(name)
	if existing == nil {
		var st fileops.StatResult
		if rt.FileOp(r.Context(), v.ID, fileops.OpStat, fileops.StatParams{Paths: []string{name}}, &st) == nil {
			problem(w, http.StatusConflict, "Something named "+name+" that is not a world is already in the server folder. Choose another name.")
			return
		}
	}
	switch {
	case existing != nil && !replace:
		problem(w, http.StatusConflict, "A world named "+name+" already exists. Choose another name, or confirm that it is replaced.")
		return
	case existing != nil && !serverStopped(rt, v.ID):
		problem(w, http.StatusConflict, needStopped)
		return
	}

	// the archive as a file the scan can read twice
	src, size, cleanup, ok := s.stageWorldUpload(w, r)
	if !ok {
		return
	}
	defer cleanup()
	plan, err := backupfs.ScanWorld(src, size, worldUploadLimits)
	if errors.Is(err, backupfs.ErrImport) {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	level, err := worlds.ParseLevel(plan.LevelDat, plan.GenSettings)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, "The archive's level.dat is not a Minecraft world file ("+err.Error()+").")
		return
	}
	// a Bukkit world brings its _nether and _the_end: those names too
	var replacing []string // existing worlds the upload replaces
	if existing != nil {
		replacing = append(replacing, name)
	}
	for _, suf := range plan.Parts {
		if suf == "" {
			continue
		}
		folder := name + suf
		if view.Find(folder) != nil {
			if !replace {
				problem(w, http.StatusConflict, "A world named "+folder+" already exists. Choose another name, or confirm that it is replaced.")
				return
			}
			replacing = append(replacing, folder)
			continue
		}
		var st fileops.StatResult
		if rt.FileOp(r.Context(), v.ID, fileops.OpStat, fileops.StatParams{Paths: []string{folder}}, &st) == nil {
			problem(w, http.StatusConflict, "Something named "+folder+" that is not a world is already in the server folder. Choose another name.")
			return
		}
	}
	if len(replacing) > 0 && !serverStopped(rt, v.ID) {
		problem(w, http.StatusConflict, needStopped)
		return
	}

	// room: the converted archive (about the upload's size) and the world unpacked
	need := plan.Bytes + size
	var du fileops.DiskUsage
	if rt.FileOp(r.Context(), v.ID, fileops.OpDiskUsage, nil, &du) == nil && du.Free >= 0 {
		if err := backupfs.CheckSpace("the world", "the server's disk", need, du.Free, "it unpacks to "+backupfs.HumanBytes(plan.Bytes)); err != nil {
			problem(w, http.StatusInsufficientStorage, capitalize(err.Error())+".")
			return
		}
	}
	res, err := s.quota.Reserve(r.Context(), v, need)
	if err != nil {
		quotaProblem(w, err)
		return
	}
	note := ""
	if len(replacing) > 0 && old == "backup" {
		note = "Before replacing the world " + name + " with an upload"
	}
	var aside []string
	b, ok := s.worldChange(w, r, v, rt, len(replacing) > 0, note, func(ctx context.Context) error {
		var err error
		aside, err = s.installWorld(ctx, rt, v.ID, plan, name, replacing, old == "keep")
		return err
	})
	if !ok {
		res.Done(0)
		return
	}
	res.Done(plan.Bytes) // until it is measured again (worldChange)
	var folders []string
	for _, suf := range plan.Parts {
		folders = append(folders, name+suf)
	}
	detail := fmt.Sprintf("%s (%d files, %d bytes)", strings.Join(folders, ", "), plan.Files, plan.Bytes)
	switch {
	case len(aside) > 0:
		detail += "; old worlds moved to " + strings.Join(aside, ", ")
	case b != nil:
		detail += "; old worlds deleted after backup " + b.ID
	}
	s.auditWorld(r, v, "upload", detail)
	rt.Note(v.ID, "World uploaded: %s.", strings.Join(folders, ", "))
	out := map[string]any{"name": name, "folders": folders, "files": plan.Files, "bytes": plan.Bytes, "root": plan.Root, "warnings": plan.Warnings,
		"level": level, "replaced": cmpOrSlice(replacing), "aside": cmpOrSlice(aside)}
	if b != nil {
		out["backup"] = viewBackup(b)
	}
	writeJSON(w, http.StatusCreated, out)
}

// stageWorldUpload returns the request body as a file: a chunked upload is
// one already (stagedBody), a plain body is copied to the panel's disk.
func (s *Server) stageWorldUpload(w http.ResponseWriter, r *http.Request) (io.ReaderAt, int64, func(), bool) {
	if f, ok := r.Body.(*os.File); ok && r.ContentLength >= 0 {
		return f, r.ContentLength, func() {}, true
	}
	if free, err := freeSpaceOf(s.cfg.Data.Dir); err == nil && r.ContentLength > 0 {
		if err := backupfs.CheckSpace("the upload", "the panel host", r.ContentLength, free, "the archive is "+backupfs.HumanBytes(r.ContentLength)); err != nil {
			problem(w, http.StatusInsufficientStorage, capitalize(err.Error())+".")
			return nil, 0, nil, false
		}
	}
	if err := os.MkdirAll(s.worldUploadsDir(), 0o700); err != nil {
		s.internal(w, r, err)
		return nil, 0, nil, false
	}
	f, err := os.CreateTemp(s.worldUploadsDir(), "upload-*")
	if err != nil {
		s.internal(w, r, err)
		return nil, 0, nil, false
	}
	cleanup := func() { f.Close(); os.Remove(f.Name()) }
	n, err := io.Copy(f, http.MaxBytesReader(w, r.Body, fileops.MaxUpload))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		cleanup()
		problem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Uploads are limited to %d GB.", fileops.MaxUpload>>30))
		return nil, 0, nil, false
	} else if err != nil {
		cleanup()
		problem(w, http.StatusBadRequest, "The upload did not finish: "+err.Error())
		return nil, 0, nil, false
	}
	return f, n, cleanup, true
}

func cmpOrSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// installWorld puts the uploaded world in the server folder as name (and a
// Bukkit world's companions as name_nether, name_the_end): the clean archive
// is sent to the node, unpacked into hidden staging folders and renamed into
// place, so a failure leaves no half world. The worlds in replacing are moved
// aside first (keepOld) or deleted; it returns where they were moved.
func (s *Server) installWorld(ctx context.Context, rt nodes.Runtime, id string, plan *backupfs.WorldPlan, name string, replacing []string, keepOld bool) ([]string, error) {
	var tag [6]byte
	_, _ = rand.Read(tag[:])
	staging := ".world-upload-" + hex.EncodeToString(tag[:])
	archive := staging + ".tar.zst"
	action := func(ctx context.Context, a fileops.ActionParams) error {
		return rt.FileOp(ctx, id, fileops.OpAction, a, nil)
	}
	del := func(paths ...string) {
		dctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		_ = action(dctx, fileops.ActionParams{Action: "delete", Paths: paths})
	}
	var staged []string
	for _, suf := range plan.Parts {
		staged = append(staged, staging+suf)
	}
	defer del(archive)

	pr, pw := io.Pipe()
	var werr error
	done := make(chan struct{})
	// the bytes converted and sent show on the server's task (WorldTask)
	m := progress.FromContext(ctx, "Unpacking the world", progress.Bytes, plan.Bytes)
	go func() {
		defer close(done)
		_, werr = plan.WriteProgress(pw, staging, m)
		pw.CloseWithError(werr)
	}()
	_, err := rt.Upload(ctx, id, archive, pr)
	pr.CloseWithError(errors.New("the node stopped reading"))
	<-done
	if werr != nil && !errors.Is(werr, io.ErrClosedPipe) {
		if errors.Is(werr, backupfs.ErrImport) {
			return nil, &fileops.Error{Code: fileops.CodeUnprocessable, Message: capitalize(werr.Error()) + "."}
		}
		return nil, werr
	}
	if err != nil {
		return nil, err
	}
	if err := action(ctx, fileops.ActionParams{Action: "extract", Path: archive, To: "."}); err != nil {
		del(staged...)
		return nil, err
	}
	// the old worlds go first; on a failure the ones moved aside come back
	var aside, moved []string
	undo := func() {
		for i := range aside {
			_ = action(ctx, fileops.ActionParams{Action: "rename", Path: aside[i], To: moved[i]})
		}
	}
	for _, old := range replacing {
		if keepOld {
			to := worlds.AsideName(old, time.Now())
			if err := action(ctx, fileops.ActionParams{Action: "rename", Path: old, To: to}); err != nil {
				undo()
				del(staged...)
				return nil, err
			}
			aside, moved = append(aside, to), append(moved, old)
		} else if err := action(ctx, fileops.ActionParams{Action: "delete", Paths: []string{old}}); err != nil {
			del(staged...)
			return nil, err
		}
	}
	for i, suf := range plan.Parts {
		if err := action(ctx, fileops.ActionParams{Action: "rename", Path: staged[i], To: name + suf}); err != nil {
			for _, done := range plan.Parts[:i] {
				_ = action(ctx, fileops.ActionParams{Action: "rename", Path: name + done, To: staging + done})
			}
			undo()
			del(staged...)
			return nil, err
		}
	}
	return aside, nil
}
