package httpapi

import (
	"fmt"
	"mime"
	"net/http"
	"os"
	"path"
	"sort"
	"strings"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/quota"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/files"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// The file manager, config editor and Code of Conduct run in the server's
// folder on its node (pkg/fileops, in-process or in the agent). This file
// keeps what belongs to the panel: who may do what, request limits, audit.

// fileTarget loads server {id} and its node's runtime. With write set, it
// refuses while the server installs (the installer owns the folder) or while
// a backup or restore holds it.
func (s *Server) fileTarget(w http.ResponseWriter, r *http.Request, write bool) (*store.Server, nodes.Runtime) {
	v := s.loadServer(w, r)
	if v == nil {
		return nil, nil
	}
	rt := s.runtimeFor(w, v)
	if rt == nil {
		return nil, nil
	}
	if write {
		if st, _ := rt.Status(v.ID); st == serverrt.StateInstalling {
			problem(w, http.StatusConflict, "The server is installing. Wait for it to finish.")
			return nil, nil
		}
		if held := rt.Held(v.ID); held != "" {
			problem(w, http.StatusConflict, "The server is busy: "+held+". Wait for it to finish.")
			return nil, nil
		}
	}
	return v, rt
}

// nativeFilesAdminOnly explains why operators cannot change files of a native
// server. Security review H1: a native server runs as the panel's (or the
// agent's) own OS user, so a plugin or jar placed in its folder can read the
// panel's database or the node token and use the Docker socket. Only admins,
// who could do that anyway, may change files there. In Docker the server is
// confined to its container.
const nativeFilesAdminOnly = "This server runs natively, as the panel's or agent's own user: a plugin or jar placed here could take over the panel or the node. Only admins can change its files. Switch it to Docker (Settings, Runtime) to let operators manage files."

// floodgateKeys are where the panel writes the shared Floodgate key. Whoever
// holds it can claim to be any Bedrock player on servers that trust it, so
// only admins may read it, or download a folder that contains it.
var floodgateKeys = []string{"plugins/floodgate/key.pem", "config/floodgate/key.pem"}

// secretsIn returns the Floodgate key paths a non-admin would read through
// path p: p itself, or a folder that would be zipped with the key inside.
func secretsIn(r *http.Request, p string) []string {
	if u := userFrom(r); u != nil && u.Role == store.RoleAdmin {
		return nil
	}
	c, err := files.Clean(p)
	if err != nil {
		return nil // the file op refuses it anyway
	}
	c = strings.ToLower(c)
	var out []string
	for _, k := range floodgateKeys {
		if c == k || c == "." || strings.HasPrefix(k, c+"/") {
			out = append(out, k)
		}
	}
	return out
}

// hidesSecret reports whether a non-admin must not read path p because a
// Floodgate key is (or, for a file, would be) part of it.
func (s *Server) hidesSecret(r *http.Request, rt nodes.Runtime, v *store.Server, p string) bool {
	for _, k := range secretsIn(r, p) {
		if c, _ := files.Clean(p); strings.EqualFold(c, k) {
			return true
		}
		// a folder: only when the key is really in it
		var st fileops.StatResult
		if rt.FileOp(r.Context(), v.ID, fileops.OpStat, fileops.StatParams{Paths: []string{k}}, &st) == nil {
			return true
		}
	}
	return false
}

// fileWriteTarget is fileTarget for write actions that need right
// (files.write for the file manager, plugins for the addon installer). On
// native servers both are admin-only (access.go, codeRights).
func (s *Server) fileWriteTarget(w http.ResponseWriter, r *http.Request, right string) (*store.Server, nodes.Runtime) {
	v, rt := s.fileTarget(w, r, true)
	if rt != nil && !s.can(r, v, right) {
		s.deny(w, r, v, right)
		return nil, nil
	}
	return v, rt
}

// fileError maps file errors to a user-facing problem.
func (s *Server) fileError(w http.ResponseWriter, r *http.Request, err error) {
	fe := fileops.Classify(err)
	status := http.StatusUnprocessableEntity
	switch fe.Code {
	case fileops.CodeNotFound:
		status = http.StatusNotFound
	case fileops.CodeConflict:
		status = http.StatusConflict
	case fileops.CodeBadRequest:
		status = http.StatusBadRequest
	case fileops.CodeQuota:
		status = http.StatusInsufficientStorage
	}
	if status == http.StatusUnprocessableEntity {
		s.log.Warn("file operation failed", "path", r.URL.Path, "err", err)
	}
	problem(w, status, fe.Message)
}

// op runs a file operation and writes the result, adding extra fields.
func (s *Server) op(w http.ResponseWriter, r *http.Request, rt nodes.Runtime, v *store.Server, op string, params any, extra map[string]any) bool {
	var res map[string]any
	if err := rt.FileOp(r.Context(), v.ID, op, params, &res); err != nil {
		s.fileError(w, r, err)
		return false
	}
	if res == nil {
		res = map[string]any{}
	}
	for k, x := range extra {
		res[k] = x
	}
	writeJSON(w, http.StatusOK, res)
	return true
}

// ---- files ----

func (s *Server) listFiles(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileTarget(w, r, false)
	if rt == nil {
		return
	}
	extra := map[string]any{"can_write": s.can(r, v, store.RightFilesWrite), "native_locked": s.nativeLocked(r, v, store.RightFilesWrite),
		"can_secrets": s.canSecrets(r, v)}
	if s.canSecrets(r, v) {
		s.op(w, r, rt, v, fileops.OpList, fileops.PathParams{Path: r.URL.Query().Get("path")}, extra)
		return
	}
	var res map[string]any
	if err := rt.FileOp(r.Context(), v.ID, fileops.OpList, fileops.PathParams{Path: r.URL.Query().Get("path")}, &res); err != nil {
		s.fileError(w, r, err)
		return
	}
	extra["hidden"] = hideSecretEntries(res, s.secretPatterns(r.Context()))
	for k, x := range extra {
		res[k] = x
	}
	writeJSON(w, http.StatusOK, res)
}

// hideSecretEntries drops secret files from a list or search result's
// "entries" and returns how many it dropped.
func hideSecretEntries(res map[string]any, patterns []string) int {
	list, _ := res["entries"].([]any)
	kept := list[:0]
	for _, e := range list {
		m, _ := e.(map[string]any)
		p, _ := m["path"].(string)
		if t, _ := m["type"].(string); t != "dir" && isSecretFile(p, patterns) {
			continue
		}
		kept = append(kept, e)
	}
	if list != nil {
		res["entries"] = kept
	}
	return len(list) - len(kept)
}

func (s *Server) readFile(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileTarget(w, r, false)
	if rt == nil {
		return
	}
	p := r.URL.Query().Get("path")
	if s.hidesSecret(r, rt, v, p) {
		problem(w, http.StatusForbidden, "Only admins can read the Floodgate key.")
		return
	}
	if s.canSecrets(r, v) {
		s.op(w, r, rt, v, fileops.OpRead, fileops.PathParams{Path: p}, map[string]any{"can_write": s.can(r, v, store.RightFilesWrite)})
		return
	}
	if isSecretFile(p, s.secretPatterns(r.Context())) {
		problem(w, http.StatusForbidden, secretFileDenied)
		return
	}
	var res fileops.TextFile
	if err := rt.FileOp(r.Context(), v.ID, fileops.OpRead, fileops.PathParams{Path: p}, &res); err != nil {
		s.fileError(w, r, err)
		return
	}
	masked := false
	if maskable(p) {
		res.Content, masked = maskSecrets(res.Content)
	}
	// without secrets the user cannot write either (files.write implies secrets)
	writeJSON(w, http.StatusOK, map[string]any{"entry": res.Entry, "content": res.Content, "sha256": res.SHA256, "can_write": false, "masked": masked})
}

const (
	secretFileDenied   = "This file holds secrets (keys, tokens or passwords). Reading it needs the Secrets right on this server."
	secretFolderDenied = "Folders and several files are downloaded as one archive, which can hold secret files. That needs the Secrets right on this server; download single files instead."
)

// writeFile saves editor content. With base_sha256 set, it refuses if the file
// changed since it was opened (servers rewrite their configs on start and stop).
func (s *Server) writeFile(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileWriteTarget(w, r, store.RightFilesWrite)
	if rt == nil {
		return
	}
	var in fileops.WriteParams
	if !decodeLimit(w, r, &in, files.MaxEditSize+64<<10) {
		return
	}
	res, ok := s.reserveWrite(w, r, rt, v, in.Path, int64(len(in.Content)))
	if !ok {
		return
	}
	if !s.op(w, r, rt, v, fileops.OpWrite, in, nil) {
		res.Done(0)
	} else {
		s.store.Audit(r.Context(), userFrom(r).ID, "file.write", v.ID, in.Path)
		s.netw.limits.forget(v.ID) // max-players may have changed
	}
}

// uploadFile streams a raw request body (application/octet-stream) to ?path=.
// The browser sends one request per file, which gives per-file progress.
func (s *Server) uploadFile(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileWriteTarget(w, r, store.RightFilesWrite)
	if rt == nil {
		return
	}
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/octet-stream" {
		problem(w, http.StatusUnsupportedMediaType, "Send the file as application/octet-stream.")
		return
	}
	if r.ContentLength > fileops.MaxUpload {
		problem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Uploads are limited to %d GB.", fileops.MaxUpload>>30))
		return
	}
	p := r.URL.Query().Get("path")
	// with a quota the size must be known up front: a remote node keeps
	// whatever arrived when the stream ends, so it cannot be cut off half-way
	if s.quota != nil && v.DiskQuotaBytes() > 0 && r.ContentLength < 0 {
		problem(w, http.StatusLengthRequired, "This server has a disk quota: send the upload with a Content-Length.")
		return
	}
	res, ok := s.reserveWrite(w, r, rt, v, p, r.ContentLength)
	if !ok {
		return
	}
	// the body cannot be longer than its Content-Length (net/http)
	n, err := rt.Upload(r.Context(), v.ID, p, http.MaxBytesReader(w, r.Body, fileops.MaxUpload+1))
	if err != nil {
		res.Done(0)
		s.fileError(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "file.upload", v.ID, fmt.Sprintf("%s (%d bytes)", p, n))
	writeJSON(w, http.StatusCreated, map[string]any{"path": p, "size": n})
}

// downloadFiles sends one file as is, or a zip of folders or several paths.
func (s *Server) downloadFiles(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileTarget(w, r, false)
	if rt == nil {
		return
	}
	paths := r.URL.Query()["path"]
	for _, p := range paths {
		if s.hidesSecret(r, rt, v, p) {
			problem(w, http.StatusForbidden, "This contains the Floodgate key, which only admins can download.")
			return
		}
	}
	var st fileops.StatResult
	if err := rt.FileOp(r.Context(), v.ID, fileops.OpStat, fileops.StatParams{Paths: paths}, &st); err != nil {
		s.fileError(w, r, err)
		return
	}
	if !s.canSecrets(r, v) {
		if st.Zip {
			problem(w, http.StatusForbidden, secretFolderDenied)
			return
		}
		if isSecretFile(paths[0], s.secretPatterns(r.Context())) {
			problem(w, http.StatusForbidden, secretFileDenied)
			return
		}
		if maskable(paths[0]) {
			s.downloadMasked(w, r, rt, v, paths[0], st.Name)
			return
		}
	}
	if !st.Zip && s.nodes.IsLocal(v.NodeID) {
		// local files support ranges (resumable downloads)
		root, err := os.OpenRoot(s.rt.Dir(v.ID))
		if err != nil {
			s.fileError(w, r, err)
			return
		}
		defer root.Close()
		p, _ := files.Clean(paths[0])
		f, err := root.Open(p)
		if err != nil {
			s.fileError(w, r, err)
			return
		}
		defer f.Close()
		// never let the browser render server files in the panel's origin
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": st.Name}))
		http.ServeContent(w, r, "", st.ModTime, f)
		return
	}
	name := st.Name
	if name == "" {
		name = v.Name
	}
	if st.Zip {
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + ".zip"}))
	} else {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
		w.Header().Set("Content-Length", fmt.Sprint(st.Size))
	}
	if err := rt.Download(r.Context(), v.ID, paths, w); err != nil {
		// headers are gone; a truncated file or zip fails on the client
		s.log.Warn("download failed", "server", v.ID, "err", err)
	}
}

func (s *Server) searchFiles(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileTarget(w, r, false)
	if rt == nil {
		return
	}
	if s.canSecrets(r, v) {
		s.op(w, r, rt, v, fileops.OpSearch, fileops.SearchParams{Q: r.URL.Query().Get("q")}, nil)
		return
	}
	var res map[string]any
	if err := rt.FileOp(r.Context(), v.ID, fileops.OpSearch, fileops.SearchParams{Q: r.URL.Query().Get("q")}, &res); err != nil {
		s.fileError(w, r, err)
		return
	}
	hideSecretEntries(res, s.secretPatterns(r.Context()))
	writeJSON(w, http.StatusOK, res)
}

// downloadMasked sends a text file with its secret values masked (read
// through the editor's read, so it is bounded by the editor's size limit).
func (s *Server) downloadMasked(w http.ResponseWriter, r *http.Request, rt nodes.Runtime, v *store.Server, p, name string) {
	var res fileops.TextFile
	if err := rt.FileOp(r.Context(), v.ID, fileops.OpRead, fileops.PathParams{Path: p}, &res); err != nil {
		s.fileError(w, r, err)
		return
	}
	content, _ := maskSecrets(res.Content)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	w.Header().Set("Content-Length", fmt.Sprint(len(content)))
	w.Write([]byte(content))
}

// fileAction runs mkdir, create, rename, delete, extract and compress.
func (s *Server) fileAction(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileWriteTarget(w, r, store.RightFilesWrite)
	if rt == nil {
		return
	}
	var in fileops.ActionParams
	if !decode(w, r, &in) {
		return
	}
	in.Action = strings.TrimPrefix(r.URL.Path[strings.LastIndex(r.URL.Path, "/"):], "/")
	detail := in.Path
	switch in.Action {
	case "rename":
		detail = in.Path + " -> " + in.To
	case "delete":
		detail = strings.Join(in.Paths, ", ")
	case "extract":
		detail = in.Path + " -> " + cmpOr(in.To, path.Dir(in.Path))
	case "compress":
		detail = strings.Join(in.Paths, ", ") + " -> " + in.To
	}
	if in.Action == "extract" || in.Action == "compress" {
		// the size is only known while it runs: the node stops at what is left
		if left, ok := s.quota.Left(r.Context(), v); ok {
			if left <= 0 {
				quotaProblem(w, &quota.Error{Used: v.DiskQuotaBytes() - left, Quota: v.DiskQuotaBytes(), Need: 1})
				return
			}
			in.MaxBytes = left
		}
	}
	var res fileops.ActionResult
	err := rt.FileOp(r.Context(), v.ID, fileops.OpAction, in, &res)
	switch {
	case in.Action == "extract" && err == nil && res.Bytes > 0:
		s.quota.Added(v.ID, res.Bytes)
	case in.Action != "mkdir" && in.Action != "rename" && in.Action != "create":
		// deleted, compressed, or extracted by an agent that does not say
		// how much: measure again
		s.quota.Changed(v.ID)
	}
	if err != nil {
		s.fileError(w, r, err)
		return
	}
	if len(detail) > 1000 {
		detail = detail[:1000] + "…"
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "file."+in.Action, v.ID, detail)
	out := map[string]any{"ok": true}
	if in.Action == "extract" {
		out["files"] = res.Files
	}
	writeJSON(w, http.StatusOK, out)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ---- config tab ----

// canReadConfig: the config tab is for users with config (who change it) or
// files.read (who could read the files anyway).
func (s *Server) canReadConfig(w http.ResponseWriter, r *http.Request, v *store.Server) bool {
	if s.can(r, v, store.RightConfig) || s.can(r, v, store.RightFilesRead) {
		return true
	}
	s.deny(w, r, v, store.RightFilesRead)
	return false
}

func (s *Server) listConfig(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileTarget(w, r, false)
	if rt == nil || !s.canReadConfig(w, r, v) {
		return
	}
	s.op(w, r, rt, v, fileops.OpConfigList, nil, map[string]any{"can_write": s.can(r, v, store.RightConfig)})
}

func (s *Server) configDoc(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileTarget(w, r, false)
	if rt == nil || !s.canReadConfig(w, r, v) {
		return
	}
	// whoever may change the config sees it as it is; readers without
	// secrets get passwords masked
	if s.can(r, v, store.RightConfig) || s.canSecrets(r, v) {
		s.op(w, r, rt, v, fileops.OpConfigDoc, fileops.PathParams{Path: r.URL.Query().Get("path")}, map[string]any{"can_write": s.can(r, v, store.RightConfig)})
		return
	}
	var res map[string]any
	if err := rt.FileOp(r.Context(), v.ID, fileops.OpConfigDoc, fileops.PathParams{Path: r.URL.Query().Get("path")}, &res); err != nil {
		s.fileError(w, r, err)
		return
	}
	maskDoc(res)
	res["can_write"] = false
	writeJSON(w, http.StatusOK, res)
}

// maskDoc masks the value of every field whose key names a secret.
func maskDoc(x any) {
	switch t := x.(type) {
	case map[string]any:
		k, _ := t["key"].(string)
		if w, _ := t["widget"].(string); w == "secret" || secretKeyName(k) {
			if v, ok := t["value"].(string); ok && maskableValue(v) {
				t["value"] = secretMask
				t["masked"] = true
			}
		}
		for _, c := range t {
			maskDoc(c)
		}
	case []any:
		for _, c := range t {
			maskDoc(c)
		}
	}
}

func (s *Server) putConfigDoc(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileTarget(w, r, true)
	if rt == nil {
		return
	}
	var in fileops.ConfigPutParams
	if !decode(w, r, &in) {
		return
	}
	if s.op(w, r, rt, v, fileops.OpConfigPut, in, map[string]any{"can_write": true}) {
		s.store.Audit(r.Context(), userFrom(r).ID, "config.update", v.ID, in.Path+": "+strings.Join(sortedKeys(in.Values), ", "))
		s.netw.limits.forget(v.ID) // max-players may have changed
	}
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

func (s *Server) getCoC(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileTarget(w, r, false)
	if rt == nil {
		return
	}
	s.op(w, r, rt, v, fileops.OpCoCGet, nil, map[string]any{"can_write": s.can(r, v, store.RightConfig)})
}

// putCoC replaces the set of languages: listed ones are written, missing ones deleted.
func (s *Server) putCoC(w http.ResponseWriter, r *http.Request) {
	v, rt := s.fileTarget(w, r, true)
	if rt == nil {
		return
	}
	var in fileops.CoCPutParams
	if !decodeLimit(w, r, &in, 1<<20) {
		return
	}
	if s.op(w, r, rt, v, fileops.OpCoCPut, in, map[string]any{"can_write": true}) {
		s.store.Audit(r.Context(), userFrom(r).ID, "coc.update", v.ID, fmt.Sprintf("enabled=%t languages=%s", in.Enabled, strings.Join(sortedKeys(in.Languages), ",")))
	}
}
