package importer

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// ---- fixtures ----

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// jar writes a jar with a manifest and, if mc is set, a vanilla version.json.
func jar(t *testing.T, dir, name, mainClass, mc string, java int, extra ...string) {
	t.Helper()
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	w, _ := z.Create("META-INF/MANIFEST.MF")
	fmt.Fprintf(w, "Manifest-Version: 1.0\r\nMain-Class: %s\r\n\r\n", mainClass)
	if mc != "" {
		w, _ = z.Create("version.json")
		json.NewEncoder(w).Encode(map[string]any{"id": mc, "name": mc, "java_version": java})
	}
	for _, e := range extra {
		w, _ = z.Create(e)
		w.Write([]byte("x"))
	}
	z.Close()
	write(t, dir, name, buf.String())
}

func props(port int) string {
	return fmt.Sprintf("#Minecraft server properties\nmotd=A Minecraft Server\nserver-port=%d\nlevel-name=world\n", port)
}

// ---- detection ----

func TestDetectSoftware(t *testing.T) {
	cases := []struct {
		name                        string
		setup                       func(t *testing.T, d string)
		software, version, jar, arg string
		java                        int
	}{
		{"vanilla", func(t *testing.T, d string) {
			// the real bundler jar also has META-INF/versions.list, like Paper's
			jar(t, d, "server.jar", "net.minecraft.bundler.Main", "26.3", 25, "META-INF/versions.list", "META-INF/libraries.list")
			write(t, d, "server.properties", props(25565))
		}, "vanilla", "26.3", "server.jar", "", 25},
		{"vanilla-old", func(t *testing.T, d string) {
			jar(t, d, "minecraft_server.1.12.2.jar", "net.minecraft.server.MinecraftServer", "", 0)
			write(t, d, "server.properties", props(25565))
		}, "vanilla", "1.12.2", "minecraft_server.1.12.2.jar", "", 0},
		{"paper", func(t *testing.T, d string) {
			jar(t, d, "paper-1.21.4-232.jar", "io.papermc.paperclip.Main", "", 0, "META-INF/versions.list")
			write(t, d, "version_history.json", `{"currentVersion":"1.21.4-232-main@abc (MC: 1.21.4)"}`)
			write(t, d, "config/paper-global.yml", "proxies: {}\n")
			write(t, d, "server.properties", props(25566))
		}, "paper", "1.21.4", "paper-1.21.4-232.jar", "", 0},
		{"paper-cache", func(t *testing.T, d string) {
			jar(t, d, "server.jar", "io.papermc.paperclip.Main", "", 0, "META-INF/versions.list")
			write(t, d, "cache/mojang_1.21.11.jar", "x")
			write(t, d, "server.properties", props(25566))
		}, "paper", "1.21.11", "server.jar", "", 0},
		{"purpur", func(t *testing.T, d string) {
			jar(t, d, "purpur-1.21.3-2358.jar", "io.papermc.paperclip.Main", "", 0)
			write(t, d, "purpur.yml", "settings: {}\n")
			write(t, d, "server.properties", props(25565))
		}, "purpur", "1.21.3", "purpur-1.21.3-2358.jar", "", 0},
		{"spigot", func(t *testing.T, d string) {
			jar(t, d, "spigot-1.20.4.jar", "org.bukkit.craftbukkit.Main", "", 0)
			write(t, d, "spigot.yml", "settings: {}\n")
			write(t, d, "bukkit.yml", "settings: {}\n")
			write(t, d, "server.properties", props(25565))
		}, "spigot", "1.20.4", "spigot-1.20.4.jar", "", 0},
		{"fabric", func(t *testing.T, d string) {
			jar(t, d, "fabric-server-launch.jar", "net.fabricmc.loader.launch.server.FabricServerLauncher", "", 0)
			jar(t, d, "server.jar", "net.minecraft.bundler.Main", "1.21.1", 21)
			write(t, d, "fabric-server-launcher.properties", "serverJar=server.jar\n")
			write(t, d, ".fabric/server/1.21.1-server.jar", "x")
			write(t, d, "server.properties", props(25565))
		}, "fabric", "1.21.1", "fabric-server-launch.jar", "", 0},
		{"fabric-launcher", func(t *testing.T, d string) {
			jar(t, d, "fabric-server-mc.1.21.4-loader.0.16.10-launcher.1.0.1.jar", "net.fabricmc.loader.impl.launch.server.FabricServerLauncher", "", 0)
			write(t, d, "server.properties", props(25565))
		}, "fabric", "1.21.4", "fabric-server-mc.1.21.4-loader.0.16.10-launcher.1.0.1.jar", "", 0},
		{"forge", func(t *testing.T, d string) {
			write(t, d, "libraries/net/minecraftforge/forge/1.20.1-47.3.0/unix_args.txt", "-cp x")
			write(t, d, "run.sh", "java @user_jvm_args.txt @libraries/net/minecraftforge/forge/1.20.1-47.3.0/unix_args.txt")
			write(t, d, "server.properties", props(25565))
		}, "forge", "1.20.1", "", "libraries/net/minecraftforge/forge/1.20.1-47.3.0/unix_args.txt", 0},
		{"forge-old", func(t *testing.T, d string) {
			jar(t, d, "forge-1.12.2-14.23.5.2860.jar", "net.minecraftforge.fml.relauncher.ServerLaunchWrapper", "", 0)
			jar(t, d, "minecraft_server.1.12.2.jar", "net.minecraft.server.MinecraftServer", "", 0)
			write(t, d, "server.properties", props(25565))
		}, "forge", "1.12.2", "forge-1.12.2-14.23.5.2860.jar", "", 0},
		{"neoforge", func(t *testing.T, d string) {
			write(t, d, "libraries/net/neoforged/neoforge/21.1.77/unix_args.txt", "-cp x")
			write(t, d, "server.properties", props(25565))
		}, "neoforge", "1.21.1", "", "libraries/net/neoforged/neoforge/21.1.77/unix_args.txt", 0},
		{"velocity", func(t *testing.T, d string) {
			jar(t, d, "velocity-3.4.0-SNAPSHOT-500.jar", "com.velocitypowered.proxy.Velocity", "", 0)
			write(t, d, "velocity.toml", "config-version = \"2.7\"\nbind = \"0.0.0.0:25577\"\n")
		}, "velocity", "3.4.0-SNAPSHOT-500", "velocity-3.4.0-SNAPSHOT-500.jar", "", 0},
		{"latest-log", func(t *testing.T, d string) {
			jar(t, d, "custom.jar", "some.Main", "", 0)
			write(t, d, "server.properties", props(25565))
			write(t, d, "logs/latest.log", "[12:00:00] [Server thread/INFO]: Starting minecraft server version 1.20.6\n")
		}, "vanilla", "1.20.6", "custom.jar", "", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := t.TempDir()
			tc.setup(t, d)
			if !LooksLikeServer(d) {
				t.Fatal("LooksLikeServer = false")
			}
			c, err := Inspect(d)
			if err != nil {
				t.Fatal(err)
			}
			if c.Software != tc.software || c.Version != tc.version || c.Jar != tc.jar || c.ArgsFile != tc.arg || c.Java != tc.java {
				t.Fatalf("got %s %s jar=%q args=%q java=%d, want %s %s jar=%q args=%q java=%d (evidence %v)",
					c.Software, c.Version, c.Jar, c.ArgsFile, c.Java, tc.software, tc.version, tc.jar, tc.arg, tc.java, c.Evidence)
			}
			if tc.software == "velocity" {
				if c.Kind != "proxy" || c.Port != 25577 {
					t.Fatalf("velocity kind %s port %d", c.Kind, c.Port)
				}
			} else if c.Kind != "server" {
				t.Fatalf("kind %s", c.Kind)
			}
			if c.Size <= 0 || c.Files == 0 {
				t.Fatalf("size %d files %d", c.Size, c.Files)
			}
		})
	}
}

func TestHelpers(t *testing.T) {
	for in, want := range map[string]int{
		"java -Xms1000M -Xmx2000M -jar paper.jar nogui": 2000,
		"java -Xmx4G -jar server.jar":                   4096,
		"java -Xmx2097152k -jar server.jar":             2048,
		"java -jar server.jar":                          0,
	} {
		if got := MemoryFromCommand(in); got != want {
			t.Errorf("MemoryFromCommand(%q) = %d, want %d", in, got, want)
		}
	}
	for in, want := range map[string]string{"21.1.77": "1.21.1", "20.4.237": "1.20.4", "21.0.167": "1.21", "26.1.0.5-beta": "26.1", "26.1.1.3": "26.1.1"} {
		if got := neoForgeMC(in); got != want {
			t.Errorf("neoForgeMC(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]int{"26.3": 25, "1.21.11": 21, "1.20.5": 21, "1.20.4": 17, "1.18": 17, "1.17.1": 16, "1.12.2": 8} {
		if got := JavaFor(in); got != want {
			t.Errorf("JavaFor(%q) = %d, want %d", in, got, want)
		}
	}
}

// ---- Crafty ----

// craftySchema is the servers table as peewee creates it from Crafty 4's
// app/classes/models/servers.py (Servers model), and server_stats from
// server_stats.py.
const craftySchema = `
CREATE TABLE "servers" ("server_id" VARCHAR(255) NOT NULL PRIMARY KEY, "created" DATETIME NOT NULL, "server_name" VARCHAR(255) NOT NULL,
 "path" VARCHAR(255) NOT NULL, "executable" VARCHAR(255) NOT NULL, "log_path" VARCHAR(255) NOT NULL, "execution_command" VARCHAR(255) NOT NULL,
 "auto_start" INTEGER NOT NULL, "auto_start_delay" INTEGER NOT NULL, "crash_detection" INTEGER NOT NULL, "stop_command" VARCHAR(255) NOT NULL,
 "executable_update_url" VARCHAR(255) NOT NULL, "server_ip" VARCHAR(255) NOT NULL, "server_port" INTEGER NOT NULL, "logs_delete_after" INTEGER NOT NULL,
 "type" VARCHAR(255) NOT NULL, "show_status" INTEGER NOT NULL, "created_by" INTEGER NOT NULL, "shutdown_timeout" INTEGER NOT NULL,
 "ignored_exits" VARCHAR(255) NOT NULL, "app_id" INTEGER, "count_players" INTEGER NOT NULL, "update_watcher" INTEGER NOT NULL, "ping_mode" VARCHAR(255) NOT NULL);
CREATE INDEX "servers_server_name" ON "servers" ("server_name");`

const statsSchema = `
CREATE TABLE "server_stats" ("stats_id" INTEGER NOT NULL PRIMARY KEY, "created" DATETIME NOT NULL, "server_id" VARCHAR(255) NOT NULL,
 "started" VARCHAR(255) NOT NULL, "running" INTEGER NOT NULL, "cpu" REAL NOT NULL, "mem" REAL NOT NULL, "mem_percent" REAL NOT NULL,
 "world_name" VARCHAR(255) NOT NULL, "world_size" VARCHAR(255) NOT NULL, "server_port" INTEGER NOT NULL, "int_ping_results" VARCHAR(255) NOT NULL,
 "online" INTEGER NOT NULL, "max" INTEGER NOT NULL, "players" VARCHAR(255) NOT NULL, "desc" VARCHAR(255) NOT NULL, "icon" VARCHAR(255) NOT NULL,
 "version" VARCHAR(255) NOT NULL, "updating" INTEGER NOT NULL, "waiting_start" INTEGER NOT NULL, "crashed" INTEGER NOT NULL, "importing" INTEGER NOT NULL);`

func addCraftyServer(t *testing.T, db *sql.DB, id, name, path, exe, cmd, typ string, port int) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO servers VALUES (?, '2025-01-01 10:00:00', ?, ?, ?, ?, ?, 0, 10, 0, 'stop', '', '127.0.0.1', ?, 0, ?, 1, 1, 60, '0', NULL, 1, 0, 'auto')`,
		id, name, path, exe, filepath.Join(path, "logs", "latest.log"), cmd, port, typ)
	if err != nil {
		t.Fatal(err)
	}
}

func openDB(t *testing.T, p string, wal bool) *sql.DB {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	q := ""
	if wal {
		q = "?_pragma=journal_mode(wal)"
	}
	db, err := sql.Open("sqlite", "file:"+p+q)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	return db
}

func TestCrafty(t *testing.T) {
	root := filepath.Join(t.TempDir(), "crafty-4")
	const (
		idVanilla = "7fbeceb0-f56f-4805-aa7f-e8dea8c9fa80"
		idPaper   = "0b7e0f8e-1111-4c2b-9a51-2d3c4e5f6a7b"
		idBedrock = "a1b2c3d4-2222-4c2b-9a51-2d3c4e5f6a7b"
		idGone    = "deadbeef-3333-4c2b-9a51-2d3c4e5f6a7b"
		idOrphan  = "cafebabe-4444-4c2b-9a51-2d3c4e5f6a7b"
	)
	srv := func(id string) string { return filepath.Join(root, "servers", id) }
	jar(t, srv(idVanilla), "server.jar", "net.minecraft.bundler.Main", "26.3", 25)
	write(t, srv(idVanilla), "server.properties", props(25570))
	write(t, srv(idVanilla), ".crafty", "Survival last started now")
	jar(t, srv(idPaper), "paper.jar", "io.papermc.paperclip.Main", "", 0)
	jar(t, srv(idPaper), "other.jar", "x.Main", "", 0)
	write(t, srv(idPaper), "version_history.json", `{"currentVersion":"git-Paper-196 (MC: 1.20.1)"}`)
	write(t, srv(idPaper), "server.properties", props(25571))
	write(t, srv(idBedrock), "server.properties", props(19132))
	write(t, srv(idBedrock), "bedrock_server", "elf")
	jar(t, srv(idOrphan), "server.jar", "net.minecraft.bundler.Main", "1.21.11", 21)
	write(t, srv(idOrphan), "server.properties", props(25572))

	// the database in WAL mode with its last writes still in the WAL: the copy
	// must take the -wal file along
	db := openDB(t, filepath.Join(root, "app/config/db/crafty.sqlite"), true)
	if _, err := db.Exec(craftySchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA wal_autocheckpoint=0"); err != nil {
		t.Fatal(err)
	}
	// Crafty ran in Docker: its paths are /crafty/servers/<id>
	addCraftyServer(t, db, idVanilla, "Survival", "/crafty/servers/"+idVanilla, "server.jar", "java -Xms1024M -Xmx3072M -jar server.jar nogui", "minecraft-java", 25570)
	addCraftyServer(t, db, idPaper, "Creative", srv(idPaper), "paper.jar", "java -Xmx2G -jar paper.jar nogui", "minecraft-java", 25571)
	addCraftyServer(t, db, idBedrock, "Bedrock", srv(idBedrock), "bedrock_server", "./bedrock_server", "minecraft-bedrock", 19132)
	addCraftyServer(t, db, idGone, "Gone", "/nowhere/"+idGone, "server.jar", "java -jar server.jar", "minecraft-java", 25573)

	stats := openDB(t, filepath.Join(root, "app/config/db/servers", idPaper, "crafty_server_stats.sqlite"), false)
	if _, err := stats.Exec(statsSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := stats.Exec(`INSERT INTO server_stats VALUES (1, '2025-01-01 10:00:00', ?, '', 1, 0, 0, 0, 'world', '', 25571, '', 0, 20, '', '', '', '1.20.1', 0, 0, 0, 0)`, idPaper); err != nil {
		t.Fatal(err)
	}

	dbBefore, _ := os.ReadFile(filepath.Join(root, "app/config/db/crafty.sqlite"))
	walBefore, _ := os.ReadFile(filepath.Join(root, "app/config/db/crafty.sqlite-wal"))
	if len(walBefore) == 0 {
		t.Fatal("test setup: expected a WAL file")
	}

	if !IsCraftyRoot(root) {
		t.Fatal("IsCraftyRoot = false")
	}
	found := FindCrafty(context.Background(), []string{filepath.Dir(root)}, nil)
	if len(found) != 1 || found[0].Root != root {
		t.Fatalf("FindCrafty = %+v", found)
	}
	ci := found[0]
	if ci.Error != "" || ci.DB == "" {
		t.Fatalf("db not read: %q", ci.Error)
	}
	by := map[string]*Candidate{}
	for _, c := range ci.Servers {
		by[c.Name] = c
	}
	if len(ci.Servers) != 5 {
		t.Fatalf("%d servers: %v", len(ci.Servers), by)
	}
	v := by["Survival"]
	if v == nil || v.Path != srv(idVanilla) || v.Software != "vanilla" || v.Version != "26.3" || v.MemoryMB != 3072 || v.Port != 25570 || v.CraftyID != idVanilla || v.Problem != "" {
		t.Fatalf("Survival: %+v", v)
	}
	p := by["Creative"]
	if p == nil || p.Software != "paper" || p.Version != "1.20.1" || p.Jar != "paper.jar" || p.MemoryMB != 2048 || len(p.MaybeRunning) == 0 {
		t.Fatalf("Creative: %+v", p)
	}
	if b := by["Bedrock"]; b == nil || !strings.Contains(b.Problem, "minecraft-bedrock") {
		t.Fatalf("Bedrock: %+v", b)
	}
	if g := by["Gone"]; g == nil || g.Problem == "" {
		t.Fatalf("Gone: %+v", g)
	}
	if o := by[idOrphan]; o == nil || o.Version != "1.21.11" || len(o.Warnings) == 0 {
		t.Fatalf("orphan: %+v", by)
	}

	// nothing of Crafty's was changed
	dbAfter, _ := os.ReadFile(filepath.Join(root, "app/config/db/crafty.sqlite"))
	walAfter, _ := os.ReadFile(filepath.Join(root, "app/config/db/crafty.sqlite-wal"))
	if !bytes.Equal(dbBefore, dbAfter) || !bytes.Equal(walBefore, walAfter) {
		t.Fatal("Crafty's database was changed")
	}

	// no database at all: the folders are scanned
	os.RemoveAll(filepath.Join(root, "app"))
	os.MkdirAll(filepath.Join(root, "app/classes"), 0o755)
	ci = ReadCrafty(context.Background(), root, nil)
	if ci.DB != "" || ci.Error == "" || len(ci.Servers) != 4 {
		t.Fatalf("scan fallback: db=%q err=%q %d servers", ci.DB, ci.Error, len(ci.Servers))
	}
}

// ---- paths ----

func TestCheckSource(t *testing.T) {
	data := t.TempDir()
	srv := t.TempDir()
	file := filepath.Join(srv, "f.txt")
	write(t, srv, "f.txt", "x")
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(filepath.Join(data, "servers"), link); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(data, "servers"), 0o755)

	if got, err := CheckSource(srv, []string{data}); err != nil || got == "" {
		t.Fatalf("plain folder refused: %v", err)
	}
	bad := []string{"", "relative/path", file, filepath.Join(srv, "missing"), data, filepath.Join(data, "servers"), filepath.Dir(data), link}
	if runtime.GOOS != "windows" {
		bad = append(bad, "/", "/proc", "/proc/self", "/sys", "/dev", "/etc", "/usr/lib", "/var/lib")
	}
	if home, err := os.UserHomeDir(); err == nil {
		bad = append(bad, home)
	}
	for _, p := range bad {
		if _, err := CheckSource(p, []string{data}); err == nil {
			t.Errorf("CheckSource(%q) passed", p)
		}
	}
}

// ---- copy ----

func TestCopy(t *testing.T) {
	src := filepath.Join(t.TempDir(), "src")
	outside := t.TempDir()
	write(t, outside, "secret.txt", "secret")
	write(t, src, "server.properties", props(25565))
	write(t, src, "world/level.dat", "level")
	write(t, src, "plugins/a/config.yml", "a: 1")
	write(t, src, ".crafty", "marker")
	write(t, src, ".Craterium/pid.json", "{}")
	if err := os.WriteFile(filepath.Join(src, "start.sh"), []byte("#!/bin/sh\n"), 0o750); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	os.Chtimes(filepath.Join(src, "world/level.dat"), old, old)
	links := map[string]string{
		"plugins/inside-rel":  "a/config.yml",
		"plugins/inside-abs":  filepath.Join(src, "world/level.dat"),
		"plugins/up-inside":   "../server.properties",
		"plugins/outside-rel": "../../" + filepath.Base(outside) + "/secret.txt",
		"plugins/outside-abs": filepath.Join(outside, "secret.txt"),
		"dotlink":             ".",
		"via-dotlink":         "dotlink/../escape",
		"world-link":          "world",
	}
	for p, target := range links {
		if err := os.Symlink(target, filepath.Join(src, filepath.FromSlash(p))); err != nil {
			t.Fatal(err)
		}
	}
	mkfifo(t, filepath.Join(src, "fifo"))
	dstDir := t.TempDir()
	dst, err := os.OpenRoot(dstDir)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	rep, err := Copy(context.Background(), src, dst, nil)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(dstDir, "plugins/a/config.yml")); string(b) != "a: 1" {
		t.Fatal("file not copied")
	}
	if fi, _ := os.Stat(filepath.Join(dstDir, "start.sh")); fi == nil || fi.Mode().Perm() != 0o750 {
		t.Fatalf("mode not kept: %v", fi)
	}
	if fi, _ := os.Stat(filepath.Join(dstDir, "world/level.dat")); fi == nil || !fi.ModTime().Equal(old) {
		t.Fatalf("mtime not kept: %v", fi)
	}
	for _, p := range []string{".crafty", ".Craterium", "fifo", "plugins/outside-rel", "plugins/outside-abs", "via-dotlink"} {
		if _, err := os.Lstat(filepath.Join(dstDir, p)); err == nil {
			t.Errorf("%s was copied", p)
		}
	}
	for p, want := range map[string]string{"plugins/inside-rel": "a/config.yml", "plugins/inside-abs": "../world/level.dat", "plugins/up-inside": "../server.properties", "world-link": "world", "dotlink": "."} {
		got, err := os.Readlink(filepath.Join(dstDir, filepath.FromSlash(p)))
		if err != nil || got != want {
			t.Errorf("link %s = %q (%v), want %q", p, got, err, want)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dstDir, "plugins/inside-abs")); string(b) != "level" {
		t.Error("absolute inside link does not resolve in the copy")
	}
	if rep.SkippedCount < 5 {
		t.Errorf("skipped %d: %v", rep.SkippedCount, rep.Skipped)
	}
	// the source is untouched
	if b, _ := os.ReadFile(filepath.Join(src, ".crafty")); string(b) != "marker" {
		t.Error("source changed")
	}
}

// ---- zip ----

func makeZip(t *testing.T, entries func(z *zip.Writer)) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "up.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	entries(z)
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	f.Close()
	return p
}

func extract(t *testing.T, zp string, lim ZipLimits) (string, string, *CopyReport, error) {
	dir := t.TempDir()
	r, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	top, rep, err := ExtractZip(zp, r, lim)
	return dir, top, rep, err
}

func TestZip(t *testing.T) {
	add := func(z *zip.Writer, name, content string) {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		w.Write([]byte(content))
	}
	// a normal zip with one top folder, a symlink entry and macOS junk
	ok := makeZip(t, func(z *zip.Writer) {
		add(z, "MyServer/server.properties", props(25565))
		add(z, "MyServer/world/level.dat", "level")
		add(z, "__MACOSX/MyServer/._server.properties", "junk")
		h := &zip.FileHeader{Name: "MyServer/evil-link"}
		h.SetMode(os.ModeSymlink | 0o777)
		w, _ := z.CreateHeader(h)
		w.Write([]byte("/etc/passwd"))
	})
	dir, top, rep, err := extract(t, ok, DefaultZipLimits)
	if err != nil || top != "MyServer" {
		t.Fatalf("top %q err %v", top, err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "MyServer/world/level.dat")); string(b) != "level" {
		t.Fatal("not extracted")
	}
	if _, err := os.Lstat(filepath.Join(dir, "MyServer/evil-link")); err == nil || rep.SkippedCount != 1 {
		t.Fatalf("symlink extracted (skipped %v)", rep.Skipped)
	}
	if _, err := os.Lstat(filepath.Join(dir, "__MACOSX")); err == nil {
		t.Fatal("__MACOSX extracted")
	}

	flat := makeZip(t, func(z *zip.Writer) {
		add(z, "server.properties", props(25565))
		add(z, "world/level.dat", "x")
	})
	if _, top, _, err := extract(t, flat, DefaultZipLimits); err != nil || top != "." {
		t.Fatalf("flat: top %q err %v", top, err)
	}

	bad := map[string]func(z *zip.Writer){
		"slip":     func(z *zip.Writer) { add(z, "../evil.txt", "x") },
		"slip-mid": func(z *zip.Writer) { add(z, "a/../../evil.txt", "x") },
		"absolute": func(z *zip.Writer) { add(z, "/etc/evil", "x") },
		"drive":    func(z *zip.Writer) { add(z, "C:/evil", "x") },
		"backslash": func(z *zip.Writer) {
			add(z, "..\\evil.txt", "x")
		},
		"duplicate": func(z *zip.Writer) { add(z, "a.txt", "1"); add(z, "a.txt", "2") },
	}
	for name, f := range bad {
		if _, _, _, err := extract(t, makeZip(t, f), DefaultZipLimits); !errors.Is(err, ErrZip) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// a zip bomb: 8 MB of zeros compress to almost nothing
	bomb := makeZip(t, func(z *zip.Writer) { add(z, "zeros", strings.Repeat("\x00", 8<<20)) })
	if fi, _ := os.Stat(bomb); fi.Size() > 64<<10 {
		t.Fatalf("bomb fixture is %d bytes", fi.Size())
	}
	if _, _, _, err := extract(t, bomb, ZipLimits{MaxBytes: 1 << 20, MaxFiles: 10}); !errors.Is(err, ErrZip) {
		t.Errorf("bomb: %v", err)
	}
	many := makeZip(t, func(z *zip.Writer) {
		for i := range 20 {
			add(z, fmt.Sprintf("f%d", i), "x")
		}
	})
	if _, _, _, err := extract(t, many, ZipLimits{MaxBytes: 1 << 20, MaxFiles: 10}); !errors.Is(err, ErrZip) {
		t.Errorf("file count: %v", err)
	}
	if _, _, _, err := extract(t, filepath.Join(t.TempDir(), "none.zip"), DefaultZipLimits); err == nil {
		t.Error("missing zip passed")
	}
}
