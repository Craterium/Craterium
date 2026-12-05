package httpapi

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The panel is often opened at http://<LAN IP> while its public URL is the
// https domain. The session cookie must follow the request, or the browser
// drops the Secure cookie and every request after setup is signed out.
func TestSessionCookieOverPlainHTTPWithHTTPSPublicURL(t *testing.T) {
	p := newPanel(t)
	body := `{"code":"` + strings.ToLower(p.code) + `","instance_name":"Test","public_url":"https://panel.example.com",` +
		`"username":"alice","display_name":"Alice","password":"a very good password"}`
	req, _ := http.NewRequest("POST", p.url+"/api/v1/setup", strings.NewReader(body))
	req.Host = "192.0.2.2:8420" // not loopback: Go's jar and browsers treat 127.0.0.1 as secure
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://192.0.2.2:8420")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("create admin: %d", res.StatusCode)
	}
	var c *http.Cookie
	for _, k := range res.Cookies() {
		if strings.HasSuffix(k.Name, "crt_session") {
			c = k
		}
	}
	if c == nil {
		t.Fatal("no session cookie")
	}
	if c.Secure || c.Name != "crt_session" {
		t.Fatalf("plain http got %s secure=%v; the browser would drop it", c.Name, c.Secure)
	}
	// the next requests must find that cookie again (they used to look for __Host-)
	for _, path := range []string{"/api/v1/auth/me", "/api/v1/account/totp/begin"} {
		method := "GET"
		if strings.HasSuffix(path, "begin") {
			method = "POST"
		}
		req, _ := http.NewRequest(method, p.url+path, nil)
		req.Host = "192.0.2.2:8420"
		req.Header.Set("Origin", "http://192.0.2.2:8420")
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 200 {
			t.Fatalf("%s %s after setup over http: %d", method, path, res.StatusCode)
		}
	}
}

func TestSecureCookieDecision(t *testing.T) {
	p := newPanel(t)
	admin := map[string]string{
		"code": strings.ToLower(p.code), "instance_name": "Test", "public_url": "https://panel.example.com",
		"username": "alice", "display_name": "Alice", "password": "a very good password",
	}
	if code := p.do("POST", "/api/v1/setup", admin, nil); code != 200 {
		t.Fatalf("create admin: %d", code)
	}
	srv := p.srv
	cases := []struct {
		name string
		req  func() *http.Request
		want bool
	}{
		{"http by IP", func() *http.Request { return httptest.NewRequest("GET", "http://192.0.2.2:8420/", nil) }, false},
		{"direct TLS", func() *http.Request {
			r := httptest.NewRequest("GET", "https://192.0.2.2:8420/", nil)
			r.TLS = &tls.ConnectionState{}
			return r
		}, true},
		// TLS terminated by a proxy that is not in trusted_proxies: the browser
		// came through the public https host
		{"untrusted proxy, public host", func() *http.Request { return httptest.NewRequest("GET", "http://panel.example.com/", nil) }, true},
		{"forged proto from untrusted client", func() *http.Request {
			r := httptest.NewRequest("GET", "http://192.0.2.2:8420/", nil)
			r.Header.Set("X-Forwarded-Proto", "https")
			return r
		}, false},
	}
	for _, c := range cases {
		var got bool
		h := srv.realIP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got = srv.secure(r) }))
		h.ServeHTTP(httptest.NewRecorder(), c.req())
		if got != c.want {
			t.Errorf("%s: secure=%v, want %v", c.name, got, c.want)
		}
	}
}
