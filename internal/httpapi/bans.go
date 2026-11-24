package httpapi

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/gameproxy/panelsrc"
	"github.com/Craterium/Craterium/internal/store"
)

func (s *Server) listBans(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.IPBans(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if list == nil {
		list = []*store.IPBan{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"bans": list, "proxy_enabled": s.proxy != nil})
}

// createBan bans an IP or CIDR, network-wide or for one server, optionally for a while.
func (s *Server) createBan(w http.ResponseWriter, r *http.Request) {
	var in struct {
		CIDR     string `json:"cidr"`
		ServerID string `json:"server_id"`
		Reason   string `json:"reason"`
		Hours    int    `json:"hours"` // 0 = permanent
	}
	if !decode(w, r, &in) {
		return
	}
	p, err := panelsrc.ParseCIDR(in.CIDR)
	if err != nil {
		problem(w, http.StatusUnprocessableEntity, "Enter an IP address like 203.0.113.7 or a range like 203.0.113.0/24.")
		return
	}
	// a /0 (or a tiny prefix) would lock everybody out
	if (p.Addr().Is4() && p.Bits() < 8) || (p.Addr().Is6() && p.Bits() < 16) {
		problem(w, http.StatusUnprocessableEntity, "That range is too wide; it would ban a large part of the internet.")
		return
	}
	in.Reason = strings.TrimSpace(in.Reason)
	if utf8.RuneCountInString(in.Reason) > 200 {
		problem(w, http.StatusUnprocessableEntity, "Keep the reason under 200 characters.")
		return
	}
	if in.Hours < 0 || in.Hours > 24*365*10 {
		problem(w, http.StatusUnprocessableEntity, "Pick a duration up to 10 years, or 0 for permanent.")
		return
	}
	if in.ServerID != "" {
		if _, err := s.store.Server(r.Context(), in.ServerID); errors.Is(err, store.ErrNotFound) {
			problem(w, http.StatusUnprocessableEntity, "That server does not exist.")
			return
		}
	}
	b := &store.IPBan{ServerID: in.ServerID, CIDR: p.String(), Reason: in.Reason, CreatedBy: userFrom(r).ID}
	if in.Hours > 0 {
		t := time.Now().Add(time.Duration(in.Hours) * time.Hour).UTC().Truncate(time.Second)
		b.ExpiresAt = &t
	}
	if err := s.store.CreateIPBan(r.Context(), b); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "ban.created", b.ID, b.CIDR)
	s.proxyChanged()
	writeJSON(w, http.StatusCreated, b)
}

func (s *Server) deleteBan(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if err := s.store.DeleteIPBan(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "Ban not found.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "ban.deleted", id, "")
	s.proxyChanged()
	w.WriteHeader(http.StatusNoContent)
}
