package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/sso"
	"github.com/Craterium/Craterium/internal/store"
)

type meResponse struct {
	User     *store.User `json:"user"`
	TOTP     bool        `json:"totp"`
	Passkeys int         `json:"passkeys"`
	// Password: the user has one (accounts made by single sign-on have none)
	Password bool `json:"password"`
	// Notice is shown once after signing in until dismissed (an admin reset
	// the authenticator app); "" = none.
	Notice string `json:"notice,omitempty"`
}

func (s *Server) meFor(ctx context.Context, u *store.User) (meResponse, error) {
	pk, err := s.store.Passkeys(ctx, u.ID)
	if err != nil {
		return meResponse{}, err
	}
	notice, err := s.store.SecurityNotice(ctx, u.ID)
	if err != nil {
		return meResponse{}, err
	}
	return meResponse{User: u, TOTP: u.TOTPEnabled(), Passkeys: len(pk), Password: u.PasswordHash != "", Notice: notice}, nil
}

func (s *Server) me(w http.ResponseWriter, r *http.Request) {
	me, err := s.meFor(r.Context(), userFrom(r))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, me)
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Username = strings.TrimSpace(in.Username)
	ip := truncatedIP(r)
	name := strings.ToLower(in.Username)
	// per address, per account from that address, and per account overall with
	// a much larger budget: someone hammering an account from one address
	// cannot lock its owner out, a distributed guesser is still slowed down
	if !s.loginLimit.Allow("ip:"+ip) || !s.loginLimit.Allow("user:"+name+"|"+ip) || !s.accountLimit.Allow(name) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	c, err := s.ssoSettings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// one form for panel passwords and the LDAP directory, in the order the
	// admin chose; the limits above count both
	var u *store.User
	method := methodPassword
	var ldapErr error
	tryLDAP := func() bool {
		if !c.LDAP.Enabled || u != nil {
			return false
		}
		lu, ok, err := s.ldapLogin(r.Context(), c, in.Username, in.Password)
		if err != nil {
			s.log.Warn("ldap: sign-in", "err", err)
			ldapErr = err
		}
		if ok {
			u, method = lu, methodLDAP
		}
		return ok
	}
	if c.LDAP.Order == sso.OrderLDAPFirst {
		tryLDAP()
	}
	var wrong *store.User // a panel user whose password did not match
	if u == nil {
		local, err := s.store.UserByUsername(r.Context(), in.Username)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			s.internal(w, r, err)
			return
		}
		// argon2id takes 64 MiB per check: bound how many run at once
		select {
		case s.hashSlots <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		if local == nil || local.PasswordHash == "" || !localAllowed(c, local) {
			auth.BurnPasswordTime(in.Password)
		} else if err := auth.VerifyPassword(local.PasswordHash, in.Password); err == nil {
			u = local
		} else {
			wrong = local
		}
		<-s.hashSlots
	}
	if c.LDAP.Order != sso.OrderLDAPFirst {
		tryLDAP()
	}
	if u == nil {
		if wrong != nil {
			s.store.Audit(r.Context(), wrong.ID, "login.failed", "", ip)
		}
		s.noteLoginFailed(name, ip)
		if ldapErr != nil {
			problem(w, http.StatusUnauthorized, "Wrong username or password, or the directory server is not reachable.")
			return
		}
		problem(w, http.StatusUnauthorized, "Wrong username or password.")
		return
	}
	if err := s.startSessionVia(w, r, u.ID, u.TOTPEnabled(), method); err != nil {
		s.internal(w, r, err)
		return
	}
	if u.TOTPEnabled() {
		writeJSON(w, http.StatusOK, map[string]any{"mfa_required": "totp"})
		return
	}
	s.noteLogin(r.Context(), u, ip)
	s.store.Audit(r.Context(), u.ID, "login", method, ip)
	s.respondMe(w, r, u)
}

// loginTOTP completes a password login when the user has an authenticator app set up.
func (s *Server) loginTOTP(w http.ResponseWriter, r *http.Request) {
	ss := sessionFrom(r)
	u, _ := r.Context().Value(ctxUser).(*store.User)
	if ss == nil || !ss.MFAPending || u == nil {
		problem(w, http.StatusUnauthorized, "Sign in with your password first.")
		return
	}
	var in struct {
		Code string `json:"code"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !s.loginLimit.Allow("totp:" + u.ID) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	if !s.checkTOTP(r.Context(), u, in.Code) {
		// the password was right: worth a trace in the audit log
		s.store.Audit(r.Context(), u.ID, "login.totp_failed", "", truncatedIP(r))
		s.noteLoginFailed(u.Username, truncatedIP(r))
		problem(w, http.StatusUnauthorized, "That code is not valid. Codes change every 30 seconds.")
		return
	}
	method := ss.Method
	if method == "" {
		method = methodPassword
	}
	// issue a fresh token rather than upgrading the pending one
	_ = s.store.DeleteSession(r.Context(), ss.TokenHash)
	if err := s.startSessionVia(w, r, u.ID, false, method); err != nil {
		s.internal(w, r, err)
		return
	}
	s.noteLogin(r.Context(), u, truncatedIP(r))
	s.store.Audit(r.Context(), u.ID, "login", method+"+totp", truncatedIP(r))
	s.respondMe(w, r, u)
}

func (s *Server) checkTOTP(ctx context.Context, u *store.User, code string) bool {
	step, ok := auth.MatchTOTP(u.TOTPSecret, code, time.Now())
	if !ok {
		return false
	}
	fresh, err := s.store.UseTOTPStep(ctx, u.ID, step)
	return err == nil && fresh
}

func (s *Server) respondMe(w http.ResponseWriter, r *http.Request, u *store.User) {
	me, err := s.meFor(r.Context(), u)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, me)
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if ss := sessionFrom(r); ss != nil {
		_ = s.store.DeleteSession(r.Context(), ss.TokenHash)
	}
	s.clearSessionCookie(w, r)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var in struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !s.loginLimit.Allow("pw:" + u.ID) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	if err := auth.VerifyPassword(u.PasswordHash, in.Current); err != nil {
		problem(w, http.StatusForbidden, "Your current password is not correct.")
		return
	}
	if err := auth.CheckPasswordPolicy(in.New); err != nil {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	hash, err := auth.HashPassword(in.New)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if err := s.store.UpdatePassword(r.Context(), u.ID, hash); err != nil {
		s.internal(w, r, err)
		return
	}
	_ = s.store.DeleteUserSessions(r.Context(), u.ID, sessionFrom(r).TokenHash)
	s.store.Audit(r.Context(), u.ID, "password.changed", "", "")
	w.WriteHeader(http.StatusNoContent)
}

// ---- TOTP enrollment ----

type pendingSecret struct {
	secret string
	until  time.Time
}

type pendingTOTP struct {
	mu sync.Mutex
	m  map[string]pendingSecret
}

func (s *Server) totpBegin(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	if u.TOTPEnabled() {
		problem(w, http.StatusConflict, "An authenticator app is already set up. Turn it off first to replace it.")
		return
	}
	e, err := s.settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	en, err := auth.NewTOTP(e.InstanceName, u.Username)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.totpSetup.mu.Lock()
	s.totpSetup.m[u.ID] = pendingSecret{secret: en.Secret, until: time.Now().Add(10 * time.Minute)}
	s.totpSetup.mu.Unlock()
	writeJSON(w, http.StatusOK, en)
}

func (s *Server) totpEnable(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var in struct {
		Code string `json:"code"`
	}
	if !decode(w, r, &in) {
		return
	}
	s.totpSetup.mu.Lock()
	p, ok := s.totpSetup.m[u.ID]
	s.totpSetup.mu.Unlock()
	if !ok || time.Now().After(p.until) {
		problem(w, http.StatusConflict, "Setup expired. Start again.")
		return
	}
	step, match := auth.MatchTOTP(p.secret, in.Code, time.Now())
	if !match {
		problem(w, http.StatusUnprocessableEntity, "That code does not match. Check the time on your phone and try the next code.")
		return
	}
	if err := s.store.SetTOTP(r.Context(), u.ID, p.secret, step); err != nil {
		s.internal(w, r, err)
		return
	}
	s.totpSetup.mu.Lock()
	delete(s.totpSetup.m, u.ID)
	s.totpSetup.mu.Unlock()
	s.store.Audit(r.Context(), u.ID, "totp.enabled", "", "")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) totpDisable(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var in struct {
		Password string `json:"password"`
		// Code is a current code from the app: a stolen session plus the
		// password must not be enough to drop the second factor. Lost phones
		// are reset by an admin (Users, Reset authenticator).
		Code string `json:"code"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !u.TOTPEnabled() {
		problem(w, http.StatusConflict, "No authenticator app is set up.")
		return
	}
	if !s.loginLimit.Allow("pw:" + u.ID) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	// accounts made by single sign-on have no password: the code is the proof
	if u.PasswordHash != "" {
		if err := auth.VerifyPassword(u.PasswordHash, in.Password); err != nil {
			problem(w, http.StatusForbidden, "Your password is not correct.")
			return
		}
	}
	if !s.checkTOTP(r.Context(), u, in.Code) {
		s.store.Audit(r.Context(), u.ID, "totp.disable_failed", "", truncatedIP(r))
		problem(w, http.StatusForbidden, "That code is not valid. Enter the current code from your authenticator app; if you lost your phone, ask an admin to reset it.")
		return
	}
	if err := s.store.SetTOTP(r.Context(), u.ID, "", 0); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), u.ID, "totp.disabled", "", "")
	w.WriteHeader(http.StatusNoContent)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
