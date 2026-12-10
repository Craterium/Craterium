package httpapi

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"slices"
	"testing"

	"github.com/Craterium/Craterium/internal/gameproxy"
)

func (fp *filesPanel) loginAs(t *testing.T, username, role string, restricted bool) *testPanel {
	t.Helper()
	if c := fp.admin.do("POST", "/api/v1/users", map[string]any{
		"username": username, "display_name": username, "role": role, "password": "a long enough password", "restricted": restricted,
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create %s: %d", username, c)
	}
	jar, _ := cookiejar.New(nil)
	p := &testPanel{t: t, url: fp.admin.url, c: &http.Client{Jar: jar}}
	if c := p.do("POST", "/api/v1/auth/login", map[string]string{"username": username, "password": "a long enough password"}, nil); c != 200 {
		t.Fatalf("%s login: %d", username, c)
	}
	return p
}

func TestProtectionAPI(t *testing.T) {
	fp := newFilesPanel(t)
	ctx := context.Background()

	// the proxy off: 409
	if c := fp.admin.do("GET", "/api/v1/network/protection", nil, nil); c != http.StatusConflict {
		t.Fatalf("proxy off: %d", c)
	}
	g := gameproxy.NewGuard()
	fp.srv.SetProtection(g)

	type view struct {
		State     gameproxy.ProtectionState  `json:"state"`
		Refused   map[string]int             `json:"refused"`
		Config    gameproxy.ProtectionConfig `json:"config"`
		CanSwitch bool                       `json:"can_switch"`
	}
	var v view
	if c := fp.viewer.do("GET", "/api/v1/network/protection", nil, &v); c != 200 || v.CanSwitch || v.State.On || v.Config.AutoThreshold != gameproxy.DefaultProtection.AutoThreshold {
		t.Fatalf("viewer view: %d %+v", c, v)
	}
	if c := fp.viewer.do("POST", "/api/v1/network/protection", map[string]bool{"on": true}, nil); c != http.StatusForbidden {
		t.Fatalf("viewer switch: %d", c)
	}
	limited := fp.loginAs(t, "lim", "operator", true)
	if c := limited.do("POST", "/api/v1/network/protection", map[string]bool{"on": true}, nil); c != http.StatusForbidden {
		t.Fatalf("restricted operator switch: %d", c)
	}
	op := fp.loginAs(t, "olga", "operator", false)
	if c := op.do("POST", "/api/v1/network/protection", map[string]bool{"on": true}, &v); c != 200 || !v.State.On || v.State.Auto || v.State.By != "olga" {
		t.Fatalf("operator switch: %d %+v", c, v.State)
	}
	if !g.State().On {
		t.Fatal("guard not switched")
	}
	// kept for a restart
	kv, _ := fp.st.Settings(ctx)
	if kv["proxy_protection_state"] == "" {
		t.Fatal("manual state not saved")
	}
	if c := op.do("POST", "/api/v1/network/protection", map[string]bool{"on": false}, &v); c != 200 || v.State.On {
		t.Fatalf("switch off: %d %+v", c, v.State)
	}
	kv, _ = fp.st.Settings(ctx)
	if kv["proxy_protection_state"] != "" {
		t.Fatal("state not cleared")
	}
	list, _ := fp.st.AuditActions(ctx, "")
	if !slices.Contains(list, "proxy.protection") {
		t.Fatalf("not audited: %v", list)
	}

	// settings: admins only, validated, applied to the guard and saved
	cfg := gameproxy.DefaultProtection
	cfg.AutoThreshold = 77
	cfg.Servers = map[string]string{fp.id: gameproxy.ServerAttackAlways, "gone": gameproxy.ServerAttackNever}
	if c := op.do("PUT", "/api/v1/settings/proxy-protection", cfg, nil); c != http.StatusForbidden {
		t.Fatalf("operator settings: %d", c)
	}
	bad := cfg
	bad.QuietMinutes = 0
	if c := fp.admin.do("PUT", "/api/v1/settings/proxy-protection", bad, nil); c != http.StatusUnprocessableEntity {
		t.Fatalf("invalid: %d", c)
	}
	if c := fp.admin.do("PUT", "/api/v1/settings/proxy-protection", cfg, &v); c != 200 || v.Config.AutoThreshold != 77 {
		t.Fatalf("admin settings: %d %+v", c, v.Config)
	}
	if g.Config().AutoThreshold != 77 || g.Config().Servers[fp.id] != gameproxy.ServerAttackAlways || len(g.Config().Servers) != 1 {
		t.Fatalf("guard config: %+v", g.Config())
	}
	if !g.Restricted(fp.id) {
		t.Fatal("override not applied")
	}
	kv, _ = fp.st.Settings(ctx)
	if kv["proxy_protection"] == "" {
		t.Fatal("settings not saved")
	}
	// a restricted user does not see per-server overrides
	v = view{}
	if c := limited.do("GET", "/api/v1/network/protection", nil, &v); c != 200 || len(v.Config.Servers) != 0 {
		t.Fatalf("restricted view: %d %+v", c, v.Config.Servers)
	}
}
