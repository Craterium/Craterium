package phpmyadmin

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// fakePMA stands in for the container: the signon script and a page that
// echoes the cookies it got.
func fakePMA(t *testing.T, secret string) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/craterium-signon.php" {
			if r.Header.Get(signonHeader) != secret || r.Method != http.MethodPost {
				http.NotFound(w, r)
				return
			}
			r.ParseForm()
			if r.PostForm.Get("user") != "s_abc" || r.PostForm.Get("host") != "craterium-db-abc" {
				t.Errorf("signon form %v", r.PostForm)
			}
			http.SetCookie(w, &http.Cookie{Name: SignonSession, Value: "sess1", Path: "/"})
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.Header().Set("X-Cookies", r.Header.Get("Cookie"))
		w.Header().Set("X-Signon", r.Header.Get(signonHeader))
		io.WriteString(w, "pma page")
	}))
}

type gateFixture struct {
	s       *Service
	allowed map[string]bool // user/server pairs the authorizer accepts
	now     time.Time
}

func newGate(t *testing.T) *gateFixture {
	f := &gateFixture{allowed: map[string]bool{"u1/abc": true}, now: time.Unix(1_000_000, 0)}
	secret := strings.Repeat("s", 48)
	pma := fakePMA(t, secret)
	t.Cleanup(pma.Close)
	s := New(nil, slog.New(slog.NewTextHandler(io.Discard, nil)), t.TempDir(), "127.0.0.1:8661",
		func(context.Context) string { return "http://localhost:8661" }, nil,
		func(_ context.Context, user, server string) (Login, error) {
			if !f.allowed[user+"/"+server] {
				return Login{}, errors.New("no right")
			}
			return Login{Host: "craterium-db-" + server, Port: 3306, User: "s_" + server, Password: "pw", Database: "s_" + server, Back: "http://localhost:8661/servers/" + server}, nil
		})
	s.now = func() time.Time { return f.now }
	s.target = strings.TrimPrefix(pma.URL, "http://")
	s.signon = secret
	s.url = "http://localhost:8662"
	f.s = s
	return f
}

func (f *gateFixture) do(method, path string, form url.Values, cookies ...*http.Cookie) *http.Response {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req := httptest.NewRequest(method, "http://localhost:8662"+path, body)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, req)
	return w.Result()
}

func cookie(res *http.Response, name string) *http.Cookie {
	for _, c := range res.Cookies() {
		if c.Name == name && c.MaxAge >= 0 && c.Value != "" {
			return c
		}
	}
	return nil
}

func TestTokenSingleUseExpiryBinding(t *testing.T) {
	f := newGate(t)
	tok, exp := f.s.Token("u1", "abc")
	if exp.Sub(f.now) != tokenTTL || len(tok) < 40 {
		t.Fatalf("token %q exp %v", tok, exp)
	}
	got, ok := f.s.redeem(tok)
	if !ok || got.user != "u1" || got.server != "abc" {
		t.Fatalf("redeem %+v %v", got, ok)
	}
	if _, ok := f.s.redeem(tok); ok {
		t.Fatal("token used twice")
	}
	tok2, _ := f.s.Token("u1", "abc")
	f.now = f.now.Add(tokenTTL + time.Second)
	if _, ok := f.s.redeem(tok2); ok {
		t.Fatal("expired token accepted")
	}
	if _, ok := f.s.redeem(""); ok {
		t.Fatal("empty token accepted")
	}
}

func TestGateSignon(t *testing.T) {
	f := newGate(t)
	// without a session nothing reaches phpMyAdmin
	res := f.do("GET", "/index.php", nil)
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "/craterium/expired" {
		t.Fatalf("no session: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	// bad, missing, GET tokens
	for _, form := range []url.Values{{"token": {"nope"}}, {}} {
		if res := f.do("POST", "/craterium/signon", form); res.StatusCode != http.StatusForbidden || cookie(res, gateCookie) != nil {
			t.Fatalf("bad token: %d", res.StatusCode)
		}
	}
	tok, _ := f.s.Token("u1", "abc")
	if res := f.do("GET", "/craterium/signon?token="+tok, nil); res.StatusCode != http.StatusOK || cookie(res, gateCookie) != nil {
		t.Fatalf("GET signon: %d", res.StatusCode)
	}
	// a token of a user without the right
	tokX, _ := f.s.Token("u2", "abc")
	if res := f.do("POST", "/craterium/signon", url.Values{"token": {tokX}}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("no right: %d", res.StatusCode)
	}

	// the good one
	res = f.do("POST", "/craterium/signon", url.Values{"token": {tok}})
	if res.StatusCode != http.StatusSeeOther || !strings.Contains(res.Header.Get("Location"), "db=s_abc") {
		t.Fatalf("signon: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	gate, sess := cookie(res, gateCookie), cookie(res, SignonSession)
	if gate == nil || sess == nil || !gate.HttpOnly {
		t.Fatalf("cookies %v", res.Cookies())
	}
	// the token works once
	if res := f.do("POST", "/craterium/signon", url.Values{"token": {tok}}); res.StatusCode != http.StatusForbidden {
		t.Fatalf("reuse: %d", res.StatusCode)
	}

	// proxied, without the panel's cookie and without a forged signon header
	panel := &http.Cookie{Name: "craterium_session", Value: "secret-panel-session"}
	req := httptest.NewRequest("GET", "http://localhost:8662/index.php", nil)
	req.AddCookie(gate)
	req.AddCookie(sess)
	req.AddCookie(panel)
	req.AddCookie(&http.Cookie{Name: "__Host-craterium_session", Value: "x"})
	req.Header.Set(signonHeader, "forged")
	w := httptest.NewRecorder()
	f.s.ServeHTTP(w, req)
	if w.Code != 200 || w.Body.String() != "pma page" {
		t.Fatalf("proxy: %d %s", w.Code, w.Body.String())
	}
	if c := w.Header().Get("X-Cookies"); strings.Contains(c, "craterium") && !strings.Contains(c, SignonSession) || strings.Contains(c, "secret-panel-session") || strings.Contains(c, gateCookie) {
		t.Fatalf("cookies forwarded: %q", c)
	}
	if w.Header().Get("X-Signon") != "" {
		t.Fatal("signon header forwarded")
	}
	if w.Header().Get("Cross-Origin-Opener-Policy") != "same-origin" {
		t.Fatal("no COOP")
	}

	// the signon script is never reachable through the gate
	for _, p := range []string{"/craterium-signon.php", "/Craterium-Signon.php", "/craterium-signon.php/x", "/%63raterium-signon.php"} {
		if res := f.do("POST", p, url.Values{}, gate, sess); res.StatusCode != http.StatusNotFound {
			t.Fatalf("%s: %d", p, res.StatusCode)
		}
	}

	// losing the right ends the session at the next check
	delete(f.allowed, "u1/abc")
	f.now = f.now.Add(recheckEvery + time.Second)
	if res := f.do("GET", "/index.php", nil, gate, sess); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("after losing the right: %d", res.StatusCode)
	}
	f.allowed["u1/abc"] = true
	if res := f.do("GET", "/index.php", nil, gate, sess); res.StatusCode != http.StatusSeeOther {
		t.Fatal("the ended session came back")
	}
}

func TestGateSessionLifetimeAndLogout(t *testing.T) {
	f := newGate(t)
	login := func() *http.Cookie {
		tok, _ := f.s.Token("u1", "abc")
		return cookie(f.do("POST", "/craterium/signon", url.Values{"token": {tok}}), gateCookie)
	}
	gate := login()
	f.now = f.now.Add(sessionIdle + time.Second)
	if res := f.do("GET", "/index.php", nil, gate); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("idle session: %d", res.StatusCode)
	}
	gate = login()
	for i := 0; i < int(sessionMax/(20*time.Minute))+1; i++ {
		f.now = f.now.Add(20 * time.Minute)
		f.do("GET", "/index.php", nil, gate)
	}
	if res := f.do("GET", "/index.php", nil, gate); res.StatusCode != http.StatusSeeOther {
		t.Fatalf("session past its maximum: %d", res.StatusCode)
	}
	gate = login()
	res := f.do("GET", "/craterium/logout", nil, gate)
	if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != "http://localhost:8661/servers/abc?tab=database" && res.Header.Get("Location") != "http://localhost:8661/servers/abc" {
		t.Fatalf("logout: %d %s", res.StatusCode, res.Header.Get("Location"))
	}
	if res := f.do("GET", "/index.php", nil, gate); res.StatusCode != http.StatusSeeOther {
		t.Fatal("session survived logout")
	}
}

func TestSettings(t *testing.T) {
	for _, c := range []struct {
		s    Settings
		ok   bool
		port int
		url  string
	}{
		{Settings{}, true, 8662, "http://localhost:8662"},
		{Settings{Port: 9000}, true, 9000, "http://localhost:9000"},
		{Settings{Port: 8661}, false, 0, ""},
		{Settings{Port: 80}, false, 0, ""},
		{Settings{PublicURL: "https://db.example.com/"}, true, 8662, "https://db.example.com"},
		{Settings{PublicURL: "https://db.example.com/pma"}, false, 0, ""},
		{Settings{PublicURL: "javascript:alert(1)"}, false, 0, ""},
	} {
		s := c.s
		err := s.Validate("127.0.0.1:8661")
		if (err == nil) != c.ok {
			t.Errorf("%+v: %v", c.s, err)
			continue
		}
		if c.ok && (s.EffectivePort("127.0.0.1:8661") != c.port || s.URL("127.0.0.1:8661", "http://localhost:8661") != c.url) {
			t.Errorf("%+v: port %d url %s", c.s, s.EffectivePort("127.0.0.1:8661"), s.URL("127.0.0.1:8661", "http://localhost:8661"))
		}
	}
	if a := (Settings{}).ListenAddr("127.0.0.1:8661"); a != "127.0.0.1:8662" {
		t.Errorf("listen %s", a)
	}
	if a := (Settings{}).ListenAddr(":8420"); a != ":8421" {
		t.Errorf("listen %s", a)
	}
}

func TestContainerConfigPMA(t *testing.T) {
	cfg := containerConfig("/data/phpmyadmin", "https://db.example.com", secrets{Signon: strings.Repeat("a", 48), Blowfish: strings.Repeat("b", 32)}, true)
	for port, bs := range cfg.HostConfig.PortBindings {
		for _, b := range bs {
			if b.HostIP != "127.0.0.1" {
				t.Fatalf("%s published on %q", port, b.HostIP)
			}
		}
	}
	for _, b := range cfg.HostConfig.Binds {
		if !strings.HasSuffix(b, ":ro") {
			t.Fatalf("writable mount %s", b)
		}
	}
	if !strings.Contains(strings.Join(cfg.Env, " "), "PMA_ABSOLUTE_URI=https://db.example.com/") || strings.Contains(strings.Join(cfg.Env, " "), "PMA_ARBITRARY") {
		t.Fatal(cfg.Env)
	}
	if got := containerConfig("/data/phpmyadmin", "https://db.example.com", secrets{Signon: strings.Repeat("a", 48), Blowfish: strings.Repeat("b", 32)}, false); len(got.HostConfig.PortBindings) != 0 {
		t.Fatal("published without publish")
	}
	if !strings.Contains(string(configPHP), "'auth_type' => 'signon'") || !strings.Contains(string(configPHP), "'AllowRoot' => false") || !strings.Contains(string(configPHP), "AllowArbitraryServer'] = false") {
		t.Fatal("config")
	}
	if !strings.Contains(string(signonPHP), "hash_equals") {
		t.Fatal("signon script does not check the secret")
	}
}
