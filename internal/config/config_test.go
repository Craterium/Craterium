package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
)

func TestTemplateMatchesDefaults(t *testing.T) {
	var got Config
	if _, err := toml.Decode(string(Template), &got); err != nil {
		t.Fatal(err)
	}
	want := Defaults()
	if got.Server.Addr != want.Server.Addr || got.Data.Dir != want.Data.Dir ||
		got.Auth.SessionTTL != want.Auth.SessionTTL || got.CrateriumAPI.URL != want.CrateriumAPI.URL ||
		got.Log != want.Log || got.LocalNode != want.LocalNode || got.Server.PublicURL != want.Server.PublicURL ||
		got.Quota != want.Quota {
		t.Fatalf("default.toml drifted from Defaults():\n got %+v\nwant %+v", got, want)
	}
}

func TestEnvOverrides(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "url")
	os.WriteFile(secret, []byte("https://panel.example.com/\n"), 0o600)
	cfg, err := Load("", []string{
		"CRATERIUM_SERVER_ADDR=:9999",
		"CRATERIUM_SERVER_PUBLIC_URL_FILE=" + secret,
		"CRATERIUM_AUTH_SESSION_TTL=2h",
		"CRATERIUM_AUTH_EXTRA_ORIGINS=http://localhost:5173, http://127.0.0.1:5173",
		"OTHER_VAR=x",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Addr != ":9999" || cfg.Server.PublicURL != "https://panel.example.com" {
		t.Fatalf("server: %+v", cfg.Server)
	}
	if cfg.Auth.SessionTTL.Duration != 2*time.Hour || len(cfg.Auth.ExtraOrigins) != 2 {
		t.Fatalf("auth: %+v", cfg.Auth)
	}
}

func TestValidate(t *testing.T) {
	_, err := Load("", []string{"CRATERIUM_SERVER_PUBLIC_URL=ftp://x", "CRATERIUM_LOG_LEVEL=loud"})
	if err == nil {
		t.Fatal("invalid config accepted")
	}
}

func TestSFTPPublicHost(t *testing.T) {
	for _, h := range []string{"sftp.example.com", "203.0.113.7", "2001:db8::1"} {
		c, err := Load("", []string{"CRATERIUM_SFTP_PUBLIC_HOST=" + h})
		if err != nil || c.SFTP.PublicHost != h {
			t.Errorf("%s: %v %q", h, err, c.SFTP.PublicHost)
		}
	}
	for _, h := range []string{"sftp://x.example.com", "x.example.com:2022", "a b"} {
		if _, err := Load("", []string{"CRATERIUM_SFTP_PUBLIC_HOST=" + h}); err == nil {
			t.Errorf("%s accepted", h)
		}
	}
}
