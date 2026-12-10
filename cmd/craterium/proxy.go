package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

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
	src.DataDir = cfg.Data.Dir
	if q := srv.Quota(); q != nil {
		src.CanStart = q.CheckStart
	}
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
	// play sessions for the player profile (panelsrc/sessions.go)
	p.OnSession = panelsrc.NewSessions(ctx, st, log.With("component", "proxy")).Ended
	srv.SetProxy(src, p.Players)
	srv.SetOnlinePlayers(p.Online)
	if err := setupGuard(ctx, st, p.Guard, bus, log); err != nil {
		return 0, err
	}
	srv.SetProtection(p.Guard)

	pl, err := listenProxy(ctx, cfg, st, p, log)
	if err != nil {
		return 0, err
	}
	srv.SetProxyListener(pl)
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

// setupGuard wires the bot protection: known players from the store, the
// saved settings, a mode an admin left on, and an event plus an audit entry
// for every automatic switch.
func setupGuard(ctx context.Context, st *store.Store, g *gameproxy.Guard, bus *notify.Bus, log *slog.Logger) error {
	known, err := panelsrc.NewKnownPlayers(ctx, st, log.With("component", "proxy"))
	if err != nil {
		return fmt.Errorf("proxy: known players: %w", err)
	}
	g.Known, g.Seen = known.Known, known.Seen
	cfg, err := panelsrc.LoadProtection(ctx, st)
	if err != nil {
		return err
	}
	if err := g.SetConfig(cfg); err != nil {
		return err
	}
	if s, ok := panelsrc.LoadProtectionState(ctx, st); ok {
		g.RestoreState(s)
	}
	g.OnChange = func(s gameproxy.ProtectionState) {
		typ := notify.ProxyAttackOver
		if s.On {
			typ = notify.ProxyUnderAttack
		}
		bus.Publish(notify.Event{Type: typ, Message: s.Reason})
		if !s.Auto {
			return // switched by hand: the API audits it with the user
		}
		go func() {
			actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			state := "off"
			if s.On {
				state = "on"
			}
			st.Audit(actx, "", "proxy.protection", "", "automatically "+state+": "+s.Reason)
			if err := panelsrc.SaveProtectionState(actx, st, s); err != nil {
				log.Warn("proxy: saving the protection state failed", "err", err)
			}
		}()
		log.Warn("minecraft proxy: under attack mode switched", "on", s.On, "reason", s.Reason)
	}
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

// proxyListener is the proxy's public listener. Its port can change while
// the panel runs (Network in the web interface).
type proxyListener struct {
	ctx  context.Context
	p    *gameproxy.Proxy
	log  *slog.Logger
	host string // from proxy.addr, usually "" (every interface)
	def  int    // proxy.addr's port

	mu      sync.Mutex
	ln      net.Listener
	port    int
	warning string
}

// listenProxy listens on the port saved in the web interface, else on
// proxy.addr. A saved port that cannot be had falls back to proxy.addr, so a
// port taken meanwhile never keeps the panel from starting.
func listenProxy(ctx context.Context, cfg config.Config, st *store.Store, p *gameproxy.Proxy, log *slog.Logger) (*proxyListener, error) {
	host, portStr, err := net.SplitHostPort(cfg.Proxy.Addr)
	if err != nil {
		return nil, fmt.Errorf("proxy.addr: %w", err)
	}
	def, err := strconv.Atoi(portStr)
	if err != nil {
		return nil, fmt.Errorf("proxy.addr: port %q", portStr)
	}
	l := &proxyListener{ctx: ctx, p: p, log: log, host: host, def: def}
	kv, err := st.Settings(ctx)
	if err != nil {
		return nil, err
	}
	if saved, err := strconv.Atoi(kv[store.SettingProxyPort]); err == nil && saved > 0 && saved != def {
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(saved)))
		if err == nil {
			l.serve(ln, saved, true)
			return l, nil
		}
		l.warning = fmt.Sprintf("Port %d, chosen in Network, could not be used (%v). The proxy listens on %d from proxy.addr until you pick a port again.", saved, err, def)
		log.Error("minecraft proxy: saved port unavailable, using proxy.addr", "port", saved, "err", err, "fallback", def)
	}
	ln, err := net.Listen("tcp", cfg.Proxy.Addr)
	if err != nil {
		return nil, fmt.Errorf("proxy: %w (set proxy.addr, or proxy.enabled = false)", err)
	}
	l.serve(ln, def, true)
	return l, nil
}

func (l *proxyListener) serve(ln net.Listener, port int, first bool) {
	l.mu.Lock()
	l.ln, l.port = ln, port
	l.mu.Unlock()
	l.log.Info("minecraft proxy listening", "addr", ln.Addr().String())
	go func() {
		var err error
		if first {
			err = l.p.Serve(l.ctx, ln)
		} else {
			err = l.p.Accept(l.ctx, ln)
		}
		if err != nil && !errors.Is(err, net.ErrClosed) {
			l.log.Error("minecraft proxy stopped", "addr", ln.Addr().String(), "err", err)
		}
	}()
}

// Addr is where the proxy listens now, like proxy.addr.
func (l *proxyListener) Addr() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return net.JoinHostPort(l.host, strconv.Itoa(l.port))
}

// DefaultPort is proxy.addr's port.
func (l *proxyListener) DefaultPort() int { return l.def }

// Warning is why the saved port is not in use, or "".
func (l *proxyListener) Warning() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.warning
}

// Rebind moves the proxy to port. The new port is opened first, so on an
// error nothing changes; players already connected stay connected.
func (l *proxyListener) Rebind(port int) error {
	l.mu.Lock()
	cur := l.port
	l.mu.Unlock()
	if port == cur {
		l.mu.Lock()
		l.warning = ""
		l.mu.Unlock()
		return nil
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(l.host, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	l.mu.Lock()
	old := l.ln
	l.warning = ""
	l.mu.Unlock()
	l.serve(ln, port, false)
	old.Close()
	return nil
}
