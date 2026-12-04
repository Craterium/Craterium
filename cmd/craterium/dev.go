package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/store"
)

// Dev mode seeds a ready-to-use instance so `make dev` lands straight in the panel.
// Never use it on a reachable machine: the credentials are public.
const (
	devUser     = "dev"
	devPassword = "craterium-dev"
	devUIURL    = "http://localhost:5173" // Vite dev server
)

// prepareDev adjusts the config for local development and refuses unsafe setups.
func prepareDev(cfg *config.Config) error {
	if cfg.Server.PublicURL != "" {
		u, err := url.Parse(cfg.Server.PublicURL)
		if err != nil || (u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1") {
			return errors.New("-dev refuses to run with a non-localhost server.public_url")
		}
	}
	// dev mode hands out an admin session without a password: never listen on
	// the network (":8420" means every interface)
	if host, port, err := net.SplitHostPort(cfg.Server.Addr); err == nil && host == "" {
		cfg.Server.Addr = net.JoinHostPort("127.0.0.1", port)
	} else if err == nil && !isLoopbackHost(host) {
		return errors.New("-dev refuses to listen on " + cfg.Server.Addr + "; use 127.0.0.1")
	}
	// the SFTP port too (passwords are generated, but stay on this machine)
	if host, port, err := net.SplitHostPort(cfg.SFTP.Addr); err == nil && host == "" {
		cfg.SFTP.Addr = net.JoinHostPort("127.0.0.1", port)
	}
	for _, o := range []string{devUIURL, "http://localhost:8420", "http://127.0.0.1:8420"} {
		cfg.Auth.ExtraOrigins = append(cfg.Auth.ExtraOrigins, o)
	}
	return nil
}

// seedDev creates the dev admin and a local node on an empty database. Existing data is left alone.
func seedDev(ctx context.Context, st *store.Store, log *slog.Logger) error {
	n, err := st.CountUsers(ctx)
	if err != nil || n > 0 {
		return err
	}
	hash, err := auth.HashPassword(devPassword)
	if err != nil {
		return err
	}
	u := store.NewUser(devUser, "Dev", store.RoleAdmin, hash)
	if err := st.CreateFirstAdmin(ctx, u, map[string]string{
		store.SettingInstanceName:   "Craterium Dev",
		store.SettingPublicURL:      devUIURL,
		store.SettingOnboardingDone: "true",
	}); err != nil {
		return fmt.Errorf("seed dev user: %w", err)
	}
	log.Warn("DEV MODE: seeded test data, never expose this instance",
		"user", devUser, "password", devPassword, "ui", devUIURL, "one_click_login", "/api/v1/dev/login")
	return nil
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}
