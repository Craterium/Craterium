package httpapi

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/quota"
)

type apiWorlds struct {
	LevelName     string `json:"level_name"`
	ActiveMissing bool   `json:"active_missing"`
	Sizes         bool
	CanModify     bool `json:"can_modify"`
	CanDownload   bool `json:"can_download"`
	CanBackup     bool `json:"can_backup"`
	Stopped       bool
	Worlds        []struct {
		Name       string
		Size       int64
		Active     bool
		InUse      bool `json:"in_use"`
		Parent     string
		Companions []string
		Level      *struct{ Seed, Version string }
		Dimensions []struct {
			ID, Path string
			Shared   bool
		}
	}
}

func (a apiWorlds) names() string {
	var out []string
	for _, w := range a.Worlds {
		out = append(out, w.Name)
	}
	return strings.Join(out, " ")
}

func (p *testPanel) uploadWorld(id, query string, body []byte, out any) int {
	p.t.Helper()
	res := p.raw("POST", "/api/v1/servers/"+id+"/worlds/upload"+query, "application/octet-stream", bytes.NewReader(body))
	defer res.Body.Close()
	if out != nil {
		json.NewDecoder(res.Body).Decode(out)
	}
	return res.StatusCode
}

func TestWorldsAPI(t *testing.T) {
	fp := newFilesPanel(t)
	fp.grantViewer(t, "files.read")
	base := "/api/v1/servers/" + fp.id + "/worlds"
	level, err := os.ReadFile("../worlds/testdata/vanilla-1.21.10.level.dat")
	if err != nil {
		t.Fatal(err)
	}
	put := func(p string, b []byte) {
		full := filepath.Join(fp.dir, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	exists := func(p string) bool {
		_, err := os.Stat(filepath.Join(fp.dir, p))
		return err == nil
	}
	// a Paper server before 26.1: world, world_nether, world_the_end; plus a
	// Multiverse world and a world kept in the vanilla layout
	put("world/level.dat", level)
	put("world/region/r.0.0.mca", make([]byte, 1000))
	put("world/DIM1/region/r.0.0.mca", make([]byte, 10))
	put("world_nether/level.dat", level)
	put("world_nether/DIM-1/region/r.0.0.mca", make([]byte, 100))
	put("world_the_end/level.dat", level)
	put("world_the_end/DIM1/region/r.0.0.mca", make([]byte, 100))
	put("creative/level.dat", level)

	// an operator: no files.write on this native server, but worlds are not code
	if c := fp.admin.do("POST", "/api/v1/users", map[string]string{
		"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create operator: %d", c)
	}
	op := newClientLike(fp.admin)
	if c := op.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil); c != 200 {
		t.Fatalf("operator login: %d", c)
	}

	// ---- list ----
	var l apiWorlds
	if c := fp.viewer.do("GET", base, nil, &l); c != 200 {
		t.Fatalf("list: %d", c)
	}
	if l.LevelName != "world" || l.names() != "world world_nether world_the_end creative" || !l.Sizes || l.CanModify || !l.CanDownload || !l.Stopped {
		t.Fatalf("viewer list: %+v", l)
	}
	w := l.Worlds[0]
	if !w.Active || w.Size != int64(len(level))+1010 || w.Level == nil || w.Level.Seed != "-6680602083020619181" || w.Level.Version != "1.21.10" ||
		strings.Join(w.Companions, ",") != "world_nether,world_the_end" || len(w.Dimensions) != 2 || !w.Dimensions[0].Shared {
		t.Fatalf("world: %+v", w)
	}
	if l.Worlds[1].Parent != "world" || !l.Worlds[1].InUse {
		t.Fatalf("nether: %+v", l.Worlds[1])
	}
	if c := op.do("GET", base, nil, &l); c != 200 || !l.CanModify || !l.CanBackup {
		t.Fatalf("operator: %d %+v", c, l)
	}

	// ---- download ----
	res := fp.viewer.raw("GET", base+"/download?name=world&companions=1", "", nil)
	zb, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/zip" {
		t.Fatalf("download: %d", res.StatusCode)
	}
	zr, err := zip.NewReader(bytes.NewReader(zb), int64(len(zb)))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range zr.File {
		if !f.FileInfo().IsDir() {
			names = append(names, f.Name)
		}
	}
	if got := strings.Join(names, " "); !strings.Contains(got, "world/level.dat") || !strings.Contains(got, "world_the_end/DIM1/region/r.0.0.mca") {
		t.Fatalf("zip: %s", got)
	}
	if res := fp.viewer.raw("GET", base+"/download?name=plugins", "", nil); res.StatusCode != 404 {
		t.Fatalf("download of a folder that is not a world: %d", res.StatusCode)
	}

	// ---- set active ----
	if c := fp.viewer.do("POST", base+"/activate", map[string]string{"name": "creative"}, nil); c != 403 {
		t.Fatalf("viewer activate: %d", c)
	}
	if c := op.do("POST", base+"/activate", map[string]string{"name": "world_nether"}, nil); c != 422 {
		t.Fatalf("activate a companion: %d", c)
	}
	if c := op.do("POST", base+"/activate", map[string]string{"name": "nope"}, nil); c != 404 {
		t.Fatalf("activate a missing world: %d", c)
	}
	var act struct {
		LevelName string `json:"level_name"`
		NextStart bool   `json:"next_start"`
	}
	if c := op.do("POST", base+"/activate", map[string]string{"name": "creative"}, &act); c != 200 || act.LevelName != "creative" || act.NextStart {
		t.Fatalf("activate: %d %+v", c, act)
	}
	props, _ := os.ReadFile(filepath.Join(fp.dir, "server.properties"))
	if !strings.Contains(string(props), "level-name=creative\n") || !strings.Contains(string(props), "motd=A Minecraft Server\n") {
		t.Fatalf("server.properties: %s", props)
	}
	fp.admin.do("GET", base, nil, &l)
	if l.Worlds[0].Name != "creative" || !l.Worlds[0].Active || l.Worlds[1].InUse {
		t.Fatalf("after activate: %+v", l)
	}
	if c := op.do("POST", base+"/activate", map[string]string{"name": "world"}, nil); c != 200 {
		t.Fatalf("activate back: %d", c)
	}

	// ---- reset and delete guards ----
	reset := func(cl *testPanel, body map[string]any) (int, string) {
		var prob struct{ Detail string }
		c := cl.do("POST", base+"/reset", body, &prob)
		return c, prob.Detail
	}
	if c, _ := reset(op, map[string]any{"name": "world", "confirm": "World"}); c != 422 {
		t.Fatalf("wrong confirmation: %d", c)
	}
	serverStopped = func(nodes.Runtime, string) bool { return false }
	if c, d := reset(op, map[string]any{"name": "world_the_end", "confirm": "world_the_end"}); c != 409 || !strings.Contains(d, "Stop the server") {
		t.Fatalf("running: %d %s", c, d)
	}
	if c := op.do("POST", base+"/delete", map[string]any{"name": "creative", "confirm": "creative"}, nil); c != 409 {
		t.Fatalf("delete while running: %d", c)
	}
	serverStopped = isStopped
	t.Cleanup(func() { serverStopped = isStopped })
	if c := op.do("POST", base+"/delete", map[string]any{"name": "world", "confirm": "world"}, nil); c != 409 {
		t.Fatalf("delete the active world: %d", c)
	}
	if c := op.do("POST", base+"/delete", map[string]any{"name": "world_nether", "confirm": "world_nether"}, nil); c != 409 {
		t.Fatalf("delete the active world's nether: %d", c)
	}
	if c := fp.viewer.do("POST", base+"/delete", map[string]any{"name": "creative", "confirm": "creative"}, nil); c != 403 {
		t.Fatalf("viewer delete: %d", c)
	}
	if c, _ := reset(op, map[string]any{"name": "world", "confirm": "world", "dimension": "minecraft:overworld"}); c != 422 {
		t.Fatalf("reset the shared overworld: %d", c)
	}
	if c, _ := reset(op, map[string]any{"name": "creative", "confirm": "creative", "seed": "1"}); c != 422 {
		t.Fatalf("a seed for a world that is not active: %d", c)
	}
	if !exists("world") || !exists("creative") || !exists("world_nether") {
		t.Fatal("refusals changed files")
	}

	// ---- reset a dimension, delete with a backup, reset the whole world ----
	if c, d := reset(op, map[string]any{"name": "world", "confirm": "world", "dimension": "minecraft:the_end"}); c != 200 {
		t.Fatalf("reset the end: %d %s", c, d)
	}
	if exists("world/DIM1") || !exists("world/region/r.0.0.mca") || !exists("world/level.dat") {
		t.Fatal("reset the end: wrong files")
	}
	var del struct {
		Backup *struct{ ID, Kind, Note string }
	}
	if c := op.do("POST", base+"/delete", map[string]any{"name": "creative", "confirm": "creative", "backup": true}, &del); c != 200 || del.Backup == nil ||
		del.Backup.Kind != "safety" || del.Backup.Note != "Before deleting the world creative" {
		t.Fatalf("delete with backup: %d %+v", c, del.Backup)
	}
	if exists("creative") {
		t.Fatal("not deleted")
	}
	if c, d := reset(op, map[string]any{"name": "world", "confirm": "world", "companions": true, "seed": "-42"}); c != 200 {
		t.Fatalf("reset the world: %d %s", c, d)
	}
	if exists("world") || exists("world_nether") || exists("world_the_end") {
		t.Fatal("reset with companions left folders")
	}
	props, _ = os.ReadFile(filepath.Join(fp.dir, "server.properties"))
	if !strings.Contains(string(props), "level-seed=-42\n") || !strings.Contains(string(props), "level-name=world\n") {
		t.Fatalf("seed: %s", props)
	}
	fp.admin.do("GET", base, nil, &l)
	if !l.ActiveMissing || len(l.Worlds) != 0 {
		t.Fatalf("after reset: %+v", l)
	}
	audits, _ := fp.st.AuditFor(t.Context(), fp.id, 100)
	var acts []string
	for _, a := range audits {
		if strings.HasPrefix(a.Action, "world.") {
			acts = append(acts, a.Action)
		}
	}
	if got := strings.Join(acts, " "); got != "world.reset world.delete world.reset world.activate world.activate" {
		t.Fatalf("audit: %s", got)
	}

	// ---- upload ----
	worldZip := func(entries map[string][]byte) []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for n, b := range entries {
			f, _ := zw.Create(n)
			f.Write(b)
		}
		zw.Close()
		return buf.Bytes()
	}
	good := worldZip(map[string][]byte{
		"Download/My World/level.dat":        level,
		"Download/My World/region/r.0.0.mca": []byte("chunks"),
		"Download/readme.txt":                []byte("hi"),
	})
	var up struct {
		Name     string
		Files    int
		Root     string
		Warnings []string
		Level    struct{ Seed string }
		Aside    []string
		Replaced []string
		Folders  []string
	}
	if c := fp.viewer.uploadWorld(fp.id, "?name=world", good, nil); c != 403 {
		t.Fatalf("viewer upload: %d", c)
	}
	for _, bad := range []string{"plugins", "a/b", "..", "x.jar", ""} {
		if c := op.uploadWorld(fp.id, "?name="+bad, good, nil); c != 422 {
			t.Errorf("name %q: %d", bad, c)
		}
	}
	put("logs2/x.log", []byte("x"))
	if c := op.uploadWorld(fp.id, "?name=logs2", good, nil); c != 409 {
		t.Fatalf("a folder that is not a world: %d", c)
	}
	var prob struct{ Detail string }
	if c := op.uploadWorld(fp.id, "?name=w", worldZip(map[string][]byte{"level.dat": level, "../evil": {1}}), &prob); c != 422 || !strings.Contains(prob.Detail, "leaves the folder") {
		t.Fatalf("traversal: %d %s", c, prob.Detail)
	}
	if c := op.uploadWorld(fp.id, "?name=w", worldZip(map[string][]byte{"level.dat": []byte("not nbt")}), &prob); c != 422 || !strings.Contains(prob.Detail, "not a Minecraft world") {
		t.Fatalf("bad level.dat: %d %s", c, prob.Detail)
	}
	if c := op.uploadWorld(fp.id, "?name=world", good, &up); c != 201 || up.Root != "Download/My World" || up.Files != 2 || up.Level.Seed != "-6680602083020619181" || len(up.Replaced) != 0 || len(up.Warnings) != 1 {
		t.Fatalf("upload: %d %+v", c, up)
	}
	if b, _ := os.ReadFile(filepath.Join(fp.dir, "world/region/r.0.0.mca")); string(b) != "chunks" || exists("world/readme.txt") {
		t.Fatal("uploaded files")
	}
	entries, _ := os.ReadDir(fp.dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".world-upload") {
			t.Fatalf("left behind: %s", e.Name())
		}
	}
	if c := op.uploadWorld(fp.id, "?name=world", good, &prob); c != 409 || !strings.Contains(prob.Detail, "already exists") {
		t.Fatalf("no replace: %d %s", c, prob.Detail)
	}
	serverStopped = func(nodes.Runtime, string) bool { return false }
	if c := op.uploadWorld(fp.id, "?name=world&replace=1", good, &prob); c != 409 {
		t.Fatalf("replace while running: %d", c)
	}
	// a new world may arrive while the server runs
	if c := op.uploadWorld(fp.id, "?name=other", good, nil); c != 201 || !exists("other/level.dat") {
		t.Fatalf("new world while running: %d", c)
	}
	serverStopped = isStopped
	os.WriteFile(filepath.Join(fp.dir, "world/marker"), []byte("old"), 0o644)
	if c := op.uploadWorld(fp.id, "?name=world&replace=1&old=keep", good, &up); c != 201 || len(up.Replaced) != 1 || len(up.Aside) != 1 || !strings.HasPrefix(up.Aside[0], "world.old-") {
		t.Fatalf("replace: %d %+v", c, up)
	}
	if !exists(up.Aside[0]+"/marker") || exists("world/marker") || !exists("world/level.dat") {
		t.Fatal("replace: files")
	}
	var rep struct {
		Backup *struct{ Kind string }
		Aside  []string
	}
	if c := op.uploadWorld(fp.id, "?name=world&replace=1&old=backup", good, &rep); c != 201 || rep.Backup == nil || len(rep.Aside) != 0 {
		t.Fatalf("replace with backup: %d %+v", c, rep)
	}

	// a Bukkit world with its companions, as the tab downloads it, comes back
	// as three folders; the existing ones are replaced together
	put("bk/level.dat", level)
	put("bk_nether/level.dat", level)
	put("bk_nether/DIM-1/region/r.mca", []byte("n"))
	res = fp.admin.raw("GET", base+"/download?name=bk&companions=1", "", nil)
	bkZip, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if c := op.uploadWorld(fp.id, "?name=copy", bkZip, &up); c != 201 || strings.Join(up.Folders, ",") != "copy,copy_nether" || !exists("copy_nether/DIM-1/region/r.mca") {
		t.Fatalf("bukkit upload: %d %+v", c, up)
	}
	put("copy2_nether/x", []byte("not a world"))
	if c := op.uploadWorld(fp.id, "?name=copy2", bkZip, &prob); c != 409 || !strings.Contains(prob.Detail, "copy2_nether") || exists("copy2") {
		t.Fatalf("a companion name that is taken: %d %s", c, prob.Detail)
	}
	if c := op.uploadWorld(fp.id, "?name=copy&replace=1", bkZip, &up); c != 201 || len(up.Replaced) != 2 || len(up.Aside) != 2 {
		t.Fatalf("bukkit replace: %d %+v", c, up)
	}

	// the disk quota counts the world unpacked
	reg := fp.srv.Nodes()
	fp.srv.SetQuota(quota.New(fp.st, func(id string) quota.Node {
		if rt := reg.For(id); rt != nil {
			return rt
		}
		return nil
	}, slog.New(slog.NewTextHandler(io.Discard, nil))))
	if c := fp.admin.do("PATCH", "/api/v1/servers/"+fp.id, map[string]any{"disk_quota_mb": 1}, nil); c != 200 {
		t.Fatalf("set quota: %d", c)
	}
	big := worldZip(map[string][]byte{"level.dat": level, "region/r.0.0.mca": make([]byte, 2<<20)})
	if c := op.uploadWorld(fp.id, "?name=big", big, &prob); c != 507 || exists("big") {
		t.Fatalf("over the quota: %d %s", c, prob.Detail)
	}
}
