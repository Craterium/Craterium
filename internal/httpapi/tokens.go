package httpapi

import (
	"context"
	"errors"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
)

// Personal API tokens (docs/decisions.md, "API tokens and MCP"). A request
// with an Authorization header is authenticated by its token alone: cookies
// are not read, so it cannot ride on a browser session, and the cookie CSRF
// checks (checkOrigin) do not apply to it. A token acts as its user with at
// most the user's rights, checked at each request (userCan); its scope and
// server list only narrow them. Some endpoints are never open to tokens
// (tokenBlocked).

const (
	maxTokensPerUser = 50
	maxTokenName     = 64
	// tokenTouchEvery throttles the last-used update
	tokenTouchEvery = time.Minute
)

// tokenExpiries are the expiries the UI offers, in days (0 = never).
var tokenExpiries = []int{0, 30, 90, 365}

func tokenFrom(r *http.Request) *store.APIToken { return tokenFromCtx(r.Context()) }

func tokenFromCtx(ctx context.Context) *store.APIToken {
	t, _ := ctx.Value(ctxToken).(*store.APIToken)
	return t
}

// isBearer reports whether the request carries an Authorization: Bearer header.
func isBearer(r *http.Request) bool {
	scheme, _, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	return strings.EqualFold(scheme, "Bearer")
}

// tokenAuth authenticates a request that has an Authorization header. A
// failure is final (401): the request does not fall back to a cookie.
// Failures are rate limited per address.
func (s *Server) tokenAuth(w http.ResponseWriter, r *http.Request, next http.Handler) {
	ip := truncatedIP(r)
	if s.tokenLimit.Exhausted(ip) {
		w.Header().Set("Retry-After", "30")
		problem(w, http.StatusTooManyRequests, "Too many requests with a wrong API token. Wait a minute and try again.")
		return
	}
	t, u, msg := s.verifyToken(r)
	if t == nil {
		s.tokenLimit.Allow(ip)
		w.Header().Set("WWW-Authenticate", `Bearer realm="Craterium", error="invalid_token"`)
		problem(w, http.StatusUnauthorized, msg)
		return
	}
	if reason := tokenBlocked(r, t); reason != "" {
		problem(w, http.StatusForbidden, reason)
		return
	}
	if t.LastUsedAt == nil || time.Since(*t.LastUsedAt) > tokenTouchEvery {
		if err := s.store.TouchAPIToken(r.Context(), t.ID); err != nil {
			s.log.Warn("touch api token", "token", t.ID, "err", err)
		}
	}
	ctx := context.WithValue(r.Context(), ctxUser, u)
	ctx = context.WithValue(ctx, ctxToken, t)
	ctx = store.WithAuditVia(ctx, "token "+t.Name)
	next.ServeHTTP(w, r.WithContext(ctx))
}

// verifyToken checks the request's bearer token; on failure t is nil and msg
// says why.
func (s *Server) verifyToken(r *http.Request) (t *store.APIToken, u *store.User, msg string) {
	scheme, cred, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	cred = strings.TrimSpace(cred)
	if !strings.EqualFold(scheme, "Bearer") || !auth.LooksLikeAPIToken(cred) {
		return nil, nil, "Send a Craterium API token: Authorization: Bearer crt_…"
	}
	t, err := s.store.APITokenByHash(r.Context(), auth.HashToken(cred))
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.log.Error("api token lookup", "err", err)
		}
		return nil, nil, "This API token is not valid. It may have been revoked."
	}
	if t.Expired(time.Now()) {
		return nil, nil, "This API token has expired. Create a new one in your account settings."
	}
	u, err = s.store.UserByID(r.Context(), t.UserID)
	if err != nil {
		return nil, nil, "This API token is not valid. Its user no longer exists."
	}
	return t, u, ""
}

// tokenBlocked says why a token may not call this endpoint ("" = it may).
// Rights on servers are checked later as for every user (userCan); this is
// what no right covers:
//   - account security, the tokens themselves, users, panel settings,
//     self-update, setup: a stolen token must not be able to lock the owner
//     out, make itself permanent or take over the panel; this holds for
//     admins' full tokens too (they sign in for that)
//   - endpoints that hand out other credentials (node tokens, SFTP logins,
//     phpMyAdmin sign-on, a server's grants) that would outlive a revoked token
//   - a read-only token sends nothing but GET (and MCP, which offers it read
//     tools only)
//   - a token limited to some servers reaches only those servers and a few
//     harmless endpoints
func tokenBlocked(r *http.Request, t *store.APIToken) string {
	p := r.URL.Path
	// one spelling only: what is checked here is what the router routes
	if c := path.Clean(p); c != p && c+"/" != p {
		return "API tokens need a canonical path."
	}
	rel, ok := strings.CutPrefix(p, "/api/v1")
	if !ok {
		return "API tokens are for /api/v1."
	}
	seg := strings.Split(strings.Trim(rel, "/"), "/")
	read := r.Method == http.MethodGet || r.Method == http.MethodHead
	if seg[0] == "mcp" && len(seg) == 1 {
		// the MCP endpoint lists and runs its tools by the token's scope
		return ""
	}
	if t.ReadOnly() && !read {
		return "This API token is read-only."
	}
	switch seg[0] {
	case "account", "tokens", "users", "update", "settings", "setup", "dev", "onboarding", "shared-servers", "federation":
		return "API tokens cannot use this endpoint. Sign in to the panel for account, user, token and panel settings."
	case "auth":
		if len(seg) != 2 || seg[1] != "me" {
			return "API tokens cannot use this endpoint."
		}
	case "notifications":
		if len(seg) > 1 && (seg[1] == "channels" || seg[1] == "settings") {
			return "API tokens cannot change notification channels. Sign in to the panel."
		}
	case "nodes":
		if !read {
			return "API tokens cannot add or change nodes."
		}
	case "servers":
		if len(seg) >= 3 {
			switch {
			case seg[2] == "access":
				return "API tokens cannot change who has access to a server."
			case seg[2] == "shares":
				return "API tokens cannot share servers with other panels. Sign in to the panel."
			case seg[2] == "sftp" && !read:
				return "API tokens cannot change SFTP logins. Sign in to the panel."
			case seg[2] == "database" && len(seg) > 3 && seg[3] == "phpmyadmin":
				return "API tokens cannot open phpMyAdmin. Sign in to the panel."
			}
		}
	}
	if len(t.Servers) > 0 {
		switch {
		case seg[0] == "servers" && len(seg) == 1 && read:
			// listServers leaves out the other servers
		case seg[0] == "servers" && len(seg) >= 2:
			if !t.AllowsServer(seg[1]) {
				return "This API token is limited to other servers."
			}
		case seg[0] == "auth", seg[0] == "instance", seg[0] == "software", seg[0] == "catalog",
			seg[0] == "uploads", seg[0] == "schedules" && len(seg) == 2 && seg[1] == "preview",
			seg[0] == "players" && len(seg) == 3 && seg[2] == "head",
			seg[0] == "addons" && len(seg) == 2 && seg[1] == "image":
		default:
			return "This API token is limited to some servers and cannot use this endpoint."
		}
	}
	return ""
}

// requireToken lets only requests authenticated with an API token through.
func requireToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if tokenFrom(r) == nil {
			w.Header().Set("WWW-Authenticate", `Bearer realm="Craterium"`)
			problem(w, http.StatusUnauthorized, "Send a Craterium API token: Authorization: Bearer crt_…")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// ---- managing tokens (signed in, never with a token) ----

type tokenView struct {
	*store.APIToken
	Expired bool `json:"expired"`
	// Username: the owner (admin list only)
	Username string `json:"username,omitempty"`
}

func viewToken(t *store.APIToken) tokenView {
	return tokenView{APIToken: t, Expired: t.Expired(time.Now())}
}

// GET /account/tokens
func (s *Server) listMyTokens(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.APITokens(r.Context(), userFrom(r).ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]tokenView, 0, len(list))
	for _, t := range list {
		out = append(out, viewToken(t))
	}
	writeJSON(w, http.StatusOK, out)
}

// POST /account/tokens {name, scope, expires_days, servers}: the answer has
// the token itself, the only time it is shown.
func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	var in struct {
		Name        string   `json:"name"`
		Scope       string   `json:"scope"`
		ExpiresDays int      `json:"expires_days"`
		Servers     []string `json:"servers"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	if in.Name == "" || utf8.RuneCountInString(in.Name) > maxTokenName || strings.ContainsAny(in.Name, "\r\n\t") {
		problem(w, http.StatusUnprocessableEntity, "Give the token a name of up to 64 characters on one line.")
		return
	}
	if in.Scope != store.ScopeRead && in.Scope != store.ScopeFull {
		problem(w, http.StatusUnprocessableEntity, "Scope must be read or full.")
		return
	}
	if !slices.Contains(tokenExpiries, in.ExpiresDays) {
		problem(w, http.StatusUnprocessableEntity, "Expiry must be 0 (never), 30, 90 or 365 days.")
		return
	}
	servers := []string{}
	for _, id := range in.Servers {
		if slices.Contains(servers, id) {
			continue
		}
		v, err := s.store.Server(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			problem(w, http.StatusUnprocessableEntity, "No server with id "+id+".")
			return
		} else if err != nil {
			s.internal(w, r, err)
			return
		}
		if !s.userCan(r.Context(), u, v, store.RightView) {
			problem(w, http.StatusUnprocessableEntity, "You cannot see server "+v.Name+".")
			return
		}
		servers = append(servers, v.ID)
	}
	n, err := s.store.CountAPITokens(r.Context(), u.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if n >= maxTokensPerUser {
		problem(w, http.StatusConflict, "You have 50 API tokens. Revoke some first.")
		return
	}
	secret, prefix, hash := auth.NewAPIToken()
	t := &store.APIToken{UserID: u.ID, Name: in.Name, Prefix: prefix, TokenHash: hash, Scope: in.Scope, Servers: servers}
	if in.ExpiresDays > 0 {
		exp := time.Now().UTC().Truncate(time.Second).AddDate(0, 0, in.ExpiresDays)
		t.ExpiresAt = &exp
	}
	if err := s.store.CreateAPIToken(r.Context(), t); err != nil {
		s.internal(w, r, err)
		return
	}
	detail := in.Name + " (" + in.Scope
	if len(servers) > 0 {
		detail += ", servers " + strings.Join(servers, ",")
	}
	if t.ExpiresAt != nil {
		detail += ", expires " + t.ExpiresAt.Format(time.DateOnly)
	}
	s.store.Audit(r.Context(), u.ID, "token.created", t.ID, detail+")")
	writeJSON(w, http.StatusCreated, map[string]any{"token": viewToken(t), "secret": secret})
}

// DELETE /account/tokens/{id}
func (s *Server) revokeMyToken(w http.ResponseWriter, r *http.Request) {
	s.revokeToken(w, r, false)
}

// GET /tokens: every user's tokens (admins)
func (s *Server) listAllTokens(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.APITokens(r.Context(), "")
	if err != nil {
		s.internal(w, r, err)
		return
	}
	users, err := s.store.ListUsers(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	names := map[string]string{}
	for _, u := range users {
		names[u.ID] = u.Username
	}
	out := make([]tokenView, 0, len(list))
	for _, t := range list {
		v := viewToken(t)
		v.Username = names[t.UserID]
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, out)
}

// DELETE /tokens/{id}: revoke anyone's token (admins)
func (s *Server) revokeAnyToken(w http.ResponseWriter, r *http.Request) {
	s.revokeToken(w, r, true)
}

func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request, anyUser bool) {
	u := userFrom(r)
	t, err := s.store.APIToken(r.Context(), chi.URLParam(r, "id"))
	if errors.Is(err, store.ErrNotFound) || (err == nil && !anyUser && t.UserID != u.ID) {
		problem(w, http.StatusNotFound, "No such API token.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	if err := s.store.DeleteAPIToken(r.Context(), t.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internal(w, r, err)
		return
	}
	detail := t.Name
	if t.UserID != u.ID {
		if owner, err := s.store.UserByID(r.Context(), t.UserID); err == nil {
			detail += " of " + owner.Username
		}
	}
	s.store.Audit(r.Context(), u.ID, "token.revoked", t.ID, detail)
	w.WriteHeader(http.StatusNoContent)
}
