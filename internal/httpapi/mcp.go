package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Craterium/Craterium/internal/store"
)

// MCP (Model Context Protocol) at /api/v1/mcp, so AI assistants can look
// after servers through the panel (docs/decisions.md, "API tokens and MCP").
// It is the Streamable HTTP transport of the official Go SDK, stateless (no
// Mcp-Session-Id; GET and DELETE answer 405) with plain JSON answers, and
// only with an API token.
//
// Every tool calls the panel's own HTTP API in-process, as the same request
// would from outside: same token, same middleware, same handler. So a tool
// checks exactly the rights the API checks, writes the same audit entries
// (marked with the token) and cannot do what the token cannot. A read-only
// token is offered the read tools only.

func (s *Server) mcpHandler() http.Handler {
	cache := mcp.NewSchemaCache()
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		return s.mcpServer(r, cache)
	}, &mcp.StreamableHTTPOptions{
		Stateless:    true,
		JSONResponse: true,
		// requests need an API token, which a DNS-rebinding page cannot have;
		// the check would also refuse a panel behind a reverse proxy on
		// localhost
		DisableLocalhostProtection: true,
		MaxRequestBodyBytes:        1 << 20,
	})
}

// mcpServer is the MCP server for one request, with the tools its token may use.
func (s *Server) mcpServer(r *http.Request, cache *mcp.SchemaCache) *mcp.Server {
	t := tokenFrom(r)
	srv := mcp.NewServer(&mcp.Implementation{Name: "craterium", Title: "Craterium", Version: s.version}, &mcp.ServerOptions{
		SchemaCache: cache,
		Instructions: "Craterium runs Minecraft servers. Use list_servers to find a server's id, then the other tools with it. " +
			"Every tool acts as the token's user and has only that user's rights; a refused call says so.",
	})
	c := &mcpCaller{s: s, r: r}
	for _, tool := range mcpTools {
		if t.ReadOnly() && !tool.read {
			continue
		}
		tool.add(srv, c)
	}
	return srv
}

type mcpTool struct {
	read bool
	add  func(*mcp.Server, *mcpCaller)
}

func ptr[T any](v T) *T { return &v }

// tool registers a handler that returns a JSON object (or an error).
func tool[In any](read, destructive bool, name, title, desc string, h func(context.Context, *mcpCaller, In) (map[string]any, error)) mcpTool {
	ann := &mcp.ToolAnnotations{Title: title, ReadOnlyHint: read, OpenWorldHint: ptr(false)}
	if !read {
		ann.DestructiveHint = ptr(destructive)
	}
	return mcpTool{read: read, add: func(srv *mcp.Server, c *mcpCaller) {
		mcp.AddTool(srv, &mcp.Tool{Name: name, Title: title, Description: desc, Annotations: ann},
			func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
				out, err := h(ctx, c, in)
				c.logCall(name, in, err)
				if err != nil {
					return nil, nil, err
				}
				return nil, out, nil
			})
	}}
}

// ---- calling the API in-process ----

type mcpCaller struct {
	s *Server
	r *http.Request // the MCP request: its token authenticates every call
}

// logCall writes which tool was used, by whom and on which server, so the log
// tells what an assistant did. Arguments stay out: they can hold secrets.
func (c *mcpCaller) logCall(tool string, in any, err error) {
	var target struct {
		ServerID string `json:"server_id"`
	}
	if b, e := json.Marshal(in); e == nil {
		_ = json.Unmarshal(b, &target)
	}
	attrs := []any{"tool", tool}
	if u := userFrom(c.r); u != nil {
		attrs = append(attrs, "user", u.Username)
	}
	if target.ServerID != "" {
		attrs = append(attrs, "server", target.ServerID)
	}
	if err != nil {
		attrs = append(attrs, "err", err)
	}
	c.s.log.Info("mcp tool", attrs...)
}

// apiError is a refused API call; its message is the API's own.
type apiError struct {
	status int
	detail string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s (HTTP %d)", e.detail, e.status)
}

// call runs method path (below /api/v1) with body through the panel's router,
// authenticated like the MCP request, and decodes the JSON answer into out.
func (c *mcpCaller) call(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	// a fresh chi routing context: the router routes the new path from the top
	ctx = context.WithValue(ctx, chi.RouteCtxKey, (*chi.Context)(nil))
	req, err := http.NewRequestWithContext(ctx, method, "/api/v1"+path, rd)
	if err != nil {
		return err
	}
	req.Host = c.r.Host
	req.RemoteAddr = c.r.RemoteAddr
	req.TLS = c.r.TLS
	for _, h := range []string{"Authorization", "X-Forwarded-For", "X-Forwarded-Proto", "User-Agent"} {
		if v := c.r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := &captureWriter{h: http.Header{}}
	c.s.router.ServeHTTP(rec, req)
	if rec.code == 0 {
		rec.code = http.StatusOK
	}
	if rec.code >= 400 {
		var p struct {
			Detail string `json:"detail"`
		}
		if json.Unmarshal(rec.buf.Bytes(), &p) != nil || p.Detail == "" {
			p.Detail = http.StatusText(rec.code)
		}
		return &apiError{status: rec.code, detail: p.Detail}
	}
	if out == nil || rec.code == http.StatusNoContent {
		return nil
	}
	if rec.overflow {
		return errors.New("the answer is too large")
	}
	return json.Unmarshal(rec.buf.Bytes(), out)
}

// captureWriter keeps a handler's answer in memory.
type captureWriter struct {
	h        http.Header
	code     int
	buf      bytes.Buffer
	overflow bool
}

func (c *captureWriter) Header() http.Header { return c.h }

func (c *captureWriter) WriteHeader(code int) {
	if c.code == 0 {
		c.code = code
	}
}

func (c *captureWriter) Write(b []byte) (int, error) {
	c.WriteHeader(http.StatusOK)
	if c.buf.Len()+len(b) > 8<<20 {
		c.overflow = true
		return len(b), nil
	}
	return c.buf.Write(b)
}

func serverPath(id string, rest ...string) string {
	return "/servers/" + url.PathEscape(id) + strings.Join(rest, "")
}

// ---- tools ----

type serverArg struct {
	ServerID string `json:"server_id" jsonschema:"the server's id, from list_servers"`
}

type logsArg struct {
	ServerID string `json:"server_id" jsonschema:"the server's id, from list_servers"`
	Lines    int    `json:"lines,omitempty" jsonschema:"how many of the last console lines to return (1 to 2000, default 100)"`
}

type commandArg struct {
	ServerID    string `json:"server_id" jsonschema:"the server's id, from list_servers"`
	Command     string `json:"command" jsonschema:"the console command, without a leading slash, e.g. 'list' or 'say Restart in 5 minutes'"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"seconds (0 to 5, default 1) to collect the console lines printed after the command"`
}

type playerArg struct {
	ServerID string `json:"server_id" jsonschema:"the server's id, from list_servers"`
	Name     string `json:"name" jsonschema:"the player's name"`
}

type listArg struct {
	ServerID string `json:"server_id" jsonschema:"the server's id, from list_servers"`
	Action   string `json:"action" jsonschema:"add or remove"`
	Name     string `json:"name" jsonschema:"the player's name"`
}

type reasonArg struct {
	ServerID string `json:"server_id" jsonschema:"the server's id, from list_servers"`
	Name     string `json:"name" jsonschema:"the player's name"`
	Reason   string `json:"reason,omitempty" jsonschema:"why, shown to the player"`
}

type backupArg struct {
	ServerID string `json:"server_id" jsonschema:"the server's id, from list_servers"`
	Note     string `json:"note,omitempty" jsonschema:"a short note stored with the backup"`
}

type configArg struct {
	ServerID string `json:"server_id" jsonschema:"the server's id, from list_servers"`
	Path     string `json:"path" jsonschema:"the config file's path as list_config_files gives it, e.g. server.properties"`
}

type configWriteArg struct {
	ServerID string         `json:"server_id" jsonschema:"the server's id, from list_servers"`
	Path     string         `json:"path" jsonschema:"the config file's path as list_config_files gives it, e.g. server.properties"`
	Values   map[string]any `json:"values" jsonschema:"the keys to change and their new values, keys as read_config_file shows them (dotted for nested YAML keys)"`
}

// ansi matches terminal colour codes in console lines.
var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)

func plainLines(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		out[i] = ansi.ReplaceAllString(l, "")
	}
	return out
}

func power(action string) func(context.Context, *mcpCaller, serverArg) (map[string]any, error) {
	return func(ctx context.Context, c *mcpCaller, in serverArg) (map[string]any, error) {
		var v map[string]any
		if err := c.call(ctx, "POST", serverPath(in.ServerID, "/power"), map[string]string{"action": action}, &v); err != nil {
			return nil, err
		}
		return map[string]any{"ok": true, "action": action, "state": v["state"]}, nil
	}
}

func playerChange(action string) func(context.Context, *mcpCaller, reasonArg) (map[string]any, error) {
	return func(ctx context.Context, c *mcpCaller, in reasonArg) (map[string]any, error) {
		return changePlayer(ctx, c, in.ServerID, map[string]any{"action": action, "name": in.Name, "reason": in.Reason})
	}
}

func changePlayer(ctx context.Context, c *mcpCaller, serverID string, body map[string]any) (map[string]any, error) {
	var out struct {
		Result map[string]any `json:"result"`
	}
	if err := c.call(ctx, "POST", serverPath(serverID, "/players"), body, &out); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "action": body["action"], "result": out.Result}, nil
}

func addRemove(kind string) func(context.Context, *mcpCaller, listArg) (map[string]any, error) {
	return func(ctx context.Context, c *mcpCaller, in listArg) (map[string]any, error) {
		if in.Action != "add" && in.Action != "remove" {
			return nil, errors.New("action must be add or remove")
		}
		return changePlayer(ctx, c, in.ServerID, map[string]any{"action": kind + "." + in.Action, "name": in.Name})
	}
}

var mcpTools = []mcpTool{
	tool(true, false, "list_servers", "List servers",
		"Lists the Minecraft servers this token can see, with id, name, state, software, version and player counts.",
		func(ctx context.Context, c *mcpCaller, _ struct{}) (map[string]any, error) {
			var list []map[string]any
			if err := c.call(ctx, "GET", "/servers", nil, &list); err != nil {
				return nil, err
			}
			out := make([]map[string]any, 0, len(list))
			for _, v := range list {
				out = append(out, pick(v, "id", "name", "kind", "software", "mc_version", "state", "address", "players", "max_players", "rights"))
			}
			return map[string]any{"servers": out}, nil
		}),
	tool(true, false, "server_status", "Server status",
		"Shows one server's state, start time, players, CPU and memory use (when measured) and disk use.",
		func(ctx context.Context, c *mcpCaller, in serverArg) (map[string]any, error) {
			var v map[string]any
			if err := c.call(ctx, "GET", serverPath(in.ServerID), nil, &v); err != nil {
				return nil, err
			}
			out := pick(v, "id", "name", "software", "mc_version", "state", "started_at", "address", "players", "max_players", "memory_mb", "disk", "rights")
			var m struct {
				Latest *store.ServerSample `json:"latest"`
			}
			if err := c.call(ctx, "GET", serverPath(in.ServerID, "/metrics?range=now"), nil, &m); err == nil && m.Latest != nil {
				out["usage"] = map[string]any{"cpu_percent_of_one_core": m.Latest.CPU, "memory_used_bytes": m.Latest.MemUsed,
					"memory_limit_bytes": m.Latest.MemLimit, "players": m.Latest.Players}
			}
			return out, nil
		}),
	tool(true, false, "get_recent_logs", "Recent console log",
		"Returns the last lines of a server's console (default 100, at most 2000), oldest first, without colour codes.",
		func(ctx context.Context, c *mcpCaller, in logsArg) (map[string]any, error) {
			n := in.Lines
			if n <= 0 {
				n = defaultLogTail
			}
			var out struct {
				State string   `json:"state"`
				Lines []string `json:"lines"`
			}
			if err := c.call(ctx, "GET", serverPath(in.ServerID, "/logs?lines="+strconv.Itoa(n)), nil, &out); err != nil {
				return nil, err
			}
			return map[string]any{"state": out.State, "lines": plainLines(out.Lines)}, nil
		}),
	tool(true, false, "list_players", "List players",
		"Lists who is online and the server's whitelist, operators and bans.",
		func(ctx context.Context, c *mcpCaller, in serverArg) (map[string]any, error) {
			var o map[string]any
			if err := c.call(ctx, "GET", serverPath(in.ServerID, "/players"), nil, &o); err != nil {
				return nil, err
			}
			out := pick(o, "state", "supported", "apply", "apply_note", "whitelist", "ops", "bans", "ip_bans", "properties")
			var online any
			if err := c.call(ctx, "GET", serverPath(in.ServerID, "/players/online"), nil, &online); err == nil {
				out["online"] = online
			}
			return out, nil
		}),
	tool(true, false, "list_backups", "List backups",
		"Lists a server's backups, newest first, and the backup running now, if any.",
		func(ctx context.Context, c *mcpCaller, in serverArg) (map[string]any, error) {
			var o map[string]any
			if err := c.call(ctx, "GET", serverPath(in.ServerID, "/backups"), nil, &o); err != nil {
				return nil, err
			}
			return pick(o, "backups", "operation", "max_per_server"), nil
		}),
	tool(true, false, "list_config_files", "List config files",
		"Lists the config files of a server the panel can read and edit by key (server.properties, Paper, Spigot, Bukkit, plugin configs).",
		func(ctx context.Context, c *mcpCaller, in serverArg) (map[string]any, error) {
			var o map[string]any
			err := c.call(ctx, "GET", serverPath(in.ServerID, "/config"), nil, &o)
			return o, err
		}),
	tool(true, false, "read_config_file", "Read a config file",
		"Reads one config file as keys and values, with the file's sha256.",
		func(ctx context.Context, c *mcpCaller, in configArg) (map[string]any, error) {
			var o map[string]any
			err := c.call(ctx, "GET", serverPath(in.ServerID, "/config/doc?path="+url.QueryEscape(in.Path)), nil, &o)
			return o, err
		}),

	tool(false, false, "start_server", "Start server",
		"Starts a stopped server. Refused when the machine has too little free RAM for it. Needs the power right.", power("start")),
	tool(false, true, "stop_server", "Stop server",
		"Stops a running server: players are disconnected. Needs the power right.", power("stop")),
	tool(false, true, "restart_server", "Restart server",
		"Restarts a server: players are disconnected while it restarts. Needs the power right.", power("restart")),
	tool(false, true, "send_console_command", "Send console command",
		"Runs a command in the server console as the server operator would (anything from 'list' to 'stop' or 'op'). "+
			"It is written to the audit log. Returns the console lines printed shortly after. Needs the console right.",
		func(ctx context.Context, c *mcpCaller, in commandArg) (map[string]any, error) {
			wait := in.WaitSeconds
			if wait == 0 {
				wait = 1
			}
			wait = min(max(wait, 0), 5)
			var out struct {
				Output []string `json:"output"`
			}
			if err := c.call(ctx, "POST", serverPath(in.ServerID, "/command"), map[string]any{"command": in.Command, "wait_ms": wait * 1000}, &out); err != nil {
				return nil, err
			}
			return map[string]any{"sent": true, "output": plainLines(out.Output)}, nil
		}),
	tool(false, true, "whitelist_player", "Whitelist a player",
		"Adds a player to the server's whitelist or removes one. Needs the players right.", addRemove("whitelist")),
	tool(false, true, "op_player", "Make a player operator",
		"Makes a player a server operator (full in-game admin) or removes that. Needs the players right.", addRemove("op")),
	tool(false, true, "kick_player", "Kick a player",
		"Disconnects an online player. Needs the players right.", playerChange("kick")),
	tool(false, true, "ban_player", "Ban a player",
		"Bans a player from the server for good (lift it with unban_player). Needs the players right.", playerChange("ban.add")),
	tool(false, false, "unban_player", "Unban a player",
		"Lifts a player's ban. Needs the players right.",
		func(ctx context.Context, c *mcpCaller, in playerArg) (map[string]any, error) {
			return changePlayer(ctx, c, in.ServerID, map[string]any{"action": "ban.remove", "name": in.Name})
		}),
	tool(false, false, "create_backup", "Create backup",
		"Starts a backup of the server. It runs in the background: check list_backups for its status. Needs the backups right.",
		func(ctx context.Context, c *mcpCaller, in backupArg) (map[string]any, error) {
			var b map[string]any
			if err := c.call(ctx, "POST", serverPath(in.ServerID, "/backups"), map[string]string{"note": in.Note}, &b); err != nil {
				return nil, err
			}
			return map[string]any{"started": true, "backup": b}, nil
		}),
	tool(false, true, "update_config_values", "Change config values",
		"Changes keys in one config file, checked against the file's schema like the panel's config editor. "+
			"Most changes take effect after a restart. Needs the config right.",
		func(ctx context.Context, c *mcpCaller, in configWriteArg) (map[string]any, error) {
			if len(in.Values) == 0 {
				return nil, errors.New("values is empty")
			}
			var o map[string]any
			if err := c.call(ctx, "PUT", serverPath(in.ServerID, "/config/doc"), map[string]any{"path": in.Path, "values": in.Values}, &o); err != nil {
				return nil, err
			}
			return map[string]any{"ok": true, "sha256": o["sha256"]}, nil
		}),
}

// pick copies some keys of m.
func pick(m map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, k := range keys {
		if v, ok := m[k]; ok {
			out[k] = v
		}
	}
	return out
}
