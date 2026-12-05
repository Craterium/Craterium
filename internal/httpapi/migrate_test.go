package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/addons"
	"github.com/Craterium/Craterium/internal/backup"
	"github.com/Craterium/Craterium/internal/migrate"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
	"github.com/Craterium/Craterium/pkg/protocol"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// ---- a fake Craterium API ----

// fakeCraterium serves the software list, builds and Java versions; every
// build's jar is served by itself with the right checksum.
type fakeCraterium struct {
	*httptest.Server
	java map[string]int // Minecraft version → Java major (default 21)
}

func jarBytes(name string) []byte { return []byte("server jar " + name) }

func newFakeCraterium(t *testing.T) *fakeCraterium {
	f := &fakeCraterium{java: map[string]int{"26.1": 25}}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/v1/software":
			list := []map[string]any{}
			for _, s := range [][3]string{{"paper", "Paper", "server"}, {"purpur", "Purpur", "server"}, {"folia", "Folia", "server"},
				{"vanilla", "Vanilla", "server"}, {"fabric", "Fabric", "loader"}, {"velocity", "Velocity", "proxy"}} {
				list = append(list, map[string]any{"id": s[0], "name": s[1], "category": s[2], "downloads_available": true})
			}
			writeAny(w, map[string]any{"items": list})
		case strings.HasPrefix(p, "/v1/java/"):
			j := f.java[strings.TrimPrefix(p, "/v1/java/")]
			if j == 0 {
				j = 21
			}
			writeAny(w, map[string]any{"java_major": j})
		case strings.HasPrefix(p, "/v1/software/") && strings.Contains(p, "/builds/"):
			// /v1/software/{sw}/versions/{v}/builds/{b}
			parts := strings.Split(p, "/")
			sw, v, b := parts[3], parts[5], parts[7]
			if v == "latest" {
				v = "26.1"
			}
			if b == "latest" {
				b = "7"
			}
			if v == "9.9" {
				http.NotFound(w, r)
				return
			}
			name := sw + "-" + v + "-" + b + ".jar"
			sum := sha256.Sum256(jarBytes(name))
			writeAny(w, map[string]any{
				"software": sw, "version": v, "id": b, "java_minimum": 17, "default_artifact": "server",
				"install": map[string]any{"required": false},
				"artifacts": []map[string]any{{"name": "server", "file_name": name, "size": len(jarBytes(name)),
					"checksums": map[string]string{"sha256": hex.EncodeToString(sum[:])}, "download_url": "/dl/" + name}},
			})
		case strings.HasPrefix(p, "/dl/"):
			w.Write(jarBytes(strings.TrimPrefix(p, "/dl/")))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// ---- a fake Modrinth and Hangar ----

type fakeVersion struct {
	project, id, number, channel string
	games, loaders               []string
	published                    string
}

// fakeAddonSites knows a few projects; every version's jar is jarFor(id).
type fakeAddonSites struct {
	*httptest.Server
	mu       sync.Mutex
	versions []fakeVersion
	calls    map[string]int // path → requests
}

func (f *fakeAddonSites) mversion(v fakeVersion) map[string]any {
	s1, _, s512 := hexSums(jarFor(v.id))
	return map[string]any{
		"id": v.id, "project_id": v.project, "name": v.number, "version_number": v.number, "version_type": v.channel,
		"date_published": v.published, "game_versions": v.games, "loaders": v.loaders,
		"files": []map[string]any{{"url": f.URL + "/cdn/" + v.id + "/" + v.project + "-" + v.number + ".jar", "filename": v.project + "-" + v.number + ".jar",
			"primary": true, "size": len(jarFor(v.id)), "hashes": map[string]string{"sha1": s1, "sha512": s512}}},
		"dependencies": []any{},
	}
}

func (f *fakeAddonSites) byHash(h string) *fakeVersion {
	for i, v := range f.versions {
		if _, _, s := hexSums(jarFor(v.id)); s == h {
			return &f.versions[i]
		}
	}
	return nil
}

func overlap(a, b []string) bool {
	return slices.ContainsFunc(a, func(x string) bool { return slices.Contains(b, x) })
}

func newFakeAddonSites(t *testing.T) *fakeAddonSites {
	f := &fakeAddonSites{calls: map[string]int{}, versions: []fakeVersion{
		// newest first per project, like Modrinth
		{"projA", "A2", "2.0", "release", []string{"26.1"}, []string{"paper"}, "2026-10-01T00:00:00Z"},
		{"projA", "A1", "1.0", "release", []string{"1.21.10"}, []string{"paper"}, "2026-01-01T00:00:00Z"},
		{"projB", "B1", "1.0", "release", []string{"1.21.10"}, []string{"paper"}, "2026-01-01T00:00:00Z"},
		{"projE", "E1", "3.0", "release", []string{"1.21.10", "26.1"}, []string{"paper", "folia"}, "2026-01-01T00:00:00Z"},
		// a beta for 26.1 is newer than projF's release for it
		{"projF", "F3", "3.0-beta", "beta", []string{"26.1"}, []string{"paper"}, "2026-11-01T00:00:00Z"},
		{"projF", "F2", "2.0", "release", []string{"26.1"}, []string{"paper"}, "2026-10-01T00:00:00Z"},
		{"projF", "F1", "1.0", "release", []string{"1.21.10"}, []string{"paper"}, "2026-01-01T00:00:00Z"},
	}}
	f.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		f.mu.Lock()
		f.calls[p]++
		f.mu.Unlock()
		switch {
		case strings.HasPrefix(p, "/cdn/"):
			w.Write(jarFor(strings.Split(p, "/")[2]))
		case p == "/modrinth/version_files" || p == "/modrinth/version_files/update":
			var in struct {
				Hashes       []string `json:"hashes"`
				Loaders      []string `json:"loaders"`
				GameVersions []string `json:"game_versions"`
			}
			json.NewDecoder(r.Body).Decode(&in)
			out := map[string]any{}
			for _, h := range in.Hashes {
				cur := f.byHash(h)
				if cur == nil {
					continue
				}
				if p == "/modrinth/version_files" {
					out[h] = f.mversion(*cur)
					continue
				}
				for _, v := range f.versions { // newest first
					if v.project == cur.project && overlap(v.loaders, in.Loaders) && (len(in.GameVersions) == 0 || overlap(v.games, in.GameVersions)) {
						out[h] = f.mversion(v)
						break
					}
				}
			}
			writeAny(w, out)
		case strings.HasPrefix(p, "/modrinth/project/") && strings.HasSuffix(p, "/version"):
			id := strings.Split(p, "/")[3]
			var loaders, games []string
			json.Unmarshal([]byte(r.URL.Query().Get("loaders")), &loaders)
			json.Unmarshal([]byte(r.URL.Query().Get("game_versions")), &games)
			out := []any{}
			for _, v := range f.versions {
				if v.project == id && overlap(v.loaders, loaders) && (len(games) == 0 || overlap(v.games, games)) {
					out = append(out, f.mversion(v))
				}
			}
			writeAny(w, out)
		case strings.HasPrefix(p, "/modrinth/version/"):
			id := strings.TrimPrefix(p, "/modrinth/version/")
			for _, v := range f.versions {
				if v.id == id {
					writeAny(w, f.mversion(v))
					return
				}
			}
			http.NotFound(w, r)
		case p == "/modrinth/projects":
			var ids []string
			json.Unmarshal([]byte(r.URL.Query().Get("ids")), &ids)
			out := []any{}
			for _, id := range ids {
				out = append(out, map[string]any{"id": id, "slug": strings.ToLower(id), "title": "Project " + id, "project_type": "plugin"})
			}
			writeAny(w, out)
		case p == "/hangar/projects/ViaThing":
			writeAny(w, map[string]any{"id": 9, "name": "ViaThing", "namespace": map[string]string{"owner": "via", "slug": "ViaThing"}})
		case strings.HasPrefix(p, "/hangar/projects/ViaThing/versions"):
			key := "hangar:ViaThing:5.1"
			_, s256, _ := hexSums(jarFor(key))
			v := map[string]any{"id": 51, "name": "5.1", "createdAt": "2026-10-01T00:00:00Z", "channel": map[string]string{"name": "Release"},
				"downloads": map[string]any{"PAPER": map[string]any{
					"fileInfo":    map[string]any{"name": "ViaThing-5.1.jar", "sizeBytes": len(jarFor(key)), "sha256Hash": s256},
					"downloadUrl": f.URL + "/cdn/" + url.PathEscape(key) + "/ViaThing-5.1.jar"}},
				"platformDependencies": map[string][]string{"PAPER": {"26.1"}}}
			if strings.HasSuffix(p, "/5.1") {
				writeAny(w, v)
				return
			}
			if pv := r.URL.Query().Get("platformVersion"); pv != "" && pv != "26.1" {
				writeAny(w, map[string]any{"result": []any{}})
				return
			}
			writeAny(w, map[string]any{"result": []any{v}})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.Close)
	return f
}

// migratePanel is a files panel (Paper 1.21.10 on a local node with Java
// 21 and 25) wired to the fake Craterium API and plugin sites, with plugins:
// A (has a 26.1 version), B (none), C (unknown), E (supports 26.1 already),
// F (a release and a newer beta for 26.1) and ViaThing (installed from Hangar).
func newMigratePanel(t *testing.T) (*filesPanel, *fakeAddonSites) {
	t.Helper()
	fp := newFilesPanel(t, protocol.JavaRuntime{Path: "/bin/true", Major: 21}, protocol.JavaRuntime{Path: "/bin/true", Major: 25})
	fp.srv.mig.poll = 10 * time.Millisecond
	ctx := context.Background()
	api := newFakeCraterium(t)
	if err := fp.st.SetSettings(ctx, map[string]string{store.SettingCrateriumAPI: api.URL}); err != nil {
		t.Fatal(err)
	}
	if err := fp.st.SetInstallResult(ctx, fp.id, store.InstallInstalled, "", "1.21.10", "1", 21, `{"jar":"paper-1.21.10-1.jar"}`); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(fp.dir, "paper-1.21.10-1.jar"), jarBytes("paper-1.21.10-1.jar"), 0o644)
	sites := newFakeAddonSites(t)
	fp.srv.addons.ModrinthURL = sites.URL + "/modrinth"
	fp.srv.addons.HangarURL = sites.URL + "/hangar"
	fp.srv.addons.SetHTTPClient(sites.Client())
	oldHosts, oldClient := fileops.AddonHosts, fileops.AddonClient
	fileops.AddonHosts = []string{"127.0.0.1"}
	fileops.AddonClient = sites.Client()
	t.Cleanup(func() { fileops.AddonHosts, fileops.AddonClient = oldHosts, oldClient })

	plugins := filepath.Join(fp.dir, "plugins")
	for file, key := range map[string]string{"A.jar": "A1", "B.jar": "B1", "C.jar": "not on any site", "E.jar": "E1", "F.jar": "F1", "ViaThing.jar": "hangar:ViaThing:5.0"} {
		os.WriteFile(filepath.Join(plugins, file), jarFor(key), 0o644)
	}
	_, s256, s512 := hexSums(jarFor("hangar:ViaThing:5.0"))
	if err := fp.st.PutAddonInstall(ctx, &store.AddonInstall{ServerID: fp.id, Dir: "plugins", File: "ViaThing.jar", Source: addons.Hangar,
		ProjectID: "ViaThing", VersionID: "5.0", VersionName: "5.0", SHA512: s512, SHA256: s256}); err != nil {
		t.Fatal(err)
	}
	return fp, sites
}

func (p migratePlan) item(file string) addonCheck {
	for _, it := range p.Addons.Items {
		if it.File == file {
			return it
		}
	}
	return addonCheck{}
}

func (p migratePlan) has(code string) bool {
	return slices.ContainsFunc(p.Consequences, func(c migrate.Consequence) bool { return c.Code == code })
}

func TestMigratePlanPlugins(t *testing.T) {
	fp, sites := newMigratePanel(t)
	base := "/api/v1/servers/" + fp.id + "/migrate"

	// admins only, like reinstall
	if c := fp.viewer.do("GET", base+"/plan?software=paper&version=26.1", nil, nil); c != 403 {
		t.Fatalf("viewer plan: %d", c)
	}
	var p migratePlan
	if c := fp.admin.do("GET", base+"/plan?software=paper&version=26.1", nil, &p); c != 200 {
		t.Fatalf("plan: %d", c)
	}
	if p.To.Version != "26.1" || p.To.Build != "7" || p.Direction != "upgrade" || p.Downgrade || len(p.Blockers) != 0 {
		t.Fatalf("plan: %+v", p)
	}
	if !p.Java.Changes || p.Java.From != 21 || p.Java.To != 25 || p.Java.Problem != "" {
		t.Fatalf("java: %+v", p.Java)
	}
	if p.Addons == nil || !p.Addons.Checked || p.Addons.LookupError != "" {
		t.Fatalf("addons: %+v", p.Addons)
	}
	for file, want := range map[string][2]string{
		"A.jar":        {addonAvailable, "2.0"},
		"B.jar":        {addonNotAvailable, ""},
		"C.jar":        {addonUnknown, ""},
		"E.jar":        {addonCurrent, ""},
		"F.jar":        {addonAvailable, "2.0"}, // the release, not the newer beta
		"ViaThing.jar": {addonAvailable, "5.1"},
	} {
		it := p.item(file)
		if it.Status != want[0] || it.TargetVersion != want[1] {
			t.Errorf("%s: %+v, want %v", file, it, want)
		}
	}
	if it := p.item("A.jar"); it.Title != "Project projA" || it.Version != "1.0" || it.Source != "modrinth" {
		t.Errorf("A: %+v", it)
	}
	// one batch call each to identify the jars and to find their target versions
	if n, m := sites.calls["/modrinth/version_files"], sites.calls["/modrinth/version_files/update"]; n != 1 || m != 1 {
		t.Errorf("version_files calls: %d, update: %d", n, m)
	}

	// Folia: Hangar has no Folia platform; E supports Folia, A does not
	p = migratePlan{}
	if c := fp.admin.do("POST", base+"/plan", map[string]string{"software": "folia", "version": "26.1"}, &p); c != 200 {
		t.Fatalf("folia plan: %d", c)
	}
	if !p.Risky || !p.has("folia_plugins") {
		t.Fatalf("folia: %+v", p.Consequences)
	}
	if p.item("E.jar").Status != addonCurrent || p.item("A.jar").Status != addonNotAvailable || p.item("ViaThing.jar").Status != addonUnknown {
		t.Fatalf("folia items: %+v", p.Addons.Items)
	}

	// vanilla does not load plugins: they are listed, not looked up
	p = migratePlan{}
	if c := fp.admin.do("GET", base+"/plan?software=vanilla&version=1.21.10", nil, &p); c != 200 {
		t.Fatalf("vanilla plan: %d", c)
	}
	if p.Addons.Checked || p.item("A.jar").Status != addonNotLoaded || !p.has("plugins_dropped") || !p.has("nether_end_layout") {
		t.Fatalf("vanilla: %+v %+v", p.Consequences, p.Addons)
	}

	// a downgrade is flagged
	p = migratePlan{}
	fp.admin.do("GET", base+"/plan?software=paper&version=1.21.4", nil, &p)
	if !p.Downgrade || p.Direction != "downgrade" || !p.has("downgrade") {
		t.Fatalf("downgrade: %+v", p)
	}

	// bad input
	for q, want := range map[string]int{"software=nope&version=1": 422, "software=paper&version=9.9": 422, "software=velocity&version=3.4.0": 200, "software=../x": 422} {
		p = migratePlan{}
		if c := fp.admin.do("GET", base+"/plan?"+q, nil, &p); c != want {
			t.Errorf("%s: %d, want %d", q, c, want)
		}
		if q == "software=velocity&version=3.4.0" && len(p.Blockers) == 0 {
			t.Error("server to proxy is not blocked")
		}
	}
}

func waitMigration(t *testing.T, fp *filesPanel) (out struct {
	Migration *store.ServerMigration `json:"migration"`
	Report    migrationReport        `json:"report"`
	Running   bool                   `json:"running"`
}) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		out.Migration, out.Running = nil, false
		if c := fp.admin.do("GET", "/api/v1/servers/"+fp.id+"/migrate", nil, &out); c != 200 {
			t.Fatalf("status: %d", c)
		}
		if out.Migration != nil && !out.Running {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatalf("the migration did not finish: %+v", out)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestMigrateApply(t *testing.T) {
	fp, _ := newMigratePanel(t)
	ctx := context.Background()
	base := "/api/v1/servers/" + fp.id + "/migrate"
	plugins := filepath.Join(fp.dir, "plugins")

	// the EULA and, for risky changes, the confirmations are required
	if c := fp.admin.do("POST", base, map[string]any{"software": "paper", "version": "26.1"}, nil); c != 422 {
		t.Fatalf("without EULA: %d", c)
	}
	if c := fp.admin.do("POST", base, map[string]any{"software": "folia", "version": "26.1", "accept_eula": true}, nil); c != 422 {
		t.Fatalf("folia without confirm_risks: %d", c)
	}
	if c := fp.viewer.do("POST", base, map[string]any{"software": "paper", "version": "26.1", "accept_eula": true}, nil); c != 403 {
		t.Fatalf("viewer: %d", c)
	}
	// refused while another task holds the server
	unlock, err := fp.srv.bk.TryLock(fp.id, backup.Operation{Kind: "backup"})
	if err != nil {
		t.Fatal(err)
	}
	if c := fp.admin.do("POST", base, map[string]any{"software": "paper", "version": "26.1", "accept_eula": true}, nil); c != 409 {
		t.Fatalf("while a backup runs: %d", c)
	}
	unlock()

	if c := fp.admin.do("POST", base, map[string]any{"software": "paper", "version": "26.1", "accept_eula": true, "update_plugins": true}, nil); c != 202 {
		t.Fatalf("apply: %d", c)
	}
	res := waitMigration(t, fp)
	if res.Migration.Status != store.MigrationDone || res.Migration.BackupID == "" || res.Migration.Error != "" {
		t.Fatalf("migration: %+v %+v", res.Migration, res.Report)
	}
	v, _ := fp.st.Server(ctx, fp.id)
	if v.Software != "paper" || v.MCVersion != "26.1" || v.Build != "7" || v.JavaMajor != 25 || v.InstallState != store.InstallInstalled ||
		!strings.Contains(v.Launch, "paper-26.1-7.jar") {
		t.Fatalf("server: %+v", v)
	}
	if got, err := os.ReadFile(filepath.Join(fp.dir, "paper-26.1-7.jar")); err != nil || string(got) != string(jarBytes("paper-26.1-7.jar")) {
		t.Fatalf("new jar: %v", err)
	}
	// plugins: A, F and ViaThing were replaced by their 26.1 versions
	updated := map[string]string{}
	for _, r := range res.Report.Plugins {
		updated[r.File] = r.Status
	}
	if updated["A.jar"] != "updated" || updated["F.jar"] != "updated" || updated["ViaThing.jar"] != "updated" || updated["B.jar"] != "kept" || updated["E.jar"] != "kept" {
		t.Fatalf("plugins: %+v", res.Report.Plugins)
	}
	for _, gone := range []string{"A.jar", "F.jar", "ViaThing.jar"} {
		if _, err := os.Stat(filepath.Join(plugins, gone)); !os.IsNotExist(err) {
			t.Errorf("%s is still there", gone)
		}
	}
	if got := mustRead(t, filepath.Join(plugins, "projA-2.0.jar")); string(got) != string(jarFor("A2")) {
		t.Fatal("A 2.0")
	}
	if got := mustRead(t, filepath.Join(plugins, "ViaThing-5.1.jar")); string(got) != string(jarFor("hangar:ViaThing:5.1")) {
		t.Fatal("ViaThing 5.1")
	}
	// the backup came first and holds the old jar
	var list backupList
	fp.admin.do("GET", "/api/v1/servers/"+fp.id+"/backups", nil, &list)
	var bk *apiBackup
	for i := range list.Backups {
		if list.Backups[i].ID == res.Migration.BackupID {
			bk = &list.Backups[i]
		}
	}
	if bk == nil || bk.Status != store.BackupDone || bk.Kind != store.BackupSafety || !strings.Contains(bk.Note, "Paper 1.21.10 to Paper 26.1") {
		t.Fatalf("backup: %+v", bk)
	}
	for _, a := range []string{"server.migrate", "server.migrate.done", "addon.update"} {
		if !fp.audited(t, a) {
			t.Errorf("no %s in the audit log", a)
		}
	}
	// the same again is blocked: nothing to change
	var p migratePlan
	fp.admin.do("GET", base+"/plan?software=paper&version=26.1&build=7", nil, &p)
	if len(p.Blockers) == 0 {
		t.Fatal("same version not blocked")
	}

	// a downgrade needs its own confirmation
	body := map[string]any{"software": "paper", "version": "1.21.4", "accept_eula": true}
	if c := fp.admin.do("POST", base, body, nil); c != 422 {
		t.Fatalf("downgrade without confirm: %d", c)
	}

	// restoring the backup taken first puts the files and the record back
	if c := fp.admin.do("POST", "/api/v1/servers/"+fp.id+"/backups/"+res.Migration.BackupID+"/restore", nil, nil); c != 202 {
		t.Fatalf("restore: %d", c)
	}
	deadline := time.Now().Add(20 * time.Second)
	for fp.srv.bk.Current(fp.id) != nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	v, _ = fp.st.Server(ctx, fp.id)
	if v.Software != "paper" || v.MCVersion != "1.21.10" || v.Build != "1" || v.JavaMajor != 21 || !strings.Contains(v.Launch, "paper-1.21.10-1.jar") || v.InstallState != store.InstallInstalled {
		t.Fatalf("after the restore: %+v", v)
	}
	if _, err := os.Stat(filepath.Join(plugins, "A.jar")); err != nil {
		t.Fatal("A.jar did not come back")
	}
	if !fp.audited(t, "server.migrate.rollback") {
		t.Error("no rollback in the audit log")
	}
}

func TestMigrateInstallFailure(t *testing.T) {
	fp, _ := newMigratePanel(t)
	ctx := context.Background()
	base := "/api/v1/servers/" + fp.id + "/migrate"
	// purpur's jar is served with the wrong bytes: the checksum fails
	api := newFakeCraterium(t)
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/dl/purpur") {
			w.Write([]byte("tampered"))
			return
		}
		api.Config.Handler.ServeHTTP(w, r)
	}))
	t.Cleanup(broken.Close)
	fp.st.SetSettings(ctx, map[string]string{store.SettingCrateriumAPI: broken.URL})

	if c := fp.admin.do("POST", base, map[string]any{"software": "purpur", "version": "1.21.10", "accept_eula": true}, nil); c != 202 {
		t.Fatalf("apply: %d", c)
	}
	res := waitMigration(t, fp)
	if res.Migration.Status != store.MigrationFailed || res.Migration.BackupID == "" || !strings.Contains(res.Migration.Error, "restore the backup") {
		t.Fatalf("migration: %+v", res.Migration)
	}
	v, _ := fp.st.Server(ctx, fp.id)
	if v.Software != "paper" || v.MCVersion != "1.21.10" || v.InstallState != store.InstallFailed || !strings.Contains(v.InstallError, "Restore the backup") {
		t.Fatalf("server: %+v", v)
	}
	// the backup brings it back to installed
	if c := fp.admin.do("POST", "/api/v1/servers/"+fp.id+"/backups/"+res.Migration.BackupID+"/restore", nil, nil); c != 202 {
		t.Fatalf("restore: %d", c)
	}
	deadline := time.Now().Add(20 * time.Second)
	for fp.srv.bk.Current(fp.id) != nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if v, _ = fp.st.Server(ctx, fp.id); v.InstallState != store.InstallInstalled || v.Software != "paper" {
		t.Fatalf("after the restore: %+v", v)
	}
}

// ---- the order of the steps ----

type fakeSteps struct {
	calls                      []string
	stopErr, backupErr, insErr error
}

func (f *fakeSteps) stop(context.Context) error {
	f.calls = append(f.calls, "stop")
	return f.stopErr
}

func (f *fakeSteps) backup(context.Context) (*store.Backup, error) {
	f.calls = append(f.calls, "backup")
	if f.backupErr != nil {
		return nil, f.backupErr
	}
	return &store.Backup{ID: "b1", Note: "Before changing"}, nil
}

func (f *fakeSteps) install(context.Context) error {
	f.calls = append(f.calls, "install")
	return f.insErr
}

func (f *fakeSteps) plugins(context.Context) []pluginResult {
	f.calls = append(f.calls, "plugins")
	return []pluginResult{{File: "a.jar", Status: "updated"}, {File: "b.jar", Status: "failed"}}
}

func (f *fakeSteps) finish(_ context.Context, ok bool) {
	f.calls = append(f.calls, map[bool]string{true: "finish ok", false: "finish failed"}[ok])
}

func (f *fakeSteps) save(context.Context) { f.calls = append(f.calls, "save") }

func newJob() *migrationJob {
	return &migrationJob{rec: &store.ServerMigration{Status: store.MigrationRunning}, rep: migrationReport{Steps: []serverrt.InstallStep{
		{ID: "stop", Status: "pending"}, {ID: "backup", Status: "pending"}, {ID: "install", Status: "pending"}, {ID: "plugins", Status: "pending"},
	}}}
}

func TestRunMigrationOrder(t *testing.T) {
	ctx := context.Background()

	f := &fakeSteps{}
	j := newJob()
	runMigration(ctx, j, f, true)
	if want := []string{"stop", "backup", "save", "install", "plugins", "finish ok", "save"}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls %v, want %v", f.calls, want)
	}
	if j.rec.Status != store.MigrationDone || j.rec.BackupID != "b1" || len(j.rep.Warnings) != 1 || j.rep.Steps[3].Status != "failed" {
		t.Fatalf("job: %+v %+v", j.rec, j.rep)
	}

	// a failed backup stops everything: nothing is installed
	f = &fakeSteps{backupErr: errors.New("disk full")}
	j = newJob()
	runMigration(ctx, j, f, true)
	if want := []string{"stop", "backup", "finish failed", "save"}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls %v, want %v", f.calls, want)
	}
	if j.rec.Status != store.MigrationFailed || !strings.Contains(j.rec.Error, "nothing was changed") || j.rep.Steps[2].Status != "skipped" || j.rep.Steps[1].Status != "failed" {
		t.Fatalf("job: %+v %+v", j.rec, j.rep.Steps)
	}

	// an install failure points at the backup
	f = &fakeSteps{insErr: errors.New("checksum mismatch")}
	j = newJob()
	runMigration(ctx, j, f, false)
	if want := []string{"stop", "backup", "save", "install", "finish failed", "save"}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls %v, want %v", f.calls, want)
	}
	if !strings.Contains(j.rec.Error, `restore the backup "Before changing"`) || j.rec.BackupID != "b1" {
		t.Fatalf("job: %+v", j.rec)
	}

	// stopping fails: no backup, no install
	f = &fakeSteps{stopErr: errors.New("timeout")}
	runMigration(ctx, newJob(), f, false)
	if want := []string{"stop", "finish failed", "save"}; !slices.Equal(f.calls, want) {
		t.Fatalf("calls %v, want %v", f.calls, want)
	}
}
