package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"strings"

	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/gameproxy/limbo"
	"github.com/Craterium/Craterium/internal/gameproxy/panelsrc"
	"github.com/Craterium/Craterium/internal/geyser"
	"github.com/Craterium/Craterium/internal/httpapi"
	"github.com/Craterium/Craterium/internal/notify"
	"github.com/Craterium/Craterium/internal/store"
)

const settingBanKey = "proxy_ban_key"

// startProxy runs the built-in Minecraft proxy for the local node, and its
// loopback listener for the panel's Geyser. It returns that listener's port.
func startProxy(ctx context.Context, cfg config.Config, st *store.Store, srv *httpapi.Server, bus *notify.Bus, log *slog.Logger) (int, error) {
	key, err := banKey(ctx, st)
	if err != nil {
		return 0, err
	}
	src := panelsrc.New(st, srv.Nodes(), key, log)
	p := gameproxy.New(src, src, log.With("component", "proxy"))
	p.Limbo, p.LimboSupports = limbo.Run, limbo.Supports
	p.BedrockStatus = srv.BedrockStatus
	p.OnPlayer = func(serverID, name string, joined bool) {
		typ := notify.PlayerLeft
		if joined {
			typ = notify.PlayerJoined
		}
		bus.Publish(notify.Event{Type: typ, ServerID: serverID, Subject: name, Key: strings.ToLower(name)})
	}
	srv.SetProxy(src, p.Players)
	srv.SetOnlinePlayers(p.Online)

	ln, err := net.Listen("tcp", cfg.Proxy.Addr)
	if err != nil {
		return 0, fmt.Errorf("proxy: %w (set proxy.addr, or proxy.enabled = false)", err)
	}
	log.Info("minecraft proxy listening", "addr", ln.Addr().String())
	go func() {
		if err := p.Serve(ctx, ln); err != nil {
			log.Error("minecraft proxy stopped", "err", err)
		}
	}()
	// Bedrock players: only the panel's Geyser connects here (loopback, with
	// a PROXY header for each player)
	gl, err := geyser.Listen(ctx, st)
	if err != nil {
		return 0, fmt.Errorf("proxy: listener for Geyser: %w", err)
	}
	go func() {
		if err := p.ServeGeyser(ctx, gl); err != nil {
			log.Error("proxy listener for Geyser stopped", "err", err)
		}
	}()
	return gl.Addr().(*net.TCPAddr).Port, nil
}

// banKey is the secret that keys IP hashes of "ban this player's IP" bans.
func banKey(ctx context.Context, st *store.Store) ([]byte, error) {
	kv, err := st.Settings(ctx)
	if err != nil {
		return nil, err
	}
	if k, err := hex.DecodeString(kv[settingBanKey]); err == nil && len(k) == 32 {
		return k, nil
	}
	k := make([]byte, 32)
	rand.Read(k)
	return k, st.SetSettings(ctx, map[string]string{settingBanKey: hex.EncodeToString(k)})
}
