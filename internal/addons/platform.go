// Package addons finds plugins and mods on Modrinth (API v2) and Hangar
// (PaperMC, API v1) for a server, renders their descriptions without HTML and
// proxies their images, so the browser never talks to a third party. The
// files themselves are downloaded by the server's node (pkg/fileops,
// addons.fetch), with the hashes this package gets from the API.
package addons

import "strings"

// Sources.
const (
	Modrinth = "modrinth"
	Hangar   = "hangar"
)

// Platform is what a server can load: plugins or mods, for which loaders and
// Minecraft version.
type Platform struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason,omitempty"` // why not supported
	Kind      string `json:"kind"`             // plugin, mod
	Dir       string `json:"dir"`              // plugins, mods
	Label     string `json:"label"`            // Plugins, Mods
	// Loaders are Modrinth loader names that run on this server, best first.
	Loaders []string `json:"loaders"`
	// Hangar is the Hangar platform (PAPER, VELOCITY, WATERFALL), "" when
	// Hangar has nothing for this software.
	Hangar string `json:"hangar,omitempty"`
	// GameVersion filters versions; "" for proxies, whose plugins do not
	// depend on the Minecraft version.
	GameVersion string   `json:"game_version,omitempty"`
	Sources     []string `json:"sources"`
}

// For maps a server's software (Craterium API id), kind and Minecraft
// version to what it can load.
func For(software, kind, mcVersion string) Platform {
	plugins := func(loaders []string, hangar string) Platform {
		p := Platform{Supported: true, Kind: "plugin", Dir: "plugins", Label: "Plugins", Loaders: loaders, Hangar: hangar, GameVersion: mcVersion, Sources: []string{Modrinth}}
		if hangar != "" {
			p.Sources = append(p.Sources, Hangar)
		}
		return p
	}
	mods := func(loaders ...string) Platform {
		return Platform{Supported: true, Kind: "mod", Dir: "mods", Label: "Mods", Loaders: loaders, GameVersion: mcVersion, Sources: []string{Modrinth}}
	}
	var p Platform
	switch strings.ToLower(software) {
	case "paper", "pufferfish", "leaf", "leaves":
		p = plugins([]string{"paper", "spigot", "bukkit"}, "PAPER")
	case "purpur":
		p = plugins([]string{"purpur", "paper", "spigot", "bukkit"}, "PAPER")
	case "folia", "canvas":
		// Folia runs only plugins made for it; Hangar has no Folia platform
		p = plugins([]string{"folia"}, "")
	case "spigot":
		p = plugins([]string{"spigot", "bukkit"}, "")
	case "velocity":
		p = plugins([]string{"velocity"}, "VELOCITY")
	case "waterfall":
		p = plugins([]string{"waterfall", "bungeecord"}, "WATERFALL")
	case "bungeecord":
		p = plugins([]string{"bungeecord"}, "")
	case "fabric":
		p = mods("fabric")
	case "quilt":
		p = mods("quilt", "fabric")
	case "forge":
		p = mods("forge")
	case "neoforge":
		p = mods("neoforge")
	case "vanilla":
		return Platform{Reason: "Vanilla servers cannot load plugins or mods. Use Paper for plugins, or Fabric or NeoForge for mods.", Label: "Plugins", Loaders: []string{}, Sources: []string{}}
	default:
		return Platform{Reason: "Installing plugins or mods is not supported for " + software + " yet.", Label: "Plugins", Loaders: []string{}, Sources: []string{}}
	}
	if kind == "proxy" {
		p.GameVersion = ""
	}
	return p
}

// Has reports whether source is offered for this platform.
func (p Platform) Has(source string) bool {
	for _, s := range p.Sources {
		if s == source {
			return true
		}
	}
	return false
}

// Fits reports whether any of loaders runs on this platform.
func (p Platform) Fits(loaders []string) bool {
	for _, l := range loaders {
		for _, m := range p.Loaders {
			if strings.EqualFold(l, m) {
				return true
			}
		}
	}
	return false
}

// Category is a search filter.
type Category struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func cats(ids ...string) []Category {
	out := make([]Category, len(ids))
	for i, id := range ids {
		name := strings.ReplaceAll(id, "_", " ")
		name = strings.ReplaceAll(name, "-", " ")
		out[i] = Category{ID: id, Name: strings.ToUpper(name[:1]) + name[1:]}
	}
	return out
}

// Categories of each source (Modrinth: GET /v2/tag/category, header
// "categories"; Hangar: the Category enum).
var Categories = map[string][]Category{
	Modrinth: cats("adventure", "cursed", "decoration", "economy", "equipment", "food", "game-mechanics", "library", "magic", "management",
		"minigame", "mobs", "optimization", "social", "storage", "technology", "transportation", "utility", "worldgen"),
	Hangar: cats("admin_tools", "chat", "dev_tools", "economy", "gameplay", "games", "protection", "role_playing", "world_management", "misc"),
}
