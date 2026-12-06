package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/pquerna/otp/totp"

	"github.com/Craterium/Craterium/internal/agentlink"
	"github.com/Craterium/Craterium/internal/config"
	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/protocol"
)

type testPanel struct {
	t    *testing.T
	url  string
	code string
	c    *http.Client
	srv  *Server
}

func newPanel(t *testing.T) *testPanel {
	t.Helper()
	ctx := context.Background()
	st, err := store.OpenSQLite(ctx, filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Defaults()
	srv, err := New(cfg, st, agentlink.New(st, log, "test"), log, "test")
	if err != nil {
		t.Fatal(err)
	}
	code, err := srv.SetupCode(ctx)
	if err != nil || code == "" {
		t.Fatalf("setup code: %q %v", code, err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	jar, _ := cookiejar.New(nil)
	return &testPanel{t: t, url: ts.URL, code: code, c: &http.Client{Jar: jar}, srv: srv}
}

func (p *testPanel) do(method, path string, body any, out any) int {
	p.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, p.url+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Origin", p.url)
	res, err := p.c.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer res.Body.Close()
	if out != nil {
		json.NewDecoder(res.Body).Decode(out)
	}
	return res.StatusCode
}

func TestOnboardingLoginAndAgent(t *testing.T) {
	p := newPanel(t)

	var status struct{ Needed bool }
	p.do("GET", "/api/v1/setup", nil, &status)
	if !status.Needed {
		t.Fatal("setup should be needed on a fresh database")
	}
	if code := p.do("POST", "/api/v1/setup/verify", map[string]string{"code": "WRONG-CODE-0000"}, nil); code != 403 {
		t.Fatalf("wrong setup code: %d", code)
	}
	admin := map[string]string{
		"code": strings.ToLower(p.code), "instance_name": "Test", "public_url": p.url,
		"username": "alice", "display_name": "Alice", "password": "a very good password",
	}
	if code := p.do("POST", "/api/v1/setup", admin, nil); code != 200 {
		t.Fatalf("create admin: %d", code)
	}
	if code := p.do("POST", "/api/v1/setup", admin, nil); code != 403 {
		t.Fatalf("setup must not run twice (code is invalidated): %d", code)
	}
	var me meResponse
	if code := p.do("GET", "/api/v1/auth/me", nil, &me); code != 200 || me.User.Username != "alice" || me.User.Role != "admin" {
		t.Fatalf("me: %d %+v", code, me.User)
	}

	// cross-site writes are refused
	req, _ := http.NewRequest("POST", p.url+"/api/v1/nodes", strings.NewReader(`{"name":"x"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	if res, _ := p.c.Do(req); res.StatusCode != 403 {
		t.Fatalf("cross-origin write allowed: %d", res.StatusCode)
	}

	// TOTP enrollment, then a password login needs the code
	var en struct{ Secret string }
	p.do("POST", "/api/v1/account/totp/begin", nil, &en)
	now := time.Now()
	c1, _ := totp.GenerateCode(en.Secret, now)
	if code := p.do("POST", "/api/v1/account/totp/enable", map[string]string{"code": c1}, nil); code != 204 {
		t.Fatalf("enable totp: %d", code)
	}
	p.do("POST", "/api/v1/auth/logout", nil, nil)
	if code := p.do("GET", "/api/v1/auth/me", nil, nil); code != 401 {
		t.Fatalf("after logout: %d", code)
	}
	var lr map[string]any
	p.do("POST", "/api/v1/auth/login", map[string]string{"username": "Alice", "password": "a very good password"}, &lr)
	if lr["mfa_required"] != "totp" {
		t.Fatalf("login should ask for totp: %v", lr)
	}
	if code := p.do("GET", "/api/v1/auth/me", nil, nil); code != 401 {
		t.Fatalf("pending mfa session must not be signed in: %d", code)
	}
	if code := p.do("POST", "/api/v1/auth/login/totp", map[string]string{"code": c1}, nil); code != 401 {
		t.Fatalf("replayed totp code accepted: %d", code)
	}
	c2, _ := totp.GenerateCode(en.Secret, now.Add(30*time.Second))
	if code := p.do("POST", "/api/v1/auth/login/totp", map[string]string{"code": c2}, nil); code != 200 {
		t.Fatalf("totp login: %d", code)
	}

	// create a node and connect a fake agent
	var created struct {
		Node    nodeView    `json:"node"`
		Connect connectInfo `json:"connect"`
	}
	if code := p.do("POST", "/api/v1/nodes", map[string]string{"name": "node-1"}, &created); code != 201 {
		t.Fatalf("create node: %d", code)
	}
	if !strings.HasPrefix(created.Connect.Token, nodeTokenPrefix) {
		t.Fatalf("token: %q", created.Connect.Token)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(p.url, "http")+protocol.ConnectPath, &websocket.DialOptions{
		Subprotocols: []string{protocol.SubProtocol},
		HTTPHeader:   http.Header{"Authorization": {"Bearer crtn_wrong"}},
	}); err == nil {
		t.Fatal("agent with a wrong token connected")
	}
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(p.url, "http")+protocol.ConnectPath, &websocket.DialOptions{
		Subprotocols: []string{protocol.SubProtocol},
		HTTPHeader:   http.Header{"Authorization": {"Bearer " + created.Connect.Token}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	hello, _ := protocol.New(protocol.TypeHello, "1", protocol.AgentHello{
		Protocol: protocol.Version, AgentVersion: "0.0.1", Hostname: "box", OS: "linux", Arch: "amd64", CPUs: 4,
		Docker: protocol.DockerInfo{Available: true, Version: "29.0"},
	})
	if err := wsjson.Write(ctx, ws, hello); err != nil {
		t.Fatal(err)
	}
	var welcome protocol.Envelope
	if err := wsjson.Read(ctx, ws, &welcome); err != nil || welcome.Type != protocol.TypeWelcome {
		t.Fatalf("welcome: %v %+v", err, welcome)
	}
	// keep reading so pings are answered
	go func() {
		for {
			if _, _, err := ws.Read(ctx); err != nil {
				return
			}
		}
	}()

	var nodes []nodeView
	p.do("GET", "/api/v1/nodes", nil, &nodes)
	if len(nodes) != 1 || !nodes[0].Online || nodes[0].AgentVersion != "0.0.1" {
		t.Fatalf("node not online: %+v", nodes)
	}

	// the overview carries the newest sample and the last hour
	sec := time.Now().Unix()
	for i, at := range []int64{sec - 30*60, sec - 5} {
		m := store.NodeMetric{At: at, CPU: float64(10 * (i + 1)), MemUsed: 1 << 30, MemTotal: 4 << 30, DiskUsed: 5 << 30, DiskTotal: 50 << 30}
		if err := p.srv.store.AddNodeMetric(context.Background(), created.Node.ID, m); err != nil {
			t.Fatal(err)
		}
	}
	var list []nodeListView
	p.do("GET", "/api/v1/nodes", nil, &list)
	if len(list) != 1 || len(list[0].History) != 2 || list[0].Usage == nil || list[0].Usage.CPU != 20 || list[0].ServerUsage == nil {
		t.Fatalf("overview: %+v", list)
	}

	// rotating the token kicks the agent
	p.do("POST", "/api/v1/nodes/"+created.Node.ID+"/token", nil, nil)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		p.do("GET", "/api/v1/nodes", nil, &nodes)
		if !nodes[0].Online {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("agent still online after token rotation")
}

func TestUIFallbackAndHeaders(t *testing.T) {
	p := newPanel(t)
	res, err := http.Get(p.url + "/servers/abc")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	// index.html exists only after `make web`; either way it must not be a 404
	if res.StatusCode == 404 {
		t.Fatal("client-side route returned 404")
	}
	if res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("security headers missing")
	}
	if res, _ := http.Get(p.url + "/api/v1/nope"); res.StatusCode != 404 {
		t.Fatalf("unknown api route: %d", res.StatusCode)
	}
}
