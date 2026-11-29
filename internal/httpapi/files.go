package httpapi

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/Craterium/Craterium/internal/configedit"
	"github.com/Craterium/Craterium/internal/files"
	"github.com/Craterium/Craterium/internal/serverrt"
	"github.com/Craterium/Craterium/internal/store"
)

const (
	// maxUpload is the largest single upload (worlds and modpacks can be big).
	maxUpload = 16 << 30
	// maxSearchResults caps file search.
	maxSearchResults = 200
	// maxCoCText is the largest Code of Conduct text per language.
	maxCoCText = 16 << 10
	cocDir     = "codeofconduct"
	cocKey     = "enable-code-of-conduct"
)

var cocLangRe = regexp.MustCompile(`^[a-z]{2,3}_[a-z]{2,4}$`)

// serverRoot opens the files of server {id} on the local node. With write set, it
// refuses while the server installs, since the installer owns the folder then.
func (s *Server) serverRoot(w http.ResponseWriter, r *http.Request, write bool) (*store.Server, *os.Root) {
	v := s.loadServer(w, r)
	if v == nil || !s.runtimeFor(w, v) {
		return nil, nil
	}
	if write {
		if st, _ := s.rt.Status(v.ID); st == serverrt.StateInstalling {
			problem(w, http.StatusConflict, "The server is installing. Wait for it to finish.")
			return nil, nil
		}
		if held := s.rt.Held(v.ID); held != "" {
			problem(w, http.StatusConflict, "The server is busy: "+held+". Wait for it to finish.")
			return nil, nil
		}
	}
	root, err := os.OpenRoot(s.rt.Dir(v.ID))
	if errors.Is(err, fs.ErrNotExist) {
		problem(w, http.StatusConflict, "The server has no files yet. Install it first.")
		return nil, nil
	}
	if err != nil {
		s.internal(w, r, err)
		return nil, nil
	}
	return v, root
}

// nativeFilesAdminOnly explains why operators cannot change files of a native
// server. Security review H1: a native server runs as the panel's own OS user,
// so a plugin or jar placed in its folder can read the panel's database and use
// its Docker socket. Only admins, who could do that anyway, may change files
// there. In Docker the server is confined to its container.
const nativeFilesAdminOnly = "This server runs natively, as the panel's own user: a plugin or jar placed here could take over the panel. Only admins can change its files. Switch it to Docker (Settings, Runtime) to let operators manage files."

// canWriteFiles reports whether the user may change files of server v.
func canWriteFiles(r *http.Request, v *store.Server) bool {
	u := userFrom(r)
	if u == nil {
		return false
	}
	return u.Role == store.RoleAdmin || (u.Role == store.RoleOperator && v.Runtime == "docker")
}

// fileWriteRoot is serverRoot for the file manager's write actions.
func (s *Server) fileWriteRoot(w http.ResponseWriter, r *http.Request) (*store.Server, *os.Root) {
	v, root := s.serverRoot(w, r, true)
	if root != nil && !canWriteFiles(r, v) {
		root.Close()
		problem(w, http.StatusForbidden, nativeFilesAdminOnly)
		return nil, nil
	}
	return v, root
}

// fileError maps file-manager errors to a user-facing problem.
func (s *Server) fileError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, files.ErrNotFound):
		problem(w, http.StatusNotFound, "That file or folder does not exist.")
	case errors.Is(err, files.ErrExists):
		problem(w, http.StatusConflict, capitalize(err.Error())+".")
	case errors.Is(err, files.ErrHidden), errors.Is(err, files.ErrBadPath), errors.Is(err, files.ErrRootTouch):
		problem(w, http.StatusBadRequest, capitalize(err.Error())+".")
	case errors.Is(err, files.ErrTooLarge), errors.Is(err, files.ErrBinary):
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
	default:
		var pe *fs.PathError
		var le *os.LinkError
		switch {
		case errors.As(err, &pe):
			// permissions, folder vs file and similar: show the cause without host paths
			s.log.Warn("file operation failed", "path", r.URL.Path, "err", err)
			problem(w, http.StatusUnprocessableEntity, capitalize(pe.Err.Error())+".")
		case errors.As(err, &le):
			s.log.Warn("file operation failed", "path", r.URL.Path, "err", err)
			problem(w, http.StatusUnprocessableEntity, capitalize(le.Err.Error())+".")
		default:
			// the files package returns user-facing messages ("that is a folder", ...)
			problem(w, http.StatusUnprocessableEntity, capitalize(strings.TrimSuffix(err.Error(), "."))+".")
		}
	}
}

func canWrite(r *http.Request) bool {
	u := userFrom(r)
	return u != nil && (u.Role == store.RoleAdmin || u.Role == store.RoleOperator)
}

func hashOf(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

// ---- files ----

func (s *Server) listFiles(w http.ResponseWriter, r *http.Request) {
	v, root := s.serverRoot(w, r, false)
	if root == nil {
		return
	}
	defer root.Close()
	p, err := files.Clean(r.URL.Query().Get("path"))
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	list, err := files.List(root, p)
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"path": p, "entries": list, "can_write": canWriteFiles(r, v), "native_locked": canWrite(r) && !canWriteFiles(r, v)})
}

func (s *Server) readFile(w http.ResponseWriter, r *http.Request) {
	v, root := s.serverRoot(w, r, false)
	if root == nil {
		return
	}
	defer root.Close()
	content, entry, err := files.ReadText(root, r.URL.Query().Get("path"))
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entry": entry, "content": content, "sha256": hashOf(content), "can_write": canWriteFiles(r, v)})
}

// writeFile saves editor content. With base_sha256 set, it refuses if the file
// changed since it was opened (servers rewrite their configs on start and stop).
func (s *Server) writeFile(w http.ResponseWriter, r *http.Request) {
	v, root := s.fileWriteRoot(w, r)
	if root == nil {
		return
	}
	defer root.Close()
	var in struct {
		Path       string `json:"path"`
		Content    string `json:"content"`
		BaseSHA256 string `json:"base_sha256"`
	}
	if !decodeLimit(w, r, &in, files.MaxEditSize+64<<10) {
		return
	}
	if !utf8.ValidString(in.Content) {
		problem(w, http.StatusUnprocessableEntity, "The content is not valid UTF-8 text.")
		return
	}
	if in.BaseSHA256 != "" {
		cur, _, err := files.ReadText(root, in.Path)
		if err != nil && !errors.Is(err, files.ErrNotFound) {
			s.fileError(w, r, err)
			return
		}
		if (errors.Is(err, files.ErrNotFound) && in.BaseSHA256 != hashOf("")) || (err == nil && hashOf(cur) != in.BaseSHA256) {
			problem(w, http.StatusConflict, "The file changed on disk since you opened it (the server may have rewritten it). Reload it, then apply your changes again.")
			return
		}
	}
	if err := files.WriteText(root, in.Path, in.Content); err != nil {
		s.fileError(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "file.write", v.ID, in.Path)
	writeJSON(w, http.StatusOK, map[string]any{"sha256": hashOf(in.Content)})
}

// uploadFile streams a raw request body (application/octet-stream) to ?path=.
// The browser sends one request per file, which gives per-file progress.
func (s *Server) uploadFile(w http.ResponseWriter, r *http.Request) {
	v, root := s.fileWriteRoot(w, r)
	if root == nil {
		return
	}
	defer root.Close()
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/octet-stream" {
		problem(w, http.StatusUnsupportedMediaType, "Send the file as application/octet-stream.")
		return
	}
	if r.ContentLength > maxUpload {
		problem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Uploads are limited to %d GB.", maxUpload>>30))
		return
	}
	p := r.URL.Query().Get("path")
	n, err := files.Upload(root, p, r.Body, maxUpload)
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "file.upload", v.ID, fmt.Sprintf("%s (%d bytes)", p, n))
	writeJSON(w, http.StatusCreated, map[string]any{"path": p, "size": n})
}

// downloadFiles sends one file as is, or a zip of folders or several paths.
func (s *Server) downloadFiles(w http.ResponseWriter, r *http.Request) {
	v, root := s.serverRoot(w, r, false)
	if root == nil {
		return
	}
	defer root.Close()
	paths := r.URL.Query()["path"]
	if len(paths) == 0 {
		problem(w, http.StatusBadRequest, "Pick at least one file.")
		return
	}
	if len(paths) == 1 {
		p, err := files.Clean(paths[0])
		if err != nil {
			s.fileError(w, r, err)
			return
		}
		if p != "." {
			f, err := root.Open(p)
			if err != nil {
				s.fileError(w, r, err)
				return
			}
			defer f.Close()
			fi, err := f.Stat()
			if err != nil {
				s.fileError(w, r, err)
				return
			}
			if fi.Mode().IsRegular() {
				// never let the browser render server files in the panel's origin
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(p)}))
				http.ServeContent(w, r, "", fi.ModTime(), f)
				return
			}
		}
	}
	for _, p := range paths {
		if _, err := files.Clean(p); err != nil {
			s.fileError(w, r, err)
			return
		}
	}
	name := v.Name
	if len(paths) == 1 {
		if c, _ := files.Clean(paths[0]); c != "." {
			name = path.Base(c)
		}
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + ".zip"}))
	if err := files.Zip(root, paths, w); err != nil {
		// headers are gone; the truncated zip will fail to open on the client
		s.log.Warn("zip download failed", "server", v.ID, "err", err)
	}
}

func (s *Server) searchFiles(w http.ResponseWriter, r *http.Request) {
	_, root := s.serverRoot(w, r, false)
	if root == nil {
		return
	}
	defer root.Close()
	res, err := files.Search(root, r.URL.Query().Get("q"), maxSearchResults)
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": res, "truncated": len(res) >= maxSearchResults})
}

// fileAction runs mkdir, create, rename, delete, extract and compress.
func (s *Server) fileAction(w http.ResponseWriter, r *http.Request) {
	v, root := s.fileWriteRoot(w, r)
	if root == nil {
		return
	}
	defer root.Close()
	var in struct {
		Path  string   `json:"path"`
		Paths []string `json:"paths"`
		To    string   `json:"to"`
	}
	if !decode(w, r, &in) {
		return
	}
	action := strings.TrimPrefix(r.URL.Path[strings.LastIndex(r.URL.Path, "/"):], "/")
	detail := in.Path
	var err error
	var extracted int
	switch action {
	case "mkdir":
		err = files.Mkdir(root, in.Path)
	case "create":
		err = files.CreateFile(root, in.Path)
	case "rename":
		err = files.Rename(root, in.Path, in.To)
		detail = in.Path + " -> " + in.To
	case "delete":
		if len(in.Paths) == 0 {
			problem(w, http.StatusBadRequest, "Pick at least one file.")
			return
		}
		err = files.Delete(root, in.Paths)
		detail = strings.Join(in.Paths, ", ")
	case "extract":
		dest := in.To
		if dest == "" {
			dest = path.Dir(in.Path)
		}
		extracted, err = files.Extract(root, in.Path, dest)
		detail = in.Path + " -> " + dest
	case "compress":
		if len(in.Paths) == 0 || in.To == "" {
			problem(w, http.StatusBadRequest, "Pick files and a name for the archive.")
			return
		}
		err = files.Compress(root, in.Paths, in.To)
		detail = strings.Join(in.Paths, ", ") + " -> " + in.To
	default:
		problem(w, http.StatusNotFound, "No such file action.")
		return
	}
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	if len(detail) > 1000 {
		detail = detail[:1000] + "…"
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "file."+action, v.ID, detail)
	out := map[string]any{"ok": true}
	if action == "extract" {
		out["files"] = extracted
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- config tab ----

func (s *Server) listConfig(w http.ResponseWriter, r *http.Request) {
	_, root := s.serverRoot(w, r, false)
	if root == nil {
		return
	}
	defer root.Close()
	exists := func(p string) bool {
		fi, err := root.Stat(p)
		return err == nil && fi.Mode().IsRegular()
	}
	glob := func(dir string) []string {
		var out []string
		filesIn := func(d string) {
			list, err := files.List(root, d)
			if err != nil {
				return
			}
			for _, e := range list {
				if e.Type == "file" {
					out = append(out, e.Path)
				}
			}
		}
		if d, ok := strings.CutSuffix(dir, "/*"); ok {
			list, err := files.List(root, d)
			if err != nil {
				return nil
			}
			for _, e := range list {
				if e.Type == "dir" {
					filesIn(e.Path)
				}
			}
			return out
		}
		filesIn(dir)
		return out
	}
	writeJSON(w, http.StatusOK, map[string]any{"files": configedit.Discover(exists, glob), "can_write": canWrite(r)})
}

func (s *Server) configDoc(w http.ResponseWriter, r *http.Request) {
	_, root := s.serverRoot(w, r, false)
	if root == nil {
		return
	}
	defer root.Close()
	p, err := files.Clean(r.URL.Query().Get("path"))
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	content, _, err := files.ReadText(root, p)
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	doc, err := configedit.Build(p, []byte(content))
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, "This file cannot be shown as a form: "+err.Error()+". Use the editor.")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"doc": doc, "sha256": hashOf(content), "can_write": canWrite(r)})
}

func (s *Server) putConfigDoc(w http.ResponseWriter, r *http.Request) {
	v, root := s.serverRoot(w, r, true)
	if root == nil {
		return
	}
	defer root.Close()
	var in struct {
		Path   string         `json:"path"`
		Values map[string]any `json:"values"`
	}
	if !decode(w, r, &in) {
		return
	}
	p, err := files.Clean(in.Path)
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	content, _, err := files.ReadText(root, p)
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	// values apply to the file as it is now: only the listed keys change
	out, err := configedit.Apply(p, []byte(content), in.Values)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	if err := files.WriteText(root, p, string(out)); err != nil {
		s.fileError(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "config.update", v.ID, p+": "+strings.Join(sortedKeys(in.Values), ", "))
	doc, err := configedit.Build(p, out)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"doc": doc, "sha256": hashOf(string(out)), "can_write": true})
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// ---- Code of Conduct (Minecraft 1.21.9+) ----
//
// Files live in codeofconduct/<language>.txt; server.properties has
// enable-code-of-conduct. A server.properties without that key is an older
// version that does not support it.

type cocState struct {
	Supported bool              `json:"supported"`
	Enabled   bool              `json:"enabled"`
	Languages map[string]string `json:"languages"`
	CanWrite  bool              `json:"can_write"`
}

func readCoC(root *os.Root) (cocState, []byte, error) {
	st := cocState{Languages: map[string]string{}}
	props, err := root.ReadFile("server.properties")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return st, nil, err
	}
	for _, e := range configedit.ParseProperties(props) {
		if e.Key == cocKey {
			st.Supported = true
			st.Enabled = strings.EqualFold(strings.TrimSpace(e.Value), "true")
		}
	}
	list, err := files.List(root, cocDir)
	if err != nil && !errors.Is(err, files.ErrNotFound) {
		return st, nil, err
	}
	for _, e := range list {
		lang, ok := strings.CutSuffix(e.Name, ".txt")
		if !ok || e.Type != "file" || !cocLangRe.MatchString(lang) {
			continue
		}
		if text, _, err := files.ReadText(root, e.Path); err == nil {
			st.Languages[lang] = text
		}
	}
	return st, props, nil
}

func (s *Server) getCoC(w http.ResponseWriter, r *http.Request) {
	_, root := s.serverRoot(w, r, false)
	if root == nil {
		return
	}
	defer root.Close()
	st, _, err := readCoC(root)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	st.CanWrite = canWrite(r)
	writeJSON(w, http.StatusOK, st)
}

// putCoC replaces the set of languages: listed ones are written, missing ones deleted.
func (s *Server) putCoC(w http.ResponseWriter, r *http.Request) {
	v, root := s.serverRoot(w, r, true)
	if root == nil {
		return
	}
	defer root.Close()
	var in struct {
		Enabled   bool              `json:"enabled"`
		Languages map[string]string `json:"languages"`
	}
	if !decodeLimit(w, r, &in, 1<<20) {
		return
	}
	if len(in.Languages) > 64 {
		problem(w, http.StatusUnprocessableEntity, "Too many languages.")
		return
	}
	for lang, text := range in.Languages {
		switch {
		case !cocLangRe.MatchString(lang):
			problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("%q is not a Minecraft language code like en_us.", lang))
			return
		case len(text) > maxCoCText:
			problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("The %s text is longer than %d KB.", lang, maxCoCText>>10))
			return
		case !utf8.ValidString(text):
			problem(w, http.StatusUnprocessableEntity, "The text is not valid UTF-8.")
			return
		}
	}
	cur, props, err := readCoC(root)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if !cur.Supported {
		problem(w, http.StatusConflict, "This server version has no Code of Conduct setting (it needs Minecraft 1.21.9 or newer). Start it once after updating so server.properties lists enable-code-of-conduct.")
		return
	}
	if in.Enabled && len(in.Languages) == 0 {
		problem(w, http.StatusUnprocessableEntity, "Add text in at least one language before turning the Code of Conduct on.")
		return
	}
	for lang := range cur.Languages {
		if _, keep := in.Languages[lang]; !keep {
			if err := files.Delete(root, []string{cocDir + "/" + lang + ".txt"}); err != nil {
				s.fileError(w, r, err)
				return
			}
		}
	}
	for _, lang := range sortedKeys(in.Languages) {
		if err := files.WriteText(root, cocDir+"/"+lang+".txt", in.Languages[lang]); err != nil {
			s.fileError(w, r, err)
			return
		}
	}
	if in.Enabled != cur.Enabled {
		out := configedit.SetProperties(props, map[string]string{cocKey: fmt.Sprint(in.Enabled)})
		if err := files.WriteText(root, "server.properties", string(out)); err != nil {
			s.fileError(w, r, err)
			return
		}
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "coc.update", v.ID, fmt.Sprintf("enabled=%t languages=%s", in.Enabled, strings.Join(sortedKeys(in.Languages), ",")))
	st, _, err := readCoC(root)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	st.CanWrite = true
	writeJSON(w, http.StatusOK, st)
}
