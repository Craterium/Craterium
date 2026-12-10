package httpapi

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5/middleware"
)

type ctxKey int

const (
	ctxClientIP ctxKey = iota
	ctxSession
	ctxUser
	ctxToken // *store.APIToken of a request authenticated with an API token (tokens.go)
	ctxShare // *sharePrincipal of another panel using a shared server (share_owner.go)
)

// ---- JSON ----

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// problem writes an RFC 9457 problem document. detail is shown to the user as is.
func problem(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"title":  http.StatusText(status),
		"status": status,
		"detail": detail,
	})
}

// decode reads a JSON body into v, rejecting unknown fields and bodies over 64 KiB.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	return decodeLimit(w, r, v, 64<<10)
}

// decodeLimit is decode with a custom size limit (the file editor sends up to 5 MB).
func decodeLimit(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	if r.ContentLength > limit {
		problem(w, http.StatusRequestEntityTooLarge, "The request is too large.")
		return false
	}
	dec := json.NewDecoder(io.LimitReader(r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		problem(w, http.StatusBadRequest, "Invalid request body: "+err.Error())
		return false
	}
	return true
}

// jsonOnly rejects request bodies that are not JSON, except raw file uploads.
// Besides input hygiene this is a CSRF layer: a cross-site HTML form cannot send
// application/json or application/octet-stream without a CORS preflight.
func jsonOnly(next http.Handler) http.Handler {
	json := middleware.AllowContentType("application/json")(next)
	upload := middleware.AllowContentType("application/octet-stream")(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if (r.Method == http.MethodPost && (strings.HasSuffix(r.URL.Path, "/files/upload") || strings.HasSuffix(r.URL.Path, "/resource-pack") || strings.HasSuffix(r.URL.Path, "/limbo-structure") ||
			strings.HasSuffix(r.URL.Path, "/backups/upload") || strings.HasSuffix(r.URL.Path, "/worlds/upload") || r.URL.Path == "/api/v1/import/upload")) ||
			(r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/api/v1/uploads/")) {
			upload.ServeHTTP(w, r)
			return
		}
		json.ServeHTTP(w, r)
	})
}

// ---- headers ----

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		h.Set("Cross-Origin-Resource-Policy", "same-origin")
		h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
		// script-src is set by SvelteKit as a <meta> CSP with hashes of its inline
		// bootstrap; a header CSP would be intersected with it, so only set what the
		// meta tag cannot (frame-ancestors) plus safe extras.
		h.Set("Content-Security-Policy", "frame-ancestors 'none'; base-uri 'self'; form-action 'self'; object-src 'none'")
		if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

func noStore(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// checkOrigin blocks cross-site writes (CSRF). Browsers always send Origin on
// non-GET fetches; clients without it (curl, scripts) have no ambient cookies to abuse.
// Requests with a bearer token are exempt: they are authenticated by the
// token alone, never by a cookie (loadSession), and a cross-site page cannot
// add the header without a CORS preflight the panel does not answer.
func (s *Server) checkOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		if isBearer(r) {
			next.ServeHTTP(w, r)
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
			problem(w, http.StatusForbidden, "Cross-site request blocked.")
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			// a reverse proxy that terminates TLS without being in trusted_proxies
			// forwards plain http: the browser's https origin for this very host
			// is still this site
			allowed := append(s.allowedOrigins(r), requestOrigin(r), "https://"+r.Host)
			if !slices.Contains(allowed, o) {
				problem(w, http.StatusForbidden, fmt.Sprintf("Origin %s is not allowed. Set server.public_url or auth.extra_origins.", o))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// ---- client IP ----

type clientIPs struct {
	trusted []netip.Prefix
}

func newClientIPs(list []string) (*clientIPs, error) {
	c := &clientIPs{}
	for _, s := range list {
		if !strings.Contains(s, "/") {
			a, err := netip.ParseAddr(s)
			if err != nil {
				return nil, fmt.Errorf("server.trusted_proxies %q: %w", s, err)
			}
			c.trusted = append(c.trusted, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return nil, fmt.Errorf("server.trusted_proxies %q: %w", s, err)
		}
		c.trusted = append(c.trusted, p.Masked())
	}
	return c, nil
}

func (c *clientIPs) isTrusted(a netip.Addr) bool {
	for _, p := range c.trusted {
		if p.Contains(a.Unmap()) {
			return true
		}
	}
	return false
}

// resolve walks X-Forwarded-For from the right while hops are trusted proxies.
func (c *clientIPs) resolve(r *http.Request) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	peer = peer.Unmap()
	if !c.isTrusted(peer) {
		return peer, false
	}
	hops := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	addr := peer
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		addr = a.Unmap()
		if !c.isTrusted(addr) {
			break
		}
	}
	return addr, true
}

func (s *Server) realIP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ip, viaProxy := s.ips.resolve(r)
		if !viaProxy {
			// only trusted proxies may claim https
			r.Header.Del("X-Forwarded-Proto")
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxClientIP, ip)))
	})
}

func clientIP(r *http.Request) netip.Addr {
	ip, _ := r.Context().Value(ctxClientIP).(netip.Addr)
	return ip
}

// truncatedIP keeps IPv4 /24 and IPv6 /48 (GDPR data minimisation).
func truncatedIP(r *http.Request) string {
	ip := clientIP(r)
	if !ip.IsValid() {
		return ""
	}
	bits := 24
	if ip.Is6() {
		bits = 48
	}
	p, _ := ip.Prefix(bits)
	return p.String()
}

func (s *Server) accessLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
		next.ServeHTTP(ww, r)
		if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
			return
		}
		status := ww.Status()
		if status == 0 {
			status = http.StatusOK
		}
		level := s.log.Debug
		if strings.HasPrefix(r.URL.Path, "/api/") || status >= 500 {
			level = s.log.Info
		}
		level("http", "method", r.Method, "path", r.URL.Path, "status", status,
			"dur_ms", time.Since(start).Milliseconds(), "ip", truncatedIP(r), "request_id", middleware.GetReqID(r.Context()))
	})
}
