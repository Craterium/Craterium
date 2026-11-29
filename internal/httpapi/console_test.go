package httpapi

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// An open console must not outlive the session it was opened with (security
// review M2): after logout the next command closes the socket.
func TestConsoleClosesAfterLogout(t *testing.T) {
	fp := newFilesPanel(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(fp.admin.url, "http") + "/api/v1/servers/" + fp.id + "/console"
	ws, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{
		HTTPClient: fp.admin.c,
		HTTPHeader: http.Header{"Origin": {fp.admin.url}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	var hello map[string]any
	if err := wsjson.Read(ctx, ws, &hello); err != nil || hello["type"] != "history" || hello["can_write"] != true {
		t.Fatalf("hello: %v %v", hello, err)
	}

	if c := fp.admin.do("POST", "/api/v1/auth/logout", nil, nil); c != 204 && c != 200 {
		t.Fatalf("logout: %d", c)
	}
	if err := wsjson.Write(ctx, ws, map[string]string{"type": "command", "line": "op mallory"}); err != nil {
		t.Fatal(err)
	}
	for {
		var ev map[string]any
		err := wsjson.Read(ctx, ws, &ev)
		if err == nil {
			continue // state or line events
		}
		if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			t.Fatalf("socket ended with %v, want a policy-violation close", err)
		}
		return
	}
}

func TestAuditCommand(t *testing.T) {
	for in, want := range map[string]string{
		"say hello":                   "say hello",
		"authme register bob hunter2": "authme [arguments hidden]",
		"/changepassword old new":     "/changepassword [arguments hidden]",
		"login":                       "login",
	} {
		if got := auditCommand(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}
