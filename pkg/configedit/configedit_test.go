package configedit

import (
	"strings"
	"testing"
)

const props = `#Minecraft server properties
#Tue Nov 11 12:00:00 CET 2026
motd=A Minecraft Server
max-players=20
online-mode=true
server-port=30001
`

func TestPropertiesRoundTrip(t *testing.T) {
	out, err := Apply("server.properties", []byte(props), map[string]any{
		"motd":        "§aHello\\nWorld",
		"max-players": float64(50),
		"online-mode": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"#Minecraft server properties", `motd=\u00A7aHello\\nWorld`, "max-players=50", "online-mode=false", "server-port=30001"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	// read back: escapes decode to the same text
	for _, e := range ParseProperties(out) {
		if e.Key == "motd" && e.Value != "§aHello\\nWorld" {
			t.Errorf("motd round trip: %q", e.Value)
		}
	}
}

func TestManagedKeysRejected(t *testing.T) {
	if _, err := Apply("server.properties", []byte(props), map[string]any{"server-port": float64(25565)}); err == nil {
		t.Fatal("managed key accepted")
	}
	if _, err := Apply("server.properties", []byte(props), map[string]any{"max-players": float64(0)}); err == nil {
		t.Fatal("out-of-range value accepted")
	}
	if _, err := Apply("server.properties", []byte(props), map[string]any{"made-up-key": "x"}); err == nil {
		t.Fatal("unknown key accepted")
	}
}

const yml = `# Bukkit config
settings:
  # whether the end is on
  allow-end: true
  connection-throttle: 4000
  shutdown-message: Server closed
spawn-limits:
  monsters: 70
anticheat:
  anti-xray:
    engine-mode: 1
`

func TestYAMLKeepsComments(t *testing.T) {
	out, err := Apply("bukkit.yml", []byte(yml), map[string]any{
		"settings.allow-end":              false,
		"spawn-limits.monsters":           float64(40),
		"settings.shutdown-message":       "Back soon: maintenance",
		"anticheat.anti-xray.engine-mode": float64(2),
	})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"# Bukkit config", "# whether the end is on", "allow-end: false", "monsters: 40", "'Back soon: maintenance'", "engine-mode: 2", "connection-throttle: 4000"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
}

const tomlDoc = `# Velocity config
config-version = "2.7"
bind = "0.0.0.0:25565" # managed
motd = "<#09add3>A Velocity Server"
online-mode = true

[advanced]
# ms
compression-threshold = 256
haproxy-protocol = false
`

func TestTOMLLineEdit(t *testing.T) {
	out, err := Apply("velocity.toml", []byte(tomlDoc), map[string]any{
		"motd":                           `My "great" proxy`,
		"online-mode":                    false,
		"advanced.compression-threshold": float64(512),
	})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{"# Velocity config", `bind = "0.0.0.0:25565" # managed`, `motd = "My \"great\" proxy"`, "online-mode = false", "# ms", "compression-threshold = 512", "haproxy-protocol = false"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if _, err := Apply("velocity.toml", []byte(tomlDoc), map[string]any{"bind": "x"}); err == nil {
		t.Fatal("managed bind accepted")
	}
}

func TestBuildHidesMissingCuratedKeys(t *testing.T) {
	doc, err := Build("server.properties", []byte(props))
	if err != nil {
		t.Fatal(err)
	}
	if !doc.Curated || !doc.Enhanced {
		t.Fatal("server.properties should be curated and enhanced")
	}
	for _, sec := range doc.Sections {
		for _, f := range sec.Fields {
			if f.Key == "difficulty" {
				t.Fatal("difficulty is not in the file and must not be shown")
			}
			if f.Key == "max-players" && f.Value != int64(20) {
				t.Fatalf("max-players value %v (%T)", f.Value, f.Value)
			}
		}
	}
}
