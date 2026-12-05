package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/backupfs"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/importer"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Importing existing servers (from Crafty Controller, a folder on the panel
// host, or an uploaded zip). Admin only: it reads arbitrary host folders.
// The source is always read on the panel host. Onto the local node it is
// copied by the runtime (serverrt.Import); onto a remote node the agent
// installs a fresh jar and the files are sent through its upload stream
// (importremote.go).

// freeSpaceOf measures the free space for the checks before an upload and an
// import; tests replace it.
var freeSpaceOf = backupfs.FreeSpace

func (s *Server) importRoutes(r chi.Router) {
	r.Get("/import", s.importOverview)
	r.Post("/import/scan", s.importScan)
	r.With(s.stagedBody).Post("/import/upload", s.importUpload)
	r.Delete("/import/upload/{upload}", s.importDiscard)
	r.Post("/import", s.importServer)
}

// panelDirs are folders an import must never read.
func (s *Server) panelDirs() []string {
	return []string{s.cfg.Data.Dir}
}

func (s *Server) importsDir() string { return filepath.Join(s.cfg.Data.Dir, "imports") }

type importOverview struct {
	// InContainer: the panel runs in Docker and sees only mounted folders.
	InContainer bool     `json:"in_container"`
	ImportDirs  []string `json:"import_dirs"`
	// Local is false when this panel has no local node to import into.
	Local       bool                      `json:"local"`
	LocalNodeID string                    `json:"local_node_id"`
	Crafty      []*importer.CraftyInstall `json:"crafty"`
	// Searched are the folders that were looked at for Crafty.
	Searched []string `json:"searched"`
	MaxZip   int64    `json:"max_zip"`
}

func (s *Server) importOverview(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	roots := append(importer.ImportDirs(), importer.CraftyRoots()...)
	out := importOverview{
		InContainer: importer.InContainer(), ImportDirs: importer.ImportDirs(),
		Local: s.rt != nil, LocalNodeID: s.localNode,
		Crafty: importer.FindCrafty(ctx, roots, s.panelDirs()), MaxZip: fileops.MaxUpload,
	}
	if out.ImportDirs == nil {
		out.ImportDirs = []string{}
	}
	if out.Crafty == nil {
		out.Crafty = []*importer.CraftyInstall{}
	}
	for _, d := range roots {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			out.Searched = append(out.Searched, d)
		}
	}
	if out.Searched == nil {
		out.Searched = []string{}
	}
	writeJSON(w, http.StatusOK, out)
}

type scanResult struct {
	// Kind: crafty (a Crafty install), server (one server), folder (servers in subfolders)
	Kind    string                  `json:"kind"`
	Path    string                  `json:"path"`
	Crafty  *importer.CraftyInstall `json:"crafty,omitempty"`
	Servers []*importer.Candidate   `json:"servers"`
}

func (s *Server) importScan(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Path string `json:"path"`
	}
	if !decode(w, r, &in) {
		return
	}
	real, err := importer.CheckSource(in.Path, s.panelDirs())
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "import.scan", "", real)
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res := scanResult{Path: real, Servers: []*importer.Candidate{}}
	switch {
	case importer.IsCraftyRoot(real):
		res.Kind = "crafty"
		res.Crafty = importer.ReadCrafty(ctx, real, s.panelDirs())
		res.Servers = res.Crafty.Servers
	case importer.LooksLikeServer(real):
		res.Kind = "server"
		c, err := importer.Inspect(real)
		if err != nil {
			problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		res.Servers = append(res.Servers, c)
	default:
		res.Kind = "folder"
		list, _ := os.ReadDir(real)
		for k, e := range list {
			if k >= 500 || ctx.Err() != nil {
				break
			}
			if !e.IsDir() {
				continue
			}
			sub, err := importer.CheckSource(filepath.Join(real, e.Name()), s.panelDirs())
			if err != nil || !importer.LooksLikeServer(sub) {
				continue
			}
			if c, err := importer.Inspect(sub); err == nil {
				res.Servers = append(res.Servers, c)
			}
		}
		if len(res.Servers) == 0 {
			problem(w, http.StatusNotFound, "No Minecraft server was found in "+real+" or its subfolders (looked for server.properties, velocity.toml or a server jar).")
			return
		}
	}
	writeJSON(w, http.StatusOK, res)
}

// ---- uploads ----

var uploadIDRe = regexp.MustCompile(`^[a-z2-7]{16}$`)

type uploadMeta struct {
	Top     string    `json:"top"`
	Name    string    `json:"name"`
	Created time.Time `json:"created"`
}

// uploadDir returns the staging folder of an upload and the server folder in it.
func (s *Server) uploadDir(id string) (base, dir string, err error) {
	if !uploadIDRe.MatchString(id) {
		return "", "", errors.New("unknown upload")
	}
	base = filepath.Join(s.importsDir(), id)
	b, err := os.ReadFile(filepath.Join(base, "meta.json"))
	if err != nil {
		return "", "", errors.New("unknown upload; upload the zip again")
	}
	var m uploadMeta
	if err := json.Unmarshal(b, &m); err != nil {
		return "", "", err
	}
	top, err := cleanTop(m.Top)
	if err != nil {
		return "", "", err
	}
	return base, filepath.Join(base, "files", filepath.FromSlash(top)), nil
}

func cleanTop(t string) (string, error) {
	t = path.Clean("/" + t)[1:]
	if t == "" {
		t = "."
	}
	if strings.Contains(t, "..") {
		return "", errors.New("bad upload")
	}
	return t, nil
}

// cleanOldUploads removes staged uploads older than a day.
func (s *Server) cleanOldUploads() {
	list, _ := os.ReadDir(s.importsDir())
	for _, e := range list {
		if fi, err := e.Info(); err == nil && e.IsDir() && time.Since(fi.ModTime()) > 24*time.Hour && uploadIDRe.MatchString(e.Name()) {
			_ = os.RemoveAll(filepath.Join(s.importsDir(), e.Name()))
		}
	}
}

func (s *Server) importUpload(w http.ResponseWriter, r *http.Request) {
	// staged on the panel host whatever the target node is
	if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct != "application/octet-stream" {
		problem(w, http.StatusUnsupportedMediaType, "Send the zip as application/octet-stream.")
		return
	}
	if r.ContentLength > fileops.MaxUpload {
		problem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Uploads are limited to %d GB.", fileops.MaxUpload>>30))
		return
	}
	s.cleanOldUploads()
	// the zip, then its files next to it: at least twice its size
	if free, err := freeSpaceOf(s.cfg.Data.Dir); err == nil && r.ContentLength > 0 {
		if err := backupfs.CheckSpace("the upload", "the panel host", 2*r.ContentLength, free,
			"the zip is "+backupfs.HumanBytes(r.ContentLength)+" and is unpacked next to itself"); err != nil {
			problem(w, http.StatusInsufficientStorage, capitalize(err.Error())+".")
			return
		}
	}
	id := strings.ToLower(store.NewID())[:16]
	base := filepath.Join(s.importsDir(), id)
	if err := os.MkdirAll(filepath.Join(base, "files"), 0o700); err != nil {
		s.internal(w, r, err)
		return
	}
	ok := false
	defer func() {
		if !ok {
			_ = os.RemoveAll(base)
		}
	}()
	zipPath := filepath.Join(base, "upload.zip")
	f, err := os.OpenFile(zipPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	n, err := io.Copy(f, http.MaxBytesReader(w, r.Body, fileops.MaxUpload))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		problem(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("Uploads are limited to %d GB.", fileops.MaxUpload>>30))
		return
	} else if err != nil {
		problem(w, http.StatusBadRequest, "The upload did not finish: "+err.Error())
		return
	}
	if unpacked, err := importer.ZipSize(zipPath); err == nil {
		if free, err := freeSpaceOf(s.cfg.Data.Dir); err == nil {
			if err := backupfs.CheckSpace("unpacking the zip", "the panel host", unpacked, free,
				"its files are "+backupfs.HumanBytes(unpacked)); err != nil {
				problem(w, http.StatusInsufficientStorage, capitalize(err.Error())+".")
				return
			}
		}
	}
	root, err := os.OpenRoot(filepath.Join(base, "files"))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	top, rep, err := importer.ExtractZip(zipPath, root, importer.DefaultZipLimits)
	root.Close()
	_ = os.Remove(zipPath)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	name := strings.TrimSuffix(path.Base(r.URL.Query().Get("name")), ".zip")
	meta, _ := json.Marshal(uploadMeta{Top: top, Name: name, Created: time.Now().UTC()})
	if err := os.WriteFile(filepath.Join(base, "meta.json"), meta, 0o600); err != nil {
		s.internal(w, r, err)
		return
	}
	dir := filepath.Join(base, "files", filepath.FromSlash(top))
	if !importer.LooksLikeServer(dir) {
		problem(w, http.StatusUnprocessableEntity, "The zip holds no Minecraft server (no server.properties, velocity.toml or server jar at its top, or in its one top folder).")
		return
	}
	c, err := importer.Inspect(dir)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	c.Path, c.UploadID = "", id
	if top == "." && name != "" {
		c.Name = name
	}
	ok = true
	s.store.Audit(r.Context(), userFrom(r).ID, "import.upload", "", fmt.Sprintf("%s (%d bytes, %d files)", name, n, rep.Files))
	writeJSON(w, http.StatusCreated, map[string]any{"upload_id": id, "server": c, "skipped": rep.Skipped, "skipped_count": rep.SkippedCount})
}

func (s *Server) importDiscard(w http.ResponseWriter, r *http.Request) {
	base, _, err := s.uploadDir(chi.URLParam(r, "upload"))
	if err != nil {
		problem(w, http.StatusNotFound, capitalize(err.Error())+".")
		return
	}
	if err := os.RemoveAll(base); err != nil {
		s.internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---- the import ----

func (s *Server) importServer(w http.ResponseWriter, r *http.Request) {
	var in struct {
		// the source: a folder on the panel host, or an upload
		Path     string `json:"path"`
		UploadID string `json:"upload_id"`
		CraftyID string `json:"crafty_id"`

		Name     string  `json:"name"`
		NodeID   string  `json:"node_id"`
		Runtime  string  `json:"runtime"`
		Software string  `json:"software"`
		Version  string  `json:"version"`
		MemoryMB int     `json:"memory_mb"`
		Hostname string  `json:"hostname"`
		CPULimit float64 `json:"cpu_limit"`
		// Jar to launch (a jar in the server's top folder); "" uses the
		// Forge/NeoForge args file. Ignored with Fresh.
		Jar   string `json:"jar"`
		Fresh bool   `json:"fresh"`
		// AcceptEULA is needed for every server that is not a proxy.
		AcceptEULA bool `json:"accept_eula"`
		// Confirm: the admin checked that the source is stopped although its
		// port answers or Crafty reported it running.
		Confirm bool `json:"confirm_stopped"`
		// AllowUnverified: with Fresh, the admin confirmed a jar without a sha256
		AllowUnverified bool `json:"allow_unverified"`
	}
	if !decode(w, r, &in) {
		return
	}
	// the target: the panel host's node, or a remote node (files are sent
	// through the agent's upload stream, see importRemote)
	remote := in.NodeID != "" && in.NodeID != s.localNode
	nrt := s.nodes.For(s.localNode)
	nodeID := s.localNode
	if remote {
		nrt, nodeID = s.nodes.For(in.NodeID), in.NodeID
		if _, err := s.store.Node(r.Context(), in.NodeID); err != nil || nrt == nil {
			problem(w, http.StatusUnprocessableEntity, "Pick a node.")
			return
		}
		if on, _ := s.hub.Online(in.NodeID); !on {
			problem(w, http.StatusConflict, "The node is offline: its agent is not connected.")
			return
		}
		if !in.Fresh {
			problem(w, http.StatusUnprocessableEntity, "On a remote node the import downloads a fresh jar: the agent creates a server's folder only by installing it, and keeps the world, plugins and configs from the import. Pick \"Download a fresh jar\", or import onto this machine's node to keep the server's own jar.")
			return
		}
	} else if s.rt == nil || nrt == nil {
		problem(w, http.StatusConflict, "Imports go to the panel host's own node, and it is turned off.")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Hostname = strings.ToLower(strings.TrimSpace(in.Hostname))
	in.Software = strings.TrimSpace(in.Software)
	in.Version = strings.TrimSpace(in.Version)
	if in.Runtime == "" {
		in.Runtime = "native"
	}
	switch {
	case in.Name == "" || utf8.RuneCountInString(in.Name) > 48:
		problem(w, http.StatusUnprocessableEntity, "Server names are 1 to 48 characters.")
		return
	case !slugRe.MatchString(in.Software):
		problem(w, http.StatusUnprocessableEntity, "Pick the server software.")
		return
	case !versionRe.MatchString(in.Version):
		problem(w, http.StatusUnprocessableEntity, "Enter the Minecraft version, e.g. 1.21.11.")
		return
	case in.Hostname != "" && !hostnameRe.MatchString(in.Hostname):
		problem(w, http.StatusUnprocessableEntity, "The hostname must be a domain like survival.example.com.")
		return
	case in.MemoryMB < 256 || in.MemoryMB > 1024*1024:
		problem(w, http.StatusUnprocessableEntity, "Give the server at least 256 MB of RAM.")
		return
	case in.Runtime != "native" && in.Runtime != "docker":
		problem(w, http.StatusUnprocessableEntity, "Runtime must be docker or native.")
		return
	}
	noImage := ""
	if msg := validDocker(in.CPULimit, &noImage); msg != "" {
		problem(w, http.StatusUnprocessableEntity, msg)
		return
	}
	if in.Runtime == "docker" && !nrt.HasDocker() {
		problem(w, http.StatusConflict, "Docker is not available on this node. Install Docker and give the panel access to its socket, or use native Java.")
		return
	}

	// the source, checked again: never trust what the browser saw
	var dir, uploadBase, source string
	if in.UploadID != "" {
		base, d, err := s.uploadDir(in.UploadID)
		if err != nil {
			problem(w, http.StatusNotFound, capitalize(err.Error())+".")
			return
		}
		dir, uploadBase, source = d, base, "upload "+in.UploadID
	} else {
		real, err := importer.CheckSource(in.Path, s.panelDirs())
		if err != nil {
			problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		dir, source = real, real
		if in.CraftyID != "" {
			source += " (Crafty " + in.CraftyID + ")"
		}
	}
	c, err := importer.Inspect(dir)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	if c.Running {
		problem(w, http.StatusConflict, "This server is running: its world is locked. Stop it (in Crafty, or wherever it runs) and try again; copying a running world can corrupt it.")
		return
	}
	if len(c.MaybeRunning) > 0 && !in.Confirm {
		problem(w, http.StatusConflict, "This server may be running ("+strings.Join(c.MaybeRunning, "; ")+"). Stop it first, then confirm that it is stopped.")
		return
	}
	// the copy must fit on the target disk
	freeOf, where := func() (int64, error) { return freeSpaceOf(s.cfg.Data.Dir) }, "the panel host"
	if remote {
		freeOf, where = func() (int64, error) { return 0, errors.New("unknown") }, "the node"
		if sn, ok := nrt.(backup.SpaceNode); ok {
			freeOf = func() (int64, error) { return sn.FreeSpace(r.Context()) }
		}
	}
	if free, err := freeOf(); err == nil {
		if err := backupfs.CheckSpace("the import", where, c.Size, free, "the server's files are "+backupfs.HumanBytes(c.Size)); err != nil {
			problem(w, http.StatusInsufficientStorage, capitalize(err.Error())+".")
			return
		}
	}

	e, err := s.settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	kind := importer.KindOf(in.Software)
	var launch serverrt.Launch
	build := "imported"
	unverified := ""
	if in.Fresh {
		// the same checks as a new server: the download must exist
		list, err := s.api.Software(ctx, e.CrateriumAPI)
		if err != nil {
			problem(w, http.StatusBadGateway, "The Craterium API is not reachable: "+err.Error())
			return
		}
		kind = ""
		for _, sw := range list {
			if sw.ID == in.Software && sw.DownloadsAvailable {
				kind = sw.Category
			}
		}
		if kind == "" {
			problem(w, http.StatusUnprocessableEntity, "The Craterium API has no download for "+in.Software+"; keep the server's own jar instead.")
			return
		}
		b, err := s.api.Build(ctx, e.CrateriumAPI, in.Software, in.Version, "latest")
		if err != nil {
			problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("%s %s was not found on the Craterium API; keep the server's own jar instead.", in.Software, in.Version))
			return
		}
		art, err := b.Artifact()
		if err != nil {
			problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		if !checkVerified(w, art, in.AllowUnverified) {
			return
		}
		unverified = unverifiedNote(art, in.AllowUnverified)
		build = "latest"
	} else {
		switch {
		case in.Jar != "":
			if !slices.Contains(c.Jars, in.Jar) {
				problem(w, http.StatusUnprocessableEntity, "Pick a jar from the server's folder.")
				return
			}
			launch.Jar = in.Jar
		case c.ArgsFile != "":
			launch.ArgsUnix = c.ArgsFile
			if strings.HasSuffix(c.ArgsFile, "/unix_args.txt") {
				win := strings.TrimSuffix(c.ArgsFile, "unix_args.txt") + "win_args.txt"
				if _, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(win))); err == nil {
					launch.ArgsWindows = win
				}
			}
		default:
			problem(w, http.StatusUnprocessableEntity, "No server jar was found. Pick one, or download a fresh jar.")
			return
		}
	}
	if kind != "proxy" && !in.AcceptEULA {
		problem(w, http.StatusUnprocessableEntity, "Accept the Minecraft EULA to import this server.")
		return
	}
	java := 0
	if c.Java > 0 && c.Version == in.Version {
		java = c.Java
	} else if kind != "proxy" {
		if j, err := s.api.JavaFor(ctx, e.CrateriumAPI, in.Version); err == nil && j > 0 {
			java = j
		} else {
			java = importer.JavaFor(in.Version)
		}
	} else {
		java = 21
	}

	port, err := s.freePort(r.Context(), nodeID, !remote)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	v := &store.Server{
		NodeID: nodeID, Name: in.Name, Runtime: in.Runtime, Software: in.Software, Kind: kind,
		MCVersion: in.Version, Build: build, MemoryMB: in.MemoryMB, Port: port, Hostname: in.Hostname,
		JavaMajor: java, InstallState: store.InstallInstalling, CPULimit: in.CPULimit,
		DiskQuotaMB: s.cfg.Quota.DefaultMB,
	}
	eulaBy := ""
	if in.AcceptEULA {
		eulaBy = userFrom(r).ID
	}
	if err := s.store.CreateServer(r.Context(), v, eulaBy); errors.Is(err, store.ErrConflict) {
		problem(w, http.StatusConflict, "That hostname is already used by another server.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	spec := v.Spec()
	spec.AllowUnverified = in.Fresh && in.AllowUnverified
	if remote {
		go s.importRemote(v, spec, nrt, remoteImport{dir: dir, uploadBase: uploadBase, total: c.Size, acceptEULA: in.AcceptEULA})
		s.proxyChanged()
		s.store.Audit(r.Context(), userFrom(r).ID, "server.imported", v.ID,
			fmt.Sprintf("%s %s %s from %s onto node %s, fresh jar, eula=%t%s", v.Name, v.Software, v.MCVersion, source, nodeID, in.AcceptEULA, unverified))
		writeJSON(w, http.StatusCreated, s.viewServer(v, s.nodeNames(r.Context())))
		return
	}
	job := serverrt.ImportJob{
		Total: c.Size, Fresh: in.Fresh, Launch: launch, AcceptEULA: in.AcceptEULA,
		Copy: func(ctx context.Context, dst *os.Root, progress func(int64, int)) (string, error) {
			rep, err := importer.Copy(ctx, dir, dst, progress)
			if err != nil {
				return "", err
			}
			sum := fmt.Sprintf("Copied %d files (%.1f MB)", rep.Files, float64(rep.Bytes)/1e6)
			if rep.SkippedCount > 0 {
				sum += fmt.Sprintf("; left out %d: %s", rep.SkippedCount, strings.Join(rep.Skipped[:min(5, len(rep.Skipped))], ", "))
			}
			return sum, nil
		},
		Done: func(err error) {
			if uploadBase != "" && err == nil {
				_ = os.RemoveAll(uploadBase)
			}
		},
	}
	if err := s.rt.Import(spec, job); err != nil {
		_ = s.store.DeleteServer(context.WithoutCancel(r.Context()), v.ID)
		problem(w, http.StatusConflict, "Could not start the import: "+err.Error()+".")
		return
	}
	s.proxyChanged()
	mode := "keep jar"
	if in.Fresh {
		mode = "fresh jar"
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "server.imported", v.ID,
		fmt.Sprintf("%s %s %s from %s, %s, eula=%t%s", v.Name, v.Software, v.MCVersion, source, mode, in.AcceptEULA, unverified))
	writeJSON(w, http.StatusCreated, s.viewServerFor(r, v, s.nodeNames(r.Context())))
}
