package httpapi

import (
	"errors"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/store"
)

// TOTPResetNotice is what a user sees after signing in once an admin (or the
// command line) turned their authenticator app off.
func TOTPResetNotice(by string, at time.Time) string {
	who := "An admin"
	if by != "" {
		who = by
	}
	return who + " turned off your authenticator app on " + at.UTC().Format("2006-01-02 15:04 UTC") +
		" (lost phone). Your account is protected by your password only: set the app up again in Account."
}

// POST /users/{id}/totp/reset (admins): turn off the authenticator app of a
// user who lost their phone. Audited; their sessions end, and they are told
// on their next sign-in. Admins turn off their own app in Account, with a code.
func (s *Server) resetUserTOTP(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	me := userFrom(r)
	if id == me.ID {
		problem(w, http.StatusConflict, "Turn off your own authenticator app in Account, with a current code.")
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
	if !target.TOTPEnabled() {
		problem(w, http.StatusConflict, "This user has no authenticator app set up.")
		return
	}
	if err := s.store.ResetTOTP(r.Context(), id, TOTPResetNotice(cmpOr(me.DisplayName, me.Username), time.Now())); err != nil {
		s.internal(w, r, err)
		return
	}
	// a session that passed the second factor stays out: they sign in again
	_ = s.store.DeleteAllUserSessions(r.Context(), id)
	s.store.Audit(r.Context(), me.ID, "user.totp_reset", id, target.Username)
	target.TOTPSecret = ""
	writeJSON(w, http.StatusOK, userView{User: target, TOTP: false})
}

// POST /account/notice/dismiss: the user read their security notice.
func (s *Server) dismissNotice(w http.ResponseWriter, r *http.Request) {
	if err := s.store.SetSecurityNotice(r.Context(), userFrom(r).ID, ""); err != nil {
		s.internal(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
