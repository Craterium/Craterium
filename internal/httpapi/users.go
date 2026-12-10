package httpapi

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
)

const restrictedAdmin = "Admins see every server; only operators and viewers can be limited to their assigned servers."

type userView struct {
	*store.User
	TOTP bool `json:"totp"`
	// Grants: extra rights on single servers (access.go); only in the list
	Grants []userGrant `json:"grants,omitempty"`
}

type userGrant struct {
	ServerID   string   `json:"server_id"`
	ServerName string   `json:"server_name"`
	Rights     []string `json:"rights"`
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request) {
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	grants, err := s.store.Grants(r.Context(), "", "")
	if err != nil {
		s.internal(w, r, err)
		return
	}
	servers, err := s.store.Servers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	names := map[string]string{}
	for _, v := range servers {
		names[v.ID] = v.Name
	}
	byUser := map[string][]userGrant{}
	for _, g := range grants {
		byUser[g.UserID] = append(byUser[g.UserID], userGrant{ServerID: g.ServerID, ServerName: names[g.ServerID], Rights: g.Rights})
	}
	out := make([]userView, 0, len(users))
	for _, u := range users {
		gs := byUser[u.ID]
		if gs == nil {
			gs = []userGrant{}
		}
		out = append(out, userView{User: u, TOTP: u.TOTPEnabled(), Grants: gs})
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username    string `json:"username"`
		DisplayName string `json:"display_name"`
		Role        string `json:"role"`
		Restricted  bool   `json:"restricted"`
		Password    string `json:"password"`
		// SSOInvite: email or directory username of the identity server
		// account that may claim this user at its first single sign-on; with
		// it the password may be left empty (sso.go)
		SSOInvite string `json:"sso_invite"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	switch {
	case !usernameRe.MatchString(in.Username):
		problem(w, http.StatusUnprocessableEntity, "Usernames are 2 to 32 characters: letters, numbers, dot, dash and underscore.")
		return
	case utf8.RuneCountInString(in.DisplayName) > 64:
		problem(w, http.StatusUnprocessableEntity, "Display name is too long (64 characters max).")
		return
	case !store.ValidRole(in.Role):
		problem(w, http.StatusUnprocessableEntity, "Role must be admin, operator or viewer.")
		return
	case in.Restricted && in.Role == store.RoleAdmin:
		problem(w, http.StatusUnprocessableEntity, restrictedAdmin)
		return
	}
	in.SSOInvite = strings.TrimSpace(in.SSOInvite)
	if !validInvite(in.SSOInvite) {
		problem(w, http.StatusUnprocessableEntity, "Enter an email address or a directory username without spaces.")
		return
	}
	var hash string
	if in.Password != "" || in.SSOInvite == "" {
		if err := auth.CheckPasswordPolicy(in.Password); err != nil {
			problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
			return
		}
		var err error
		if hash, err = auth.HashPassword(in.Password); err != nil {
			s.internal(w, r, err)
			return
		}
	}
	u := store.NewUser(in.Username, in.DisplayName, in.Role, hash)
	u.Restricted = in.Restricted
	if err := s.store.CreateUser(r.Context(), u); errors.Is(err, store.ErrConflict) {
		problem(w, http.StatusConflict, "That username is taken.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	if in.SSOInvite != "" {
		if err := s.store.SetSSOInvite(r.Context(), u.ID, in.SSOInvite); err != nil {
			_ = s.store.DeleteUser(r.Context(), u.ID)
			if errors.Is(err, store.ErrConflict) {
				problem(w, http.StatusConflict, "Another user is already invited under this name.")
				return
			}
			s.internal(w, r, err)
			return
		}
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "user.created", u.ID, u.Username)
	writeJSON(w, http.StatusCreated, userView{User: u})
}

func (s *Server) updateUser(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	var in struct {
		Role       string `json:"role"`
		Restricted *bool  `json:"restricted"` // unchanged when left out
	}
	if !decode(w, r, &in) {
		return
	}
	target, err := s.store.UserByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "User not found.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	if in.Role == "" {
		in.Role = target.Role
	}
	restricted := target.Restricted
	if in.Restricted != nil {
		restricted = *in.Restricted
	}
	if in.Role == store.RoleAdmin {
		if in.Restricted != nil && *in.Restricted {
			problem(w, http.StatusUnprocessableEntity, restrictedAdmin)
			return
		}
		restricted = false
	}
	if !store.ValidRole(in.Role) {
		problem(w, http.StatusUnprocessableEntity, "Role must be admin, operator or viewer.")
		return
	}
	if target.Role == store.RoleAdmin && in.Role != store.RoleAdmin && !s.otherAdminExists(w, r) {
		return
	}
	if err := s.store.UpdateUserRole(r.Context(), id, in.Role, restricted); err != nil {
		s.internal(w, r, err)
		return
	}
	if in.Role != target.Role {
		s.store.Audit(r.Context(), userFrom(r).ID, "user.role", id, in.Role)
	}
	if restricted != target.Restricted {
		s.store.Audit(r.Context(), userFrom(r).ID, "user.restricted", id, strconv.FormatBool(restricted))
	}
	target.Role, target.Restricted = in.Role, restricted
	writeJSON(w, http.StatusOK, userView{User: target, TOTP: target.TOTPEnabled()})
}

func (s *Server) deleteUser(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if id == userFrom(r).ID {
		problem(w, http.StatusConflict, "You cannot delete your own account.")
		return
	}
	target, err := s.store.UserByID(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "User not found.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	if target.Role == store.RoleAdmin && !s.otherAdminExists(w, r) {
		return
	}
	if err := s.store.DeleteUser(r.Context(), id); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "user.deleted", id, target.Username)
	// what they did stays in the log, but not their name or addresses
	if err := s.store.AnonymizeUserAudit(r.Context(), id, target.Username); err != nil {
		s.log.Warn("anonymize the audit log of a deleted user", "user", id, "err", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

// otherAdminExists keeps at least one admin around.
func (s *Server) otherAdminExists(w http.ResponseWriter, r *http.Request) bool {
	n, err := s.store.CountAdmins(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return false
	}
	if n <= 1 {
		problem(w, http.StatusConflict, "This is the last admin. Make someone else an admin first.")
		return false
	}
	return true
}
