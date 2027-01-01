package httpapi

import (
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
)

func TestStartNeedsFreeRAM(t *testing.T) {
	fp, _ := newCountdownPanel(t)
	fp.srv.rt.SetMemoryReserve(1 << 30) // more than any machine has: every start is short
	power := "/api/v1/servers/" + fp.id + "/power"
	var prob struct{ Code, Detail string }
	if c := fp.admin.do("POST", power, map[string]any{"action": "start"}, &prob); c != 409 || prob.Code != "low_memory" || !strings.Contains(prob.Detail, "Not enough free RAM") {
		t.Fatalf("start: %d %+v", c, prob)
	}

	// an assistant gets the reason and cannot force it
	token := newToken(t, fp.admin, "assistant", store.ScopeFull)
	if r := callTool(t, fp.admin.url, token, "start_server", map[string]any{"server_id": fp.id}); !r.IsError || !strings.Contains(r.Content[0].Text, "Not enough free RAM") {
		t.Fatalf("start_server: %+v", r)
	}
	fp.waitState(t, "stopped")

	if c := fp.admin.do("POST", power, map[string]any{"action": "start", "ignore_memory": true}, &prob); c != 200 {
		t.Fatalf("forced: %d %+v", c, prob)
	}
	fp.waitState(t, "running")
	// a restart does not leave a running server down
	_, started := fp.srv.rt.Status(fp.id)
	if c := fp.admin.do("POST", power, map[string]any{"action": "restart"}, &prob); c != 200 {
		t.Fatalf("restart: %d %+v", c, prob)
	}
	waitFor(t, "running again", func() bool {
		st, at := fp.srv.rt.Status(fp.id)
		return st == "running" && at.After(started)
	})
}
