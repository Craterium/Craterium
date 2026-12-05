package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Craterium/Craterium/internal/store"
)

func TestChatAPI(t *testing.T) {
	fp := newFilesPanel(t)
	ctx := context.Background()
	path := "/api/v1/servers/" + fp.id + "/chat"
	send := func(p *testPanel, text string) int {
		return p.do("POST", path, map[string]string{"text": text}, nil)
	}

	// viewers read chat but cannot send; a grant of the chat right lets them
	if c := send(fp.viewer, "hi"); c != 403 {
		t.Fatalf("viewer send: %d", c)
	}
	// the server is stopped: valid messages get as far as the runtime
	if c := send(fp.admin, "hello"); c != 409 {
		t.Fatalf("admin send to a stopped server: %d", c)
	}
	for _, bad := range []string{"", "   ", "two\nlines", "§cred", strings.Repeat("x", 257)} {
		if c := send(fp.admin, bad); c != 422 {
			t.Errorf("%q: %d", bad, c)
		}
	}

	// one a second per user, burst five: 1 was used above
	for i := range 4 {
		if c := send(fp.admin, "spam"); c != 409 {
			t.Fatalf("message %d: %d", i+2, c)
		}
	}
	if c := send(fp.admin, "spam"); c != 429 {
		t.Fatalf("sixth message: %d, want 429", c)
	}
	// per user: the viewer, once granted chat, has its own bucket
	vu, err := fp.st.UserByUsername(ctx, "victor")
	if err != nil {
		t.Fatal(err)
	}
	viewerID := vu.ID
	if err := fp.st.SetGrant(ctx, fp.id, viewerID, []string{store.RightChat}); err != nil {
		t.Fatal(err)
	}
	if c := send(fp.viewer, "hi"); c != 409 {
		t.Fatalf("granted viewer: %d", c)
	}
	time.Sleep(1100 * time.Millisecond)
	if c := send(fp.admin, "again"); c != 409 {
		t.Fatalf("after a second: %d", c)
	}

	// the socket says who may send
	dial := func(p *testPanel) map[string]any {
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		u := "ws" + strings.TrimPrefix(p.url, "http") + path
		ws, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: p.c, HTTPHeader: http.Header{"Origin": {p.url}}})
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		var hello map[string]any
		if err := wsjson.Read(ctx, ws, &hello); err != nil {
			t.Fatal(err)
		}
		return hello
	}
	if h := dial(fp.admin); h["type"] != "history" || h["can_send"] != true || h["max_length"] != float64(256) {
		t.Errorf("admin hello: %v", h)
	}
	if err := fp.st.SetGrant(ctx, fp.id, viewerID, nil); err != nil {
		t.Fatal(err)
	}
	if h := dial(fp.viewer); h["type"] != "history" || h["can_send"] != false {
		t.Errorf("viewer hello: %v", h)
	}

	// proxies have no chat
	v, err := fp.st.Server(ctx, fp.id)
	if err != nil {
		t.Fatal(err)
	}
	px := &store.Server{NodeID: v.NodeID, Name: "Proxy", Runtime: "native", Software: "velocity", Kind: "proxy",
		MCVersion: "3.4.0", Build: "1", MemoryMB: 512, Port: 30002, InstallState: store.InstallInstalled}
	if err := fp.st.CreateServer(ctx, px, ""); err != nil {
		t.Fatal(err)
	}
	pp := "/api/v1/servers/" + px.ID + "/chat"
	if c := fp.admin.do("POST", pp, map[string]string{"text": "hi"}, nil); c != 409 {
		t.Errorf("proxy send: %d", c)
	}
	if c := fp.admin.do("GET", pp, nil, nil); c != 409 {
		t.Errorf("proxy socket: %d", c)
	}
}
