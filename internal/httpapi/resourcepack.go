package httpapi

// Resource packs: an admin uploads a zip, the panel hosts it under its public
// URL and points server.properties at it (resource-pack, -sha1, -id). The
// file stays on the panel, so it works for servers on any node.

import (
	"archive/zip"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// maxPackSize is what the Minecraft client downloads at most (250 MiB).
const maxPackSize = 250 << 20

type packMeta struct {
	Name       string    `json:"name"` // the uploaded file's name
	SHA1       string    `json:"sha1"`
	Size       int64     `json:"size"`
	Flattened  bool      `json:"flattened"` // the zip's single top folder was removed
	UploadedAt time.Time `json:"uploaded_at"`
}

type packView struct {
	Hosted *packMeta `json:"hosted"` // nil: no pack uploaded here
	URL    string    `json:"url,omitempty"`
	// InUse: server.properties points at the hosted pack
	InUse bool `json:"in_use"`
	// Warning: players outside the panel's network cannot download it
	Warning string `json:"warning,omitempty"`
}

var sha1Re = regexp.MustCompile(`^[0-9a-f]{40}$`)

func (s *Server) packDir() string { return filepath.Join(s.cfg.Data.Dir, "resourcepacks") }

func (s *Server) packPaths(serverID string) (zipPath, metaPath string) {
	return filepath.Join(s.packDir(), serverID+".zip"), filepath.Join(s.packDir(), serverID+".json")
}

func (s *Server) packMeta(serverID string) *packMeta {
	_, mp := s.packPaths(serverID)
	b, err := os.ReadFile(mp)
	if err != nil {
		return nil
	}
	var m packMeta
	if json.Unmarshal(b, &m) != nil || !sha1Re.MatchString(m.SHA1) {
		return nil
	}
	return &m
}

func (s *Server) packURL(r *http.Request, serverID, sum string) string {
	return strings.TrimRight(s.publicURL(r), "/") + "/rp/" + serverID + "/" + sum + ".zip"
}

// packWarning explains why players may not reach the pack URL, or "".
func packWarning(publicURL string) string {
	u, err := url.Parse(publicURL)
	if err != nil || u.Hostname() == "" {
		return "The panel has no public URL (Settings), so players cannot download the pack."
	}
	h := u.Hostname()
	if ip := net.ParseIP(h); ip != nil && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified()) ||
		h == "localhost" || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".lan") || strings.HasSuffix(h, ".internal") {
		return fmt.Sprintf("Players download the pack from %s, which only works inside your network. Set the panel URL (Settings) to an address players can reach.", u.Host)
	}
	return ""
}

func (s *Server) getResourcePack(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	writeJSON(w, http.StatusOK, s.packView(r, v))
}

func (s *Server) packView(r *http.Request, v *store.Server) packView {
	out := packView{Hosted: s.packMeta(v.ID)}
	if out.Hosted == nil {
		return out
	}
	out.URL = s.packURL(r, v.ID, out.Hosted.SHA1)
	out.Warning = packWarning(s.publicURL(r))
	if nrt := s.nodes.For(v.NodeID); nrt != nil {
		var f fileops.TextFile
		if nrt.FileOp(r.Context(), v.ID, fileops.OpRead, fileops.PathParams{Path: "server.properties"}, &f) == nil {
			out.InUse = strings.Contains(f.Content, "resource-pack-sha1="+out.Hosted.SHA1)
		}
	}
	return out
}

// uploadResourcePack takes the zip as the request body (?name= its file name).
func (s *Server) uploadResourcePack(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if v.Kind == "proxy" {
		problem(w, http.StatusConflict, "Resource packs are set on the servers behind a proxy, not on the proxy.")
		return
	}
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/octet-stream" {
		problem(w, http.StatusUnsupportedMediaType, "Send the zip as application/octet-stream.")
		return
	}
	if r.ContentLength > maxPackSize {
		problem(w, http.StatusRequestEntityTooLarge, "Minecraft downloads resource packs up to 250 MB.")
		return
	}
	if err := os.MkdirAll(s.packDir(), 0o700); err != nil {
		s.internal(w, r, err)
		return
	}
	tmp, err := os.CreateTemp(s.packDir(), ".upload-*")
	if err != nil {
		s.internal(w, r, err)
		return
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, http.MaxBytesReader(w, r.Body, maxPackSize))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		problem(w, http.StatusRequestEntityTooLarge, "Minecraft downloads resource packs up to 250 MB.")
		return
	} else if err != nil {
		problem(w, http.StatusBadRequest, "The upload broke off: "+err.Error()+".")
		return
	}

	final, flattened, msg := normalizePack(tmp.Name(), n)
	if msg != "" {
		problem(w, http.StatusUnprocessableEntity, msg)
		return
	}
	if final != tmp.Name() {
		defer os.Remove(final)
	}
	sum, size, err := fileSHA1(final)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if size > maxPackSize {
		problem(w, http.StatusRequestEntityTooLarge, "Minecraft downloads resource packs up to 250 MB.")
		return
	}

	name := filepath.Base(strings.TrimSpace(r.URL.Query().Get("name")))
	if name == "." || name == "/" || len(name) > 128 {
		name = "pack.zip"
	}
	meta := packMeta{Name: name, SHA1: sum, Size: size, Flattened: flattened, UploadedAt: time.Now().UTC()}

	// point server.properties at it first: a node that cannot be reached
	// leaves the old pack in place
	props := map[string]string{
		"resource-pack":      s.packURL(r, v.ID, sum),
		"resource-pack-sha1": sum,
		"resource-pack-id":   packUUID(sum),
	}
	if msg := s.setPackProperties(r, v, props); msg != "" {
		problem(w, http.StatusConflict, msg)
		return
	}
	zp, mp := s.packPaths(v.ID)
	if err := os.Rename(final, zp); err != nil {
		s.internal(w, r, err)
		return
	}
	b, _ := json.Marshal(meta)
	if err := os.WriteFile(mp, b, 0o600); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "server.resource_pack", v.ID, sum)
	writeJSON(w, http.StatusOK, s.packView(r, v))
}

// deleteResourcePack removes the hosted pack, and the properties when they
// still point at it (a pack set by hand stays).
func (s *Server) deleteResourcePack(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if m := s.packMeta(v.ID); m != nil {
		if nrt := s.nodes.For(v.NodeID); nrt != nil {
			var f fileops.TextFile
			if nrt.FileOp(r.Context(), v.ID, fileops.OpRead, fileops.PathParams{Path: "server.properties"}, &f) == nil &&
				strings.Contains(f.Content, "resource-pack-sha1="+m.SHA1) {
				if msg := s.setPackProperties(r, v, map[string]string{"resource-pack": "", "resource-pack-sha1": "", "resource-pack-id": ""}); msg != "" {
					problem(w, http.StatusConflict, msg)
					return
				}
			}
		}
	}
	s.removePack(v.ID)
	s.store.Audit(r.Context(), userFrom(r).ID, "server.resource_pack_removed", v.ID, "")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removePack(serverID string) {
	zp, mp := s.packPaths(serverID)
	_ = os.Remove(zp)
	_ = os.Remove(mp)
}

func (s *Server) setPackProperties(r *http.Request, v *store.Server, set map[string]string) string {
	nrt := s.nodes.For(v.NodeID)
	if nrt == nil {
		return "The server's node is not connected."
	}
	var f fileops.TextFile
	if err := nrt.FileOp(r.Context(), v.ID, fileops.OpRead, fileops.PathParams{Path: "server.properties"}, &f); err != nil {
		return "Could not read server.properties: " + err.Error() + ". Start the server once so it writes the file."
	}
	out := serverrt.SetProperties(f.Content, set)
	if out == f.Content {
		return ""
	}
	if err := nrt.FileOp(r.Context(), v.ID, fileops.OpWrite, fileops.WriteParams{Path: "server.properties", Content: out, BaseSHA256: f.SHA256}, nil); err != nil {
		return "Could not write server.properties: " + err.Error() + "."
	}
	return ""
}

// serveResourcePack hands the pack to Minecraft clients. No sign-in: the
// client downloads it by itself. Only the current hash answers.
func (s *Server) serveResourcePack(w http.ResponseWriter, r *http.Request) {
	id, file := chi.URLParam(r, "id"), chi.URLParam(r, "file")
	sum := strings.TrimSuffix(file, ".zip")
	m := s.packMeta(id)
	if m == nil || !strings.HasSuffix(file, ".zip") || sum != m.SHA1 {
		http.NotFound(w, r)
		return
	}
	zp, _ := s.packPaths(id)
	f, err := os.Open(zp)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/zip")
	// the hash is in the URL, so the content never changes
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeContent(w, r, sum+".zip", m.UploadedAt, f)
}

// normalizePack checks the zip is a resource pack. A pack zipped as its
// folder (pack.mcmeta one level down) is repacked without that folder.
// It returns the file to keep, whether it was repacked, and an error message.
func normalizePack(path string, size int64) (string, bool, string) {
	f, err := os.Open(path)
	if err != nil {
		return "", false, "Could not read the upload."
	}
	defer f.Close()
	zr, err := zip.NewReader(f, size)
	if err != nil {
		return "", false, "That is not a zip file."
	}
	prefix := ""
	var meta *zip.File
	for _, e := range zr.File {
		if e.Name == "pack.mcmeta" {
			meta, prefix = e, ""
			break
		}
		if dir, base := splitTop(e.Name); base == "pack.mcmeta" && dir != "" && meta == nil {
			meta, prefix = e, dir+"/"
		}
	}
	if meta == nil {
		return "", false, "No pack.mcmeta in the zip. A resource pack has pack.mcmeta and an assets folder at its top level."
	}
	if prefix != "" {
		// only when everything sits in that one folder (macOS adds __MACOSX)
		for _, e := range zr.File {
			if !strings.HasPrefix(e.Name, prefix) && !strings.HasPrefix(e.Name, "__MACOSX/") && e.Name != strings.TrimSuffix(prefix, "/") {
				return "", false, "pack.mcmeta is inside " + strings.TrimSuffix(prefix, "/") + "/, next to other files. Zip the contents of the pack folder, not the folder."
			}
		}
	}
	rc, err := meta.Open()
	if err != nil {
		return "", false, "pack.mcmeta cannot be read: " + err.Error() + "."
	}
	var mc struct {
		Pack *json.RawMessage `json:"pack"`
	}
	err = json.NewDecoder(io.LimitReader(rc, 1<<20)).Decode(&mc)
	rc.Close()
	if err != nil || mc.Pack == nil {
		return "", false, "pack.mcmeta is not valid: it needs a \"pack\" section with pack_format."
	}
	if prefix == "" {
		return path, false, ""
	}

	out, err := os.CreateTemp(filepath.Dir(path), ".flat-*")
	if err != nil {
		return "", false, "Could not repack the zip: " + err.Error() + "."
	}
	zw := zip.NewWriter(out)
	fail := func(err error) (string, bool, string) {
		out.Close()
		os.Remove(out.Name())
		return "", false, "Could not repack the zip: " + err.Error() + "."
	}
	for _, e := range zr.File {
		if !strings.HasPrefix(e.Name, prefix) || e.Name == prefix {
			continue
		}
		h := e.FileHeader
		h.Name = strings.TrimPrefix(e.Name, prefix)
		if e.FileInfo().IsDir() {
			if _, err := zw.CreateHeader(&h); err != nil {
				return fail(err)
			}
			continue
		}
		// copy the compressed bytes as they are
		raw, err := e.OpenRaw()
		if err != nil {
			return fail(err)
		}
		dst, err := zw.CreateRaw(&h)
		if err != nil {
			return fail(err)
		}
		if _, err := io.Copy(dst, raw); err != nil {
			return fail(err)
		}
	}
	if err := zw.Close(); err != nil {
		return fail(err)
	}
	if err := out.Close(); err != nil {
		return fail(err)
	}
	return out.Name(), true, ""
}

func splitTop(name string) (string, string) {
	dir, base, ok := strings.Cut(name, "/")
	if !ok {
		return "", name
	}
	return dir, base
}

func fileSHA1(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha1.New()
	n, err := io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), n, err
}

// packUUID is a stable resource-pack-id for a pack's hash (UUID v5 layout).
func packUUID(sum string) string {
	h := sha1.Sum([]byte("craterium-resource-pack:" + sum))
	h[6] = h[6]&0x0f | 0x50
	h[8] = h[8]&0x3f | 0x80
	x := hex.EncodeToString(h[:16])
	return x[0:8] + "-" + x[8:12] + "-" + x[12:16] + "-" + x[16:20] + "-" + x[20:32]
}
