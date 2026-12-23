package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/geyser"
	"github.com/Craterium/Craterium/internal/players"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/fileops"
)

// The players tab: who is online, whitelist, operators, bans and kicks
// (internal/players). Everyone reads; admins and operators change, and every
// change is audited. IP bans hold addresses, so viewers only see their count
// (as with the panel's own IP bans).

func (s *Server) newPlayers() *players.Service {
	return players.New(s.store, func(nodeID string) players.Runtime {
		if rt := s.nodes.For(nodeID); rt != nil {
			return rt
		}
		return nil
	}, s.log)
}

// Players is the player service, for the timed-ban loop.
func (s *Server) Players() *players.Service { return s.playerSvc }

// SetOnlinePlayers wires the built-in proxy's online list.
func (s *Server) SetOnlinePlayers(online func(serverID string) []gameproxy.OnlinePlayer) {
	s.playerSvc.SetProxy(online)
}

func (s *Server) playersError(w http.ResponseWriter, r *http.Request, err error) {
	var pe *players.Error
	var fe *fileops.Error
	switch {
	case errors.As(err, &pe):
		problem(w, pe.Status, pe.Message)
	case errors.As(err, &fe):
		s.fileError(w, r, err)
	default:
		s.internal(w, r, err)
	}
}

type playersView struct {
	*players.Overview
	// Skins: the panel serves skin heads (fetched from Mojang by the panel)
	Skins bool `json:"skins"`
	// ProxyOnline: the online list comes from the built-in proxy
	ProxyOnline bool `json:"proxy_online"`
}

func (s *Server) getPlayers(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	o, err := s.playerSvc.Overview(r.Context(), v, s.can(r, v, store.RightPlayers))
	if err != nil {
		s.playersError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, playersView{Overview: o, Skins: s.store.PlayerSkins(r.Context()), ProxyOnline: s.proxy != nil})
}

// getNotices: short warnings about how open the server is (whitelist off,
// offline mode, weak RCON), for everyone who sees it.
func (s *Server) getNotices(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	if v.InstallState != store.InstallInstalled {
		writeJSON(w, http.StatusOK, []players.Notice{})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	n, err := s.playerSvc.Notices(ctx, v)
	if err != nil {
		s.playersError(w, r, err)
		return
	}
	if set, err := geyser.LoadSettings(ctx, s.store); err == nil && set.Enabled && s.geyser != nil {
		if p := s.geyserPluginOf(ctx, v, set); p != nil {
			text := fmt.Sprintf("Geyser is installed on this server (%s, port %d), but the panel already runs one Geyser for all servers. Remove it and restart; Floodgate stays.", p.File, p.Port)
			if p.Conflict {
				text = fmt.Sprintf("Geyser is installed on this server (%s) and wants port %d, which the panel's own Geyser uses. Only one of them can have it: remove this one and restart; Floodgate stays.", p.File, p.Port)
			}
			n = append(n, players.Notice{ID: "geyser-plugin", Level: "warning", Text: text})
		}
	}
	writeJSON(w, http.StatusOK, n)
}

func (s *Server) onlinePlayers(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	list, err := s.playerSvc.Online(ctx, v)
	if err != nil {
		s.playersError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

func (s *Server) changePlayers(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	var in struct {
		Action    string     `json:"action"`
		Name      string     `json:"name"`
		IP        string     `json:"ip"`
		Reason    string     `json:"reason"`
		Level     int        `json:"level"`
		Bypass    bool       `json:"bypasses_player_limit"`
		ExpiresAt *time.Time `json:"expires_at"`
		Enabled   *bool      `json:"enabled"`
		Enforce   *bool      `json:"enforce"`
	}
	if !decode(w, r, &in) {
		return
	}
	u := userFrom(r)
	c := players.Change{
		Action: in.Action, Name: in.Name, IP: in.IP, Reason: in.Reason, Level: in.Level, Bypass: in.Bypass,
		Expires: in.ExpiresAt, Enabled: in.Enabled, Enforce: in.Enforce, By: u.ID,
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	res, err := s.playerSvc.Apply(ctx, v, c)
	if err != nil {
		s.playersError(w, r, err)
		return
	}
	s.store.Audit(context.WithoutCancel(ctx), u.ID, "server.players."+in.Action, v.ID, auditPlayers(c, res))
	o, err := s.playerSvc.Overview(ctx, v, true)
	if err != nil {
		s.playersError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": res, "players": playersView{Overview: o, Skins: s.store.PlayerSkins(r.Context()), ProxyOnline: s.proxy != nil}})
}

// auditPlayers is the audit detail of a player change.
func auditPlayers(c players.Change, res players.Result) string {
	var parts []string
	switch {
	case c.Action == "whitelist.toggle":
		if c.Enabled != nil {
			parts = append(parts, "whitelist="+boolWord(*c.Enabled))
		}
		if c.Enforce != nil {
			parts = append(parts, "enforce="+boolWord(*c.Enforce))
		}
	case strings.HasPrefix(c.Action, "ipban."):
		parts = append(parts, c.IP)
	default:
		parts = append(parts, c.Name)
	}
	if c.Action == "op.add" && c.Level > 0 {
		parts = append(parts, "level "+string(rune('0'+c.Level)))
	}
	if c.Expires != nil {
		parts = append(parts, "until "+c.Expires.UTC().Format(time.RFC3339))
	}
	if c.Reason != "" {
		parts = append(parts, "reason: "+c.Reason)
	}
	parts = append(parts, "via "+res.Via)
	return strings.Join(parts, ", ")
}

func boolWord(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

// playerHead serves the 8x8 face of a player's skin. The panel fetches it
// from Mojang; the browser only talks to the panel.
func (s *Server) playerHead(w http.ResponseWriter, r *http.Request) {
	if !s.store.PlayerSkins(r.Context()) {
		problem(w, http.StatusNotFound, "Skins are turned off.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	img, err := s.heads.Head(ctx, chi.URLParam(r, "uuid"))
	if errors.Is(err, players.ErrNoSkin) {
		w.Header().Set("Cache-Control", "private, max-age=1800")
		problem(w, http.StatusNotFound, "No skin.")
		return
	}
	if err != nil {
		problem(w, http.StatusBadGateway, "Mojang did not send the skin.")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "private, max-age=21600")
	_, _ = w.Write(img)
}

func (s *Server) putPlayerSkins(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Enabled bool `json:"enabled"`
	}
	if !decode(w, r, &in) {
		return
	}
	val := "on"
	if !in.Enabled {
		val = "off"
	}
	if err := s.store.SetSettings(r.Context(), map[string]string{store.SettingPlayerSkins: val}); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "settings.player_skins", "", val)
	writeJSON(w, http.StatusOK, map[string]bool{"enabled": in.Enabled})
}
