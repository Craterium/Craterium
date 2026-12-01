// Package importer finds existing Minecraft servers on the panel host (in a
// Crafty Controller install, in any folder, or in an uploaded zip), tells what
// they run, and copies them into a Craterium server folder.
//
// Everything here reads folders the panel does not own. Reads go through
// os.Root, so a symlink in a source folder never leads outside it, and nothing
// in a source is ever written.
package importer

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Candidate is a server folder found on the panel host, with what the
// detection made of it. The UI prefills the import form from it.
type Candidate struct {
	// Path is the folder on the panel host ("" for uploads; see UploadID).
	Path     string `json:"path"`
	UploadID string `json:"upload_id,omitempty"`
	Name     string `json:"name"`
	// Software is a Craterium API software id (paper, fabric, ...), "" when unknown.
	Software string `json:"software"`
	Kind     string `json:"kind"` // server, proxy
	// Version is the Minecraft version ("" when unknown); for proxies the proxy's own.
	Version string `json:"version"`
	// Loader is the loader or build version where it differs (Forge 47.2.0, ...).
	Loader string `json:"loader,omitempty"`
	// Launch: the jar to run, or an args file of the Forge/NeoForge installer.
	Jar      string   `json:"jar"`
	ArgsFile string   `json:"args_file,omitempty"`
	Jars     []string `json:"jars"`       // jars in the top folder, to pick another
	Java     int      `json:"java_major"` // from the jar's version.json, 0 = unknown
	Size     int64    `json:"size"`
	Files    int      `json:"files"`
	// SizePartial: the count stopped early (huge folder or slow disk).
	SizePartial bool `json:"size_partial"`
	Port        int  `json:"port"`
	// MemoryMB from Crafty's start command (-Xmx), 0 = unknown.
	MemoryMB int `json:"memory_mb"`
	// Running: the world is locked by a running server; importing is refused.
	Running bool `json:"running"`
	// MaybeRunning lists softer signs that it runs (port answers, Crafty says so).
	MaybeRunning []string `json:"maybe_running"`
	Evidence     []string `json:"evidence"`
	Warnings     []string `json:"warnings"`
	// Problem is set when it cannot be imported at all (e.g. Bedrock).
	Problem string `json:"problem,omitempty"`

	// Crafty fields, set when the server comes from a Crafty Controller install.
	CraftyID   string `json:"crafty_id,omitempty"`
	CraftyType string `json:"crafty_type,omitempty"`
	CraftyRoot string `json:"crafty_root,omitempty"`
}

// proxies are the softwares that are proxies (no world, no EULA).
var proxies = map[string]bool{"velocity": true, "bungeecord": true, "waterfall": true}

// KindOf returns "proxy" or "server" for a software id.
func KindOf(software string) string {
	if proxies[software] {
		return "proxy"
	}
	return "server"
}

// LooksLikeServer reports whether dir holds a Minecraft server (or proxy).
func LooksLikeServer(dir string) bool {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer r.Close()
	for _, f := range []string{"server.properties", "velocity.toml", "eula.txt", "bukkit.yml", "fabric-server-launcher.properties"} {
		if isFile(r, f) {
			return true
		}
	}
	return len(topJars(r)) > 0 && (isDir(r, "libraries") || isDir(r, "world") || isDir(r, "plugins") || isDir(r, "mods"))
}

// Inspect looks at a server folder. It never writes to it.
func Inspect(dir string) (*Candidate, error) {
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	c := &Candidate{Path: dir, Name: filepath.Base(dir), Kind: "server", Jars: topJars(r), MaybeRunning: []string{}, Evidence: []string{}, Warnings: []string{}}
	detect(r, c)
	c.Kind = KindOf(c.Software)
	props := readProps(r, "server.properties")
	if p, err := strconv.Atoi(props["server-port"]); err == nil {
		c.Port = p
	}
	if c.Software == "velocity" {
		c.Port = velocityPort(r)
	}
	if motd := props["motd"]; motd != "" && motd != "A Minecraft Server" {
		c.Evidence = append(c.Evidence, "motd: "+motd)
	}
	c.Size, c.Files, c.SizePartial = du(r, 5*time.Second, 2_000_000)

	// a running server keeps an OS lock on its world's session.lock
	level := props["level-name"]
	if level == "" {
		level = "world"
	}
	if l, err := cleanRel(level); err == nil && c.Kind == "server" {
		if worldLocked(r, l+"/session.lock") {
			c.Running = true
		}
	}
	if c.Port > 0 && portAnswers(c.Port) {
		c.MaybeRunning = append(c.MaybeRunning, "something answers on its port "+strconv.Itoa(c.Port))
	}
	if isFile(r, "bedrock_server") || isFile(r, "bedrock_server.exe") {
		c.Problem = "This is a Bedrock Dedicated Server; only Minecraft Java servers can be imported."
	} else if c.Jar == "" && c.ArgsFile == "" {
		c.Warnings = append(c.Warnings, "No server jar was found. Pick one, or download a fresh jar.")
	}
	return c, nil
}

func portAnswers(port int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 300*time.Millisecond)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

// cleanRel makes p a clean relative path inside a root, or fails.
func cleanRel(p string) (string, error) {
	p = path.Clean(strings.ReplaceAll(p, "\\", "/"))
	if p == "." || p == ".." || strings.HasPrefix(p, "../") || path.IsAbs(p) {
		return "", errors.New("not inside the folder")
	}
	return p, nil
}

func isFile(r *os.Root, name string) bool {
	fi, err := r.Lstat(name)
	return err == nil && fi.Mode().IsRegular()
}

func isDir(r *os.Root, name string) bool {
	fi, err := r.Lstat(name)
	return err == nil && fi.IsDir()
}

func readDirNames(r *os.Root, name string) []fs.DirEntry {
	f, err := r.Open(name)
	if err != nil {
		return nil
	}
	defer f.Close()
	list, _ := f.ReadDir(-1)
	sort.Slice(list, func(i, j int) bool { return list[i].Name() < list[j].Name() })
	return list
}

func topJars(r *os.Root) []string {
	out := []string{}
	for _, e := range readDirNames(r, ".") {
		if e.Type().IsRegular() && strings.EqualFold(path.Ext(e.Name()), ".jar") {
			out = append(out, e.Name())
		}
	}
	return out
}

// readSmall reads at most n bytes of a regular file.
func readSmall(r *os.Root, name string, n int64) []byte {
	fi, err := r.Lstat(name)
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	f, err := r.Open(name)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, _ := io.ReadAll(io.LimitReader(f, n))
	return b
}

// readProps parses a Java .properties file (enough of it for server.properties).
func readProps(r *os.Root, name string) map[string]string {
	out := map[string]string{}
	for _, l := range strings.Split(string(readSmall(r, name, 1<<20)), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || l[0] == '#' || l[0] == '!' {
			continue
		}
		if k, v, ok := strings.Cut(l, "="); ok {
			out[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return out
}

var velocityBind = regexp.MustCompile(`(?m)^\s*bind\s*=\s*"[^"]*:(\d+)"`)

func velocityPort(r *os.Root) int {
	if m := velocityBind.FindSubmatch(readSmall(r, "velocity.toml", 1<<20)); m != nil {
		p, _ := strconv.Atoi(string(m[1]))
		return p
	}
	return 0
}

// jarInfo is what a jar tells about itself.
type jarInfo struct {
	mainClass, title, version string
	mcVersion                 string // from version.json
	java                      int
	files                     map[string]bool // a few interesting entries
}

// readJar opens a jar through the root (zip reads only the central directory
// and the entries asked for).
func readJar(r *os.Root, name string) *jarInfo {
	fi, err := r.Lstat(name)
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	f, err := r.Open(name)
	if err != nil {
		return nil
	}
	defer f.Close()
	z, err := zip.NewReader(f, fi.Size())
	if err != nil {
		return nil
	}
	ji := &jarInfo{files: map[string]bool{}}
	for _, e := range z.File {
		switch {
		case e.Name == "META-INF/MANIFEST.MF":
			for _, l := range strings.Split(string(readZipEntry(e, 64<<10)), "\n") {
				k, v, ok := strings.Cut(strings.TrimSpace(l), ":")
				if !ok {
					continue
				}
				v = strings.TrimSpace(v)
				switch k {
				case "Main-Class":
					ji.mainClass = v
				case "Implementation-Title":
					ji.title = v
				case "Implementation-Version":
					ji.version = v
				}
			}
		case e.Name == "version.json":
			var v struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				Java int    `json:"java_version"`
			}
			if json.Unmarshal(readZipEntry(e, 64<<10), &v) == nil {
				ji.mcVersion, ji.java = v.ID, v.Java
				if ji.mcVersion == "" {
					ji.mcVersion = v.Name
				}
			}
		case e.Name == "META-INF/versions.list", e.Name == "fabric-server-launch.properties", e.Name == "install.properties",
			e.Name == "quilt-server-launch.properties", strings.HasPrefix(e.Name, "org/purpurmc/"):
			ji.files[e.Name] = true
		}
	}
	return ji
}

func readZipEntry(e *zip.File, n int64) []byte {
	rc, err := e.Open()
	if err != nil {
		return nil
	}
	defer rc.Close()
	b, _ := io.ReadAll(io.LimitReader(rc, n))
	return b
}

var (
	mcVersionRe  = regexp.MustCompile(`^(1\.\d+(\.\d+)?|[2-9]\d\.\d+(\.\d+)?)$`)
	mcInNameRe   = regexp.MustCompile(`(1\.\d{1,2}(\.\d{1,2})?|[2-9]\d\.\d{1,2}(\.\d{1,2})?)`)
	paperHistRe  = regexp.MustCompile(`\(MC: ([0-9.]+)\)`)
	latestLogRe  = regexp.MustCompile(`Starting minecraft server version ([0-9A-Za-z.\-_ ]+)`)
	mojangJarRe  = regexp.MustCompile(`^mojang_(.+)\.jar$`)
	fabricJarRe  = regexp.MustCompile(`^fabric-server-mc\.(.+?)-loader\.([^-]+)-launcher`)
	fabricMcJar  = regexp.MustCompile(`^(.+)-server\.jar$`)
	forgeOldJar  = regexp.MustCompile(`^forge-(1\.[0-9.]+)-([0-9.]+)(-universal|-server)?\.jar$`)
	velocityJar  = regexp.MustCompile(`^velocity-([0-9][0-9A-Za-z.\-]*)\.jar$`)
	softwareJars = []string{"paper", "purpur", "folia", "spigot", "craftbukkit", "velocity", "waterfall", "bungeecord", "minecraft_server", "server"}
)

// detect fills in software, version, launch and evidence.
func detect(r *os.Root, c *Candidate) {
	ev := func(s string) { c.Evidence = append(c.Evidence, s) }

	// Forge and NeoForge (1.17+) leave an args file from their installer
	if list := readDirNames(r, "libraries/net/neoforged/neoforge"); len(list) > 0 {
		v := list[len(list)-1].Name()
		c.Software, c.Loader, c.Version = "neoforge", v, neoForgeMC(v)
		ev("libraries/net/neoforged/neoforge/" + v)
		c.ArgsFile = argsFile(r, "libraries/net/neoforged/neoforge/"+v)
	} else if list := readDirNames(r, "libraries/net/neoforged/forge"); len(list) > 0 {
		// NeoForge for 1.20.1 kept Forge's layout
		v := list[len(list)-1].Name()
		mc, loader, _ := strings.Cut(v, "-")
		c.Software, c.Version, c.Loader = "neoforge", mc, loader
		ev("libraries/net/neoforged/forge/" + v)
		c.ArgsFile = argsFile(r, "libraries/net/neoforged/forge/"+v)
	} else if list := readDirNames(r, "libraries/net/minecraftforge/forge"); len(list) > 0 {
		v := list[len(list)-1].Name()
		mc, loader, _ := strings.Cut(v, "-")
		c.Software, c.Version, c.Loader = "forge", mc, loader
		ev("libraries/net/minecraftforge/forge/" + v)
		c.ArgsFile = argsFile(r, "libraries/net/minecraftforge/forge/"+v)
	}
	if c.Software == "" {
		for _, j := range c.Jars {
			if m := forgeOldJar.FindStringSubmatch(j); m != nil {
				c.Software, c.Version, c.Loader, c.Jar = "forge", m[1], m[2], j
				ev(j)
				break
			}
		}
	}

	// Fabric and Quilt
	if c.Software == "" {
		fabricProps := readProps(r, "fabric-server-launcher.properties")
		switch {
		case isDir(r, ".fabric") || isFile(r, "fabric-server-launch.jar") || len(fabricProps) > 0:
			c.Software = "fabric"
		case isDir(r, ".quilt") || isFile(r, "quilt-server-launch.jar"):
			c.Software = "quilt"
		}
		for _, j := range c.Jars {
			if m := fabricJarRe.FindStringSubmatch(j); m != nil {
				c.Software, c.Version, c.Loader, c.Jar = "fabric", m[1], m[2], j
				ev(j)
			}
		}
		if c.Software == "fabric" || c.Software == "quilt" {
			if c.Jar == "" {
				for _, j := range []string{c.Software + "-server-launch.jar"} {
					if isFile(r, j) {
						c.Jar = j
						ev(j)
					}
				}
			}
			if c.Version == "" {
				// the launcher keeps the vanilla jar it downloaded in .fabric/server
				for _, e := range readDirNames(r, "."+c.Software+"/server") {
					if m := fabricMcJar.FindStringSubmatch(e.Name()); m != nil && mcVersionRe.MatchString(m[1]) {
						c.Version = m[1]
						ev("." + c.Software + "/server/" + e.Name())
					}
				}
			}
			if c.Version == "" {
				vj := fabricProps["serverJar"]
				if vj == "" {
					vj = "server.jar"
				}
				if vj, err := cleanRel(vj); err == nil {
					if ji := readJar(r, vj); ji != nil && ji.mcVersion != "" {
						c.Version, c.Java = ji.mcVersion, ji.java
						ev(vj + " version.json")
					}
				}
			}
		}
	}

	// proxies
	if c.Software == "" {
		for _, j := range c.Jars {
			if m := velocityJar.FindStringSubmatch(j); m != nil {
				c.Software, c.Version, c.Jar = "velocity", m[1], j
				ev(j)
			}
		}
		if c.Software == "" && isFile(r, "velocity.toml") {
			c.Software = "velocity"
			ev("velocity.toml")
		}
	}

	// Paper and its forks write version_history.json; Spigot writes spigot.yml
	if c.Software == "" {
		switch {
		case isFile(r, "purpur.yml") || isFile(r, "config/purpur.yml"):
			c.Software = "purpur"
			ev("purpur.yml")
		case isFile(r, "config/folia-global.yml"):
			c.Software = "folia"
			ev("config/folia-global.yml")
		case isFile(r, "config/paper-global.yml") || isFile(r, "paper.yml") || isFile(r, "version_history.json"):
			c.Software = "paper"
			if isFile(r, "config/paper-global.yml") {
				ev("config/paper-global.yml")
			} else if isFile(r, "paper.yml") {
				ev("paper.yml")
			} else {
				ev("version_history.json")
			}
		case isFile(r, "spigot.yml"):
			c.Software = "spigot"
			ev("spigot.yml")
		case isFile(r, "bukkit.yml"):
			c.Software = "craftbukkit"
			ev("bukkit.yml")
		}
		if c.Software == "paper" || c.Software == "purpur" || c.Software == "folia" {
			var h struct {
				Current string `json:"currentVersion"`
			}
			if json.Unmarshal(readSmall(r, "version_history.json", 64<<10), &h) == nil {
				if m := paperHistRe.FindStringSubmatch(h.Current); m != nil {
					c.Version = m[1]
					ev("version_history.json: " + h.Current)
				}
			}
		}
	}

	// pick the jar to launch when nothing above did
	if c.Jar == "" && c.ArgsFile == "" {
		c.Jar = pickJar(c.Jars, c.Software)
	}
	if c.Jar != "" {
		if ji := readJar(r, c.Jar); ji != nil {
			jarSoftware(ji, c, ev)
		}
	}
	if c.Version == "" && !proxies[c.Software] {
		// Paper keeps the vanilla jar it patched in cache/
		for _, e := range readDirNames(r, "cache") {
			if m := mojangJarRe.FindStringSubmatch(e.Name()); m != nil && mcVersionRe.MatchString(m[1]) {
				c.Version = m[1]
				ev("cache/" + e.Name())
			}
		}
	}
	if c.Version == "" && c.Jar != "" && c.Software != "velocity" {
		if m := mcInNameRe.FindString(c.Jar); m != "" {
			c.Version = m
			ev("jar name " + c.Jar)
		}
	}
	if c.Version == "" && !proxies[c.Software] {
		if m := latestLogRe.FindSubmatch(readSmall(r, "logs/latest.log", 256<<10)); m != nil {
			c.Version = strings.TrimSpace(string(m[1]))
			ev("logs/latest.log")
		}
	}
	if c.Software == "" && c.Version != "" && c.Jar != "" {
		c.Software = "vanilla"
	}
}

// jarSoftware reads the manifest and version.json of the launch jar.
func jarSoftware(ji *jarInfo, c *Candidate, ev func(string)) {
	if ji.mcVersion != "" && (c.Version == "" || c.Software == "vanilla" || c.Software == "") {
		c.Version, c.Java = ji.mcVersion, ji.java
		ev(c.Jar + " version.json: " + ji.mcVersion)
	} else if ji.mcVersion == c.Version && ji.java > 0 {
		c.Java = ji.java
	}
	main := ji.mainClass
	switch {
	case c.Software != "":
	case strings.HasPrefix(main, "com.velocitypowered."):
		c.Software = "velocity"
		if c.Version == "" {
			c.Version = ji.version
		}
	case strings.HasPrefix(main, "net.md_5.bungee."):
		c.Software = "bungeecord"
		if strings.Contains(strings.ToLower(ji.title), "waterfall") {
			c.Software = "waterfall"
		}
	case strings.HasPrefix(main, "io.papermc.paperclip.") || strings.HasPrefix(main, "com.destroystokyo.paperclip."):
		// (vanilla's bundler has META-INF/versions.list too, so only the main class counts)
		c.Software = "paper"
		if ji.files["org/purpurmc/"] || strings.Contains(strings.ToLower(c.Jar), "purpur") {
			c.Software = "purpur"
		}
	case strings.HasPrefix(main, "net.fabricmc."):
		c.Software = "fabric"
	case strings.HasPrefix(main, "org.quiltmc."):
		c.Software = "quilt"
	case strings.HasPrefix(main, "org.bukkit.craftbukkit."):
		c.Software = "spigot"
	case main == "net.minecraft.bundler.Main" || main == "net.minecraft.server.Main" || main == "net.minecraft.server.MinecraftServer":
		c.Software = "vanilla"
	}
	if main != "" {
		ev(c.Jar + " Main-Class: " + main)
	}
}

func pickJar(jars []string, software string) string {
	if len(jars) == 0 {
		return ""
	}
	if len(jars) == 1 {
		return jars[0]
	}
	names := softwareJars
	if software != "" {
		names = append([]string{software}, names...)
	}
	for _, n := range names {
		for _, j := range jars {
			l := strings.ToLower(j)
			if l == n+".jar" || strings.HasPrefix(l, n+"-") || strings.HasPrefix(l, n+".") || strings.HasPrefix(l, n+"_") {
				return j
			}
		}
	}
	return ""
}

// argsFile finds unix_args.txt of a Forge/NeoForge install.
func argsFile(r *os.Root, dir string) string {
	if isFile(r, dir+"/unix_args.txt") {
		return dir + "/unix_args.txt"
	}
	return ""
}

// neoForgeMC maps a NeoForge version to its Minecraft version: 21.1.77 is for
// 1.21.1, 20.4.237 for 1.20.4, 21.0.x for 1.21, and since 26.1 the first
// numbers are the Minecraft version itself (26.1.0.5 for 26.1).
func neoForgeMC(v string) string {
	v, _, _ = strings.Cut(v, "-")
	p := strings.Split(v, ".")
	if len(p) < 2 {
		return ""
	}
	major, err := strconv.Atoi(p[0])
	if err != nil {
		return ""
	}
	if major >= 26 {
		if len(p) >= 4 && p[2] != "0" {
			return p[0] + "." + p[1] + "." + p[2]
		}
		return p[0] + "." + p[1]
	}
	if p[1] == "0" {
		return "1." + p[0]
	}
	return "1." + p[0] + "." + p[1]
}

// JavaFor guesses the Java a Minecraft version needs, for when neither the jar
// nor the Craterium API says.
func JavaFor(mc string) int {
	p := strings.Split(mc, ".")
	if len(p) < 2 {
		return 21
	}
	a, _ := strconv.Atoi(p[0])
	b, _ := strconv.Atoi(p[1])
	c := 0
	if len(p) > 2 {
		c, _ = strconv.Atoi(p[2])
	}
	switch {
	case a >= 26:
		return 25
	case a != 1:
		return 21
	case b > 20 || (b == 20 && c >= 5):
		return 21
	case b >= 18:
		return 17
	case b == 17:
		return 16
	default:
		return 8
	}
}

// du adds up sizes without following symlinks; it stops after limit or maxFiles.
func du(r *os.Root, limit time.Duration, maxFiles int) (size int64, files int, partial bool) {
	deadline := time.Now().Add(limit)
	var walk func(dir string) bool
	walk = func(dir string) bool {
		f, err := r.Open(dir)
		if err != nil {
			return true
		}
		list, _ := f.ReadDir(-1)
		f.Close()
		for _, e := range list {
			if files >= maxFiles || time.Now().After(deadline) {
				partial = true
				return false
			}
			p := path.Join(dir, e.Name())
			if e.IsDir() {
				if !walk(p) {
					return false
				}
				continue
			}
			if e.Type().IsRegular() {
				if fi, err := e.Info(); err == nil {
					size += fi.Size()
				}
			}
			files++
		}
		return true
	}
	walk(".")
	return size, files, partial
}
