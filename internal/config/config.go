// Package config loads the panel configuration from a TOML file and
// CRATERIUM_<SECTION>_<KEY> environment variables (env wins).
package config

import (
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// EnvPrefix is prepended to every env override, e.g. CRATERIUM_SERVER_ADDR.
const EnvPrefix = "CRATERIUM"

// DefaultCrateriumAPI is the public Craterium API instance used for server software
// until an admin points the panel at another one.
const DefaultCrateriumAPI = "https://api.craterium.app"

// Template is the commented config written on first start.
//
//go:embed default.toml
var Template []byte

type Config struct {
	Server       Server       `toml:"server"`
	Data         Data         `toml:"data"`
	Auth         Auth         `toml:"auth"`
	LocalNode    LocalNode    `toml:"local_node"`
	CrateriumAPI CrateriumAPI `toml:"craterium_api"`
	Proxy        Proxy        `toml:"proxy"`
	SFTP         SFTP         `toml:"sftp"`
	Log          Log          `toml:"log"`
	LogShare     LogShare     `toml:"log_share"`
	Metrics      Metrics      `toml:"metrics"`
	Quota        Quota        `toml:"quota"`
}

// Quota is the per-server disk quota (internal/quota): the panel measures
// every server folder in the background and refuses its own writes beyond a
// server's quota. The quota itself is set per server (Settings, admins).
type Quota struct {
	// DefaultMB is the quota new servers get, in MB; 0 = unlimited.
	DefaultMB int `toml:"default_mb"`
	// WarnPercent: a server past this share of its quota triggers a
	// notification.
	WarnPercent int `toml:"warn_percent"`
	// CheckInterval is how often the folder of a server with a quota is
	// measured (servers near their quota more often, others less).
	CheckInterval Duration `toml:"check_interval"`
}

// LogShare uploads server logs to an mclo.gs-compatible paste service (the
// public one, or a self-hosted github.com/aternosorg/mclogs).
type LogShare struct {
	// URL is the service's API, e.g. "https://api.mclo.gs". "" turns sharing off.
	URL string `toml:"url"`
}

// Metrics serves Prometheus metrics at /metrics on the panel's address.
type Metrics struct {
	Enabled bool `toml:"enabled"`
	// Token must be sent as "Authorization: Bearer <token>". Required when
	// enabled: metrics name servers and players.
	Token string `toml:"token"`
}

// LocalNode makes the panel host a node too, without installing an agent.
type LocalNode struct {
	Enabled bool   `toml:"enabled"`
	Name    string `toml:"name"`
	// KeepServersRunning leaves servers up when the panel exits; the next panel
	// process reconnects to them. Off: servers are stopped gracefully with the panel.
	KeepServersRunning bool `toml:"keep_servers_running"`
	// DockerSocket is the Docker Engine socket for the Docker runtime ("" = DOCKER_HOST
	// or /var/run/docker.sock).
	DockerSocket string `toml:"docker_socket"`
	// DockerDataDir is the data dir as the Docker host sees it, when the panel itself
	// runs in a container (bind mounts are host paths). "" = the same as data.dir.
	DockerDataDir string `toml:"docker_data_dir"`
	// ImageRefreshDays: a start pulls a Docker server's image again in the
	// background when Craterium pulled it longer ago than this (the start
	// itself uses the local copy). 0 = never.
	ImageRefreshDays int `toml:"image_refresh_days"`
	// MemoryReserveMB: a start is refused unless all the RAM the server may
	// use plus this much is free. -1 = never refuse.
	MemoryReserveMB int `toml:"memory_reserve_mb"`
}

type Server struct {
	Addr string `toml:"addr"`
	// PublicURL is the address users open in the browser. Used for passkeys, cookies and
	// the agent install command. Empty means: the value saved during onboarding.
	PublicURL string `toml:"public_url"`
	// TrustedProxies may set X-Forwarded-For / X-Forwarded-Proto.
	TrustedProxies []string `toml:"trusted_proxies"`
}

type Data struct {
	Dir string `toml:"dir"`
}

type Auth struct {
	SessionTTL Duration `toml:"session_ttl"`
	// ExtraOrigins are additional browser origins allowed for passkeys and API writes,
	// e.g. the Vite dev server during development.
	ExtraOrigins []string `toml:"extra_origins"`
}

type CrateriumAPI struct {
	// URL is the default Craterium API. Admins can change it in the panel; that value wins.
	URL string `toml:"url"`
}

// Proxy is the built-in Minecraft proxy that routes players by hostname.
type Proxy struct {
	Enabled bool `toml:"enabled"`
	// Addr is where players connect, normally the Minecraft default port. A
	// port chosen in the web interface (Network) overrides this port.
	Addr string `toml:"addr"`
}

// SFTP is the panel's SFTP server. Each server opts in with a login of its own.
type SFTP struct {
	Enabled bool   `toml:"enabled"`
	Addr    string `toml:"addr"`
	// PublicHost is the host name or IP the UI tells people to connect to.
	// Empty: the panel's own host name. Set it when that name does not reach
	// port 2022, e.g. behind Cloudflare's proxy or a tunnel, which only pass
	// web traffic.
	PublicHost string `toml:"public_host"`
}

type Log struct {
	Level  string `toml:"level"`  // debug, info, warn, error
	Format string `toml:"format"` // text, json
}

// Duration is a time.Duration that reads "30s", "12h" etc. from TOML and env.
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalText(b []byte) error {
	v, err := time.ParseDuration(string(b))
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

// DefaultLogShareURL is the public mclo.gs API.
const DefaultLogShareURL = "https://api.mclo.gs"

func Defaults() Config {
	return Config{
		Server:       Server{Addr: ":8420"},
		Data:         Data{Dir: "data"},
		Auth:         Auth{SessionTTL: Duration{14 * 24 * time.Hour}},
		LocalNode:    LocalNode{Enabled: true, Name: "local", KeepServersRunning: true, ImageRefreshDays: 7, MemoryReserveMB: 512},
		CrateriumAPI: CrateriumAPI{URL: DefaultCrateriumAPI},
		Proxy:        Proxy{Enabled: true, Addr: ":25565"},
		SFTP:         SFTP{Enabled: true, Addr: ":2022"},
		Log:          Log{Level: "info", Format: "text"},
		LogShare:     LogShare{URL: DefaultLogShareURL},
		Quota:        Quota{WarnPercent: 90, CheckInterval: Duration{10 * time.Minute}},
	}
}

// Load reads path (if it exists), then applies env overrides and validates.
// A missing file is not an error: env and defaults are enough to run.
func Load(path string, environ []string) (Config, error) {
	cfg := Defaults()
	if path != "" {
		md, err := toml.DecodeFile(path, &cfg)
		switch {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return cfg, fmt.Errorf("%s: %w", path, err)
		default:
			if un := md.Undecoded(); len(un) > 0 {
				return cfg, fmt.Errorf("%s: unknown keys: %v", path, un)
			}
		}
	}
	if err := applyEnv(&cfg, environ); err != nil {
		return cfg, err
	}
	return cfg, cfg.Validate()
}

// WriteTemplate writes the commented default config to path unless it exists.
func WriteTemplate(path string) (bool, error) {
	if _, err := os.Stat(path); err == nil {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return false, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return false, err
	}
	defer f.Close()
	_, err = f.Write(Template)
	return err == nil, err
}

func (c *Config) Validate() error {
	var errs []error
	if c.Server.Addr == "" {
		errs = append(errs, errors.New("server.addr is empty"))
	}
	if c.Server.PublicURL != "" {
		if err := checkHTTPURL(c.Server.PublicURL); err != nil {
			errs = append(errs, fmt.Errorf("server.public_url: %w", err))
		}
		c.Server.PublicURL = strings.TrimRight(c.Server.PublicURL, "/")
	}
	for _, o := range c.Auth.ExtraOrigins {
		if err := checkHTTPURL(o); err != nil {
			errs = append(errs, fmt.Errorf("auth.extra_origins %q: %w", o, err))
		}
	}
	if c.CrateriumAPI.URL != "" {
		if err := checkHTTPURL(c.CrateriumAPI.URL); err != nil {
			errs = append(errs, fmt.Errorf("craterium_api.url: %w", err))
		}
		c.CrateriumAPI.URL = strings.TrimRight(c.CrateriumAPI.URL, "/")
	}
	if c.LogShare.URL != "" {
		if err := checkHTTPURL(c.LogShare.URL); err != nil {
			errs = append(errs, fmt.Errorf("log_share.url: %w", err))
		}
		c.LogShare.URL = strings.TrimRight(c.LogShare.URL, "/")
	}
	if c.Metrics.Enabled && len(c.Metrics.Token) < 16 {
		errs = append(errs, errors.New("metrics.token must be at least 16 characters when metrics are enabled"))
	}
	if c.Auth.SessionTTL.Duration < time.Minute {
		errs = append(errs, errors.New("auth.session_ttl must be at least 1m"))
	}
	if c.LocalNode.DockerDataDir != "" && !filepath.IsAbs(c.LocalNode.DockerDataDir) {
		errs = append(errs, errors.New("local_node.docker_data_dir must be an absolute path"))
	}
	if c.Quota.DefaultMB < 0 {
		errs = append(errs, errors.New("quota.default_mb must be 0 (unlimited) or more"))
	}
	if c.Quota.WarnPercent < 1 || c.Quota.WarnPercent > 100 {
		errs = append(errs, errors.New("quota.warn_percent must be 1 to 100"))
	}
	if c.Quota.CheckInterval.Duration < time.Minute || c.Quota.CheckInterval.Duration > 24*time.Hour {
		errs = append(errs, errors.New("quota.check_interval must be 1m to 24h"))
	}
	if c.LocalNode.ImageRefreshDays < 0 || c.LocalNode.ImageRefreshDays > 3650 {
		errs = append(errs, errors.New("local_node.image_refresh_days must be 0 (never) to 3650"))
	}
	if c.LocalNode.MemoryReserveMB < -1 || c.LocalNode.MemoryReserveMB > 1<<20 {
		errs = append(errs, errors.New("local_node.memory_reserve_mb must be -1 (off) to 1048576"))
	}
	if c.LocalNode.Enabled && (c.LocalNode.Name == "" || len(c.LocalNode.Name) > 48) {
		errs = append(errs, errors.New("local_node.name must be 1 to 48 characters"))
	}
	if c.Proxy.Enabled {
		if _, _, err := net.SplitHostPort(c.Proxy.Addr); err != nil {
			errs = append(errs, fmt.Errorf("proxy.addr %q: %w", c.Proxy.Addr, err))
		} else if c.Proxy.Addr == c.Server.Addr {
			errs = append(errs, errors.New("proxy.addr must differ from server.addr"))
		}
	}
	if c.SFTP.Enabled {
		if _, _, err := net.SplitHostPort(c.SFTP.Addr); err != nil {
			errs = append(errs, fmt.Errorf("sftp.addr %q: %w", c.SFTP.Addr, err))
		} else if h := c.SFTP.PublicHost; h != "" && (strings.ContainsAny(h, "/: ") && net.ParseIP(h) == nil) {
			errs = append(errs, fmt.Errorf("sftp.public_host %q: a host name or IP only, without scheme or port", h))
		} else if c.SFTP.Addr == c.Server.Addr || (c.Proxy.Enabled && c.SFTP.Addr == c.Proxy.Addr) {
			errs = append(errs, errors.New("sftp.addr must differ from server.addr and proxy.addr"))
		}
	}
	if c.Data.Dir == "" {
		errs = append(errs, errors.New("data.dir is empty"))
	}
	switch c.Log.Level {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("log.level %q: want debug, info, warn or error", c.Log.Level))
	}
	switch c.Log.Format {
	case "text", "json":
	default:
		errs = append(errs, fmt.Errorf("log.format %q: want text or json", c.Log.Format))
	}
	return errors.Join(errs...)
}

// CheckHTTPURL reports whether s is an absolute http(s) URL without query or fragment.
func checkHTTPURL(s string) error {
	u, err := url.Parse(s)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("must start with http:// or https://")
	}
	if u.Host == "" {
		return errors.New("missing host")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return errors.New("must not contain a query or fragment")
	}
	return nil
}

// CheckHTTPURL is exported for settings that are edited in the panel.
func CheckHTTPURL(s string) error { return checkHTTPURL(s) }
