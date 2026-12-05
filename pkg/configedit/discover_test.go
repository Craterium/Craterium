package configedit

import (
	"path"
	"slices"
	"strings"
	"testing"
)

func TestFormatOf(t *testing.T) {
	for p, want := range map[string]string{
		"server.properties":                 "properties",
		"plugins/Essentials/config.yml":     "yaml",
		"plugins/x/config.yaml":             "yaml",
		"velocity.toml":                     "toml",
		"plugins/dynmap/configuration.txt":  "yaml",
		"plugins/other/configuration.txt":   "",
		"plugins/BlueMap/core.conf":         "hocon",
		"plugins/bluemap/maps/world.conf":   "hocon",
		"config/bluemap/webserver.conf":     "hocon",
		"plugins/Other/settings.conf":       "",
		"config/other.conf":                 "",
		"plugins/BlueMap/web/settings.json": "",
	} {
		if got := FormatOf(p); got != want {
			t.Errorf("FormatOf(%s) = %q, want %q", p, got, want)
		}
	}
}

func TestSchemaAlsoPaths(t *testing.T) {
	for _, p := range []string{"plugins/Geyser-Velocity/config.yml", "config/floodgate/config.yml", "plugins/BlueMap/maps/world_the_end.conf", "config/bluemap/core.conf"} {
		if SchemaFor(p) == nil {
			t.Errorf("%s has no schema", p)
		}
	}
	if s := SchemaFor("plugins/BlueMap/maps/world_the_end.conf"); s.titleFor("plugins/BlueMap/maps/world_the_end.conf") != "BlueMap map (world_the_end)" {
		t.Errorf("map title %q", s.titleFor("plugins/BlueMap/maps/world_the_end.conf"))
	}
	if s := SchemaFor("plugins/Geyser-Velocity/config.yml"); s.titleFor("plugins/Geyser-Velocity/config.yml") != s.Title {
		t.Errorf("Geyser title %q", s.titleFor("plugins/Geyser-Velocity/config.yml"))
	}
	ok := Schema{ID: "x", File: "plugins/X/config.yml", Also: []string{"config/x/config.yml"}, Format: "yaml", Title: "X"}
	if err := checkSchema(&ok); err != nil {
		t.Fatal(err)
	}
	for name, also := range map[string][]string{
		"absolute":     {"/plugins/X/a.yml"},
		"parent":       {"../a.yml"},
		"unclean":      {"plugins/X/../a.yml"},
		"empty":        {""},
		"other format": {"plugins/X/config.toml"},
		"not editable": {"plugins/X/config.json"},
		"same as file": {"plugins/X/config.yml"},
		"listed twice": {"a.yml", "a.yml"},
	} {
		s := ok
		s.Also = also
		if err := checkSchema(&s); err == nil {
			t.Errorf("%s: accepted %v", name, also)
		}
	}
}

func TestDiscover(t *testing.T) {
	present := map[string]bool{}
	dirs := map[string][]string{}
	for _, p := range []string{
		"server.properties", "bukkit.yml", "config/paper-global.yml", "ops.json", "config/other.yml",
		"config/floodgate/config.yml",
		"plugins/Geyser-Velocity/config.yml", "plugins/Essentials/config.yml", "plugins/Essentials/messages.yml",
		"plugins/Other/config.yaml", "plugins/Toml/config.toml", "plugins/Toml/data.toml",
		"plugins/BlueMap/core.conf", "plugins/BlueMap/maps/world.conf", "plugins/BlueMap/maps/creative.conf",
		"plugins/dynmap/configuration.txt",
	} {
		present[p] = true
		if strings.HasPrefix(p, "plugins/") && strings.Count(p, "/") == 2 {
			dirs["plugins/*"] = append(dirs["plugins/*"], p)
		}
		dirs[path.Dir(p)] = append(dirs[path.Dir(p)], p)
	}
	got := Discover(func(p string) bool { return present[p] }, func(dir string) []string { return dirs[dir] })
	type row struct {
		path, title     string
		curated, plugin bool
	}
	var rows []row
	for _, l := range got {
		rows = append(rows, row{l.Path, l.Title, l.Curated, l.Plugin})
	}
	want := []row{
		{"server.properties", "Server properties", true, false},
		{"bukkit.yml", "Bukkit", true, false},
		{"config/paper-global.yml", "Paper (global)", true, false},
		{"config/other.yml", "other.yml", false, false},
		{"config/floodgate/config.yml", "Floodgate", true, true},
		{"plugins/BlueMap/core.conf", "BlueMap", true, true},
		{"plugins/BlueMap/maps/creative.conf", "BlueMap map (creative)", false, true},
		{"plugins/BlueMap/maps/world.conf", "BlueMap map (world)", true, true},
		{"plugins/Essentials/config.yml", "EssentialsX", true, true},
		{"plugins/Geyser-Velocity/config.yml", "Geyser", true, true},
		{"plugins/Other/config.yaml", "Other", false, true},
		{"plugins/Toml/config.toml", "Toml", false, true},
		{"plugins/dynmap/configuration.txt", "Dynmap", true, true},
	}
	if !slices.Equal(rows, want) {
		t.Errorf("Discover:\n got %v\nwant %v", rows, want)
	}
}
