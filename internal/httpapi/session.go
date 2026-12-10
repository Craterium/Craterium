package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/federation"
	"github.com/Craterium/Craterium/internal/store"
)

const sessionTokenPrefix = "crts_"

// cookieName uses the __Host- prefix on https, which pins the cookie to this host and path /.
func (s *Server) cookieName(r *http.Request) string {
	if s.secure(r) {
		return "__Host-crt_session"
	}
	return "crt_session"
}

// secure reports whether the browser reached this request over https. It
// follows the request, not the configured public URL: the panel is often also
// opened at http://<LAN IP>, where a Secure cookie would be dropped and every
// request after sign-in would look signed out.
func (s *Server) secure(r *http.Request) bool {
	// X-Forwarded-Proto survives realIP only from a trusted proxy
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		return true
	}
	// TLS ended at a proxy that is not in trusted_proxies: if the request came
	// in under the https public host, the browser is on https
	pub, err := url.Parse(s.publicURL(r))
	return err == nil && pub.Scheme == "https" && strings.EqualFold(pub.Host, r.Host)
}

func (s *Server) startSession(w http.ResponseWriter, r *http.Request, userID string, mfaPending bool) error {
	return s.startSessionVia(w, r, userID, mfaPending, "")
}

// startSessionVia records how the user signed in (password, passkey, oidc,
// ldap); a pending second factor keeps it for the audit entry.
func (s *Server) startSessionVia(w http.ResponseWriter, r *http.Request, userID string, mfaPending bool, method string) error {
	token, hash := auth.NewToken(sessionTokenPrefix)
	now := time.Now()
	ttl := s.cfg.Auth.SessionTTL.Duration
	if mfaPending {
		ttl = 5 * time.Minute
	}
	ua := r.UserAgent()
	if len(ua) > 200 {
		ua = ua[:200]
	}
	if err := s.store.CreateSession(r.Context(), &store.Session{
		TokenHash: hash, UserID: userID, MFAPending: mfaPending,
		CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(ttl),
		UserAgent: ua, IP: truncatedIP(r), Method: method,
	}); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: s.cookieName(r), Value: token, Path: "/",
		HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteLaxMode,
		// session cookie on purpose: the server-side expiry is what counts
	})
	return nil
}

func (s *Server) clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: s.cookieName(r), Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteLaxMode})
}

// loadSession attaches the session and user (if any) to the request context.
// A request with an Authorization header is authenticated by its API token
// only, never by the cookie (tokens.go).
func (s *Server) loadSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			if _, cred, _ := strings.Cut(r.Header.Get("Authorization"), " "); isBearer(r) && federation.LooksLikeCredential(strings.TrimSpace(cred)) {
				s.shareAuth(w, r, next) // another panel using a shared server
				return
			}
			s.tokenAuth(w, r, next)
			return
		}
		c, err := r.Cookie(s.cookieName(r))
		if err != nil || !strings.HasPrefix(c.Value, sessionTokenPrefix) {
			next.ServeHTTP(w, r)
			return
		}
		hash := auth.HashToken(c.Value)
		ss, err := s.store.SessionByHash(r.Context(), hash)
		if errors.Is(err, store.ErrNotFound) {
			s.clearSessionCookie(w, r)
			next.ServeHTTP(w, r)
			return
		}
		if err != nil {
			s.internal(w, r, err)
			return
		}
		u, err := s.store.UserByID(r.Context(), ss.UserID)
		if err != nil {
			s.clearSessionCookie(w, r)
			next.ServeHTTP(w, r)
			return
		}
		// slide expiry at most once a minute
		if !ss.MFAPending && time.Since(ss.LastSeenAt) > time.Minute {
			_ = s.store.TouchSession(r.Context(), hash, time.Now().Add(s.cfg.Auth.SessionTTL.Duration))
		}
		ctx := context.WithValue(r.Context(), ctxSession, ss)
		ctx = context.WithValue(ctx, ctxUser, u)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func sessionFrom(r *http.Request) *store.Session {
	ss, _ := r.Context().Value(ctxSession).(*store.Session)
	return ss
}

// userFrom returns the fully authenticated user, or nil. With an API token
// that is the token's user (tokenFrom has the token).
func userFrom(r *http.Request) *store.User {
	if tokenFrom(r) != nil || shareFromCtx(r.Context()) != nil {
		u, _ := r.Context().Value(ctxUser).(*store.User)
		return u
	}
	ss := sessionFrom(r)
	if ss == nil || ss.MFAPending {
		return nil
	}
	u, _ := r.Context().Value(ctxUser).(*store.User)
	return u
}

func (s *Server) requireUser(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if userFrom(r) == nil {
			problem(w, http.StatusUnauthorized, "Please sign in.")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func requireRole(roles ...string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			u := userFrom(r)
			for _, role := range roles {
				if u != nil && u.Role == role {
					next.ServeHTTP(w, r)
					return
				}
			}
			problem(w, http.StatusForbidden, "You do not have permission to do this.")
		})
	}
}
