package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"

	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/gameproxy/limbo"
	"github.com/Craterium/Craterium/internal/gameproxy/panelsrc"
	"github.com/Craterium/Craterium/internal/httpapi"
	"github.com/Craterium/Craterium/internal/serverrt"
	"github.com/Craterium/Craterium/internal/store"
)

const settingBanKey = "proxy_ban_key"

// startProxy runs the built-in Minecraft proxy for the local node.
func startProxy(ctx context.Context, cfg config.Config, st *store.Store, rt *serverrt.Manager, nodeID string, srv *httpapi.Server, log *slog.Logger) error {
	key, err := banKey(ctx, st)
	if err != nil {
		return err
	}
	src := panelsrc.New(st, rt, nodeID, key, log)
	p := gameproxy.New(src, src, log.With("component", "proxy"))
	p.Limbo, p.LimboSupports = limbo.Run, limbo.Supports
	srv.SetProxy(src, p.Players)

	ln, err := net.Listen("tcp", cfg.Proxy.Addr)
	if err != nil {
		return fmt.Errorf("proxy: %w (set proxy.addr, or proxy.enabled = false)", err)
	}
	log.Info("minecraft proxy listening", "addr", ln.Addr().String())
	go func() {
		if err := p.Serve(ctx, ln); err != nil {
			log.Error("minecraft proxy stopped", "err", err)
		}
	}()
	return nil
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
