// Package migrate decides what changing an installed server's software or
// Minecraft version means: which plugins or mods stop loading, whether the
// world is converted or downgraded, and what must be confirmed first. It only
// judges; the panel (internal/httpapi, migrate.go) looks up Java, plugins and
// disk space and runs the change.
//
// The rules are deliberately conservative: when Craterium cannot tell, it says
// so instead of promising that something keeps working.
package migrate

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Families group software by what it loads.
const (
	FamBukkit   = "bukkit"   // Paper, Purpur, Spigot and other Bukkit/Paper forks
	FamFolia    = "folia"    // Folia and its forks: region threading, own plugin list
	FamVanilla  = "vanilla"  // Mojang's server
	FamFabric   = "fabric"   // Fabric
	FamQuilt    = "quilt"    // Quilt (loads most Fabric mods)
	FamForge    = "forge"    // Forge
	FamNeoForge = "neoforge" // NeoForge
	FamHybrid   = "hybrid"   // Bukkit plugins and Forge mods on one server
	FamVelocity = "velocity" // the Velocity proxy
	FamBungee   = "bungee"   // BungeeCord and Waterfall
	FamOther    = "other"    // anything else: no predictions
)

// Family classifies a software id (Craterium API) and its catalog category.
func Family(software, kind string) string {
	switch strings.ToLower(software) {
	case "paper", "purpur", "spigot", "pufferfish", "leaf", "leaves", "bukkit", "craftbukkit":
		return FamBukkit
	case "folia", "canvas":
		return FamFolia
	case "vanilla":
		return FamVanilla
	case "fabric":
		return FamFabric
	case "quilt":
		return FamQuilt
	case "forge":
		return FamForge
	case "neoforge":
		return FamNeoForge
	case "velocity":
		return FamVelocity
	case "waterfall", "bungeecord":
		return FamBungee
	}
	if kind == "hybrid" {
		return FamHybrid
	}
	return FamOther
}

// notJava are catalog entries that are not Java Edition servers.
var notJava = map[string]bool{"bedrock": true, "pocketmine": true, "nukkit": true}

// Side is one end of a change.
type Side struct {
	Software string `json:"software"`
	Name     string `json:"name"` // display name, e.g. "Paper"
	Kind     string `json:"kind"` // server, loader, hybrid, proxy
	Version  string `json:"version"`
	Build    string `json:"build"`
	// Stable: the version is a release (false: snapshot, pre-release, rc)
	Stable bool `json:"stable"`
}

func (s Side) label() string {
	n := s.Name
	if n == "" {
		n = s.Software
	}
	return n
}

// Consequence levels.
const (
	Info    = "info"
	Warning = "warning"
	Danger  = "danger"
)

// Consequence is one thing the change does.
type Consequence struct {
	Level  string `json:"level"`
	Code   string `json:"code"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

// Directions of a Minecraft version change.
const (
	DirSame      = "same"
	DirUpgrade   = "upgrade"
	DirDowngrade = "downgrade"
	DirUnknown   = "unknown"
)

// Verdict is what the rules say about a change.
type Verdict struct {
	Consequences []Consequence `json:"consequences"`
	Direction    string        `json:"direction"`
	// Downgrade must be confirmed separately (confirm_downgrade).
	Downgrade bool `json:"downgrade"`
	// Risky: a Danger consequence other than the downgrade; confirm_risks.
	Risky bool `json:"risky"`
	// Blockers make the change impossible as asked.
	Blockers []string `json:"blockers"`
	// AddonsCarry: plugins or mods stay in the same folder and are loaded by
	// the new software, so checking them for the target makes sense.
	AddonsCarry bool `json:"addons_carry"`
}

func (v *Verdict) add(level, code, title, detail string) {
	v.Consequences = append(v.Consequences, Consequence{Level: level, Code: code, Title: title, Detail: detail})
	if level == Danger && code != "downgrade" {
		v.Risky = true
	}
}

func pluginFam(f string) bool { return f == FamBukkit || f == FamFolia }
func modFam(f string) bool {
	return f == FamFabric || f == FamQuilt || f == FamForge || f == FamNeoForge
}
func fabricLike(f string) bool { return f == FamFabric || f == FamQuilt }
func forgeLike(f string) bool  { return f == FamForge || f == FamNeoForge }

// Judge applies the rules to a change from one side to the other.
func Judge(from, to Side) Verdict {
	v := Verdict{Consequences: []Consequence{}, Blockers: []string{}}
	ff, tf := Family(from.Software, from.Kind), Family(to.Software, to.Kind)
	fromProxy, toProxy := from.Kind == "proxy", to.Kind == "proxy"

	switch {
	case notJava[strings.ToLower(to.Software)]:
		v.Blockers = append(v.Blockers, to.label()+" is not a Java Edition server; worlds and plugins cannot move to it.")
	case fromProxy != toProxy:
		if fromProxy {
			v.Blockers = append(v.Blockers, "This server is a proxy; it can only change to another proxy. Create a new server for "+to.label()+".")
		} else {
			v.Blockers = append(v.Blockers, to.label()+" is a proxy, not a game server. Create a new server for it.")
		}
	case strings.EqualFold(from.Software, to.Software) && from.Version == to.Version && (to.Build == "" || to.Build == from.Build):
		v.Blockers = append(v.Blockers, "The server already runs "+from.label()+" "+from.Version+(buildNote(from.Build))+". Use Reinstall to download it again.")
	}
	if len(v.Blockers) > 0 {
		v.Direction = DirUnknown
		return v
	}

	family(&v, from, to, ff, tf)
	if !fromProxy {
		direction(&v, from, to)
	} else {
		v.Direction = DirUnknown
		if c, ok := CompareMC(to.Version, from.Version); ok {
			v.Direction = dirOf(c)
		}
	}
	if !to.Stable && !toProxy {
		v.add(Warning, "unstable", to.Version+" is not a release",
			"Snapshots, pre-releases and release candidates can damage worlds, and few plugins or mods support them. Use them on a test server.")
	}
	return v
}

func buildNote(b string) string {
	if b == "" || b == "latest" {
		return ""
	}
	return " (build " + b + ")"
}

const netherEndLayout = "Paper and other Bukkit servers keep the Nether in world_nether/ and the End in world_the_end/; vanilla and mod loaders keep them inside world/ (DIM-1, DIM1). "

func family(v *Verdict, from, to Side, ff, tf string) {
	fl, tl := from.label(), to.label()
	if strings.EqualFold(from.Software, to.Software) {
		v.AddonsCarry = ff != FamVanilla && ff != FamOther && ff != FamHybrid
		return
	}
	switch {
	// ---- proxies ----
	case ff == FamVelocity && tf == FamBungee || ff == FamBungee && tf == FamVelocity:
		v.add(Danger, "proxy_plugins", "Proxy plugins are not compatible",
			fmt.Sprintf("%s and %s plugins are written for different APIs: none of the jars in plugins/ load. Player info forwarding also works differently (Velocity's modern forwarding against BungeeCord IP forwarding), so the backend servers' forwarding settings must be changed too.", fl, tl))
	case ff == FamBungee && tf == FamBungee:
		v.AddonsCarry = true
		v.add(Info, "bungee_fork", "Waterfall is a fork of BungeeCord", "BungeeCord plugins run on both. Waterfall-only settings in waterfall.yml are ignored by BungeeCord.")

	// ---- Bukkit and Folia ----
	case ff == FamBukkit && tf == FamBukkit:
		v.AddonsCarry = true
		bukkitToBukkit(v, from, to)
	case ff == FamBukkit && tf == FamFolia:
		v.AddonsCarry = true
		v.add(Danger, "folia_plugins", "Most plugins do not run on Folia",
			"Folia runs regions of the world on separate threads. It loads only plugins that declare Folia support (folia-supported: true), and plugins that do not are skipped. Check every plugin before switching; Craterium lists Folia versions below where it can find them.")
		v.add(Info, "folia_config", "Folia changes how the world ticks",
			"Some vanilla mechanics that need the whole world on one thread behave differently on Folia, and parts of Paper's configuration do not apply.")
	case ff == FamFolia && tf == FamBukkit:
		v.AddonsCarry = true
		v.add(Info, "folia_to_paper", "Leaving Folia", "Plugins made for Folia usually also run on "+tl+", and plugins that Folia skipped load again.")
	case ff == FamFolia && tf == FamFolia:
		v.AddonsCarry = true

	// ---- vanilla ----
	case pluginFam(ff) && tf == FamVanilla:
		v.add(Danger, "plugins_dropped", "Plugins stop working",
			"Vanilla does not load plugins. The jars in plugins/ stay on disk but stop working, and so does everything they did: permissions, protections, economy, worlds managed by plugins.")
		v.add(Danger, "nether_end_layout", "The Nether and the End would start over",
			netherEndLayout+"Unless world_nether/DIM-1 and world_the_end/DIM1 are moved back into world/ by hand, vanilla generates a new Nether and End.")
	case ff == FamVanilla && pluginFam(tf):
		v.add(Warning, "world_converted", "The world is converted on the first start",
			"On its first start "+tl+" moves the Nether and the End out of world/ into world_nether/ and world_the_end/. Going back to vanilla later means moving them back by hand, or restoring the backup taken now.")
		v.add(Info, "paper_mechanics", tl+" changes some vanilla mechanics",
			"Paper fixes some duplication and TNT glitches that technical players use, and it has its own config files (config/paper-*.yml) where most of them can be turned back on.")
		if tf == FamFolia {
			v.add(Info, "folia_config", "Folia changes how the world ticks",
				"Some vanilla mechanics that need the whole world on one thread behave differently on Folia.")
		}
	case ff == FamVanilla && modFam(tf):
		v.add(Info, "vanilla_to_mods", "The world loads as it is", tl+" loads mods from mods/, which starts empty. Server-side mods that change world generation only affect chunks generated from now on.")
	case modFam(ff) && tf == FamVanilla:
		v.add(Danger, "mods_dropped", "Mods stop loading",
			"Vanilla loads no mods. Blocks, items and entities that came from mods are removed from the world the first time it loads without them; only the backup brings them back.")

	// ---- plugins and mods ----
	case pluginFam(ff) && modFam(tf):
		v.add(Danger, "plugins_dropped", "Plugins stop working",
			tl+" is a mod loader and does not load Bukkit plugins: plugins/ is ignored. Mods go into mods/, which starts empty. Everything the plugins did (permissions, protections, economy) stops.")
		v.add(Danger, "nether_end_layout", "The Nether and the End would start over",
			netherEndLayout+"Unless they are moved back into world/ by hand, "+tl+" generates a new Nether and End.")
	case modFam(ff) && pluginFam(tf):
		v.add(Danger, "mods_dropped", "Mods stop loading",
			tl+" loads Bukkit plugins, not mods: mods/ is ignored. Blocks, items and entities from mods are removed from the world the first time it loads without them.")
		v.add(Warning, "world_converted", "The world is converted on the first start",
			"On its first start "+tl+" moves the Nether and the End out of world/ into world_nether/ and world_the_end/.")

	// ---- mod loaders ----
	case ff == FamFabric && tf == FamQuilt:
		v.AddonsCarry = true
		v.add(Info, "fabric_to_quilt", "Quilt loads most Fabric mods", "Most Fabric mods work on Quilt, but not all; check the list below.")
	case ff == FamQuilt && tf == FamFabric:
		v.AddonsCarry = true
		v.add(Warning, "quilt_to_fabric", "Quilt-only mods stop loading", "Fabric loads Fabric mods but not mods made only for Quilt.")
	case fabricLike(ff) && forgeLike(tf) || forgeLike(ff) && fabricLike(tf):
		v.add(Danger, "mods_incompatible", "The mods are not compatible",
			fmt.Sprintf("%s and %s mods are built for different loaders: none of the mods in mods/ load on %s. You need the %s versions of your mods; blocks, items and entities from mods that are missing are removed from the world.", fl, tl, tl, tl))
	case forgeLike(ff) && forgeLike(tf):
		v.add(Danger, "mods_incompatible", "Forge and NeoForge mods are separate builds",
			"Since Minecraft 1.20.2 Forge and NeoForge mods are built separately; most mods in mods/ will not load on "+tl+". Blocks, items and entities from mods that are missing are removed from the world.")

	default:
		v.add(Warning, "unpredictable", "Craterium cannot predict this change",
			fmt.Sprintf("Changing from %s to %s is not something Craterium knows the rules for. Check your plugins, mods and world yourself after the change; the backup is the way back.", fl, tl))
	}
}

func bukkitToBukkit(v *Verdict, from, to Side) {
	f, t := strings.ToLower(from.Software), strings.ToLower(to.Software)
	fl, tl := from.label(), to.label()
	switch {
	case t == "spigot":
		v.add(Warning, "paper_api", "Plugins that need Paper do not load on Spigot",
			"Spigot runs Bukkit and Spigot plugins only. Plugins that use Paper's API (many modern ones do) stop working, and Paper's settings in config/paper-*.yml are ignored.")
	case f == "spigot":
		v.add(Info, "spigot_to_paper", tl+" runs Spigot plugins", tl+" is built on Paper, which runs Bukkit and Spigot plugins. It adds its own config files (config/paper-*.yml).")
	case f == "paper" && t == "purpur":
		v.add(Info, "paper_to_purpur", "Purpur is built on Paper", "Paper plugins keep working. Purpur adds purpur.yml with extra gameplay options; its defaults behave like Paper.")
	case f == "purpur" && t == "paper":
		v.add(Warning, "purpur_to_paper", "Purpur's extra options are ignored",
			"Settings in purpur.yml no longer apply, and the few plugins that need Purpur's own API stop working. Plugins for Paper keep working.")
	case f == "paper" || t == "paper":
		v.add(Info, "paper_fork", fl+" and "+tl+" are both Paper-based", "Paper plugins usually keep working. Settings in the fork's own config files no longer apply on "+tl+".")
	default:
		v.add(Warning, "paper_fork", fl+" and "+tl+" are different Paper forks",
			"Paper plugins usually keep working, but settings and API that only "+fl+" has no longer apply.")
	}
}

func dirOf(c int) string {
	switch {
	case c < 0:
		return DirDowngrade
	case c > 0:
		return DirUpgrade
	}
	return DirSame
}

func direction(v *Verdict, from, to Side) {
	c, ok := CompareMC(to.Version, from.Version)
	if !ok {
		v.Direction = DirUnknown
		v.add(Warning, "direction_unknown", "Craterium cannot tell whether this is an upgrade",
			fmt.Sprintf("%s and %s cannot be compared (snapshot names do not say which release they belong to). If %s is older, the world may not load or may lose data.", from.Version, to.Version, to.Version))
		return
	}
	v.Direction = dirOf(c)
	switch v.Direction {
	case DirDowngrade:
		v.Downgrade = true
		v.add(Danger, "downgrade", fmt.Sprintf("Downgrade from %s to %s", from.Version, to.Version),
			fmt.Sprintf("Minecraft does not support opening a world in an older version than it was last saved with. %s may refuse to load the world, or load it and lose chunks, blocks, items and player data that %s added. The way back is restoring the backup taken before the change, not changing the version again.", to.Version, from.Version))
	case DirSame:
		if strings.EqualFold(from.Software, to.Software) {
			v.add(Info, "build", "Only the build changes", fmt.Sprintf("Minecraft stays at %s; only %s's build changes.", to.Version, to.label()))
		}
	case DirUpgrade:
		v.add(Info, "upgrade", fmt.Sprintf("The world is upgraded to %s", to.Version),
			fmt.Sprintf("The first start converts the world to %s. After that, %s cannot open it any more; the backup taken now is the way back.", to.Version, from.Version))
	}
}

// ---- Minecraft version order ----

// mcVersion is a parsed release, pre-release, release candidate or new-style
// snapshot: 1.21.4, 1.21.5-pre1, 1.21.5-rc1, 1.14 Pre-Release 1, 26.1,
// 26.1.2, 26.1-snapshot-1, 26.4-pre-2, 26.4-rc-1.
type mcVersion struct {
	nums  [3]int // 1.21.4 → 1, 21, 4; 26.1.2 → 26, 1, 2
	stage int    // 0 snapshot, 1 pre-release, 2 release candidate, 3 release
	n     int    // number of the snapshot, pre-release or rc
}

var (
	releaseRe = regexp.MustCompile(`^(\d+)\.(\d+)(?:\.(\d+))?(?:(?:-|\s+|_)?(snapshot|pre-release|pre|rc)(?:-|\s+)?(\d+))?$`)
	// weekly snapshots of the old scheme: 25w14a
	weeklyRe = regexp.MustCompile(`^(\d{2})w(\d{2})([a-z])$`)
)

func parseMC(s string) (mcVersion, bool) {
	m := releaseRe.FindStringSubmatch(strings.ToLower(strings.TrimSpace(s)))
	if m == nil {
		return mcVersion{}, false
	}
	var v mcVersion
	for i := 0; i < 3; i++ {
		if m[i+1] != "" {
			v.nums[i], _ = strconv.Atoi(m[i+1])
		}
	}
	// 1.x is the old scheme; the new one starts at 26 (the year); anything
	// else (0.30, 2.0 April fools) is not a version Craterium can order
	if v.nums[0] != 1 && v.nums[0] < 20 {
		return mcVersion{}, false
	}
	v.stage = 3
	switch m[4] {
	case "snapshot":
		v.stage = 0
	case "pre", "pre-release":
		v.stage = 1
	case "rc":
		v.stage = 2
	}
	if m[5] != "" {
		v.n, _ = strconv.Atoi(m[5])
	}
	return v, true
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// CompareMC orders two Minecraft versions: -1 when a is older than b, 0 when
// equal, 1 when newer. ok is false when they cannot be ordered (weekly
// snapshots against releases, April fools versions, alphas and betas). The
// old scheme (1.21.10) sorts before the new one (26.1): 26.1 > 1.21.10.
func CompareMC(a, b string) (c int, ok bool) {
	if a == b {
		return 0, true
	}
	if wa, wb := weeklyRe.FindStringSubmatch(strings.ToLower(a)), weeklyRe.FindStringSubmatch(strings.ToLower(b)); wa != nil || wb != nil {
		if wa == nil || wb == nil {
			return 0, false
		}
		return strings.Compare(wa[1]+wa[2]+wa[3], wb[1]+wb[2]+wb[3]), true
	}
	va, oka := parseMC(a)
	vb, okb := parseMC(b)
	if !oka || !okb {
		return 0, false
	}
	for i := 0; i < 3; i++ {
		if c := cmpInt(va.nums[i], vb.nums[i]); c != 0 {
			return c, true
		}
	}
	if c := cmpInt(va.stage, vb.stage); c != 0 {
		return c, true
	}
	return cmpInt(va.n, vb.n), true
}

// StableMC reports whether a version string looks like a release (1.21.4,
// 26.1.2), not a snapshot, pre-release or release candidate.
func StableMC(s string) bool {
	v, ok := parseMC(s)
	return ok && v.stage == 3
}
