package geyser

import (
	"fmt"
	"strconv"
	"strings"
)

// ConfigVersion is the config-version of the layout Config writes (Geyser
// 2.12). A newer Geyser migrates it on load.
const ConfigVersion = 12

// KeyFile is Floodgate's key next to Geyser's config.
const KeyFile = "key.pem"

// Config is Geyser's config.yml for the panel: Bedrock players on s.Port,
// Java connections to the proxy's Geyser listener on 127.0.0.1:proxyPort
// with a PROXY header and the hostname the player typed, Floodgate auth.
// Everything not set here keeps Geyser's default.
func Config(s Settings, proxyPort int, serverName string) []byte {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	w("# Written by Craterium on every start of Geyser: change these settings in")
	w("# the panel (Settings, Bedrock). Edits here are overwritten.")
	w("bedrock:")
	w("  address: 0.0.0.0")
	w("  port: %d", s.Port)
	webrtc := 0
	if s.MediaPort() != s.Port {
		webrtc = s.MediaPort()
	}
	w("  webrtc-port: %d", webrtc)
	w("  transport: %s", s.Transport)
	w("java:")
	// the built-in proxy routes every Bedrock player by the name they typed
	w("  address: 127.0.0.1")
	w("  port: %d", proxyPort)
	w("  auth-type: floodgate")
	w("  forward-hostname: true")
	w("motd:")
	// the proxy answers Geyser's pings with the panel's MOTD and player count
	// (Settings, Bedrock); changes apply without restarting Geyser
	w("  passthrough-motd: true")
	w("  passthrough-player-counts: true")
	w("  ping-passthrough-interval: 3")
	w("gameplay:")
	w("  server-name: %s", yamlString(serverName))
	// privacy: no player addresses in Geyser's log, no bStats
	w("log-player-ip-addresses: false")
	w("enable-metrics: false")
	w("advanced:")
	w("  floodgate-key-file: %s", KeyFile)
	w("  java:")
	w("    use-haproxy-protocol: true")
	w("config-version: %d", ConfigVersion)
	return []byte(b.String())
}

// yamlString quotes s for YAML (a double-quoted scalar).
func yamlString(s string) string {
	return strconv.Quote(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s))
}
