package httpapi

import (
	"net/http"
	"net/http/httptest"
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
