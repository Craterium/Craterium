package httpapi

import (
	"context"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlayersAPIRoles(t *testing.T) {
	fp := newFilesPanel(t)
	base := "/api/v1/servers/" + fp.id + "/players"
	// offline mode: no Mojang lookups in tests
	os.WriteFile(filepath.Join(fp.dir, "server.properties"), []byte("online-mode=false\nwhite-list=false\nenforce-whitelist=false\n"), 0o644)
	os.WriteFile(filepath.Join(fp.dir, "banned-ips.json"), []byte(`[{"ip":"203.0.113.9","created":"2026-01-01 00:00:00 +0000","source":"Server","expires":"forever","reason":"spam"}]`), 0o644)

	// an operator
	if c := fp.admin.do("POST", "/api/v1/users", map[string]string{
		"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create operator: %d", c)
	}
	jar, _ := cookiejar.New(nil)
	op := &testPanel{t: t, url: fp.admin.url, c: &http.Client{Jar: jar}}
	if c := op.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil); c != 200 {
		t.Fatalf("operator login: %d", c)
	}

	type overview struct {
		Supported  bool
		Apply      string
		UUIDMode   string `json:"uuid_mode"`
		Whitelist  []struct{ Name, UUID string }
		IPBans     []struct{ IP string } `json:"ip_bans"`
		IPBanCount int                   `json:"ip_ban_count"`
		Skins      bool
	}
	var o overview
	if c := fp.viewer.do("GET", base, nil, &o); c != 200 {
		t.Fatalf("viewer read: %d", c)
	}
	if !o.Supported || o.Apply != "file" || o.UUIDMode != "offline" || !o.Skins {
		t.Errorf("overview %+v", o)
	}
	// viewers do not see banned addresses, only how many
	if o.IPBans != nil || o.IPBanCount != 1 {
		t.Errorf("viewer sees ip bans: %+v", o)
	}
	if c := op.do("GET", base, nil, &o); c != 200 || len(o.IPBans) != 1 || o.IPBans[0].IP != "203.0.113.9" {
		t.Errorf("operator read: %d %+v", c, o)
	}
	if c := fp.viewer.do("GET", base+"/online", nil, nil); c != 200 {
		t.Errorf("viewer online: %d", c)
	}

	// viewers cannot change anything
	if c := fp.viewer.do("POST", base, map[string]any{"action": "whitelist.add", "name": "Steve"}, nil); c != 403 {
		t.Errorf("viewer change: %d", c)
	}
	if _, err := os.Stat(filepath.Join(fp.dir, "whitelist.json")); err == nil {
		t.Error("viewer wrote whitelist.json")
	}

	// operators can, also on a native server: these are structured edits, not arbitrary files
	var res struct {
		Result  struct{ Via, Name, UUID string }
		Players overview
	}
	if c := op.do("POST", base, map[string]any{"action": "whitelist.add", "name": "Steve"}, &res); c != 200 {
		t.Fatalf("operator change: %d", c)
	}
	if res.Result.Via != "file" || len(res.Players.Whitelist) != 1 || res.Players.Whitelist[0].Name != "Steve" {
		t.Errorf("result %+v", res)
	}
	if c := fp.admin.do("POST", base, map[string]any{"action": "ban.add", "name": "Griefer", "reason": "TNT", "expires_at": "2099-01-01T00:00:00Z"}, nil); c != 200 {
		t.Errorf("admin ban: %d", c)
	}

	// bad input is refused before anything happens
	for _, b := range []map[string]any{
		{"action": "whitelist.add", "name": "Steve; stop"},
		{"action": "whitelist.add", "name": "Steve\nstop"},
		{"action": "kick", "name": "@a"},
		{"action": "ban.add", "name": "Steve", "reason": "bye\nop Griefer"},
		{"action": "ipban.add", "ip": "10.0.0.0/8"},
		{"action": "op.add", "name": "Steve", "level": 7},
		{"action": "ban.add", "name": "Steve", "expires_at": "2001-01-01T00:00:00Z"},
	} {
		if c := op.do("POST", base, b, nil); c != 422 {
			t.Errorf("%v: %d, want 422", b, c)
		}
	}
	if c := op.do("POST", base, map[string]any{"action": "kick", "name": "Steve"}, nil); c != 409 {
		t.Errorf("kick on stopped server: %d", c)
	}

	// audited, with the user
	entries, err := fp.st.AuditFor(context.Background(), fp.id, 10)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, e := range entries {
		actions = append(actions, e.Action+": "+e.Detail)
	}
	got := strings.Join(actions, "\n")
	for _, want := range []string{"server.players.whitelist.add: Steve, via file", "server.players.ban.add: Griefer, until 2099-01-01T00:00:00Z, reason: TNT, via file"} {
		if !strings.Contains(got, want) {
			t.Errorf("audit log misses %q:\n%s", want, got)
		}
	}

	// skins setting: admin only
	if c := op.do("PUT", "/api/v1/settings/player-skins", map[string]bool{"enabled": false}, nil); c != 403 {
		t.Errorf("operator skins: %d", c)
	}
	if c := fp.admin.do("PUT", "/api/v1/settings/player-skins", map[string]bool{"enabled": false}, nil); c != 200 {
		t.Errorf("admin skins: %d", c)
	}
	fp.viewer.do("GET", base, nil, &o)
	if o.Skins {
		t.Error("skins still on")
	}
	if c := fp.viewer.do("GET", "/api/v1/players/069a79f4-44e9-4726-a5be-fca90e38aaf5/head", nil, nil); c != 404 {
		t.Errorf("head with skins off: %d", c)
	}
}
