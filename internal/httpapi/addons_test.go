package httpapi

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/addons"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
)

// fakeSites serves the recorded Modrinth and Hangar answers in
// internal/addons/testdata, with every file URL pointing at its own CDN, which
// serves small fake jars whose hashes are written into the answers.
type fakeSites struct {
	*httptest.Server
	corrupt map[string]bool // version ids whose download does not match its hash
	known   map[string]string
	beta    bool // Chunky has a newer beta (BETA0001) than its newest release
}

// betaChunky is a beta of Chunky, newer than every release.
func (f *fakeSites) betaChunky() map[string]any {
	var list []map[string]any
	json.Unmarshal(f.read("modrinth/versions_fALzjamp.json"), &list)
	var v map[string]any
	b, _ := json.Marshal(list[0])
	json.Unmarshal(b, &v)
	v["id"], v["version_number"], v["version_type"], v["date_published"] = "BETA0001", "1.6.0-beta.1", "beta", "2026-11-30T00:00:00Z"
	return v
}

const fixtures = "../addons/testdata"

func jarFor(key string) []byte { return []byte("PK fake jar for " + key) }

func hexSums(b []byte) (string, string, string) {
	a, c, d := sha1.Sum(b), sha256.Sum256(b), sha512.Sum512(b)
	return hex.EncodeToString(a[:]), hex.EncodeToString(c[:]), hex.EncodeToString(d[:])
}

func newFakeSites(t *testing.T) *fakeSites {
	t.Helper()
	f := &fakeSites{corrupt: map[string]bool{}, known: map[string]string{}}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeSites) read(name string) []byte {
	b, err := os.ReadFile(filepath.Join(fixtures, name))
	if err != nil {
		return nil
	}
	return b
}

// modrinthVersion rewrites a recorded version: its file comes from our CDN.
func (f *fakeSites) modrinthVersion(v map[string]any) map[string]any {
	id := v["id"].(string)
	for _, x := range v["files"].([]any) {
		file := x.(map[string]any)
		s1, _, s512 := hexSums(jarFor(id))
		file["url"] = f.URL + "/cdn/" + id + "/" + file["filename"].(string)
		file["hashes"] = map[string]any{"sha1": s1, "sha512": s512}
		file["size"] = len(jarFor(id))
		f.known[s512] = id
	}
	return v
}

func (f *fakeSites) hangarVersion(v map[string]any, slug string) map[string]any {
	name := v["name"].(string)
	for _, x := range v["downloads"].(map[string]any) {
		d := x.(map[string]any)
		key := "hangar:" + slug + ":" + name
		_, s256, _ := hexSums(jarFor(key))
		if fi, ok := d["fileInfo"].(map[string]any); ok {
			fi["sha256Hash"] = s256
			fi["sizeBytes"] = len(jarFor(key))
		}
		d["downloadUrl"] = f.URL + "/cdn/" + url.PathEscape(key) + "/" + slug + ".jar"
	}
	return v
}

// findVersion looks a Modrinth version up in the recorded answers.
func (f *fakeSites) findVersion(id string) map[string]any {
	var m map[string]any
	if json.Unmarshal(f.read("modrinth/version_"+id+".json"), &m) == nil {
		return m
	}
	for _, project := range []string{"fALzjamp", "s86X568j"} {
		var list []map[string]any
		json.Unmarshal(f.read("modrinth/versions_"+project+".json"), &list)
		for _, x := range list {
			if x["id"] == id {
				return x
			}
		}
	}
	return nil
}

func writeAny(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func (f *fakeSites) serve(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	var v any
	switch {
	case strings.HasPrefix(p, "/cdn/"):
		key, _ := url.PathUnescape(strings.Split(p, "/")[2])
		if f.corrupt[key] {
			// same size, different bytes
			w.Write(bytes.ToUpper(jarFor(key)))
			return
		}
		w.Write(jarFor(key))
		return
	case strings.HasPrefix(p, "/img/"):
		img := image.NewRGBA(image.Rect(0, 0, 2, 2))
		img.Set(0, 0, color.Black)
		if strings.HasSuffix(p, ".svg") {
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
			return
		}
		png.Encode(w, img)
		return
	case p == "/modrinth/v2/search":
		w.Write(f.read("modrinth/search.json"))
		return
	case p == "/modrinth/v2/projects":
		w.Write(f.read("modrinth/projects.json"))
		return
	case strings.HasPrefix(p, "/modrinth/v2/project/") && strings.HasSuffix(p, "/version"):
		id := strings.Split(p, "/")[4]
		var list []map[string]any
		if json.Unmarshal(f.read("modrinth/versions_"+id+".json"), &list) != nil {
			http.NotFound(w, r)
			return
		}
		// like Modrinth, filter by game_versions
		var gv []string
		json.Unmarshal([]byte(r.URL.Query().Get("game_versions")), &gv)
		out := []map[string]any{}
		if f.beta && id == "fALzjamp" {
			list = append([]map[string]any{f.betaChunky()}, list...)
		}
		for _, x := range list {
			if len(gv) == 0 || slices.ContainsFunc(x["game_versions"].([]any), func(g any) bool { return g == gv[0] }) {
				out = append(out, f.modrinthVersion(x))
			}
		}
		v = out
	case strings.HasPrefix(p, "/modrinth/v2/project/"):
		b := f.read("modrinth/project_" + path.Base(p) + ".json")
		if b == nil {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
		return
	case strings.HasPrefix(p, "/modrinth/v2/version/"):
		m := f.findVersion(path.Base(p))
		if m == nil {
			http.NotFound(w, r)
			return
		}
		v = f.modrinthVersion(m)
	case p == "/modrinth/v2/version_files" || p == "/modrinth/v2/version_files/update":
		var in struct{ Hashes []string }
		json.NewDecoder(r.Body).Decode(&in)
		out := map[string]any{}
		for _, h := range in.Hashes {
			id, ok := f.known[h]
			if !ok {
				continue
			}
			m := f.findVersion(id)
			if strings.HasSuffix(p, "/update") && id == "P3y2MXnd" {
				// Chunky 1.4.40 has a newer version
				var list []map[string]any
				json.Unmarshal(f.read("modrinth/versions_fALzjamp.json"), &list)
				m = list[0]
				if f.beta {
					m = f.betaChunky()
				}
			}
			out[h] = f.modrinthVersion(m)
		}
		v = out
	case strings.HasPrefix(p, "/hangar/api/v1/pages/main/"):
		w.Write(f.read("hangar/page_" + path.Base(p) + ".md"))
		return
	case p == "/hangar/api/v1/projects":
		w.Write(f.read("hangar/search.json"))
		return
	case strings.HasPrefix(p, "/hangar/api/v1/projects/"):
		parts := strings.Split(strings.TrimPrefix(p, "/hangar/api/v1/projects/"), "/")
		if len(parts) == 1 {
			b := f.read("hangar/project_" + parts[0] + ".json")
			if b == nil {
				http.NotFound(w, r)
				return
			}
			w.Write(b)
			return
		}
		var list struct {
			Result []map[string]any `json:"result"`
		}
		json.Unmarshal(f.read("hangar/versions_"+parts[0]+".json"), &list)
		for i := range list.Result {
			list.Result[i] = f.hangarVersion(list.Result[i], parts[0])
		}
		if len(parts) == 3 {
			for _, x := range list.Result {
				if x["name"] == parts[2] {
					writeAny(w, x)
					return
				}
			}
			http.NotFound(w, r)
			return
		}
		v = list
	default:
		http.NotFound(w, r)
		return
	}
	writeAny(w, v)
}

func newAddonPanel(t *testing.T) (*filesPanel, *fakeSites) {
	t.Helper()
	fp := newFilesPanel(t)
	// a server on a version the recorded answers have versions for
	ctx := context.Background()
	own, _ := fp.st.Server(ctx, fp.id)
	v := &store.Server{NodeID: own.NodeID, Name: "Lobby", Runtime: "native", Software: "paper", Kind: "server",
		MCVersion: "26.1.2", MemoryMB: 1024, Port: 30010, InstallState: store.InstallInstalled}
	if err := fp.st.CreateServer(ctx, v, ""); err != nil {
		t.Fatal(err)
	}
	fp.id, fp.dir = v.ID, fp.srv.rt.Dir(v.ID)
	os.MkdirAll(filepath.Join(fp.dir, "plugins", "Essentials"), 0o755)
	os.WriteFile(filepath.Join(fp.dir, "plugins", "Essentials", "config.yml"), []byte("x: 1\n"), 0o644)
	os.WriteFile(filepath.Join(fp.dir, "server.properties"), []byte("motd=x\n"), 0o644)
	sites := newFakeSites(t)
	fp.srv.addons.ModrinthURL = sites.URL + "/modrinth/v2"
	fp.srv.addons.HangarURL = sites.URL + "/hangar/api/v1"
	fp.srv.addons.SetHTTPClient(sites.Client())
	fp.srv.images.SetHTTPClient(sites.Client())
	oldHosts, oldClient, oldImg := fileops.AddonHosts, fileops.AddonClient, addons.ImageHosts
	fileops.AddonHosts = []string{"127.0.0.1"}
	fileops.AddonClient = sites.Client()
	addons.ImageHosts = []string{"127.0.0.1"}
	t.Cleanup(func() { fileops.AddonHosts, fileops.AddonClient, addons.ImageHosts = oldHosts, oldClient, oldImg })
	return fp, sites
}

// installAnswer holds the fields of every addon answer the tests read.
type installAnswer struct {
	File          string                       `json:"file"`
	Replaced      string                       `json:"replaced"`
	RestartNeeded bool                         `json:"restart_needed"`
	Deps          []addons.Resolved            `json:"deps"`
	Detail        string                       `json:"detail"`
	Items         []installedAddon             `json:"items"`
	Hits          []addons.Hit                 `json:"hits"`
	Versions      []addons.Version             `json:"versions"`
	Platform      addons.Platform              `json:"platform"`
	CanWrite      bool                         `json:"can_write"`
	Body          []addons.Block               `json:"body"`
	Categories    map[string][]addons.Category `json:"categories"`
	LookupError   string                       `json:"lookup_error"`
}

func TestAddonsInstallFlow(t *testing.T) {
	fp, _ := newAddonPanel(t)
	base := "/api/v1/servers/" + fp.id + "/addons"
	plugins := filepath.Join(fp.dir, "plugins")

	var a installAnswer
	if c := fp.viewer.do("GET", base, nil, &a); c != 200 || !a.Platform.Supported || a.Platform.Dir != "plugins" || a.CanWrite || len(a.Categories["hangar"]) == 0 {
		t.Fatalf("info: %d %+v", c, a)
	}
	// viewers browse
	if c := fp.viewer.do("GET", base+"/search?source=modrinth&q=chunky", nil, &a); c != 200 || len(a.Hits) == 0 || a.Hits[0].Title == "" {
		t.Fatalf("search: %d %+v", c, a.Hits)
	}
	for _, h := range a.Hits {
		if h.Icon != "" && !strings.HasPrefix(h.Icon, addons.ImagePath) {
			t.Fatalf("icon not proxied: %s", h.Icon)
		}
	}
	if c := fp.viewer.do("GET", base+"/project?source=modrinth&id=fALzjamp", nil, &a); c != 200 || len(a.Body) == 0 {
		t.Fatalf("project: %d", c)
	}
	if c := fp.viewer.do("GET", base+"/versions?source=modrinth&id=fALzjamp", nil, &a); c != 200 || len(a.Versions) == 0 {
		t.Fatalf("versions: %d", c)
	}
	// ... but do not install
	if c := fp.viewer.do("POST", base+"/install", map[string]string{"source": "modrinth", "project": "fALzjamp", "version": "P3y2MXnd"}, nil); c != 403 {
		t.Fatalf("viewer install: %d", c)
	}

	// ChunkyBorder needs Chunky
	a = installAnswer{}
	if c := fp.admin.do("POST", base+"/install", map[string]string{"source": "modrinth", "project": "s86X568j", "version": "asaBBItO"}, &a); c != 200 {
		t.Fatalf("install: %d %s", c, a.Detail)
	}
	if len(a.Deps) != 1 || a.Deps[0].ProjectID != "fALzjamp" || a.Deps[0].Title != "Chunky" || a.Deps[0].VersionID == "" {
		t.Fatalf("deps: %+v", a.Deps)
	}
	got, err := os.ReadFile(filepath.Join(plugins, a.File))
	if err != nil || !bytes.Equal(got, jarFor("asaBBItO")) {
		t.Fatalf("installed jar %s: %v", a.File, err)
	}

	// Chunky 1.4.40; the installed list knows both and offers an update for Chunky
	a = installAnswer{}
	if c := fp.admin.do("POST", base+"/install", map[string]string{"source": "modrinth", "project": "fALzjamp", "version": "P3y2MXnd"}, &a); c != 200 || a.File != "Chunky-Bukkit-1.4.40.jar" {
		t.Fatalf("install chunky: %d %+v", c, a)
	}
	_, _, s512 := hexSums(jarFor("P3y2MXnd"))
	if _, _, got := hexSums(mustRead(t, filepath.Join(plugins, a.File))); got != s512 {
		t.Fatal("hash of the installed jar")
	}
	a = installAnswer{}
	if c := fp.viewer.do("GET", base+"/installed", nil, &a); c != 200 || len(a.Items) != 2 {
		t.Fatalf("installed: %d %+v", c, a)
	}
	var chunky installedAddon
	for _, it := range a.Items {
		if it.ProjectID == "fALzjamp" {
			chunky = it
		}
		if it.Source != "modrinth" || it.Title == "" || !it.Tracked {
			t.Errorf("not identified: %+v", it)
		}
	}
	if chunky.Version != "1.4.40" || chunky.Update == nil || chunky.Update.Version == "1.4.40" {
		t.Fatalf("chunky: %+v", chunky)
	}

	// update: the new version replaces the old jar
	a = installAnswer{}
	if c := fp.admin.do("POST", base+"/install", map[string]string{"source": "modrinth", "project": "fALzjamp", "version": chunky.Update.VersionID, "replace": chunky.File}, &a); c != 200 || a.Replaced != chunky.File {
		t.Fatalf("update: %d %+v", c, a)
	}
	if _, err := os.Stat(filepath.Join(plugins, chunky.File)); !os.IsNotExist(err) {
		t.Fatal("the old jar is still there")
	}

	// disable, enable, remove
	a = installAnswer{}
	if c := fp.admin.do("POST", base+"/toggle", map[string]any{"file": "Chunky-Bukkit-1.4.40.jar", "enabled": false}, &a); c != 404 {
		t.Fatalf("toggle of a removed jar: %d", c)
	}
	var tg struct{ File string }
	newFile := mustOnlyChunky(t, plugins)
	if c := fp.admin.do("POST", base+"/toggle", map[string]any{"file": newFile, "enabled": false}, &tg); c != 200 || tg.File != newFile+".disabled" {
		t.Fatalf("disable: %d %+v", c, tg)
	}
	if c := fp.admin.do("POST", base+"/remove", map[string]any{"file": "../server.properties"}, nil); c != 400 {
		t.Fatalf("remove outside: %d", c)
	}
	if c := fp.admin.do("POST", base+"/remove", map[string]any{"file": "Essentials"}, nil); c != 400 {
		t.Fatalf("remove a folder: %d", c)
	}
	if c := fp.admin.do("POST", base+"/remove", map[string]any{"file": tg.File}, nil); c != 200 {
		t.Fatalf("remove: %d", c)
	}
	if _, err := os.Stat(filepath.Join(fp.dir, "server.properties")); err != nil {
		t.Fatal("server.properties is gone")
	}
	if _, err := os.Stat(filepath.Join(plugins, "Essentials", "config.yml")); err != nil {
		t.Fatal("an unrelated plugin folder was touched")
	}

	// audit
	for _, action := range []string{"addon.install", "addon.update", "addon.disable", "addon.remove"} {
		if !fp.audited(t, action) {
			t.Errorf("no %s in the audit log", action)
		}
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustOnlyChunky(t *testing.T, dir string) string {
	t.Helper()
	list, _ := os.ReadDir(dir)
	for _, e := range list {
		if strings.HasPrefix(e.Name(), "Chunky-") {
			return e.Name()
		}
	}
	t.Fatal("no Chunky jar")
	return ""
}

func (fp *filesPanel) audited(t *testing.T, action string) bool {
	t.Helper()
	list, err := fp.st.AuditActions(context.Background(), fp.id)
	if err != nil {
		t.Fatal(err)
	}
	return slices.Contains(list, action)
}

func TestAddonsChecksumMismatch(t *testing.T) {
	fp, sites := newAddonPanel(t)
	sites.corrupt["P3y2MXnd"] = true
	base := "/api/v1/servers/" + fp.id + "/addons"
	var a installAnswer
	if c := fp.admin.do("POST", base+"/install", map[string]string{"source": "modrinth", "project": "fALzjamp", "version": "P3y2MXnd"}, &a); c != 422 || !strings.Contains(a.Detail, "checksum") {
		t.Fatalf("tampered download: %d %q", c, a.Detail)
	}
	if _, err := os.Stat(filepath.Join(fp.dir, "plugins", "Chunky-Bukkit-1.4.40.jar")); !os.IsNotExist(err) {
		t.Fatal("a tampered jar was installed")
	}
	// a version of another project is refused
	if c := fp.admin.do("POST", base+"/install", map[string]string{"source": "modrinth", "project": "s86X568j", "version": "P3y2MXnd"}, nil); c != 404 {
		t.Fatalf("version of another project: %d", c)
	}
}

func TestAddonsHangar(t *testing.T) {
	fp, _ := newAddonPanel(t)
	base := "/api/v1/servers/" + fp.id + "/addons"
	var a installAnswer
	if c := fp.viewer.do("GET", base+"/search?source=hangar", nil, &a); c != 200 || len(a.Hits) == 0 || a.Hits[0].Source != "hangar" {
		t.Fatalf("hangar search: %d", c)
	}
	if c := fp.viewer.do("GET", base+"/project?source=hangar&id=ViaBackwards", nil, &a); c != 200 || len(a.Body) == 0 {
		t.Fatalf("hangar project: %d", c)
	}
	a = installAnswer{}
	if c := fp.admin.do("POST", base+"/install", map[string]string{"source": "hangar", "project": "ViaBackwards", "version": "5.12.3"}, &a); c != 200 {
		t.Fatalf("hangar install: %d %s", c, a.Detail)
	}
	_, s256, _ := hexSums(jarFor("hangar:ViaBackwards:5.12.3"))
	if _, got, _ := hexSums(mustRead(t, filepath.Join(fp.dir, "plugins", a.File))); got != s256 {
		t.Fatal("hangar jar hash")
	}
	if len(a.Deps) != 1 || a.Deps[0].Title != "ViaVersion" || a.Deps[0].ProjectID != "ViaVersion" {
		t.Fatalf("hangar deps: %+v", a.Deps)
	}
	// identified from the install record (Hangar has no hash lookup)
	a = installAnswer{}
	if c := fp.viewer.do("GET", base+"/installed", nil, &a); c != 200 || len(a.Items) != 1 || a.Items[0].Source != "hangar" || a.Items[0].Title != "ViaBackwards" || a.Items[0].Version != "5.12.3" {
		t.Fatalf("hangar installed: %d %+v", c, a.Items)
	}
}

func TestAddonsRoles(t *testing.T) {
	fp, _ := newAddonPanel(t)
	if c := fp.admin.do("POST", "/api/v1/users", map[string]string{
		"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create operator: %d", c)
	}
	op := newClientLike(fp.admin)
	if c := op.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil); c != 200 {
		t.Fatalf("operator login: %d", c)
	}
	base := "/api/v1/servers/" + fp.id + "/addons"
	install := map[string]string{"source": "modrinth", "project": "fALzjamp", "version": "P3y2MXnd"}
	// native server: installing a jar is running code as the panel's user
	var a installAnswer
	if c := op.do("GET", base, nil, &a); c != 200 || a.CanWrite {
		t.Fatalf("native info: %d %+v", c, a.CanWrite)
	}
	if c := op.do("POST", base+"/install", install, nil); c != 403 {
		t.Fatalf("operator install on native: %d", c)
	}
	if err := fp.st.UpdateServerRuntime(context.Background(), fp.id, "docker", 0, "", false); err != nil {
		t.Fatal(err)
	}
	if c := op.do("POST", base+"/install", install, nil); c != 200 {
		t.Fatalf("operator install on docker: %d", c)
	}
	if c := fp.viewer.do("POST", base+"/remove", map[string]string{"file": "Chunky-Bukkit-1.4.40.jar"}, nil); c != 403 {
		t.Fatalf("viewer remove: %d", c)
	}
	if c := op.do("POST", base+"/remove", map[string]string{"file": "Chunky-Bukkit-1.4.40.jar"}, nil); c != 200 {
		t.Fatalf("operator remove on docker: %d", c)
	}
}

func TestAddonsUnsupported(t *testing.T) {
	fp, _ := newAddonPanel(t)
	ctx := context.Background()
	own, _ := fp.st.Server(ctx, fp.id)
	mk := func(software string, port int) string {
		v := &store.Server{NodeID: own.NodeID, Name: software, Runtime: "native", Software: software, Kind: "server",
			MCVersion: "1.21.10", MemoryMB: 1024, Port: port, InstallState: store.InstallInstalled}
		if err := fp.st.CreateServer(ctx, v, ""); err != nil {
			t.Fatal(err)
		}
		return "/api/v1/servers/" + v.ID + "/addons"
	}
	vanilla, fabric := mk("vanilla", 30002), mk("fabric", 30003)
	var a installAnswer
	if c := fp.viewer.do("GET", vanilla, nil, &a); c != 200 || a.Platform.Supported || !strings.Contains(a.Platform.Reason, "Vanilla") {
		t.Fatalf("vanilla info: %d %+v", c, a.Platform)
	}
	if c := fp.viewer.do("GET", vanilla+"/search?source=modrinth", nil, &a); c != 409 || !strings.Contains(a.Detail, "Vanilla") {
		t.Fatalf("vanilla search: %d %q", c, a.Detail)
	}
	if c := fp.admin.do("POST", vanilla+"/install", map[string]string{"source": "modrinth", "project": "fALzjamp", "version": "P3y2MXnd"}, nil); c != 409 {
		t.Fatalf("vanilla install: %d", c)
	}
	a = installAnswer{}
	if c := fp.viewer.do("GET", fabric, nil, &a); c != 200 || a.Platform.Dir != "mods" || a.Platform.Label != "Mods" {
		t.Fatalf("fabric info: %d %+v", c, a.Platform)
	}
	// Hangar has no mods; a plugin version does not fit a Fabric server
	if c := fp.viewer.do("GET", fabric+"/search?source=hangar", nil, nil); c != 400 {
		t.Fatalf("hangar on fabric: %d", c)
	}
	if c := fp.admin.do("POST", fabric+"/install", map[string]string{"source": "modrinth", "project": "fALzjamp", "version": "P3y2MXnd"}, &a); c != 422 {
		t.Fatalf("paper plugin on fabric: %d %q", c, a.Detail)
	}
}

func TestAddonImageProxy(t *testing.T) {
	fp, sites := newAddonPanel(t)
	get := func(raw string) *http.Response {
		return fp.viewer.raw("GET", addons.ImagePath+"?url="+url.QueryEscape(raw), "", nil)
	}
	res := get(sites.URL + "/img/icon.png")
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "image/png" || !strings.Contains(res.Header.Get("Cache-Control"), "max-age") || len(body) == 0 {
		t.Fatalf("png: %d %v", res.StatusCode, res.Header)
	}
	if !strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Error("no sandbox CSP on proxied images")
	}
	for _, bad := range []string{sites.URL + "/img/x.svg", "https://example.com/x.png", strings.Replace(sites.URL, "https", "http", 1) + "/img/a.png", "file:///etc/passwd"} {
		res := get(bad)
		res.Body.Close()
		if res.StatusCode == 200 {
			t.Errorf("served %s", bad)
		}
	}
	// signed-in users only
	anon := newClientLike(fp.admin)
	res = anon.raw("GET", addons.ImagePath+"?url="+url.QueryEscape(sites.URL+"/img/icon.png"), "", nil)
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Errorf("anonymous image: %d", res.StatusCode)
	}
}

// Updates are offered from the installed version's channel or a more stable
// one: a release gets the newest release even when a beta is newer, unless
// pre-releases are asked for.
func TestAddonsUpdateChannel(t *testing.T) {
	fp, sites := newAddonPanel(t)
	sites.beta = true
	base := "/api/v1/servers/" + fp.id + "/addons"
	var a installAnswer
	if c := fp.admin.do("POST", base+"/install", map[string]string{"source": "modrinth", "project": "fALzjamp", "version": "P3y2MXnd"}, &a); c != 200 {
		t.Fatalf("install chunky 1.4.40: %d %+v", c, a)
	}
	update := func(q string) *addonUpdate {
		var a installAnswer
		if c := fp.viewer.do("GET", base+"/installed"+q, nil, &a); c != 200 || len(a.Items) != 1 {
			t.Fatalf("installed: %d %+v", c, a)
		}
		return a.Items[0].Update
	}
	if u := update(""); u == nil || u.Version != "1.5.66" {
		t.Fatalf("release channel: %+v", u)
	}
	if u := update("?prerelease=1"); u == nil || u.VersionID != "BETA0001" {
		t.Fatalf("with pre-releases: %+v", u)
	}
}
