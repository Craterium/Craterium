package httpapi

import (
	"context"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
	"github.com/Craterium/Craterium/pkg/serverrt"
)

func TestExtraPorts(t *testing.T) {
	fp := newFilesPanel(t)
	ctx := context.Background()
	first, err := fp.st.Server(ctx, fp.id)
	if err != nil {
		t.Fatal(err)
	}
	other := &store.Server{NodeID: first.NodeID, Name: "Creative", Runtime: "native", Software: "paper", Kind: "server",
		MCVersion: "1.21.10", Build: "1", MemoryMB: 1024, Port: 30002, InstallState: store.InstallInstalled}
	if err := fp.st.CreateServer(ctx, other, ""); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/servers/" + fp.id
	put := func(c *testPanel, ports []map[string]any) (int, string) {
		var out struct {
			Detail     string          `json:"detail"`
			ExtraPorts []serverrt.Port `json:"extra_ports"`
		}
		code := c.do("PATCH", path, map[string]any{"extra_ports": ports}, &out)
		return code, out.Detail
	}

	ok := []map[string]any{{"port": 8123, "protocol": "TCP", "name": " Dynmap "}, {"port": 24454, "protocol": "udp"}}
	if c, d := put(fp.admin, ok); c != 200 {
		t.Fatalf("save: %d %s", c, d)
	}
	v, _ := fp.st.Server(ctx, fp.id)
	want := []serverrt.Port{{Port: 8123, Protocol: "tcp", Name: "Dynmap"}, {Port: 24454, Protocol: "udp"}}
	if len(v.ExtraPorts) != 2 || v.ExtraPorts[0] != want[0] || v.ExtraPorts[1] != want[1] {
		t.Fatalf("stored %+v", v.ExtraPorts)
	}
	if sp := v.Spec(); len(sp.ExtraPorts) != 2 {
		t.Fatalf("spec lost the ports: %+v", sp.ExtraPorts)
	}
	// the node's port list counts them, so new servers never get them
	if used, _ := fp.st.UsedPorts(ctx, v.NodeID); !used[8123] || !used[24454] {
		t.Fatalf("UsedPorts misses extra ports: %v", used)
	}

	for _, c := range []struct {
		ports []map[string]any
		want  string
	}{
		{[]map[string]any{{"port": 80}}, "1024 to 65535"},
		{[]map[string]any{{"port": 8100, "protocol": "sctp"}}, "TCP or UDP"},
		{[]map[string]any{{"port": 30001}}, "own game port"},
		{[]map[string]any{{"port": 30002}}, "game port of Creative"},
		{[]map[string]any{{"port": 8100}, {"port": 8100, "protocol": "tcp"}}, "twice"},
		{[]map[string]any{{"port": addrPort(fp.srv.cfg.Server.Addr)}}, "web interface"},
	} {
		if code, d := put(fp.admin, c.ports); code != 422 || !strings.Contains(d, c.want) {
			t.Errorf("%v: %d %q, want 422 %q", c.ports, code, d, c.want)
		}
	}
	// a port another server lists, same protocol
	if err := fp.st.SetExtraPorts(ctx, other.ID, []serverrt.Port{{Port: 8100, Protocol: "tcp"}}); err != nil {
		t.Fatal(err)
	}
	if code, d := put(fp.admin, []map[string]any{{"port": 8100}}); code != 422 || !strings.Contains(d, "Creative") {
		t.Errorf("clash with another server: %d %q", code, d)
	}
	// the same number over UDP is a different port
	if code, d := put(fp.admin, []map[string]any{{"port": 8100, "protocol": "udp"}}); code != 200 {
		t.Errorf("8100/udp next to 8100/tcp: %d %q", code, d)
	}

	// viewers may not open ports; unchanged lists pass for anyone allowed to save settings
	if code, _ := put(fp.viewer, ok); code != 403 {
		t.Errorf("viewer changed extra ports: %d", code)
	}
}
