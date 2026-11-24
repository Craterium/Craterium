package httpapi

import "testing"

func TestBansAPI(t *testing.T) {
	fp := newFilesPanel(t)

	type ban struct {
		ID, CIDR, Reason string
		ServerID         string  `json:"server_id"`
		ExpiresAt        *string `json:"expires_at"`
	}
	bad := []map[string]any{
		{"cidr": "not an ip"},
		{"cidr": "0.0.0.0/0"},
		{"cidr": "10.0.0.0/7"},
		{"cidr": "2001::/15"},
		{"cidr": "::ffff:1.2.3.0/120"},
		{"cidr": "203.0.113.7", "hours": -1},
		{"cidr": "203.0.113.7", "server_id": "nope"},
	}
	for _, b := range bad {
		if c := fp.admin.do("POST", "/api/v1/bans", b, nil); c != 422 {
			t.Errorf("POST %v: %d, want 422", b, c)
		}
	}

	var net ban
	if c := fp.admin.do("POST", "/api/v1/bans", map[string]any{"cidr": "203.0.113.77/24", "reason": " griefing "}, &net); c != 201 {
		t.Fatalf("create: %d", c)
	}
	if net.CIDR != "203.0.113.0/24" || net.Reason != "griefing" || net.ServerID != "" || net.ExpiresAt != nil {
		t.Errorf("created %+v", net)
	}
	var one ban
	if c := fp.admin.do("POST", "/api/v1/bans", map[string]any{"cidr": "::ffff:198.51.100.9", "server_id": fp.id, "hours": 24}, &one); c != 201 {
		t.Fatalf("create per-server: %d", c)
	}
	if one.CIDR != "198.51.100.9/32" || one.ServerID != fp.id || one.ExpiresAt == nil {
		t.Errorf("created %+v", one)
	}

	// bans are admin-only, also for reading (they hold IPs)
	if c := fp.viewer.do("GET", "/api/v1/bans", nil, nil); c != 403 {
		t.Errorf("viewer list: %d", c)
	}
	if c := fp.viewer.do("POST", "/api/v1/bans", map[string]any{"cidr": "192.0.2.1"}, nil); c != 403 {
		t.Errorf("viewer create: %d", c)
	}

	var list struct {
		Bans         []ban
		ProxyEnabled bool `json:"proxy_enabled"`
	}
	if c := fp.admin.do("GET", "/api/v1/bans", nil, &list); c != 200 || len(list.Bans) != 2 {
		t.Fatalf("list: %d %+v", c, list)
	}
	if c := fp.admin.do("DELETE", "/api/v1/bans/"+net.ID, nil, nil); c != 204 {
		t.Fatalf("delete: %d", c)
	}
	if c := fp.admin.do("DELETE", "/api/v1/bans/"+net.ID, nil, nil); c != 404 {
		t.Errorf("delete again: %d", c)
	}
	fp.admin.do("GET", "/api/v1/bans", nil, &list)
	if len(list.Bans) != 1 || list.Bans[0].ID != one.ID {
		t.Errorf("after delete: %+v", list.Bans)
	}
}

func TestSleepSettingsAPI(t *testing.T) {
	fp := newFilesPanel(t)
	base := "/api/v1/servers/" + fp.id

	type sv struct {
		Sleep       bool
		WakeMode    string `json:"wake_mode"`
		IdleMinutes int    `json:"idle_minutes"`
		OfflineMOTD string `json:"offline_motd"`
	}
	var got sv
	fp.admin.do("GET", base, nil, &got)
	if got.Sleep || got.WakeMode != "limbo" || got.IdleMinutes != 30 || got.OfflineMOTD != "" {
		t.Fatalf("defaults: %+v", got)
	}

	for _, b := range []map[string]any{
		{"wake_mode": "teleport"},
		{"idle_minutes": 0},
		{"idle_minutes": 24*60 + 1},
		{"offline_motd": "one\ntwo\nthree"},
	} {
		if c := fp.admin.do("PATCH", base, b, nil); c != 422 {
			t.Errorf("PATCH %v: %d, want 422", b, c)
		}
	}
	if c := fp.viewer.do("PATCH", base, map[string]any{"sleep": true}, nil); c != 403 {
		t.Errorf("viewer PATCH: %d", c)
	}

	if c := fp.admin.do("PATCH", base, map[string]any{"sleep": true, "wake_mode": "kick", "idle_minutes": 5, "offline_motd": "&6Zzz\n&7join \n"}, &got); c != 200 {
		t.Fatalf("PATCH: %d", c)
	}
	want := sv{Sleep: true, WakeMode: "kick", IdleMinutes: 5, OfflineMOTD: "&6Zzz\n&7join"}
	if got != want {
		t.Errorf("after PATCH %+v, want %+v", got, want)
	}
	// a partial update keeps the rest
	fp.admin.do("PATCH", base, map[string]any{"idle_minutes": 10}, nil)
	fp.admin.do("GET", base, nil, &got)
	want.IdleMinutes = 10
	if got != want {
		t.Errorf("after partial PATCH %+v, want %+v", got, want)
	}
}
