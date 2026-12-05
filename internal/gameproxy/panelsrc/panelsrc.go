// Package panelsrc connects the game proxy to the panel: servers and bans come
// from the store, state, start/stop and the connection to the backend from the
// runtime of each server's node (in-process, or the node's agent).
package panelsrc

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/gameproxy/limbo"
	"github.com/Craterium/Craterium/internal/nodes"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

// cacheTTL bounds how stale routes and bans can be when nobody called Invalidate.
const cacheTTL = 5 * time.Second

type Source struct {
	st     *store.Store
	nodes  *nodes.Registry
	banKey []byte
	log    *slog.Logger

	// CanStart refuses to wake a server (its disk quota); nil allows all.
	CanStart func(ctx context.Context, v *store.Server) error
	// DataDir is the panel's data dir, which holds the servers' custom limbo
	// structures (limbo.StructurePath).
	DataDir string

	mu        sync.Mutex
	loaded    time.Time
	servers   map[string]*store.Server // by id
	byHost    map[string]string        // hostname -> id
	defaultID string                   // for players whose address matches no hostname
	bans      []ban
}

type ban struct {
	serverID string
	prefix   netip.Prefix
	hash     []byte
	reason   string
	expires  *time.Time
}

// New returns a source. banKey keys the IP hashes of "ban this player's IP" bans.
func New(st *store.Store, reg *nodes.Registry, banKey []byte, log *slog.Logger) *Source {
	return &Source{st: st, nodes: reg, banKey: banKey, log: log}
}

// Invalidate makes the next lookup reload servers and bans (call after changes).
func (s *Source) Invalidate() {
	s.mu.Lock()
	s.loaded = time.Time{}
	s.mu.Unlock()
}

func (s *Source) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.loaded) < cacheTTL {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	list, err := s.st.Servers(ctx)
	if err != nil {
		s.log.Warn("proxy: loading servers failed", "err", err)
		return // keep the old routes
	}
	bans, err := s.st.ActiveIPBans(ctx)
	if err != nil {
		s.log.Warn("proxy: loading bans failed", "err", err)
		return
	}
	kv, err := s.st.Settings(ctx)
	if err != nil {
		s.log.Warn("proxy: loading settings failed", "err", err)
		return
	}
	s.defaultID = kv[store.SettingDefaultServer]
	s.servers, s.byHost = map[string]*store.Server{}, map[string]string{}
	for _, v := range list {
		s.servers[v.ID] = v
		if v.Hostname != "" {
			s.byHost[strings.ToLower(v.Hostname)] = v.ID
		}
	}
	s.bans = s.bans[:0]
	for _, b := range bans {
		x := ban{serverID: b.ServerID, hash: b.IPHash, reason: b.Reason, expires: b.ExpiresAt}
		if b.CIDR != "" {
			p, err := ParseCIDR(b.CIDR)
			if err != nil {
				continue
			}
			x.prefix = p
		}
		s.bans = append(s.bans, x)
	}
	s.loaded = time.Now()
}

// ParseCIDR accepts an IP ("203.0.113.7") or a prefix ("203.0.113.0/24").
func ParseCIDR(v string) (netip.Prefix, error) {
	v = strings.TrimSpace(v)
	if !strings.Contains(v, "/") {
		a, err := netip.ParseAddr(v)
		if err != nil {
			return netip.Prefix{}, err
		}
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(v)
	if err != nil {
		return netip.Prefix{}, err
	}
	if p.Addr().Is4In6() {
		return netip.Prefix{}, errors.New("use the plain IPv4 form")
	}
	return p.Masked(), nil
}

// HashIP is the keyed hash stored for "ban this player's IP"; the IP itself is not kept.
func HashIP(key []byte, ip netip.Addr) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(ip.Unmap().String()))
	return m.Sum(nil)
}

func (s *Source) target(v *store.Server) gameproxy.Target {
	t := gameproxy.Target{
		ServerID:    v.ID,
		Name:        v.Name,
		State:       string(serverrt.StateUnknown),
		Installed:   v.InstallState == store.InstallInstalled,
		Sleep:       v.Sleep,
		WakeMode:    gameproxy.WakeModeForSoftware(v.WakeMode, v.Software),
		IdleMinutes: v.IdleMinutes,
		OfflineMOTD: v.OfflineMOTD,
		Bedrock:     v.Bedrock,
		Watermark:   v.LimboWatermark,
		LimboWorld:  v.LimboWorld,
	}
	if v.LimboWorld == limbo.WorldCustom && s.DataDir != "" {
		t.LimboStructure = limbo.StructurePath(s.DataDir, v.ID)
	}
	rt := s.nodes.For(v.NodeID)
	if rt == nil {
		return t
	}
	st, _ := rt.Status(v.ID)
	t.State = string(st)
	t.ProxyProtocol = rt.ProxyProtocol(v.ID)
	spec := v.Spec()
	t.Dial = func(ctx context.Context) (net.Conn, error) { return rt.DialGame(ctx, spec) }
	t.Access = access{rt: rt, id: v.ID}
	if v.LimboOpLogs {
		t.Console = opConsole{rt: rt, id: v.ID}
	}
	return t
}

func (s *Source) Lookup(host string) (gameproxy.Target, bool) {
	s.load()
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.byHost[host]
	if !ok {
		// connected by IP or an unknown name: the default server, if any
		if v := s.servers[s.defaultID]; v != nil {
			return s.target(v), true
		}
		return gameproxy.Target{}, false
	}
	return s.target(s.servers[id]), true
}

func (s *Source) Get(id string) (gameproxy.Target, bool) {
	s.load()
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.servers[id]
	if !ok {
		return gameproxy.Target{}, false
	}
	return s.target(v), true
}

func (s *Source) Targets() []gameproxy.Target {
	s.load()
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]gameproxy.Target, 0, len(s.servers))
	for _, v := range s.servers {
		out = append(out, s.target(v))
	}
	return out
}

func (s *Source) Start(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	v, err := s.st.Server(ctx, id) // fresh: settings may have changed
	if err != nil {
		return err
	}
	rt := s.nodes.For(v.NodeID)
	if rt == nil {
		return errors.New("the server's node has no runtime")
	}
	if s.CanStart != nil {
		if err := s.CanStart(ctx, v); err != nil {
			return err
		}
	}
	if err := rt.Start(v.Spec()); err != nil && !errors.Is(err, serverrt.ErrRunning) {
		return err
	}
	s.st.Audit(ctx, "", "server.wake", id, "a player joined")
	return nil
}

func (s *Source) Stop(id string) error {
	s.mu.Lock()
	v := s.servers[id]
	s.mu.Unlock()
	if v == nil {
		return errors.New("unknown server")
	}
	rt := s.nodes.For(v.NodeID)
	if rt == nil {
		return errors.New("the server's node has no runtime")
	}
	err := rt.Stop(id)
	if err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		s.st.Audit(ctx, "", "server.sleep", id, "no players")
	}
	return err
}

// Banned implements gameproxy.Bans.
func (s *Source) Banned(ip netip.Addr, serverID string) (string, bool) {
	s.load()
	ip = ip.Unmap()
	var hash []byte
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.bans {
		if b.serverID != serverID || (b.expires != nil && now.After(*b.expires)) {
			continue
		}
		switch {
		case b.prefix.IsValid():
			if b.prefix.Contains(ip) {
				return b.reason, true
			}
		case len(b.hash) > 0:
			if hash == nil {
				hash = HashIP(s.banKey, ip)
			}
			if hmac.Equal(hash, b.hash) {
				return b.reason, true
			}
		}
	}
	return "", false
}
