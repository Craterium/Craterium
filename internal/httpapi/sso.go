package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/sso"
	"github.com/Craterium/Craterium/internal/store"
)

// Single sign-on: OpenID Connect and LDAP (docs/decisions.md, "Single
// sign-on"). internal/sso answers who someone is at the identity server; this
// file links that to a panel user, signs them in and manages the settings.

type ssoState struct {
	oidc  *sso.OIDC
	ldap  *sso.LDAP
	limit *auth.Limiter // OIDC starts and callbacks per address
}

func newSSOState() *ssoState {
	return &ssoState{oidc: sso.NewOIDC(), ldap: sso.NewLDAP(), limit: auth.NewLimiter(20, 10*time.Second)}
}

// sign-in methods stored in sessions and in the audit log ("login" target)
const (
	methodPassword = "password"
	methodPasskey  = "passkey"
	methodOIDC     = store.ProviderOIDC
	methodLDAP     = store.ProviderLDAP
)

const oidcCallbackPath = "/api/v1/auth/oidc/callback"

// ssoAuthRoutes go under /auth (no sign-in needed).
func (s *Server) ssoAuthRoutes(r chi.Router) {
	r.Get("/methods", s.authMethods)
	r.Post("/oidc/start", s.oidcStart)
	r.Get("/oidc/callback", s.oidcCallback)
}

// ssoAccountRoutes go under /account (signed in).
func (s *Server) ssoAccountRoutes(r chi.Router) {
	r.Get("/identities", s.myIdentities)
	r.Post("/identities/oidc", s.oidcLinkStart)
	r.Post("/identities/ldap", s.ldapLink)
	r.Delete("/identities/{id}", s.unlinkMyIdentity)
}

// ssoAdminRoutes go into the admin-only group.
func (s *Server) ssoAdminRoutes(r chi.Router) {
	r.Get("/settings/sso", s.getSSOSettings)
	r.Put("/settings/sso", s.putSSOSettings)
	r.Post("/settings/sso/oidc/test", s.testOIDC)
	r.Post("/settings/sso/ldap/test", s.testLDAP)
	r.Get("/users/sso", s.usersSSO)
	r.Put("/users/{id}/sso", s.putUserInvite)
	r.Delete("/users/{id}/identities/{identity}", s.unlinkUserIdentity)
}

func (s *Server) ssoSettings(ctx context.Context) (sso.Settings, error) {
	kv, err := s.store.Settings(ctx)
	if err != nil {
		return sso.Settings{}, err
	}
	return sso.Load(kv), nil
}

// localAllowed: may u sign in with a password or passkey under these settings?
func localAllowed(c sso.Settings, u *store.User) bool {
	return c.LocalLogin != sso.LocalAdmins || u.Role == store.RoleAdmin
}

// ssoHint tells a user who may not use a password or passkey what to use.
func ssoHint(c sso.Settings) string {
	switch {
	case c.OIDC.Enabled:
		return "Sign in with " + c.OIDC.Label + "."
	case c.LDAP.Enabled:
		return "Sign in with your directory username and password."
	}
	return "Ask an admin to turn password sign-in back on."
}

// ---- public: which sign-in methods the login page offers ----

func (s *Server) authMethods(w http.ResponseWriter, r *http.Request) {
	c, err := s.ssoSettings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	oidc := map[string]any{"enabled": c.OIDC.Enabled}
	if c.OIDC.Enabled {
		oidc["label"] = c.OIDC.Label
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"local": c.LocalLogin,
		"oidc":  oidc,
		"ldap":  c.LDAP.Enabled,
	})
}

// ---- OpenID Connect ----

func (s *Server) oidcCookie(r *http.Request) string {
	if s.secure(r) {
		return "__Host-crt_oidc"
	}
	return "crt_oidc"
}

func (s *Server) oidcRedirect(r *http.Request) string {
	return strings.TrimRight(s.publicURL(r), "/") + oidcCallbackPath
}

// safeNext keeps only paths inside the panel (as devLogin does).
func safeNext(next string) string {
	if !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") || strings.Contains(next, "\\") || len(next) > 512 {
		return "/"
	}
	return next
}

func (s *Server) oidcStart(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Next string `json:"next"`
	}
	if !decode(w, r, &in) {
		return
	}
	s.startOIDC(w, r, safeNext(in.Next), "")
}

func (s *Server) oidcLinkStart(w http.ResponseWriter, r *http.Request) {
	if !decode(w, r, &struct{}{}) {
		return
	}
	s.startOIDC(w, r, "/account", userFrom(r).ID)
}

func (s *Server) startOIDC(w http.ResponseWriter, r *http.Request, next, linkUser string) {
	if !s.sso.limit.Allow("ip:" + truncatedIP(r)) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	c, err := s.ssoSettings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if !c.OIDC.Enabled {
		problem(w, http.StatusNotFound, "Single sign-on is off.")
		return
	}
	// the state cookie is set for this host; the provider sends the browser
	// back to the panel URL, which must be the same host
	if pub, err := url.Parse(s.publicURL(r)); err == nil && !strings.EqualFold(pub.Host, r.Host) {
		problem(w, http.StatusConflict, "Open the panel at "+originOf(pub.String())+" to sign in with "+c.OIDC.Label+".")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	authURL, state, err := s.sso.oidc.Start(ctx, c.OIDC, s.oidcRedirect(r), next, linkUser)
	if err != nil {
		s.log.Warn("oidc: start", "err", err)
		problem(w, http.StatusBadGateway, "The identity server is not reachable. Try again later or sign in with your password.")
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: s.oidcCookie(r), Value: state, Path: "/", MaxAge: int(sso.FlowTTL / time.Second),
		// Lax: sent when the provider redirects the browser back (a top-level GET)
		HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteLaxMode,
	})
	writeJSON(w, http.StatusOK, map[string]string{"url": authURL})
}

// sso failure codes, shown as text by the login and account pages
const (
	ssoErrState   = "state"   // expired, used twice, or another browser
	ssoErrDenied  = "denied"  // the user cancelled at the provider
	ssoErrFailed  = "failed"  // provider error, token invalid
	ssoErrUnknown = "unknown" // no linked account and no auto-create
	ssoErrGroup   = "group"   // not in the required group
	ssoErrOff     = "off"     // turned off meanwhile
	ssoErrTaken   = "taken"   // linking: the identity belongs to someone else
	ssoErrSession = "session" // linking: signed out meanwhile
)

func ssoFail(w http.ResponseWriter, r *http.Request, page, code string) {
	http.Redirect(w, r, page+"?sso_error="+code, http.StatusSeeOther)
}

func (s *Server) oidcCallback(w http.ResponseWriter, r *http.Request) {
	ip := truncatedIP(r)
	if !s.sso.limit.Allow("ip:" + ip) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	q := r.URL.Query()
	state := q.Get("state")
	var cookie string
	if c, err := r.Cookie(s.oidcCookie(r)); err == nil {
		cookie = c.Value
	}
	http.SetCookie(w, &http.Cookie{Name: s.oidcCookie(r), Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteLaxMode})
	// the state must be the one this browser started with (login CSRF), and
	// a flow is taken once (replay)
	if !sso.SameState(cookie, state) {
		ssoFail(w, r, "/login", ssoErrState)
		return
	}
	fl, ok := s.sso.oidc.Flows.Take(state)
	if !ok {
		ssoFail(w, r, "/login", ssoErrState)
		return
	}
	page := "/login"
	if fl.LinkUser != "" {
		page = "/account"
	}
	if e := q.Get("error"); e != "" {
		if e == "access_denied" {
			ssoFail(w, r, page, ssoErrDenied)
			return
		}
		s.log.Warn("oidc: the provider returned an error", "error", e, "description", trunc(q.Get("error_description"), 200))
		ssoFail(w, r, page, ssoErrFailed)
		return
	}
	c, err := s.ssoSettings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if !c.OIDC.Enabled {
		ssoFail(w, r, page, ssoErrOff)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	id, err := s.sso.oidc.Finish(ctx, c.OIDC, fl, q.Get("code"))
	if err != nil {
		s.log.Warn("oidc: sign-in failed", "err", err)
		s.noteLoginFailed("oidc", ip)
		ssoFail(w, r, page, ssoErrFailed)
		return
	}
	if fl.LinkUser != "" {
		s.finishOIDCLink(w, r, fl, id, c)
		return
	}
	u, code, err := s.ssoUser(r.Context(), id, c.OIDC.Accounts)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if code != "" {
		s.log.Info("oidc: sign-in refused", "reason", code, "issuer", id.Issuer, "subject", id.Subject, "username", id.Username)
		s.noteLoginFailed(id.Username, ip)
		ssoFail(w, r, page, code)
		return
	}
	// the panel's own authenticator app still counts unless the provider is
	// trusted to have asked for a second factor
	pending := u.TOTPEnabled() && !c.OIDC.TrustMFA
	if err := s.startSessionVia(w, r, u.ID, pending, methodOIDC); err != nil {
		s.internal(w, r, err)
		return
	}
	if pending {
		http.Redirect(w, r, "/login?step=totp&next="+url.QueryEscape(fl.Next), http.StatusSeeOther)
		return
	}
	s.noteLogin(r.Context(), u, ip)
	s.store.Audit(r.Context(), u.ID, "login", methodOIDC, ip)
	http.Redirect(w, r, fl.Next, http.StatusSeeOther)
}

func trunc(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (s *Server) finishOIDCLink(w http.ResponseWriter, r *http.Request, fl *sso.Flow, id *sso.Identity, c sso.Settings) {
	// the browser must still be signed in as the user who started linking
	if u := userFrom(r); u == nil || u.ID != fl.LinkUser {
		ssoFail(w, r, "/account", ssoErrSession)
		return
	}
	if !c.OIDC.Allowed(id) {
		ssoFail(w, r, "/account", ssoErrGroup)
		return
	}
	if code := s.linkIdentity(r.Context(), fl.LinkUser, id); code != "" {
		ssoFail(w, r, "/account", code)
		return
	}
	http.Redirect(w, r, "/account?linked=oidc", http.StatusSeeOther)
}

// linkIdentity links id to the user; it returns a failure code, or "".
func (s *Server) linkIdentity(ctx context.Context, userID string, id *sso.Identity) string {
	now := time.Now().UTC()
	err := s.store.LinkIdentity(ctx, &store.Identity{UserID: userID, Provider: id.Provider, Issuer: id.Issuer, Subject: id.Subject,
		Username: id.Username, Email: id.Email, LastLoginAt: &now})
	if errors.Is(err, store.ErrConflict) {
		return ssoErrTaken
	}
	if err != nil {
		s.log.Error("link identity", "err", err)
		return ssoErrFailed
	}
	s.store.Audit(ctx, userID, "identity.linked", userID, id.Provider+" "+id.Username)
	return ""
}

// ssoUser finds or creates the panel user for an identity and applies the
// group mapping. A non-empty code refuses the sign-in.
func (s *Server) ssoUser(ctx context.Context, id *sso.Identity, a sso.Accounts) (*store.User, string, error) {
	if !a.Allowed(id) {
		return nil, ssoErrGroup, nil
	}
	ident := &store.Identity{Provider: id.Provider, Issuer: id.Issuer, Subject: id.Subject, Username: id.Username, Email: id.Email}
	var u *store.User
	known, err := s.store.IdentityBySubject(ctx, id.Provider, id.Issuer, id.Subject)
	switch {
	case err == nil:
		if u, err = s.store.UserByID(ctx, known.UserID); err != nil {
			return nil, "", err
		}
		_ = s.store.TouchIdentity(ctx, known.ID, id.Username, id.Email)
	case errors.Is(err, store.ErrNotFound):
		now := time.Now().UTC()
		ident.LastLoginAt = &now
		u, err = s.store.ClaimSSOInvite(ctx, inviteValues(id), ident)
		if err == nil {
			s.store.Audit(ctx, u.ID, "identity.linked", u.ID, id.Provider+" "+id.Username+" (invitation)")
			break
		}
		if errors.Is(err, store.ErrConflict) {
			return nil, ssoErrTaken, nil
		}
		if !errors.Is(err, store.ErrNotFound) {
			return nil, "", err
		}
		if !a.AutoCreate {
			return nil, ssoErrUnknown, nil
		}
		if u, err = s.createSSOUser(ctx, id, a, ident); err != nil {
			return nil, "", err
		}
	default:
		return nil, "", err
	}
	if a.MapsRoles() {
		if err := s.syncRole(ctx, u, id, a); err != nil {
			return nil, "", err
		}
	}
	return u, "", nil
}

// inviteValues: what an invitation may match. An email only when the
// identity server says it is verified; a username only from LDAP, where the
// directory's admins set it (many OIDC providers let users rename themselves).
func inviteValues(id *sso.Identity) []string {
	var v []string
	if id.Email != "" && id.EmailVerified {
		v = append(v, id.Email)
	}
	if id.Provider == store.ProviderLDAP && id.Username != "" {
		v = append(v, id.Username)
	}
	return v
}

func (s *Server) createSSOUser(ctx context.Context, id *sso.Identity, a sso.Accounts, ident *store.Identity) (*store.User, error) {
	role, restricted := a.DefaultRole, a.DefaultRestricted
	if m := a.Role(id); m != "" {
		role = m
	}
	if role == store.RoleAdmin {
		restricted = false
	}
	name := id.Name
	if len(name) > 64 {
		name = name[:64]
	}
	cands := id.UsernameCandidates()
	base := cands[0]
	if len(base) > 27 {
		base = base[:27]
	}
	for i := 0; i < 5; i++ {
		cands = append(cands, base+"-"+store.NewID()[:4])
	}
	for _, un := range cands {
		u := store.NewUser(un, name, role, "")
		u.Restricted = restricted
		err := s.store.CreateSSOUser(ctx, u, ident)
		if errors.Is(err, store.ErrConflict) {
			// the username is taken (or the identity was linked meanwhile)
			if _, e := s.store.IdentityBySubject(ctx, ident.Provider, ident.Issuer, ident.Subject); e == nil {
				return nil, errors.New("identity linked twice at once")
			}
			continue
		}
		if err != nil {
			return nil, err
		}
		s.store.Audit(ctx, "", "user.created", u.ID, u.Username+" ("+id.Provider+")")
		return u, nil
	}
	return nil, errors.New("no free username for " + id.Username)
}

// syncRole sets the role the groups give (members of neither group get the
// default role). The last admin is never demoted this way.
func (s *Server) syncRole(ctx context.Context, u *store.User, id *sso.Identity, a sso.Accounts) error {
	want := a.Role(id)
	if want == "" {
		want = a.DefaultRole
	}
	if want == u.Role {
		return nil
	}
	restricted := u.Restricted
	switch {
	case want == store.RoleAdmin:
		restricted = false
	case u.Role == store.RoleAdmin:
		n, err := s.store.CountAdmins(ctx)
		if err != nil {
			return err
		}
		if n <= 1 {
			s.log.Warn("sso: groups would demote the last admin; kept as admin", "user", u.Username)
			return nil
		}
		restricted = a.DefaultRestricted
	}
	if err := s.store.UpdateUserRole(ctx, u.ID, want, restricted); err != nil {
		return err
	}
	s.store.Audit(ctx, "", "user.role", u.ID, want+" (groups at "+id.Provider+")")
	u.Role, u.Restricted = want, restricted
	return nil
}

// ---- LDAP in the password form ----

// ldapLogin tries the directory. ok=false with err=nil: wrong username or
// password (or refused); err: the directory could not be asked.
func (s *Server) ldapLogin(ctx context.Context, c sso.Settings, username, password string) (*store.User, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	id, err := s.sso.ldap.Authenticate(ctx, c.LDAP, username, password)
	if errors.Is(err, sso.ErrBadCredentials) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	u, code, err := s.ssoUser(ctx, id, c.LDAP.Accounts)
	if err != nil {
		return nil, false, err
	}
	if code != "" {
		s.log.Info("ldap: sign-in refused", "reason", code, "username", id.Username)
		return nil, false, nil
	}
	return u, true, nil
}

// ---- account: linked identities ----

type identityView struct {
	*store.Identity
	// Active: the provider is on and still the same issuer
	Active bool `json:"active"`
}

func identityActive(c sso.Settings, i *store.Identity) bool {
	switch i.Provider {
	case store.ProviderOIDC:
		return c.OIDC.Enabled && i.Issuer == c.OIDC.Issuer
	case store.ProviderLDAP:
		return c.LDAP.Enabled && i.Issuer == c.LDAP.Issuer()
	}
	return false
}

func (s *Server) myIdentities(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	c, err := s.ssoSettings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	list, err := s.store.Identities(r.Context(), u.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]identityView, 0, len(list))
	for _, i := range list {
		out = append(out, identityView{Identity: i, Active: identityActive(c, i)})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"identities": out,
		"oidc":       map[string]any{"enabled": c.OIDC.Enabled, "label": c.OIDC.Label},
		"ldap":       c.LDAP.Enabled,
		"local":      localAllowed(c, u),
		"password":   u.PasswordHash != "",
	})
}

func (s *Server) ldapLink(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	if !s.loginLimit.Allow("pw:" + u.ID) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	c, err := s.ssoSettings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if !c.LDAP.Enabled {
		problem(w, http.StatusNotFound, "LDAP sign-in is off.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	id, err := s.sso.ldap.Authenticate(ctx, c.LDAP, strings.TrimSpace(in.Username), in.Password)
	if errors.Is(err, sso.ErrBadCredentials) {
		problem(w, http.StatusForbidden, "Wrong directory username or password.")
		return
	}
	if err != nil {
		s.log.Warn("ldap: link", "err", err)
		problem(w, http.StatusBadGateway, "The directory server is not reachable. Try again later.")
		return
	}
	if !c.LDAP.Allowed(id) {
		problem(w, http.StatusForbidden, "This directory account is not in the group that may sign in here.")
		return
	}
	switch s.linkIdentity(r.Context(), u.ID, id) {
	case "":
	case ssoErrTaken:
		problem(w, http.StatusConflict, "This directory account is linked to another panel account, or yours already has one. Unlink it there first.")
		return
	default:
		problem(w, http.StatusInternalServerError, "Linking failed. Check the panel log.")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// otherWayIn reports whether u can still sign in without identity skip
// (a password or passkey where local sign-in is allowed, or another active
// identity).
func (s *Server) otherWayIn(ctx context.Context, c sso.Settings, u *store.User, skip string) (bool, error) {
	if localAllowed(c, u) {
		if u.PasswordHash != "" {
			return true, nil
		}
		pk, err := s.store.Passkeys(ctx, u.ID)
		if err != nil {
			return false, err
		}
		if len(pk) > 0 {
			return true, nil
		}
	}
	list, err := s.store.Identities(ctx, u.ID)
	if err != nil {
		return false, err
	}
	for _, i := range list {
		if i.ID != skip && identityActive(c, i) {
			return true, nil
		}
	}
	return false, nil
}

func (s *Server) unlinkMyIdentity(w http.ResponseWriter, r *http.Request) {
	s.unlink(w, r, userFrom(r), chi.URLParam(r, "id"))
}

func (s *Server) unlinkUserIdentity(w http.ResponseWriter, r *http.Request) {
	target, err := s.store.UserByID(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "User not found.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	s.unlink(w, r, target, chi.URLParam(r, "identity"))
}

func (s *Server) unlink(w http.ResponseWriter, r *http.Request, target *store.User, id string) {
	c, err := s.ssoSettings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	// an admin may cut off another operator or viewer (and invite them again);
	// nobody removes their own last way in, and no admin is left without one
	if target.ID == userFrom(r).ID || target.Role == store.RoleAdmin {
		ok, err := s.otherWayIn(r.Context(), c, target, id)
		if err != nil {
			s.internal(w, r, err)
			return
		}
		if !ok {
			msg := "This is the only way left to sign in to this account. Add a passkey or link another account first."
			if !localAllowed(c, target) {
				msg = "This is the only way left to sign in to this account. Link another account first."
			}
			problem(w, http.StatusConflict, msg)
			return
		}
	}
	if err := s.store.UnlinkIdentity(r.Context(), target.ID, id); errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "No such linked account.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "identity.unlinked", target.ID, id)
	w.WriteHeader(http.StatusNoContent)
}

// ---- admin: settings ----

func (s *Server) getSSOSettings(w http.ResponseWriter, r *http.Request) {
	c, err := s.ssoSettings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	e, err := s.settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"settings":       c.Redacted(),
		"redirect_url":   s.oidcRedirect(r),
		"public_url_set": e.PublicURL != "",
		"ldap_issuer":    c.LDAP.Issuer(),
	})
}

type ssoInput struct {
	sso.Settings
	// secrets: "" keeps the stored one; Clear* removes it
	ClearOIDCSecret bool `json:"clear_oidc_client_secret"`
	ClearLDAPSecret bool `json:"clear_ldap_bind_password"`
}

func (in *ssoInput) merge(stored sso.Settings) {
	if in.OIDC.ClientSecret == "" && !in.ClearOIDCSecret {
		in.OIDC.ClientSecret = stored.OIDC.ClientSecret
	}
	if in.LDAP.BindPassword == "" && !in.ClearLDAPSecret {
		in.LDAP.BindPassword = stored.LDAP.BindPassword
	}
}

func (s *Server) putSSOSettings(w http.ResponseWriter, r *http.Request) {
	var in ssoInput
	if !decode(w, r, &in) {
		return
	}
	stored, err := s.ssoSettings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	in.merge(stored)
	next := in.Settings
	if err := next.Validate(); err != nil {
		problem(w, http.StatusUnprocessableEntity, capitalize(err.Error())+".")
		return
	}
	// the admin saving must keep a way in
	me := userFrom(r)
	if ok, err := s.otherWayIn(r.Context(), next, me, ""); err != nil {
		s.internal(w, r, err)
		return
	} else if !ok {
		problem(w, http.StatusConflict, "You sign in only through an identity server this change turns off or replaces. Add a passkey in Account first, or keep it on.")
		return
	}
	if err := s.store.SetSettings(r.Context(), map[string]string{sso.SettingKey: next.Encode()}); err != nil {
		s.internal(w, r, err)
		return
	}
	s.sso.oidc.Forget()
	s.store.Audit(r.Context(), me.ID, "settings.sso", "", ssoAuditDetail(stored, next))
	s.getSSOSettings(w, r)
}

// ssoAuditDetail names what changed (never the secrets' values).
func ssoAuditDetail(a, b sso.Settings) string {
	var ch []string
	add := func(name string, changed bool) {
		if changed {
			ch = append(ch, name)
		}
	}
	add("local_login="+b.LocalLogin, a.LocalLogin != b.LocalLogin)
	add("oidc.enabled="+boolStr(b.OIDC.Enabled), a.OIDC.Enabled != b.OIDC.Enabled)
	add("oidc.issuer", a.OIDC.Issuer != b.OIDC.Issuer)
	add("oidc.client_secret(redacted)", a.OIDC.ClientSecret != b.OIDC.ClientSecret)
	add("ldap.enabled="+boolStr(b.LDAP.Enabled), a.LDAP.Enabled != b.LDAP.Enabled)
	add("ldap.url", a.LDAP.URL != b.LDAP.URL)
	add("ldap.bind_password(redacted)", a.LDAP.BindPassword != b.LDAP.BindPassword)
	a.OIDC.ClientSecret, b.OIDC.ClientSecret, a.LDAP.BindPassword, b.LDAP.BindPassword = "", "", "", ""
	if len(ch) == 0 || a.Encode() != b.Encode() {
		ch = append(ch, "options")
	}
	return strings.Join(ch, ",")
}

func boolStr(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func (s *Server) testOIDC(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Issuer string `json:"issuer"`
	}
	if !decode(w, r, &in) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	d, err := s.sso.oidc.Discover(ctx, strings.TrimRight(strings.TrimSpace(in.Issuer), "/"))
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{"ok": false, "error": capitalize(err.Error()) + "."})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "discovery": d})
}

func (s *Server) testLDAP(w http.ResponseWriter, r *http.Request) {
	var in struct {
		LDAP            sso.LDAPConfig `json:"ldap"`
		ClearLDAPSecret bool           `json:"clear_ldap_bind_password"`
		Username        string         `json:"username"`
		Password        string         `json:"password"`
	}
	if !decode(w, r, &in) {
		return
	}
	stored, err := s.ssoSettings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	full := ssoInput{Settings: stored, ClearLDAPSecret: in.ClearLDAPSecret}
	full.LDAP = in.LDAP
	full.merge(stored)
	full.LDAP.Enabled = true // check as if it were on
	if err := full.Settings.Validate(); err != nil {
		writeJSON(w, http.StatusOK, sso.LDAPTest{Error: capitalize(err.Error()) + "."})
		return
	}
	if in.Password != "" && !s.loginLimit.Allow("pw:"+userFrom(r).ID) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.sso.ldap.Test(ctx, full.LDAP, strings.TrimSpace(in.Username), in.Password))
}

// ---- admin: per user ----

func (s *Server) usersSSO(w http.ResponseWriter, r *http.Request) {
	c, err := s.ssoSettings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	list, err := s.store.Identities(r.Context(), "")
	if err != nil {
		s.internal(w, r, err)
		return
	}
	invites, err := s.store.SSOInvites(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	type entry struct {
		Identities []identityView `json:"identities"`
		Invite     string         `json:"invite"`
	}
	out := map[string]*entry{}
	get := func(id string) *entry {
		if out[id] == nil {
			out[id] = &entry{Identities: []identityView{}}
		}
		return out[id]
	}
	for _, i := range list {
		e := get(i.UserID)
		e.Identities = append(e.Identities, identityView{Identity: i, Active: identityActive(c, i)})
	}
	for id, v := range invites {
		get(id).Invite = v
	}
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	noPassword := []string{}
	for _, u := range users {
		if u.PasswordHash == "" {
			noPassword = append(noPassword, u.ID)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out, "no_password": noPassword,
		"oidc": c.OIDC.Enabled, "ldap": c.LDAP.Enabled})
}

func validInvite(v string) bool {
	return len(v) <= 254 && !strings.ContainsAny(v, " \t\r\n\x00")
}

func (s *Server) putUserInvite(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Invite string `json:"invite"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Invite = strings.TrimSpace(in.Invite)
	if !validInvite(in.Invite) {
		problem(w, http.StatusUnprocessableEntity, "Enter an email address or a directory username without spaces.")
		return
	}
	id := chi.URLParam(r, "id")
	if _, err := s.store.UserByID(r.Context(), id); errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "User not found.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	if err := s.store.SetSSOInvite(r.Context(), id, in.Invite); errors.Is(err, store.ErrConflict) {
		problem(w, http.StatusConflict, "Another user is already invited under this name.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "user.sso_invite", id, in.Invite)
	w.WriteHeader(http.StatusNoContent)
}
