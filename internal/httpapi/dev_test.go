package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Dev mode signs anyone in as admin: it must only answer this machine, by a
// loopback name (DNS rebinding sends the attacker's name in Host).
func TestDevLocalOnly(t *testing.T) {
	h := devLocalOnly(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	for _, c := range []struct {
		remote, host string
		want         int
	}{
		{"127.0.0.1:5000", "localhost:8420", 200},
		{"127.0.0.1:5000", "127.0.0.1:8420", 200},
		{"[::1]:5000", "[::1]:8420", 200},
		{"192.0.2.10:5000", "localhost:8420", 403},
		{"127.0.0.1:5000", "rebind.evil.test:8420", 403},
		{"127.0.0.1:5000", "panel.example.com", 403},
	} {
		r := httptest.NewRequest("GET", "/api/v1/dev/login", nil)
		r.RemoteAddr, r.Host = c.remote, c.host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("%s Host %s: %d, want %d", c.remote, c.host, w.Code, c.want)
		}
	}
}

// Behind a reverse proxy that terminates TLS (and is not a trusted proxy) the
// panel sees http while the browser sends its https origin for the same host;
// that is this site. Another host's origin stays blocked.
func TestOriginBehindTLSProxy(t *testing.T) {
	fp := newFilesPanel(t)
	host := strings.TrimPrefix(fp.admin.url, "http://")
	for origin, want := range map[string]int{
		"https://" + host:      200,
		"http://" + host:       200,
		"https://evil.example": 403,
	} {
		req, _ := http.NewRequest("PUT", fp.admin.url+"/api/v1/servers/"+fp.id+"/files/content", strings.NewReader(`{"path":"o.txt","content":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		res, err := fp.admin.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Errorf("%s: %d, want %d", origin, res.StatusCode, want)
		}
	}
}
