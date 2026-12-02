// Package geyser runs the panel's one central Geyser (GeyserMC standalone),
// so Bedrock players can join the panel's Java servers.
//
// Geyser listens for Bedrock players on the panel host (UDP/TCP 19132 by
// default) and connects to the built-in proxy's Geyser listener on loopback,
// with a PROXY protocol header carrying the player's address and the
// hostname the player typed in the handshake (forward-hostname). The proxy
// then routes, wakes, bans and counts Bedrock players like Java ones. Servers
// take Bedrock players once Floodgate is installed with the panel's shared
// key (auth-type floodgate); see docs/decisions.md, "Bedrock players".
package geyser

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Craterium/Craterium/internal/store"
)

// Setting keys.
const (
	settingSettings = "geyser"         // Settings, JSON
	settingBuild    = "geyser_build"   // the installed Build, JSON
	settingApplied  = "geyser_applied" // fingerprint of what the running Geyser was started with
	settingListen   = "geyser_listen"  // port of the proxy's Geyser listener on 127.0.0.1
	settingKey      = "floodgate_key"  // the shared Floodgate key, hex; never sent to the browser
	settingLatest   = "geyser_latest"  // the newest build seen, JSON
	settingChecked  = "geyser_checked" // when the newest build was looked up (unix seconds)
	settingRuntime  = "geyser_runtime" // what the running Geyser was started with: native, docker:<network>
)

// Transports Geyser offers for Bedrock clients.
const (
	TransportBoth      = "both"      // RakNet (UDP Port) and NetherNet (UDP MediaPort)
	TransportNetherNet = "nethernet" // NetherNet only
)

// Settings are what an admin chooses in Settings, Bedrock (Geyser).
type Settings struct {
	Enabled bool `json:"enabled"`
	// Port is what Bedrock players type: RakNet on UDP and NetherNet's
	// built-in signaling on TCP.
	Port int `json:"port"`
	// Transport: both (default) or nethernet.
	Transport string `json:"transport"`
	// WebRTCPort is NetherNet's media port (UDP). 0: Port+1 with both
	// transports, Port with NetherNet only.
	WebRTCPort int `json:"webrtc_port"`
	// MOTD is the Bedrock server list entry, at most two lines ("" = the
	// panel's name).
	MOTD     string `json:"motd"`
	MemoryMB int    `json:"memory_mb"`
}

// Defaults are the settings before an admin saved any.
func Defaults() Settings {
	return Settings{Port: 19132, Transport: TransportBoth, MemoryMB: 1024}
}

// MediaPort is the UDP port NetherNet's media uses.
func (s Settings) MediaPort() int {
	switch {
	case s.WebRTCPort > 0:
		return s.WebRTCPort
	case s.Transport == TransportNetherNet:
		return s.Port
	default:
		return s.Port + 1
	}
}

// Validate checks values an admin entered.
func (s *Settings) Validate() error {
	s.MOTD = strings.TrimRight(strings.ReplaceAll(s.MOTD, "\r", ""), "\n ")
	switch {
	case s.Port < 1 || s.Port > 65535:
		return fmt.Errorf("the Bedrock port must be 1 to 65535")
	case s.Transport != TransportBoth && s.Transport != TransportNetherNet:
		return fmt.Errorf("the transport must be both or nethernet")
	case s.WebRTCPort < 0 || s.WebRTCPort > 65535:
		return fmt.Errorf("the NetherNet port must be 0 (automatic) to 65535")
	case s.Transport == TransportBoth && s.MediaPort() == s.Port:
		return fmt.Errorf("with RakNet and NetherNet, NetherNet needs its own UDP port")
	case s.MediaPort() > 65535:
		return fmt.Errorf("the NetherNet port would be above 65535; set it yourself")
	case strings.Count(s.MOTD, "\n") > 1 || utf8.RuneCountInString(s.MOTD) > 160:
		return fmt.Errorf("the MOTD is at most two lines and 160 characters")
	case s.MemoryMB < 256 || s.MemoryMB > 16384:
		return fmt.Errorf("give Geyser 256 MB to 16 GB of RAM")
	}
	return nil
}

// LoadSettings returns the saved settings, or the defaults.
func LoadSettings(ctx context.Context, st *store.Store) (Settings, error) {
	kv, err := st.Settings(ctx)
	if err != nil {
		return Settings{}, err
	}
	return settingsFrom(kv), nil
}

func settingsFrom(kv map[string]string) Settings {
	s := Defaults()
	if raw := kv[settingSettings]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &s)
	}
	if s.Transport == "" {
		s.Transport = TransportBoth
	}
	if s.MemoryMB == 0 {
		s.MemoryMB = 1024
	}
	return s
}

// SaveSettings stores s (validate first).
func SaveSettings(ctx context.Context, st *store.Store, s Settings) error {
	b, _ := json.Marshal(s)
	return st.SetSettings(ctx, map[string]string{settingSettings: string(b)})
}

// KeySize is the size of Floodgate's key: a raw AES-128 key (Floodgate's
// AesKeyProducer), stored as is in key.pem despite the name.
const KeySize = 16

var keyMu sync.Mutex // one key, also when two requests make it at once

// FloodgateKey returns the panel's shared Floodgate key, made on first use.
// Geyser and every server with Bedrock players get the same key; it stays
// on the server side (never in an API answer).
func FloodgateKey(ctx context.Context, st *store.Store) ([]byte, error) {
	keyMu.Lock()
	defer keyMu.Unlock()
	kv, err := st.Settings(ctx)
	if err != nil {
		return nil, err
	}
	if k, err := hex.DecodeString(kv[settingKey]); err == nil && len(k) == KeySize {
		return k, nil
	}
	k := make([]byte, KeySize)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := st.SetSettings(ctx, map[string]string{settingKey: hex.EncodeToString(k)}); err != nil {
		return nil, err
	}
	return k, nil
}

// Listen opens the proxy's listener for Geyser on 127.0.0.1. The port is kept
// in the settings, so a Geyser that outlived the panel finds it again; when
// it is taken, another port is picked (Geyser is then restarted with it,
// since its config changed).
func Listen(ctx context.Context, st *store.Store) (net.Listener, error) {
	kv, err := st.Settings(ctx)
	if err != nil {
		return nil, err
	}
	if p, err := strconv.Atoi(kv[settingListen]); err == nil && p > 0 && p < 65536 {
		if ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(p))); err == nil {
			return ln, nil
		}
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := st.SetSettings(ctx, map[string]string{settingListen: strconv.Itoa(port)}); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}
