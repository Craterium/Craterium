package httpapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/privacy"
	"github.com/Craterium/Craterium/internal/store"
)

// Privacy (docs/decisions.md, "Privacy (GDPR)"): retention periods, the
// player data tool (Art. 15 export, Art. 17 erasure) and the account export.

// SetPrivacy enables the privacy tools.
func (s *Server) SetPrivacy(p *privacy.Service) { s.privacy = p }

// privacyRoutes are admin-only (registered in the admin group).
func (s *Server) privacyRoutes(r chi.Router) {
	r.Get("/settings/privacy", s.getPrivacy)
	r.Put("/settings/privacy", s.putPrivacy)
	r.Post("/settings/privacy/purge", s.purgePrivacy)
	r.Post("/privacy/players/find", s.findPlayer)
	r.Get("/privacy/players/export", s.exportPlayer)
	r.Post("/privacy/players/erase", s.erasePlayer)
}

func (s *Server) privacyOn(w http.ResponseWriter) bool {
	if s.privacy == nil {
		problem(w, http.StatusServiceUnavailable, "The privacy tools are not available.")
		return false
	}
	return true
}

func (s *Server) getPrivacy(w http.ResponseWriter, r *http.Request) {
	set, err := privacy.Load(r.Context(), s.store)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, set)
}

func (s *Server) putPrivacy(w http.ResponseWriter, r *http.Request) {
	var in privacy.Settings
	if !decode(w, r, &in) {
		return
	}
	if err := in.Validate(); err != nil {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	if err := privacy.Save(r.Context(), s.store, in); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "settings.privacy", "",
		fmt.Sprintf("sign-ins %d, audit %d, logs %d, known players %d, sessions %d days", in.SignInDays, in.AuditDays, in.LogDays, in.KnownPlayerDays, in.SessionDays))
	writeJSON(w, http.StatusOK, in)
}

// POST /settings/privacy/purge applies the retention periods now.
func (s *Server) purgePrivacy(w http.ResponseWriter, r *http.Request) {
	if !s.privacyOn(w) {
		return
	}
	res, err := s.privacy.Purge(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// playerServers picks the servers of a player request: the ids given, or
// every server.
func (s *Server) playerServers(w http.ResponseWriter, r *http.Request, ids []string) ([]*store.Server, bool) {
	all, err := s.store.Servers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return nil, false
	}
	if len(ids) == 0 {
		return all, true
	}
	out := []*store.Server{}
	for _, id := range ids {
		i := slices.IndexFunc(all, func(v *store.Server) bool { return v.ID == id })
		if i < 0 {
			problem(w, http.StatusUnprocessableEntity, "Unknown server: "+id+".")
			return nil, false
		}
		out = append(out, all[i])
	}
	return out, true
}

func (s *Server) playerProblem(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, privacy.ErrBadPlayer) {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	s.internal(w, r, err)
}

// POST /privacy/players/find {"player", "servers"}
func (s *Server) findPlayer(w http.ResponseWriter, r *http.Request) {
	if !s.privacyOn(w) {
		return
	}
	var in struct {
		Player  string   `json:"player"`
		Servers []string `json:"servers"`
	}
	if !decode(w, r, &in) {
		return
	}
	servers, ok := s.playerServers(w, r, in.Servers)
	if !ok {
		return
	}
	rep, err := s.privacy.Find(r.Context(), servers, in.Player)
	if err != nil {
		s.playerProblem(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, rep)
}

// GET /privacy/players/export?player=&server=&server=: a zip download.
func (s *Server) exportPlayer(w http.ResponseWriter, r *http.Request) {
	if !s.privacyOn(w) {
		return
	}
	q := r.URL.Query()
	servers, ok := s.playerServers(w, r, q["server"])
	if !ok {
		return
	}
	id, err := s.privacy.Resolve(r.Context(), servers, q.Get("player"))
	if err != nil {
		s.playerProblem(w, r, err)
		return
	}
	// the record names no player: that is the point of the request
	s.store.Audit(r.Context(), userFrom(r).ID, "privacy.export", "", strconv.Itoa(len(servers))+" servers")
	name := "player-data-" + strings.Join(id.Names, "-")
	if len(id.Names) == 0 {
		name = "player-data-" + id.UUIDs[0]
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.zip"`, name))
	if err := s.privacy.Export(r.Context(), servers, id, w); err != nil {
		// the zip has started: the download ends broken, which the browser shows
		s.log.Warn("player data export", "err", err)
	}
}

// POST /privacy/players/erase {"player", "servers", "bans", "logs"}
func (s *Server) erasePlayer(w http.ResponseWriter, r *http.Request) {
	if !s.privacyOn(w) {
		return
	}
	var in struct {
		Player  string   `json:"player"`
		Servers []string `json:"servers"`
		privacy.EraseOptions
	}
	if !decode(w, r, &in) {
		return
	}
	servers, ok := s.playerServers(w, r, in.Servers)
	if !ok {
		return
	}
	// a proxy giving up must not leave a half-erased server behind
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Minute)
	defer cancel()
	id, err := s.privacy.Resolve(ctx, servers, in.Player)
	if err != nil {
		s.playerProblem(w, r, err)
		return
	}
	res := s.privacy.Erase(ctx, servers, id, in.EraseOptions)
	// the proxy's record of the player (bot protection), on every server
	known, err := s.privacy.EraseKnown(ctx, id)
	knownErr := ""
	if err != nil {
		s.log.Warn("erasing known players", "err", err)
		knownErr = "The proxy's record of the player could not be erased. Try again."
	}
	sessions, err := s.privacy.EraseSessions(ctx, id)
	if err != nil {
		s.log.Warn("erasing play sessions", "err", err)
		knownErr = "The proxy's record of the player could not be erased. Try again."
	}
	done := 0
	for _, x := range res {
		if x.Skipped == "" && x.Error == "" {
			done++
		}
	}
	s.store.Audit(ctx, userFrom(r).ID, "privacy.erase", "", fmt.Sprintf("%d of %d servers", done, len(res)))
	writeJSON(w, http.StatusOK, map[string]any{"player": id, "servers": res, "known_players": known, "sessions": sessions, "known_players_error": knownErr})
}

// ---- the signed-in user's own data ----

// GET /account/export: everything the panel keeps about the signed-in user,
// as JSON (Art. 15 and 20).
func (s *Server) exportAccount(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	u := userFrom(r)
	passkeys, err := s.store.Passkeys(ctx, u.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	sessions, err := s.store.UserSessions(ctx, u.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	tokens, err := s.store.APITokens(ctx, u.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	grants, err := s.store.Grants(ctx, "", u.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	audit, err := s.store.AuditByUser(ctx, u.ID, 100000)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	identities, err := s.store.Identities(ctx, u.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var inbox []store.Notification
	for before := ""; ; {
		page, err := s.store.Notifications(ctx, u.ID, before, 100)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		inbox = append(inbox, page...)
		if len(page) < 100 {
			break
		}
		before = page[len(page)-1].ID
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="craterium-account-%s.json"`, u.Username))
	writeJSON(w, http.StatusOK, map[string]any{
		"exported_at":     time.Now().UTC(),
		"account":         map[string]any{"id": u.ID, "username": u.Username, "display_name": u.DisplayName, "role": u.Role, "restricted": u.Restricted, "created_at": u.CreatedAt, "authenticator_app": u.TOTPEnabled()},
		"passkeys":        passkeys,
		"sessions":        sessions,
		"api_tokens":      tokens,
		"server_grants":   grants,
		"linked_accounts": identities,
		"activity":        audit,
		"notifications":   inbox,
		"about":           "Passwords, passkey keys and token secrets are stored only as hashes or public keys and are not included. Addresses are shortened (IPv4 /24, IPv6 /48).",
	})
}
