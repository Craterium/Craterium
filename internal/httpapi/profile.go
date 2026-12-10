package httpapi

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/playerprofile"
	"github.com/Craterium/Craterium/internal/players"
	"github.com/Craterium/Craterium/internal/store"
)

// The player profile (docs/decisions.md, "Player profile"): one player
// across the servers the user can see. Read-only; changes go through the
// players tab's POST /servers/{id}/players. Shared servers (federation) are
// not in store.Servers and stay out; a share principal cannot reach this
// route (it is not in federation.Allowed).

type profileState struct {
	builder *playerprofile.Builder
	// limit: profiles per user (each reads every visible server's lists)
	limit *auth.Limiter
	// mojang: lookups of names no visible server knows, for the whole panel
	mojang *auth.Limiter
}

func newProfileState(s *Server) *profileState {
	b := playerprofile.New(s.store, s.playerSvc)
	p := &profileState{builder: b, limit: auth.NewLimiter(20, 3*time.Second), mojang: auth.NewLimiter(30, 2*time.Second)}
	b.Mojang = func(ctx context.Context, name string) (string, string, error) {
		if !p.mojang.Allow("") {
			return "", "", errors.New("too many lookups at Mojang right now; try again in a minute")
		}
		return s.playerSvc.Mojang.Lookup(ctx, name)
	}
	return p
}

type profileView struct {
	*playerprofile.Profile
	// Skins: the panel serves skin heads
	Skins bool `json:"skins"`
}

// GET /players/profile?q=<name or UUID>
func (s *Server) playerProfile(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	ps := s.profile
	if !ps.limit.Allow(u.ID) {
		problem(w, http.StatusTooManyRequests, "Too many player lookups. Wait a few seconds and try again.")
		return
	}
	list, err := s.store.Servers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// what the server list shows this user: nothing else is read or matched
	t := tokenFrom(r)
	visible := make([]*store.Server, 0, len(list))
	for _, v := range list {
		if t != nil && !t.AllowsServer(v.ID) || !s.can(r, v, store.RightView) {
			continue
		}
		visible = append(visible, v)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	p, err := ps.builder.Build(ctx, playerprofile.Input{
		Query:     r.URL.Query().Get("q"),
		Servers:   visible,
		CanManage: func(v *store.Server) bool { return s.can(r, v, store.RightPlayers) },
	})
	if errors.Is(err, playerprofile.ErrBadPlayer) {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, profileView{Profile: p, Skins: s.store.PlayerSkins(r.Context())})
}

var _ playerprofile.Source = (*players.Service)(nil)
