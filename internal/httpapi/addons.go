package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"github.com/Craterium/Craterium/internal/addons"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// Plugins and mods. The panel searches Modrinth and Hangar and decides what to
// install; the server's node downloads the jar and checks its hash
// (fileops.OpAddonFetch). The browser only names a project and a version, so
// it cannot make a node download anything else. Installing a jar is running
// code on the node: the plugins right, which like files.write is admin-only
// on native servers (access.go, codeRights).

// addonTarget loads the server, its runtime and platform. write: the user
// must be allowed to change the server's files and the folder must be free.
// Unless info is set, servers that cannot load plugins or mods are refused.
func (s *Server) addonTarget(w http.ResponseWriter, r *http.Request, write, info bool) (*store.Server, nodes.Runtime, addons.Platform) {
	var v *store.Server
	var rt nodes.Runtime
	if write {
		v, rt = s.fileWriteTarget(w, r, store.RightPlugins)
	} else {
		v, rt = s.fileTarget(w, r, false)
	}
	if rt == nil {
		return nil, nil, addons.Platform{}
	}
	p := addons.For(v.Software, v.Kind, v.MCVersion)
	if !p.Supported && !info {
		problem(w, http.StatusConflict, p.Reason)
		return nil, nil, p
	}
	return v, rt, p
}

func (s *Server) addonError(w http.ResponseWriter, r *http.Request, err error) {
	var ae *addons.Error
	if errors.As(err, &ae) {
		problem(w, ae.Status, ae.Message)
		return
	}
	s.fileError(w, r, err)
}

// restartNeeded: changes to plugins and mods apply on the next start.
func restartNeeded(rt nodes.Runtime, id string) bool {
	st, _ := rt.Status(id)
	return st == serverrt.StateRunning || st == serverrt.StateStarting
}

// GET /servers/{id}/addons: what this server can load and what the user may do.
func (s *Server) addonInfo(w http.ResponseWriter, r *http.Request) {
	v, rt, p := s.addonTarget(w, r, false, true)
	if rt == nil {
		return
	}
	cats := map[string][]addons.Category{}
	for _, src := range p.Sources {
		cats[src] = addons.Categories[src]
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"platform":      p,
		"categories":    cats,
		"can_write":     s.can(r, v, store.RightPlugins),
		"native_locked": s.nativeLocked(r, v, store.RightPlugins),
		"running":       restartNeeded(rt, v.ID),
	})
}

func (s *Server) addonSearch(w http.ResponseWriter, r *http.Request) {
	_, rt, p := s.addonTarget(w, r, false, false)
	if rt == nil {
		return
	}
	q := r.URL.Query()
	offset, _ := strconv.Atoi(q.Get("offset"))
	res, err := s.addons.Search(r.Context(), p, q.Get("source"), addons.SearchQuery{
		Query: q.Get("q"), Category: q.Get("category"), Sort: q.Get("sort"), All: q.Get("all") == "1", Offset: offset, Limit: 20,
	})
	if err != nil {
		s.addonError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) addonProject(w http.ResponseWriter, r *http.Request) {
	_, rt, p := s.addonTarget(w, r, false, false)
	if rt == nil {
		return
	}
	q := r.URL.Query()
	res, err := s.addons.Project(r.Context(), p, q.Get("source"), q.Get("id"))
	if err != nil {
		s.addonError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) addonVersions(w http.ResponseWriter, r *http.Request) {
	_, rt, p := s.addonTarget(w, r, false, false)
	if rt == nil {
		return
	}
	q := r.URL.Query()
	res, err := s.addons.Versions(r.Context(), p, q.Get("source"), q.Get("id"), q.Get("all") == "1")
	if err != nil {
		s.addonError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": res})
}

// installedAddon is a jar in plugins/ or mods/, identified if possible.
type installedAddon struct {
	File      string `json:"file"`
	Enabled   bool   `json:"enabled"`
	Size      int64  `json:"size"`
	Source    string `json:"source,omitempty"` // "": not identified
	ProjectID string `json:"project_id,omitempty"`
	Title     string `json:"title,omitempty"`
	Icon      string `json:"icon,omitempty"`
	URL       string `json:"url,omitempty"`
	VersionID string `json:"version_id,omitempty"`
	Version   string `json:"version,omitempty"`
	// Tracked: installed through the panel.
	Tracked bool         `json:"tracked"`
	Update  *addonUpdate `json:"update,omitempty"`
}

type addonUpdate struct {
	VersionID string `json:"version_id"`
	Version   string `json:"version"`
}

type installedList struct {
	Dir       string           `json:"dir"`
	Items     []installedAddon `json:"items"`
	Truncated bool             `json:"truncated"`
	// LookupError: Modrinth or Hangar could not be asked; the list is
	// complete but some jars are not identified and updates are unknown.
	LookupError string `json:"lookup_error,omitempty"`
}

// addonScans keeps the last scan of each server's plugins/ or mods/, so the
// node only hashes jars whose size or modification time changed (an agent
// before AddonScanParams.Known hashes every jar anyway).
var addonScans = struct {
	sync.Mutex
	m map[string][]fileops.AddonJar // server id + "/" + dir
}{m: map[string][]fileops.AddonJar{}}

const maxAddonScans = 1000

// scanAddons lists the jars of p.Dir, with their hashes.
func scanAddons(ctx context.Context, v *store.Server, rt nodes.Runtime, dir string) (fileops.AddonScan, error) {
	key := v.ID + "/" + dir
	addonScans.Lock()
	known := addonScans.m[key]
	addonScans.Unlock()
	var scan fileops.AddonScan
	if err := rt.FileOp(ctx, v.ID, fileops.OpAddonScan, fileops.AddonScanParams{Dir: dir, Known: known}, &scan); err != nil {
		return scan, err
	}
	addonScans.Lock()
	if len(addonScans.m) >= maxAddonScans {
		clear(addonScans.m)
	}
	addonScans.m[key] = scan.Jars
	addonScans.Unlock()
	return scan, nil
}

// installed scans the folder and identifies its jars: by the panel's install
// records, then by hash on Modrinth. withUpdates also asks for newer versions:
// from the installed version's channel or a more stable one (a release gets
// releases, a beta betas and releases), or any with prerelease.
func (s *Server) installed(ctx context.Context, v *store.Server, rt nodes.Runtime, p addons.Platform, withUpdates, prerelease bool) (*installedList, error) {
	scan, err := scanAddons(ctx, v, rt, p.Dir)
	if err != nil {
		return nil, err
	}
	out := &installedList{Dir: p.Dir, Items: []installedAddon{}, Truncated: scan.Truncated}
	records, err := s.store.AddonInstalls(ctx, v.ID, p.Dir)
	if err != nil {
		return nil, err
	}
	bySHA := map[string]*store.AddonInstall{}
	for _, a := range records {
		if a.SHA512 != "" {
			bySHA[a.SHA512] = a
		}
		if a.SHA256 != "" {
			bySHA[a.SHA256] = a
		}
	}
	used := map[*store.AddonInstall]bool{}
	var unknown []string
	for _, j := range scan.Jars {
		it := installedAddon{File: j.Name, Enabled: j.Enabled, Size: j.Size}
		a := bySHA[j.SHA512]
		if a == nil {
			a = bySHA[j.SHA256]
		}
		if a != nil {
			used[a] = true
			it.Source, it.ProjectID, it.VersionID, it.Version, it.Tracked = a.Source, a.ProjectID, a.VersionID, a.VersionName, true
		}
		if it.Source != addons.Hangar {
			unknown = append(unknown, j.SHA512)
		}
		out.Items = append(out.Items, it)
	}
	// records whose jar is gone (removed or replaced by hand)
	for _, a := range records {
		if !used[a] {
			_ = s.store.DeleteAddonInstall(ctx, v.ID, a.Dir, a.File)
		}
	}
	if len(out.Items) == 0 {
		return out, nil
	}
	fail := func(err error) {
		if out.LookupError == "" {
			var ae *addons.Error
			if errors.As(err, &ae) {
				out.LookupError = ae.Message
			} else {
				out.LookupError = "The plugin sites could not be asked."
			}
		}
	}
	found, err := s.addons.Identify(ctx, p, unknown)
	if err != nil {
		fail(err)
	}
	var updates map[string]addons.Version
	if withUpdates && err == nil {
		if updates, err = s.addons.Updates(ctx, p, unknown); err != nil {
			fail(err)
		}
	}
	var ids []string
	for i := range out.Items {
		it := &out.Items[i]
		j := scan.Jars[i]
		if mv, ok := found[strings.ToLower(j.SHA512)]; ok && it.Source != addons.Hangar {
			it.Source, it.ProjectID, it.VersionID, it.Version = addons.Modrinth, mv.ProjectID, mv.ID, mv.Number
			if nv, ok := updates[strings.ToLower(j.SHA512)]; ok && nv.ID != mv.ID && nv.Published.After(mv.Published) {
				if addons.UpdateAllowed(mv.Channel, nv.Channel, prerelease) {
					it.Update = &addonUpdate{VersionID: nv.ID, Version: nv.Number}
				} else if nv := s.modrinthUpdate(ctx, p, mv, prerelease, fail); nv != nil {
					// the newest is a pre-release: the newest allowed one instead
					it.Update = &addonUpdate{VersionID: nv.ID, Version: nv.Number}
				}
			}
		}
		if it.Source == addons.Modrinth {
			ids = append(ids, it.ProjectID)
		}
	}
	if heads, err := s.addons.Projects(ctx, ids); err != nil {
		fail(err)
	} else {
		for i := range out.Items {
			it := &out.Items[i]
			if h, ok := heads[it.ProjectID]; ok && it.Source == addons.Modrinth {
				it.Title, it.Icon, it.URL = h.Title, h.Icon, h.URL
			}
		}
	}
	for i := range out.Items {
		it := &out.Items[i]
		if it.Source != addons.Hangar {
			continue
		}
		proj, err := s.addons.Project(ctx, p, addons.Hangar, it.ProjectID)
		if err != nil {
			fail(err)
			continue
		}
		it.Title, it.Icon, it.URL = proj.Title, proj.Icon, proj.URL
		if withUpdates {
			list, err := s.addons.Versions(ctx, p, addons.Hangar, it.ProjectID, false)
			if err != nil {
				fail(err)
				continue
			}
			channel := ""
			for _, lv := range list {
				if lv.ID == it.VersionID {
					channel = lv.Channel
				}
			}
			if nv := addons.LatestUpdate(list, channel, prerelease); nv != nil && nv.ID != it.VersionID && newer(list, nv.ID, it.VersionID) {
				it.Update = &addonUpdate{VersionID: nv.ID, Version: nv.Number}
			}
		}
	}
	return out, nil
}

// modrinthUpdate looks for an update of mv on its project's version list,
// when the newest version Modrinth named is on a channel that is not offered.
func (s *Server) modrinthUpdate(ctx context.Context, p addons.Platform, mv addons.Version, prerelease bool, fail func(error)) *addons.Version {
	list, err := s.addons.Versions(ctx, p, addons.Modrinth, mv.ProjectID, false)
	if err != nil {
		fail(err)
		return nil
	}
	if nv := addons.LatestUpdate(list, mv.Channel, prerelease); nv != nil && nv.ID != mv.ID && newer(list, nv.ID, mv.ID) {
		return nv
	}
	return nil
}

// newer reports whether version a is newer than b: listed before it (lists
// are newest first), or b is not listed at all.
func newer(list []addons.Version, a, b string) bool {
	for _, v := range list {
		switch v.ID {
		case a:
			return true
		case b:
			return false
		}
	}
	return false
}

func (s *Server) addonInstalled(w http.ResponseWriter, r *http.Request) {
	v, rt, p := s.addonTarget(w, r, false, false)
	if rt == nil {
		return
	}
	res, err := s.installed(r.Context(), v, rt, p, true, r.URL.Query().Get("prerelease") == "1")
	if err != nil {
		s.addonError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

var unsafeNameRe = regexp.MustCompile(`[^A-Za-z0-9._+\-]+`)

// jarName makes a safe file name from the name an API gave.
func jarName(name, project, version string) string {
	if fileops.IsJarName(name) && !strings.HasSuffix(name, ".disabled") {
		return name
	}
	n := strings.TrimSuffix(strings.TrimSuffix(name, ".disabled"), ".jar")
	n = strings.Trim(unsafeNameRe.ReplaceAllString(n, "-"), "-.")
	if n == "" {
		n = strings.Trim(unsafeNameRe.ReplaceAllString(project+"-"+version, "-"), "-.")
	}
	if len(n) > 120 {
		n = n[:120]
	}
	return n + ".jar"
}

type addonInstallReq struct {
	Source  string `json:"source"`
	Project string `json:"project"`
	Version string `json:"version"`
	// Replace: a jar in the folder to replace (update). Without it, a jar of
	// the same project is replaced.
	Replace string `json:"replace"`
}

// POST /servers/{id}/addons/install
func (s *Server) addonInstall(w http.ResponseWriter, r *http.Request) {
	v, rt, p := s.addonTarget(w, r, true, false)
	if rt == nil {
		return
	}
	var in addonInstallReq
	if !decode(w, r, &in) {
		return
	}
	ctx := r.Context()
	ver, err := s.addons.Version(ctx, p, in.Source, in.Project, in.Version)
	if err != nil {
		s.addonError(w, r, err)
		return
	}
	switch {
	case ver.File == nil:
		problem(w, http.StatusUnprocessableEntity, "This version has no file for this server.")
		return
	case ver.File.External != "" || ver.File.URL == "":
		problem(w, http.StatusUnprocessableEntity, "This version is hosted outside "+sourceName(in.Source)+"; download it from the project page and upload it in Files.")
		return
	case in.Source == addons.Modrinth && !p.Fits(ver.Loaders):
		problem(w, http.StatusUnprocessableEntity, fmt.Sprintf("This version is for %s, not for this server.", strings.Join(ver.Loaders, ", ")))
		return
	}
	list, err := s.installed(ctx, v, rt, p, false, false)
	if err != nil {
		s.addonError(w, r, err)
		return
	}
	replace := in.Replace
	if replace != "" {
		found := false
		for _, it := range list.Items {
			found = found || it.File == replace
		}
		if !found {
			problem(w, http.StatusNotFound, replace+" is not in "+p.Dir+"/.")
			return
		}
	} else {
		for _, it := range list.Items {
			if it.Source == in.Source && it.ProjectID == ver.ProjectID {
				replace = it.File // another version of the same project
				break
			}
		}
	}
	u := userFrom(r)
	res, err := s.fetchAddon(ctx, v, rt, p, in.Source, ver, replace, u.ID)
	if quotaProblem(w, err) {
		return
	}
	if err != nil {
		s.addonError(w, r, err)
		return
	}

	// required dependencies that are not there yet
	have := map[string]bool{}
	for _, it := range list.Items {
		have[it.Source+"/"+it.ProjectID] = true
		have["name/"+strings.ToLower(it.Title)] = true
		have["name/"+strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(it.File, ".disabled"), ".jar"))] = true
	}
	have[in.Source+"/"+ver.ProjectID] = true
	deps := []addons.Resolved{}
	for _, d := range ver.Deps {
		if !d.Required || len(deps) >= 10 || (d.Name != "" && have["name/"+strings.ToLower(d.Name)]) || (d.ProjectID != "" && have[d.Source+"/"+d.ProjectID]) {
			continue
		}
		rd := s.addons.Resolve(ctx, p, d)
		if have[rd.Source+"/"+rd.ProjectID] || have["name/"+strings.ToLower(rd.Title)] {
			continue
		}
		deps = append(deps, rd)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"file":           res.Name,
		"already":        res.Already,
		"replaced":       replace,
		"restart_needed": restartNeeded(rt, v.ID),
		"deps":           deps,
	})
}

// fetchAddon has the server's node download a version's jar into p.Dir and
// check its hash, replacing the jar replace when set (an update), then records
// and audits the install. A quota that the jar does not fit fails with
// *quota.Error.
func (s *Server) fetchAddon(ctx context.Context, v *store.Server, rt nodes.Runtime, p addons.Platform, source string, ver *addons.Version, replace, userID string) (fileops.AddonFetchResult, error) {
	var res fileops.AddonFetchResult
	switch {
	case ver.File == nil:
		return res, &addons.Error{Status: http.StatusUnprocessableEntity, Message: "This version has no file for this server."}
	case ver.File.External != "" || ver.File.URL == "":
		return res, &addons.Error{Status: http.StatusUnprocessableEntity, Message: "This version is hosted outside " + sourceName(source) + "; download it from the project page and upload it in Files."}
	}
	name := jarName(ver.File.Name, ver.ProjectID, ver.Number)
	// the file's size comes from the API and is checked by its hash, so this
	// check is exact; an update frees the jar it replaces
	grow := ver.File.Size
	if replace != "" {
		grow -= existingSize(ctx, rt, v.ID, p.Dir+"/"+replace)
	}
	qres, err := s.quota.Reserve(ctx, v, max(grow, 0))
	if err != nil {
		return res, err
	}
	// the page polls GET /servers/{id}/progress for the download
	pctx, done := s.jobs.track(ctx, v.ID, "addon:"+ver.ID)
	defer done()
	if err := rt.FileOp(pctx, v.ID, fileops.OpAddonFetch, fileops.AddonFetchParams{
		Dir: p.Dir, Name: name, URL: ver.File.URL, Size: ver.File.Size,
		SHA1: ver.File.SHA1, SHA256: ver.File.SHA256, SHA512: ver.File.SHA512, Replace: replace,
	}, &res); err != nil {
		qres.Done(0)
		return res, err
	}
	if res.Already {
		qres.Done(0)
	}
	if replace != "" {
		_ = s.store.DeleteAddonInstall(ctx, v.ID, p.Dir, strings.TrimSuffix(replace, ".disabled"))
	}
	if err := s.store.PutAddonInstall(ctx, &store.AddonInstall{
		ServerID: v.ID, Dir: p.Dir, File: strings.TrimSuffix(res.Name, ".disabled"), Source: source, ProjectID: ver.ProjectID,
		VersionID: ver.ID, VersionName: ver.Number, SHA512: res.SHA512, SHA256: res.SHA256, InstalledBy: userID,
	}); err != nil {
		s.log.Warn("addon record", "server", v.ID, "err", err)
	}
	action, detail := "addon.install", fmt.Sprintf("%s %s %s -> %s/%s", source, ver.ProjectID, ver.Number, p.Dir, res.Name)
	if replace != "" {
		action, detail = "addon.update", detail+" (replaced "+replace+")"
	}
	if !res.Already || replace != "" {
		s.store.Audit(ctx, userID, action, v.ID, detail)
	}
	return res, nil
}

func sourceName(s string) string {
	if s == addons.Hangar {
		return "Hangar"
	}
	return "Modrinth"
}

type addonFileReq struct {
	File    string `json:"file"`
	Enabled bool   `json:"enabled"`
}

// POST /servers/{id}/addons/toggle: enable (x.jar) or disable (x.jar.disabled).
func (s *Server) addonToggle(w http.ResponseWriter, r *http.Request) {
	v, rt, p := s.addonTarget(w, r, true, false)
	if rt == nil {
		return
	}
	var in addonFileReq
	if !decode(w, r, &in) {
		return
	}
	var res fileops.AddonToggleResult
	if err := rt.FileOp(r.Context(), v.ID, fileops.OpAddonToggle, fileops.AddonToggleParams{Dir: p.Dir, Name: in.File, Enabled: in.Enabled}, &res); err != nil {
		s.addonError(w, r, err)
		return
	}
	action := "addon.disable"
	if in.Enabled {
		action = "addon.enable"
	}
	s.store.Audit(r.Context(), userFrom(r).ID, action, v.ID, p.Dir+"/"+in.File+" -> "+res.Name)
	writeJSON(w, http.StatusOK, map[string]any{"file": res.Name, "restart_needed": restartNeeded(rt, v.ID)})
}

// POST /servers/{id}/addons/remove: delete one jar.
func (s *Server) addonRemove(w http.ResponseWriter, r *http.Request) {
	v, rt, p := s.addonTarget(w, r, true, false)
	if rt == nil {
		return
	}
	var in addonFileReq
	if !decode(w, r, &in) {
		return
	}
	if err := rt.FileOp(r.Context(), v.ID, fileops.OpAddonRemove, fileops.AddonNameParams{Dir: p.Dir, Name: in.File}, nil); err != nil {
		s.addonError(w, r, err)
		return
	}
	_ = s.store.DeleteAddonInstall(r.Context(), v.ID, p.Dir, strings.TrimSuffix(in.File, ".disabled"))
	s.store.Audit(r.Context(), userFrom(r).ID, "addon.remove", v.ID, p.Dir+"/"+in.File)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "restart_needed": restartNeeded(rt, v.ID)})
}
