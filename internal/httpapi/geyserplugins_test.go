package httpapi

import "testing"

func TestGeyserJarRe(t *testing.T) {
	for name, want := range map[string]bool{
		"Geyser-Spigot.jar": true, "Geyser-Spigot(6).jar": true, "geyser-fabric-2.12.jar": true, "Geyser-NeoForge.jar": true,
		"Geyser.jar": true, "geyser-2.12.1.jar": true, "Geyser-BungeeCord.jar": true,
		"Geyser-Spigot.jar.disabled": false, "floodgate-spigot.jar": false, "GeyserUpdater.jar": false,
		"GeyserSkinManager-Spigot.jar": false, "geyserutils-spigot.jar": false,
	} {
		if got := geyserJarRe.MatchString(name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestGeyserConfigPort(t *testing.T) {
	for in, want := range map[string]int{
		"bedrock:\n  port: 19140\n":                            19140,
		"bedrock:\n  port: 19140\n  clone-remote-port: true\n": 25565,
		"": 19132, ":::": 19132,
	} {
		if got := geyserConfigPort([]byte(in), 25565); got != want {
			t.Errorf("%q: %d, want %d", in, got, want)
		}
	}
}
