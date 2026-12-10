package httpapi

import (
	"fmt"
	"net/http"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/gameproxy"
	"github.com/Craterium/Craterium/internal/gameproxy/panelsrc"
	"github.com/Craterium/Craterium/internal/store"
)

// Bot protection of the built-in proxy (docs/decisions.md, "Bot protection").
// Everyone sees the mode and the counters; admins and operators who are not
// limited to assigned servers switch "under attack" mode (it affects every
// server, and an emergency should not wait for an admin); only admins change
// the settings.

// SetProtection wires the proxy's bot protection; nil: the proxy is off.
func (s *Server) SetProtection(g *gameproxy.Guard) { s.guard = g }

func (s *Server) protectionRoutes(r chi.Router) {
	r.Get("/network/protection", s.getProtection)
	r.Post("/network/protection", s.switchProtection)
	r.With(requireRole(store.RoleAdmin)).Put("/settings/proxy-protection", s.putProtection)
}

type protectionView struct {
	gameproxy.ProtectionStats
	Config gameproxy.ProtectionConfig `json:"config"`
	// CanSwitch: the user may switch "under attack" mode.
	CanSwitch bool `json:"can_switch"`
}

func canSwitchProtection(u *store.User) bool {
	return u != nil && (u.Role == store.RoleAdmin || (u.Role == store.RoleOperator && !u.Restricted))
}

func (s *Server) protectionOn(w http.ResponseWriter) bool {
	if s.guard == nil {
		problem(w, http.StatusConflict, "The built-in proxy is off (proxy.enabled = false).")
		return false
	}
	return true
}

func (s *Server) protectionView(r *http.Request) protectionView {
	v := protectionView{ProtectionStats: s.guard.Stats(), Config: s.guard.Config(), CanSwitch: canSwitchProtection(userFrom(r))}
	if u := userFrom(r); u != nil && u.Restricted {
		// per-server overrides name server ids the user may not see
		v.Config.Servers = map[string]string{}
	}
	return v
}

// GET /network/protection
func (s *Server) getProtection(w http.ResponseWriter, r *http.Request) {
	if !s.protectionOn(w) {
		return
	}
	writeJSON(w, http.StatusOK, s.protectionView(r))
}

// POST /network/protection {"on": bool}
func (s *Server) switchProtection(w http.ResponseWriter, r *http.Request) {
	if !s.protectionOn(w) {
		return
	}
	u := userFrom(r)
	if !canSwitchProtection(u) {
		problem(w, http.StatusForbidden, "Only admins and operators can switch under attack mode.")
		return
	}
	var in struct {
		On bool `json:"on"`
	}
	if !decode(w, r, &in) {
		return
	}
	reason := "Switched off by " + u.Username + "."
	if in.On {
		reason = "Switched on by " + u.Username + "."
	}
	st := s.guard.SetUnderAttack(in.On, u.Username, reason)
	if err := panelsrc.SaveProtectionState(r.Context(), s.store, st); err != nil {
		s.internal(w, r, err)
		return
	}
	state := "off"
	if in.On {
		state = "on"
	}
	s.store.Audit(r.Context(), u.ID, "proxy.protection", "", "under attack mode "+state+" by hand")
	writeJSON(w, http.StatusOK, s.protectionView(r))
}

// PUT /settings/proxy-protection (admins): the whole config.
func (s *Server) putProtection(w http.ResponseWriter, r *http.Request) {
	if !s.protectionOn(w) {
		return
	}
	var in gameproxy.ProtectionConfig
	if !decode(w, r, &in) {
		return
	}
	if err := in.Validate(); err != nil {
		problem(w, http.StatusUnprocessableEntity, upperFirst(err.Error())+".")
		return
	}
	if len(in.Servers) > 0 {
		list, err := s.store.Servers(r.Context())
		if err != nil {
			s.internal(w, r, err)
			return
		}
		ids := map[string]bool{}
		for _, v := range list {
			ids[v.ID] = true
		}
		for id := range in.Servers {
			if !ids[id] {
				delete(in.Servers, id) // deleted meanwhile
			}
		}
	}
	if err := panelsrc.SaveProtection(r.Context(), s.store, in); err != nil {
		s.internal(w, r, err)
		return
	}
	if err := s.guard.SetConfig(in); err != nil {
		s.internal(w, r, err)
		return
	}
	auto := "off"
	if in.Auto {
		auto = fmt.Sprintf("%d in %d s, quiet %d min", in.AutoThreshold, in.AutoSeconds, in.QuietMinutes)
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "settings.proxy_protection", "",
		fmt.Sprintf("logins %d/%d, server %d/%d, address %d/%d, subnet %d/%d; auto %s",
			in.Logins.Burst, in.Logins.PerMinute, in.ServerLogins.Burst, in.ServerLogins.PerMinute,
			in.AddressLogins.Burst, in.AddressLogins.PerMinute, in.SubnetLogins.Burst, in.SubnetLogins.PerMinute, auto))
	writeJSON(w, http.StatusOK, s.protectionView(r))
}
