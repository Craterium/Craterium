// Package phpmyadmin runs the panel's optional phpMyAdmin (Settings,
// Database): one container on the panel host, reached only through a small
// gate in the panel that listens on its own port, so phpMyAdmin never shares
// the panel's origin (its JavaScript could otherwise call the panel's API
// with the user's session).
//
// The panel hands out one-time tokens (60 s, single use) bound to a user and
// to one server's database. The gate redeems a token, logs the browser into
// phpMyAdmin with that server's own database user (phpMyAdmin's "signon"
// authentication; never root), and from then on proxies requests only for a
// valid gate session whose user still has the database right. See
// docs/decisions.md, "Databases".
package phpmyadmin

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"github.com/Craterium/Craterium/internal/store"
)

// Setting keys.
const (
	settingSettings = "phpmyadmin"         // Settings, JSON
	settingSecrets  = "phpmyadmin_secrets" // signon secret and blowfish secret, JSON; never sent to the browser
)

// Settings are what an admin chooses in Settings, Database.
type Settings struct {
	Enabled bool `json:"enabled"`
	// Port is where the gate listens (on the panel's listen address). 0: the
	// panel's port + 1.
	Port int `json:"port"`
	// PublicURL is how browsers reach the gate, e.g. https://db.example.com
	// behind a reverse proxy. "": the panel's public URL with Port.
	PublicURL string `json:"public_url"`
}

// Validate checks values an admin entered.
func (s *Settings) Validate(panelAddr string) error {
	s.PublicURL = strings.TrimRight(strings.TrimSpace(s.PublicURL), "/")
	if s.Port != 0 && (s.Port < 1024 || s.Port > 65535) {
		return fmt.Errorf("the phpMyAdmin port must be 1024 to 65535")
	}
	if p := portOf(panelAddr); p != 0 && s.EffectivePort(panelAddr) == p {
		return fmt.Errorf("phpMyAdmin needs its own port, not the panel's")
	}
	if s.PublicURL != "" {
		u, err := url.Parse(s.PublicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("the public URL must look like https://db.example.com (no path)")
		}
	}
	return nil
}

// EffectivePort is the gate's port.
func (s Settings) EffectivePort(panelAddr string) int {
	if s.Port != 0 {
		return s.Port
	}
	if p := portOf(panelAddr); p != 0 && p < 65535 {
		return p + 1
	}
	return 8421
}

// ListenAddr is the gate's listen address: the panel's host with the gate's port.
func (s Settings) ListenAddr(panelAddr string) string {
	host, _, err := net.SplitHostPort(panelAddr)
	if err != nil {
		host = ""
	}
	return net.JoinHostPort(host, strconv.Itoa(s.EffectivePort(panelAddr)))
}

// URL is where browsers open phpMyAdmin: PublicURL, or the panel's public
// URL's host with the gate's port.
func (s Settings) URL(panelAddr, panelURL string) string {
	if s.PublicURL != "" {
		return s.PublicURL
	}
	u, err := url.Parse(panelURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + net.JoinHostPort(u.Hostname(), strconv.Itoa(s.EffectivePort(panelAddr)))
}

func portOf(addr string) int {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	n, _ := strconv.Atoi(p)
	return n
}

// LoadSettings returns the saved settings, or the defaults (off).
func LoadSettings(ctx context.Context, st *store.Store) (Settings, error) {
	kv, err := st.Settings(ctx)
	if err != nil {
		return Settings{}, err
	}
	var s Settings
	if raw := kv[settingSettings]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &s)
	}
	return s, nil
}

// SaveSettings stores s (validate first).
func SaveSettings(ctx context.Context, st *store.Store, s Settings) error {
	b, _ := json.Marshal(s)
	return st.SetSettings(ctx, map[string]string{settingSettings: string(b)})
}
