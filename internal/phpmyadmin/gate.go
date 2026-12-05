package phpmyadmin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"time"
)

// The gate listens on phpMyAdmin's own port (its own origin) in front of the
// container:
//
//	POST /craterium/signon   form "token": redeem a one-time token, sign in, open phpMyAdmin
//	GET  /craterium/expired  phpMyAdmin's SignonURL: the session ended
//	GET  /craterium/logout   phpMyAdmin's LogoutURL: end the session, back to the panel
//	anything else            proxied to phpMyAdmin, only with a valid gate session
const (
	gateCookie   = "craterium_pma"
	signonHeader = "X-Craterium-Signon"
)

// forwarded reports whether a browser cookie may reach phpMyAdmin. The
// panel's own session cookie is never forwarded: with the gate on another
// port of the panel's host name the browser sends it here too.
func forwarded(name string) bool {
	return name == SignonSession || strings.HasPrefix(name, "phpMyAdmin") || strings.HasPrefix(name, "pma")
}

func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cross-Origin-Opener-Policy", "same-origin") // no handle on the panel's window
	h.Set("X-Content-Type-Options", "nosniff")
	if strings.Contains(strings.ToLower(r.URL.Path), "craterium-signon") || strings.Contains(strings.ToLower(r.URL.RawPath), "craterium-signon") {
		http.NotFound(w, r)
		return
	}
	switch r.URL.Path {
	case "/craterium/signon":
		s.signonHandler(w, r)
		return
	case "/craterium/expired":
		s.clearCookies(w, r)
		s.page(w, http.StatusOK, "The phpMyAdmin session ended", "Open phpMyAdmin again from the server's Database card in the panel.")
		return
	case "/craterium/logout":
		back := s.panelURL(r.Context())
		if c, err := r.Cookie(gateCookie); err == nil {
			s.mu.Lock()
			if sess := s.sessions[c.Value]; sess != nil && sess.back != "" {
				back = sess.back
			}
			delete(s.sessions, c.Value)
			s.mu.Unlock()
		}
		s.clearCookies(w, r)
		http.Redirect(w, r, back, http.StatusSeeOther)
		return
	}
	if !s.validSession(r) {
		s.clearCookies(w, r)
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			http.Redirect(w, r, "/craterium/expired", http.StatusSeeOther)
		} else {
			http.Error(w, "The phpMyAdmin session ended; open it again from the panel.", http.StatusUnauthorized)
		}
		return
	}
	s.proxy(w, r)
}

// secure follows the request: a Secure cookie on a plain http visit would be
// dropped and the gate would ask for a new ticket forever.
func (s *Service) secure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	s.mu.Lock()
	pub := s.url
	s.mu.Unlock()
	u, err := url.Parse(pub)
	return err == nil && u.Scheme == "https" && strings.EqualFold(u.Host, r.Host)
}

// validSession checks the gate cookie; every recheckEvery the user's right
// is checked again (a user removed or demoted loses phpMyAdmin at once).
func (s *Service) validSession(r *http.Request) bool {
	c, err := r.Cookie(gateCookie)
	if err != nil {
		return false
	}
	now := s.now()
	s.mu.Lock()
	sess := s.sessions[c.Value]
	if sess == nil || now.Sub(sess.seen) > sessionIdle || now.Sub(sess.created) > sessionMax {
		delete(s.sessions, c.Value)
		s.mu.Unlock()
		return false
	}
	sess.seen = now
	recheck := now.Sub(sess.checked) > recheckEvery
	user, server := sess.user, sess.server
	s.mu.Unlock()
	if !recheck {
		return true
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	if _, err := s.authorize(ctx, user, server); err != nil {
		s.mu.Lock()
		delete(s.sessions, c.Value)
		s.mu.Unlock()
		return false
	}
	s.mu.Lock()
	sess.checked = now
	s.mu.Unlock()
	return true
}

// signonHandler redeems a token and signs the browser in to phpMyAdmin.
func (s *Service) signonHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		// the panel opens /craterium/signon#<token>: the fragment never reaches
		// a server or a log; this page posts it here
		s.relayPage(w)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "GET, POST")
		s.page(w, http.StatusMethodNotAllowed, "Open phpMyAdmin from the panel", "This link only works from the server's Database card in the panel.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	tok, ok := s.redeem(r.PostFormValue("token"))
	if !ok {
		s.page(w, http.StatusForbidden, "This link has expired", "Links to phpMyAdmin work once and for one minute. Open phpMyAdmin again from the panel.")
		return
	}
	login, err := s.authorize(r.Context(), tok.user, tok.server)
	if err != nil {
		s.page(w, http.StatusForbidden, "Not allowed", err.Error())
		return
	}
	cookies, err := s.callSignon(r.Context(), login, s.secure(r))
	if err != nil {
		s.log.Warn("phpMyAdmin signon failed", "err", err)
		s.page(w, http.StatusBadGateway, "phpMyAdmin did not answer", "Try again in a moment. If it keeps failing, check Settings, Database in the panel.")
		return
	}

	b := make([]byte, 32)
	rand.Read(b)
	id := base64.RawURLEncoding.EncodeToString(b)
	now := s.now()
	s.mu.Lock()
	for k, v := range s.sessions {
		if now.Sub(v.seen) > sessionIdle || now.Sub(v.created) > sessionMax {
			delete(s.sessions, k)
		}
	}
	s.sessions[id] = &session{user: tok.user, server: tok.server, created: now, seen: now, checked: now, back: login.Back}
	s.mu.Unlock()

	// a phpMyAdmin session of another database must not carry over
	s.expirePMA(w, r)
	for _, c := range cookies {
		w.Header().Add("Set-Cookie", c)
	}
	http.SetCookie(w, &http.Cookie{Name: gateCookie, Value: id, Path: "/", HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteLaxMode, MaxAge: int(sessionMax / time.Second)})
	http.Redirect(w, r, "/index.php?route=/database/structure&server=1&db="+url.QueryEscape(login.Database), http.StatusSeeOther)
}

// callSignon asks the container's signon script to store login in a new
// signon session and returns the session's Set-Cookie lines.
func (s *Service) callSignon(ctx context.Context, login Login, secure bool) ([]string, error) {
	s.mu.Lock()
	target, secret := s.target, s.signon
	s.mu.Unlock()
	if target == "" {
		return nil, fmt.Errorf("phpMyAdmin is not running")
	}
	form := url.Values{"user": {login.User}, "password": {login.Password}, "host": {login.Host}, "port": {fmt.Sprint(login.Port)}}
	if secure {
		form.Set("secure", "1")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+target+"/craterium-signon.php", strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set(signonHeader, secret)
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusNoContent {
		return nil, fmt.Errorf("signon answered %s", res.Status)
	}
	var out []string
	for _, c := range res.Header.Values("Set-Cookie") {
		if strings.HasPrefix(c, SignonSession+"=") {
			out = append(out, c)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("signon set no session cookie")
	}
	return out, nil
}

// expirePMA ends phpMyAdmin's own cookies in the browser.
func (s *Service) expirePMA(w http.ResponseWriter, r *http.Request) {
	for _, c := range r.Cookies() {
		if c.Name != SignonSession && forwarded(c.Name) {
			http.SetCookie(w, &http.Cookie{Name: c.Name, Value: "", Path: "/", MaxAge: -1, Secure: s.secure(r), HttpOnly: true})
		}
	}
}

func (s *Service) clearCookies(w http.ResponseWriter, r *http.Request) {
	s.expirePMA(w, r)
	for _, name := range []string{gateCookie, SignonSession} {
		http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, Secure: s.secure(r), HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
}

func (s *Service) proxy(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	target := s.target
	s.mu.Unlock()
	if target == "" {
		http.Error(w, "phpMyAdmin is not running.", http.StatusServiceUnavailable)
		return
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(&url.URL{Scheme: "http", Host: target})
			pr.Out.Host = pr.In.Host
			pr.SetXForwarded()
			pr.Out.Header.Del(signonHeader)
			pr.Out.Header.Del("Cookie")
			var keep []string
			for _, c := range pr.In.Cookies() {
				if forwarded(c.Name) {
					keep = append(keep, c.Name+"="+c.Value)
				}
			}
			if len(keep) > 0 {
				pr.Out.Header.Set("Cookie", strings.Join(keep, "; "))
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			s.log.Warn("phpMyAdmin proxy", "err", err)
			http.Error(w, "phpMyAdmin did not answer.", http.StatusBadGateway)
		},
	}
	rp.ServeHTTP(w, r)
}

func (s *Service) page(w http.ResponseWriter, status int, title, text string) {
	back := html.EscapeString(s.panelURL(context.Background()))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title>
<style>body{margin:0;min-height:100vh;display:grid;place-items:center;background:#1b1b1f;color:#eee;font:16px/1.5 system-ui,sans-serif}
main{max-width:30rem;margin:16px;padding:24px;background:#26262c;border:2px solid #000;box-shadow:6px 6px 0 #000}
h1{margin:0 0 8px;font-size:20px}a{display:inline-block;margin-top:16px;padding:8px 14px;background:#e0a526;color:#000;border:2px solid #000;box-shadow:3px 3px 0 #000;text-decoration:none;font-weight:600}</style></head>
<body><main><h1>%s</h1><p>%s</p>%s</main></body></html>`, html.EscapeString(title), html.EscapeString(title), html.EscapeString(text), backLink(back))
}

// relayScript posts the token from the URL fragment to /craterium/signon and
// takes the fragment out of the address bar and history.
const relayScript = `(function(){var t=decodeURIComponent(location.hash.slice(1));history.replaceState(null,'',location.pathname);` +
	`if(!t){document.getElementById('m').textContent='Open phpMyAdmin from the server’s Database card in the panel.';return;}` +
	`var f=document.createElement('form');f.method='POST';f.action='/craterium/signon';var i=document.createElement('input');` +
	`i.type='hidden';i.name='token';i.value=t;f.appendChild(i);document.body.appendChild(f);f.submit();})();`

func (s *Service) relayPage(w http.ResponseWriter) {
	sum := sha256.Sum256([]byte(relayScript))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><title>phpMyAdmin</title></head>`+
		`<body style="background:#1b1b1f;color:#eee;font:16px system-ui,sans-serif"><p id="m">Signing in to phpMyAdmin…</p><script>%s</script></body></html>`, relayScript)
}

func backLink(u string) string {
	if u == "" {
		return ""
	}
	return `<a href="` + u + `">Back to the panel</a>`
}
