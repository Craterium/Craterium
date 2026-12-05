package httpapi

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPrometheusMetrics(t *testing.T) {
	p := newPanel(t)
	get := func(token string) (int, string) {
		req, _ := http.NewRequest("GET", p.url+"/metrics", nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	if code, _ := get(""); code != 404 {
		t.Fatalf("off by default: %d", code)
	}
	p.srv.cfg.Metrics.Enabled = true
	p.srv.cfg.Metrics.Token = "0123456789abcdef-token"
	if code, _ := get(""); code != 401 {
		t.Fatalf("no token: %d", code)
	}
	if code, _ := get("wrong-token-wrong-token"); code != 401 {
		t.Fatalf("wrong token: %d", code)
	}
	code, body := get("0123456789abcdef-token")
	if code != 200 || !strings.Contains(body, `craterium_build_info{version="test"} 1`) || !strings.Contains(body, "# TYPE craterium_server_up gauge") {
		t.Fatalf("%d\n%s", code, body)
	}
}

func TestPromEscape(t *testing.T) {
	var b strings.Builder
	(&promWriter{b: &b}).sample("x", 1.5, "name", "a \"b\"\\\nc")
	if got := b.String(); got != "x{name=\"a \\\"b\\\"\\\\\\nc\"} 1.5\n" {
		t.Fatalf("%q", got)
	}
}
