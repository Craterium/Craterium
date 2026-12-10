package httpapi

import (
	"strings"
	"testing"
)

func TestBulkServers(t *testing.T) {
	ap := newAccessPanel(t)
	admin, viewer := ap.admin, ap.viewer
	type res struct {
		Results []bulkResult `json:"results"`
	}
	bulk := func(c *testPanel, body map[string]any) (int, res) {
		t.Helper()
		var out res
		code := c.do("POST", "/api/v1/servers/bulk", body, &out)
		return code, out
	}

	// a category for the server and one id nobody has
	code, out := bulk(admin, map[string]any{"ids": []string{ap.id, "nope", ap.id}, "action": "category", "category": "  Survival   worlds "})
	if code != 200 || len(out.Results) != 3 || !out.Results[0].OK || out.Results[1].Error != "Server not found." || out.Results[2].Error == "" {
		t.Fatalf("category: %d %+v", code, out)
	}
	var sv struct {
		Category string `json:"category"`
	}
	admin.do("GET", "/api/v1/servers/"+ap.id, nil, &sv)
	if sv.Category != "Survival worlds" {
		t.Fatalf("category saved as %q", sv.Category)
	}

	// a viewer may see the server but not stop it or set its category
	for _, action := range []string{"stop", "category"} {
		code, out = bulk(viewer, map[string]any{"ids": []string{ap.id}, "action": action})
		if code != 200 || out.Results[0].OK || !strings.Contains(out.Results[0].Error, "right") {
			t.Fatalf("viewer %s: %d %+v", action, code, out)
		}
	}

	// a command needs a running server; the answer says so per server
	code, out = bulk(admin, map[string]any{"ids": []string{ap.id}, "action": "command", "command": "say hi"})
	if code != 200 || out.Results[0].OK || out.Results[0].Error != "The server is not running." {
		t.Fatalf("command: %d %+v", code, out)
	}
	// stopping a stopped server is fine
	if code, out = bulk(admin, map[string]any{"ids": []string{ap.id}, "action": "stop"}); code != 200 || !out.Results[0].OK {
		t.Fatalf("stop: %d %+v", code, out)
	}

	for _, body := range []map[string]any{
		{"ids": []string{}, "action": "stop"},
		{"ids": []string{ap.id}, "action": "delete"},
		{"ids": []string{ap.id}, "action": "command", "command": "say a\nop me"},
		{"ids": []string{ap.id}, "action": "category", "category": strings.Repeat("x", 41)},
		{"ids": []string{ap.id}, "action": "category", "category": "a‮b"},
	} {
		if code, _ := bulk(admin, body); code != 422 {
			t.Fatalf("%v: %d", body, code)
		}
	}
	if c := admin.do("PATCH", "/api/v1/servers/"+ap.id, map[string]any{"category": "bad\x00"}, nil); c != 422 {
		t.Fatalf("patch bad category: %d", c)
	}
}
