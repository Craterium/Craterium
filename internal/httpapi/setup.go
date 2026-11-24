package httpapi

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/store"
)

var usernameRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{1,31}$`)

func (s *Server) setupStatus(w http.ResponseWriter, r *http.Request) {
	n, err := s.store.CountUsers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"needed":              n == 0,
		"suggested_url":       requestOrigin(r),
		"public_url_locked":   s.cfg.Server.PublicURL != "",
		"public_url":          s.cfg.Server.PublicURL,
		"default_api_url":     s.cfg.CrateriumAPI.URL,
		"password_min_length": auth.MinPasswordLen,
	})
}

func (s *Server) validSetupCode(code string) bool {
	s.mu.Lock()
	want := s.setupCode
	s.mu.Unlock()
	code = strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), " ", ""))
	if want == "" || len(code) != len(want) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(code), []byte(want)) == 1
}

// setupVerify lets the wizard check the code before asking for everything else.
func (s *Server) setupVerify(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !s.setupLimit.Allow(truncatedIP(r)) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	if !s.validSetupCode(in.Code) {
		problem(w, http.StatusForbidden, "That setup code is not right. It is printed in the panel log on startup.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) setupCreateAdmin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code         string `json:"code"`
		InstanceName string `json:"instance_name"`
		PublicURL    string `json:"public_url"`
		Username     string `json:"username"`
		DisplayName  string `json:"display_name"`
		Password     string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !s.setupLimit.Allow(truncatedIP(r)) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	if !s.validSetupCode(in.Code) {
		problem(w, http.StatusForbidden, "That setup code is not right. It is printed in the panel log on startup.")
		return
	}
	in.InstanceName = strings.TrimSpace(in.InstanceName)
	in.Username = strings.TrimSpace(in.Username)
	in.DisplayName = strings.TrimSpace(in.DisplayName)
	in.PublicURL = strings.TrimRight(strings.TrimSpace(in.PublicURL), "/")
	if s.cfg.Server.PublicURL != "" {
		in.PublicURL = s.cfg.Server.PublicURL
	}
	switch {
	case in.InstanceName == "" || utf8.RuneCountInString(in.InstanceName) > 48:
		problem(w, http.StatusUnprocessableEntity, "Give your panel a name (up to 48 characters).")
		return
	case !usernameRe.MatchString(in.Username):
		problem(w, http.StatusUnprocessableEntity, "Usernames are 2 to 32 characters: letters, numbers, dot, dash and underscore.")
		return
	case utf8.RuneCountInString(in.DisplayName) > 64:
		problem(w, http.StatusUnprocessableEntity, "Display name is too long (64 characters max).")
		return
	}
	if err := config.CheckHTTPURL(in.PublicURL); err != nil {
		problem(w, http.StatusUnprocessableEntity, "Panel URL: "+err.Error()+".")
		return
	}
	if err := auth.CheckPasswordPolicy(in.Password); err != nil {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	hash, err := auth.HashPassword(in.Password)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	u := store.NewUser(in.Username, in.DisplayName, store.RoleAdmin, hash)
	err = s.store.CreateFirstAdmin(r.Context(), u, map[string]string{
		store.SettingInstanceName: in.InstanceName,
		store.SettingPublicURL:    in.PublicURL,
	})
	if errors.Is(err, store.ErrConflict) {
		problem(w, http.StatusConflict, "This panel is already set up. Sign in instead.")
		return
	}
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.mu.Lock()
	s.setupCode = ""
	s.mu.Unlock()
	s.store.Audit(r.Context(), u.ID, "setup.admin_created", u.ID, "")
	s.log.Info("first admin created, setup code invalidated", "user", u.Username)

	if err := s.startSession(w, r, u.ID, false); err != nil {
		s.internal(w, r, err)
		return
	}
	s.respondMe(w, r, u)
}

func (s *Server) onboardingComplete(w http.ResponseWriter, r *http.Request) {
	if err := s.store.SetSettings(r.Context(), map[string]string{store.SettingOnboardingDone: "true"}); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "setup.onboarding_done", "", "")
	w.WriteHeader(http.StatusNoContent)
}
