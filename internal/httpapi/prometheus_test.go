package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/gameproxy"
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
	if code != 200 || !strings.Contains(body, `craterium_build_info{version="test"} 1`) || !strings.Contains(body, "go_goroutines") {
		t.Fatalf("%d\n%s", code, body)
	}
	if strings.Contains(body, "craterium_proxy_") {
		t.Fatal("proxy metrics without a proxy")
	}
	// the bot protection's refusals, by reason
	g := gameproxy.NewGuard()
	g.SetUnderAttack(true, "", "")
	g.Known = func(string, string) bool { return false }
	who := gameproxy.LoginStart{Name: "bot"}
	if v := g.CheckPlayer("s1", who, netip.MustParseAddr("203.0.113.1"), false); !v.NeedWhitelist || g.Whitelisted(context.Background(), gameproxy.Target{ServerID: "s1"}, who, false) {
		t.Fatal("not refused")
	}
	p.srv.SetProtection(g)
	_, body = get("0123456789abcdef-token")
	for _, want := range []string{`craterium_proxy_refused_total{reason="unknown"} 1`, `craterium_proxy_refused_total{reason="rate_network"} 0`, "craterium_proxy_under_attack 1"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s:\n%s", want, body)
		}
	}
}
