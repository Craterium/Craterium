package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/files"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Browsing a backup and restoring single files and folders (internal/backup
// paths.go, pkg/backupfs browse.go). Rights (docs/decisions.md, "Backups and
// schedules"): every route needs backups (the route group) and files.read
// (the contents are server files); secret files and values follow the file
// manager's rules (secrets.go); downloading needs secrets, like a folder
// download. Restoring needs backups only, like a full restore: the files
// come from the server's own backup.

// maxBackupQuery bounds a search in a backup.
const maxBackupQuery = 200

// backupFilesTarget loads {id} and {backup} and checks files.read.
func (s *Server) backupFilesTarget(w http.ResponseWriter, r *http.Request) (*store.Server, *store.Backup) {
	v := s.backupServer(w, r)
	if v == nil {
		return nil, nil
	}
	if !s.can(r, v, store.RightFilesRead) {
		problem(w, http.StatusForbidden, "Browsing a backup shows the server's files: it needs the Read files right on this server.")
		return nil, nil
	}
	b := s.loadBackup(w, r, v)
	if b == nil {
		return nil, nil
	}
	return v, b
}

func (s *Server) backupFilesError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, backupfs.ErrNotInBackup):
		problem(w, http.StatusNotFound, capitalize(err.Error())+".")
	case errors.Is(err, backupfs.ErrBadPath):
		problem(w, http.StatusBadRequest, capitalize(err.Error())+".")
	case errors.Is(err, backupfs.ErrTooLarge):
		problem(w, http.StatusUnprocessableEntity, capitalize(strings.TrimPrefix(err.Error(), backupfs.ErrTooLarge.Error()+": "))+".")
	default:
		s.backupError(w, r, err)
	}
}

// GET /servers/{id}/backups/{backup}/files?path=&q=
// A folder of the backup, or a search below it. While the node reads the
// backup's file list (once per backup, for backups taken before indexes or
// stored only in S3) the answer is 202 with its progress; ask again.
func (s *Server) browseBackup(w http.ResponseWriter, r *http.Request) {
	v, b := s.backupFilesTarget(w, r)
	if b == nil {
		return
	}
	q := r.URL.Query()
	req := backupfs.BrowseRequest{Dir: q.Get("path"), Query: strings.TrimSpace(q.Get("q"))}
	if utf8.RuneCountInString(req.Query) > maxBackupQuery {
		problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("Search for at most %d characters.", maxBackupQuery))
		return
	}
	res, st, err := s.bk.Browse(r.Context(), v, b, req)
	if err != nil {
		s.backupFilesError(w, r, err)
		return
	}
	if st != nil {
		writeJSON(w, http.StatusAccepted, map[string]any{"state": "indexing", "started_at": st.StartedAt, "progress": st.Progress})
		return
	}
	canSecrets := s.canSecrets(r, v)
	hidden := 0
	if !canSecrets {
		patterns := s.secretPatterns(r.Context())
		kept := res.Entries[:0]
		for _, e := range res.Entries {
			if e.Type != "dir" && isSecretFile(e.Path, patterns) {
				hidden++
				continue
			}
			kept = append(kept, e)
		}
		res.Entries = kept
	}
	rt := s.nodes.For(v.NodeID)
	running := false
	if rt != nil {
		st, _ := rt.Status(v.ID)
		running = !(st == serverrt.StateStopped || st == serverrt.StateCrashed || st == serverrt.StateFailed)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"state":       "ready",
		"path":        res.Path,
		"entries":     res.Entries,
		"truncated":   res.Truncated,
		"hidden":      hidden,
		"files":       res.Files,
		"bytes":       res.Bytes,
		"can_secrets": canSecrets,
		"side_folder": backup.SideFolder(b),
		// world folders are only restored in place while the server is stopped
		"running": running,
	})
}

// GET /servers/{id}/backups/{backup}/files/content?path=
// One text file of the backup for a preview (up to the editor's limit), with
// secret values masked for users without secrets.
func (s *Server) backupFileContent(w http.ResponseWriter, r *http.Request) {
	v, b := s.backupFilesTarget(w, r)
	if b == nil {
		return
	}
	p := r.URL.Query().Get("path")
	c, err := files.Clean(p)
	if err != nil || c == "." {
		problem(w, http.StatusBadRequest, "Choose a file.")
		return
	}
	for _, k := range secretsIn(r, c) {
		if strings.EqualFold(c, k) {
			problem(w, http.StatusForbidden, "Only admins can read the Floodgate key.")
			return
		}
	}
	canSecrets := s.canSecrets(r, v)
	if !canSecrets && isSecretFile(c, s.secretPatterns(r.Context())) {
		problem(w, http.StatusForbidden, secretFileDenied)
		return
	}
	e, data, err := s.bk.ReadFile(r.Context(), v, b, c, files.MaxEditSize)
	if err != nil {
		s.backupFilesError(w, r, err)
		return
	}
	if bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data) {
		problem(w, http.StatusUnprocessableEntity, "This looks like a binary file; restore or download it instead.")
		return
	}
	content, masked := string(data), false
	if !canSecrets && maskable(c) {
		content, masked = maskSecrets(content)
	}
	writeJSON(w, http.StatusOK, map[string]any{"entry": e, "content": content, "masked": masked})
}

// GET /servers/{id}/backups/{backup}/files/download?path=a&path=b
// A zip of the chosen files and folders. Needs secrets: a folder can hold
// secret files, as for folder downloads in the file manager.
func (s *Server) downloadBackupFiles(w http.ResponseWriter, r *http.Request) {
	v, b := s.backupFilesTarget(w, r)
	if b == nil {
		return
	}
	if !s.canSecrets(r, v) {
		problem(w, http.StatusForbidden, "Files from a backup are downloaded as one archive, which can hold passwords and keys. That needs the Secrets right on this server; open text files in the preview instead.")
		return
	}
	paths := r.URL.Query()["path"]
	if len(paths) == 0 || len(paths) > backupfs.MaxSelected {
		problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("Choose 1 to %d files or folders.", backupfs.MaxSelected))
		return
	}
	// the Floodgate key stays admin-only, also inside a folder
	for _, p := range paths {
		for _, k := range secretsIn(r, p) {
			if res, st, err := s.bk.Browse(r.Context(), v, b, backupfs.BrowseRequest{Stat: k}); err == nil && st == nil && res.Entry != nil {
				problem(w, http.StatusForbidden, "This contains the Floodgate key, which only admins can download.")
				return
			}
		}
	}
	name := fileSafe(v.Name) + "-" + b.CreatedAt.UTC().Format("20060102-150405")
	if len(paths) == 1 {
		if c, err := files.Clean(paths[0]); err == nil && c != "." {
			name += "-" + fileSafe(path.Base(c))
		}
	}
	lw := &lazyHeaders{w: w, set: func(h http.Header) {
		h.Set("Content-Type", "application/zip")
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + ".zip"}))
	}}
	err := s.bk.Zip(r.Context(), v, b, paths, lw)
	if err != nil && !lw.started {
		s.backupFilesError(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "backup.files_downloaded", v.ID, auditPaths(b.ID+": ", paths))
	if err != nil {
		// headers are gone; the client sees a broken zip
		s.log.Warn("backup files download failed", "server", v.ID, "backup", b.ID, "err", err)
	}
}

// lazyHeaders sets the headers of a download on its first byte, so an error
// before it can still be answered as an error.
type lazyHeaders struct {
	w       http.ResponseWriter
	set     func(http.Header)
	started bool
}

func (l *lazyHeaders) Write(p []byte) (int, error) {
	if !l.started {
		l.started = true
		l.set(l.w.Header())
		l.w.WriteHeader(http.StatusOK)
	}
	return l.w.Write(p)
}

func auditPaths(prefix string, paths []string) string {
	d := prefix + strings.Join(paths, ", ")
	if len(d) > 1000 {
		d = d[:1000] + "…"
	}
	return d
}

// POST /servers/{id}/backups/{backup}/files/restore {paths, in_place}
// Restores the chosen files and folders: into restored/<backup date>/ (the
// default; nothing is overwritten), or in place after a safety backup.
func (s *Server) restoreBackupFiles(w http.ResponseWriter, r *http.Request) {
	v, b := s.backupFilesTarget(w, r)
	if b == nil {
		return
	}
	var in struct {
		Paths   []string `json:"paths"`
		InPlace bool     `json:"in_place"`
	}
	if !decodeLimit(w, r, &in, 1<<20) {
		return
	}
	if len(in.Paths) == 0 || len(in.Paths) > backupfs.MaxSelected {
		problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("Choose 1 to %d files or folders.", backupfs.MaxSelected))
		return
	}
	pr, err := s.bk.StartRestorePaths(v, b, in.Paths, in.InPlace, userFrom(r).ID)
	if err != nil {
		s.backupFilesError(w, r, err)
		return
	}
	where := "in place"
	if pr.Into != "" {
		where = "into " + pr.Into
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "backup.restore_files", v.ID, auditPaths(b.ID+" "+where+": ", pr.Plan.Paths))
	writeJSON(w, http.StatusAccepted, map[string]any{"operation": s.bk.Current(v.ID), "into": pr.Into, "safety_note": pr.SafetyNote, "plan": pr.Plan})
}
