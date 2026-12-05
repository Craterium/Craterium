package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/store"
)

type rpcResult struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// mcpCall posts one JSON-RPC request to /api/v1/mcp.
func mcpCall(t *testing.T, base, token, method string, params any, header http.Header) (int, http.Header, rpcResult) {
	t.Helper()
	h := http.Header{"Accept": {"application/json, text/event-stream"}}
	for k, v := range header {
		h[k] = v
	}
	res := bearerRaw(t, base, token, "POST", "/api/v1/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}, h)
	defer res.Body.Close()
	var out rpcResult
	if res.StatusCode == 200 {
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatalf("%s: decode: %v", method, err)
		}
		if out.Error != nil {
			t.Fatalf("%s: rpc error %d %s", method, out.Error.Code, out.Error.Message)
		}
	}
	return res.StatusCode, res.Header, out
}

type toolResult struct {
	IsError           bool `json:"isError"`
	Content           []struct{ Type, Text string }
	StructuredContent map[string]any `json:"structuredContent"`
}

func callTool(t *testing.T, base, token, name string, args map[string]any) toolResult {
	t.Helper()
	code, _, res := mcpCall(t, base, token, "tools/call", map[string]any{"name": name, "arguments": args}, nil)
	if code != 200 {
		t.Fatalf("tools/call %s: HTTP %d", name, code)
	}
	var tr toolResult
	if err := json.Unmarshal(res.Result, &tr); err != nil {
		t.Fatal(err)
	}
	return tr
}

func toolNames(t *testing.T, base, token string) []string {
	t.Helper()
	code, _, res := mcpCall(t, base, token, "tools/list", map[string]any{}, nil)
	if code != 200 {
		t.Fatalf("tools/list: %d", code)
	}
	var out struct {
		Tools []struct {
			Name        string
			Annotations struct {
				ReadOnlyHint    bool  `json:"readOnlyHint"`
				DestructiveHint *bool `json:"destructiveHint"`
			}
		}
	}
	json.Unmarshal(res.Result, &out)
	var names []string
	for _, x := range out.Tools {
		if x.Name == "stop_server" && (x.Annotations.ReadOnlyHint || x.Annotations.DestructiveHint == nil || !*x.Annotations.DestructiveHint) {
			t.Errorf("stop_server annotations: %+v", x.Annotations)
		}
		if x.Name == "list_servers" && !x.Annotations.ReadOnlyHint {
			t.Errorf("list_servers is not read-only")
		}
		names = append(names, x.Name)
	}
	return names
}

func TestMCP(t *testing.T) {
	ap := newAccessPanel(t)
	admin, op, viewer := ap.clients[store.RoleAdmin], ap.clients[store.RoleOperator], ap.clients[store.RoleViewer]
	full := newToken(t, op, "assistant", store.ScopeFull)

	// without a token: 401; with a cookie session only: 401 as well
	res := bearerRaw(t, admin.url, "", "POST", "/api/v1/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize"}, nil)
	res.Body.Close()
	if res.StatusCode != 401 {
		t.Fatalf("no token: %d", res.StatusCode)
	}
	if c := admin.do("POST", "/api/v1/mcp", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/list"}, nil); c != 401 {
		t.Fatalf("cookie session: %d", c)
	}

	// initialize negotiates the version; stateless: no session id
	code, h, init := mcpCall(t, admin.url, full, "initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "test", "version": "1"},
	}, nil)
	if code != 200 {
		t.Fatalf("initialize: %d", code)
	}
	var ir struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct{ Name string }
		Capabilities    map[string]any
	}
	json.Unmarshal(init.Result, &ir)
	if ir.ProtocolVersion != "2025-06-18" || ir.ServerInfo.Name != "craterium" || ir.Capabilities["tools"] == nil {
		t.Fatalf("initialize result: %s", init.Result)
	}
	if h.Get("Mcp-Session-Id") != "" {
		t.Fatalf("stateless server set a session id")
	}
	// an unsupported protocol version header is refused
	if code, _, _ := mcpCall(t, admin.url, full, "tools/list", map[string]any{}, http.Header{"Mcp-Protocol-Version": {"1999-01-01"}}); code != 400 {
		t.Fatalf("bad protocol version: %d", code)
	}
	// GET (no SSE stream) is not offered
	res = bearerRaw(t, admin.url, full, "GET", "/api/v1/mcp", nil, http.Header{"Accept": {"text/event-stream"}})
	res.Body.Close()
	if res.StatusCode != 405 {
		t.Fatalf("GET: %d", res.StatusCode)
	}

	// a full token gets every tool, a read-only token the read tools only
	all := toolNames(t, admin.url, full)
	for _, n := range []string{"list_servers", "server_status", "start_server", "stop_server", "restart_server", "send_console_command",
		"get_recent_logs", "list_players", "kick_player", "list_backups", "create_backup", "list_config_files", "read_config_file"} {
		if !slices.Contains(all, n) {
			t.Errorf("tool %s missing from %v", n, all)
		}
	}
	readTok := newToken(t, op, "reader", store.ScopeRead)
	read := toolNames(t, admin.url, readTok)
	if slices.Contains(read, "start_server") || slices.Contains(read, "send_console_command") || !slices.Contains(read, "list_servers") {
		t.Fatalf("read-only tools: %v", read)
	}

	// happy path
	r := callTool(t, admin.url, full, "list_servers", map[string]any{})
	if r.IsError || len(r.Content) == 0 || !strings.Contains(r.Content[0].Text, ap.id) {
		t.Fatalf("list_servers: %+v", r)
	}
	r = callTool(t, admin.url, full, "server_status", map[string]any{"server_id": ap.id})
	if r.IsError || r.StructuredContent["state"] != "stopped" {
		t.Fatalf("server_status: %+v", r)
	}
	r = callTool(t, admin.url, full, "read_config_file", map[string]any{"server_id": ap.id, "path": "server.properties"})
	if r.IsError || !strings.Contains(r.Content[0].Text, "max-players") {
		t.Fatalf("read_config_file: %+v", r)
	}
	r = callTool(t, admin.url, full, "get_recent_logs", map[string]any{"server_id": ap.id, "lines": 10})
	if r.IsError {
		t.Fatalf("get_recent_logs: %+v", r)
	}
	// the API's own answer comes back: the server is stopped
	r = callTool(t, admin.url, full, "send_console_command", map[string]any{"server_id": ap.id, "command": "list"})
	if !r.IsError || !strings.Contains(r.Content[0].Text, "not running") {
		t.Fatalf("command on a stopped server: %+v", r)
	}

	// rights: a viewer's token cannot start the server
	vTok := newToken(t, viewer, "viewer assistant", store.ScopeFull)
	r = callTool(t, admin.url, vTok, "start_server", map[string]any{"server_id": ap.id})
	if !r.IsError || !strings.Contains(r.Content[0].Text, "permission") {
		t.Fatalf("viewer start_server: %+v", r)
	}
	r = callTool(t, admin.url, vTok, "send_console_command", map[string]any{"server_id": ap.id, "command": "op victor"})
	if !r.IsError || !strings.Contains(r.Content[0].Text, "403") {
		t.Fatalf("viewer command: %+v", r)
	}
	// a read-only token cannot call a write tool it was not offered
	code, _, out := func() (int, http.Header, rpcResult) {
		res := bearerRaw(t, admin.url, readTok, "POST", "/api/v1/mcp", map[string]any{"jsonrpc": "2.0", "id": 2, "method": "tools/call",
			"params": map[string]any{"name": "start_server", "arguments": map[string]any{"server_id": ap.id}}},
			http.Header{"Accept": {"application/json, text/event-stream"}})
		defer res.Body.Close()
		var o rpcResult
		json.NewDecoder(res.Body).Decode(&o)
		return res.StatusCode, res.Header, o
	}()
	if code != 200 || (out.Error == nil && !strings.Contains(string(out.Result), `"isError":true`)) {
		t.Fatalf("read token start_server: %d %s %+v", code, out.Result, out.Error)
	}
	// nothing was started or audited
	if ev, _ := ap.st.QueryAudit(context.Background(), store.AuditQuery{Actions: []string{"server.start", "server.command"}, Limit: 5}); len(ev) != 0 {
		t.Fatalf("audited: %+v", ev)
	}
}
