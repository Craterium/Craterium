package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Craterium/Craterium/internal/store"
)

// accessPanel is a files panel with an operator and a viewer signed in.
type accessPanel struct {
	*filesPanel
	clients map[string]*testPanel // by role
	userIDs map[string]string     // by role
}

func newAccessPanel(t *testing.T) *accessPanel {
	t.Helper()
	fp := newFilesPanel(t)
	if c := fp.admin.do("POST", "/api/v1/users", map[string]string{
		"username": "olga", "display_name": "Olga", "role": "operator", "password": "a third good password",
	}, nil); c != 201 && c != 200 {
		t.Fatalf("create operator: %d", c)
	}
	op := newClientLike(fp.admin)
	if c := op.do("POST", "/api/v1/auth/login", map[string]string{"username": "olga", "password": "a third good password"}, nil); c != 200 {
		t.Fatalf("operator login: %d", c)
	}
	ap := &accessPanel{filesPanel: fp,
		clients: map[string]*testPanel{store.RoleAdmin: fp.admin, store.RoleOperator: op, store.RoleViewer: fp.viewer},
		userIDs: map[string]string{}}
	for name, role := range map[string]string{"alice": store.RoleAdmin, "olga": store.RoleOperator, "victor": store.RoleViewer} {
		u, err := fp.st.UserByUsername(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		ap.userIDs[role] = u.ID
	}
	return ap
}

// consoleCanWrite opens the console and reports whether commands are allowed.
func (ap *accessPanel) consoleCanWrite(t *testing.T, c *testPanel) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(c.url, "http") + "/api/v1/servers/" + ap.id + "/console"
	ws, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{HTTPClient: c.c, HTTPHeader: http.Header{"Origin": {c.url}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	var hello map[string]any
	if err := wsjson.Read(ctx, ws, &hello); err != nil || hello["type"] != "history" {
		t.Fatalf("console hello: %v %v", hello, err)
	}
	return hello["can_write"] == true
}

var probeN int

// probe calls a real route that needs right and reports whether the user got
// past the permission check (anything but 403). The requests are built so
// they do no harm: unknown actions, missing ids, a fresh folder.
func (ap *accessPanel) probe(t *testing.T, c *testPanel, right string) bool {
	t.Helper()
	base := "/api/v1/servers/" + ap.id
	var code int
	switch right {
	case store.RightView:
		code = c.do("GET", base, nil, nil)
	case store.RightFilesRead:
		code = c.do("GET", base+"/files", nil, nil)
	case store.RightConsole:
		return ap.consoleCanWrite(t, c)
	case store.RightChat:
		code = c.do("POST", base+"/chat", map[string]string{"text": ""}, nil)
	case store.RightPower:
		code = c.do("POST", base+"/power", map[string]string{"action": "nap"}, nil)
	case store.RightFilesWrite:
		probeN++
		code = c.do("POST", base+"/files/mkdir", map[string]string{"path": fmt.Sprintf("probe-%d", probeN)}, nil)
	case store.RightConfig:
		code = c.do("PUT", base+"/config/doc", map[string]any{"path": "no-such.yml", "values": map[string]any{}}, nil)
	case store.RightPlayers:
		code = c.do("POST", base+"/players", map[string]string{"action": "dance"}, nil)
	case store.RightPlugins:
		code = c.do("POST", base+"/addons/toggle", map[string]any{"file": "no-such.jar", "enabled": false}, nil)
	case store.RightBackups:
		code = c.do("GET", base+"/backups/no-such/download", nil, nil)
	case store.RightSchedules:
		code = c.do("DELETE", base+"/schedules/no-such", nil, nil)
	case store.RightSettings:
		code = c.do("PATCH", base, map[string]any{"name": "Survival"}, nil)
	case store.RightResources:
		var sv struct {
			MemoryMB int `json:"memory_mb"`
		}
		c.do("GET", base, nil, &sv)
		code = c.do("PATCH", base, map[string]any{"memory_mb": sv.MemoryMB + 1}, nil)
	case store.RightSFTP, store.RightDatabase, store.RightSecrets:
		// secrets: TestSecretFiles checks what it hides
		// no routes yet (other features): the server JSON is the check
		var sv struct{ Rights []string }
		c.do("GET", base, nil, &sv)
		return slices.Contains(sv.Rights, right)
	default:
		t.Fatalf("no probe for %s", right)
	}
	if code == 401 || code >= 500 {
		t.Fatalf("probe %s: %d", right, code)
	}
	return code != 403
}

func set(xs ...string) map[string]bool {
	m := map[string]bool{}
	for _, x := range xs {
		m[x] = true
	}
	return m
}

// What each global role gives without grants. This is the behaviour from
// before per-server permissions and must not change.
var roleTable = map[string]map[string]map[string]bool{
	"native": {
		store.RoleAdmin: set(store.Rights...),
		store.RoleOperator: set(store.RightView, store.RightConsole, store.RightChat, store.RightPower, store.RightFilesRead, store.RightSecrets, store.RightConfig,
			store.RightPlayers, store.RightBackups, store.RightSchedules, store.RightDatabase),
		store.RoleViewer: set(store.RightView),
	},
	"docker": {
		store.RoleAdmin: set(store.Rights...),
		store.RoleOperator: set(store.RightView, store.RightConsole, store.RightChat, store.RightPower, store.RightFilesRead, store.RightFilesWrite,
			store.RightSecrets, store.RightConfig, store.RightPlayers, store.RightPlugins, store.RightBackups, store.RightSchedules, store.RightSFTP, store.RightDatabase),
		store.RoleViewer: set(store.RightView),
	},
}

// Every right, every role, both runtimes, without a grant and with a grant of
// exactly one right: the grant adds that right and nothing else, never on
// native for the code rights.
func TestAccessMatrix(t *testing.T) {
	ap := newAccessPanel(t)
	ctx := context.Background()
	for _, runtime := range []string{"native", "docker"} {
		if err := ap.st.UpdateServerRuntime(ctx, ap.id, runtime, 0, "", false); err != nil {
			t.Fatal(err)
		}
		grants := append([]string{""}, store.Rights...)
		for _, granted := range grants {
			for _, role := range []string{store.RoleOperator, store.RoleViewer} {
				var rights []string
				if granted != "" {
					rights = []string{granted}
				}
				// straight to the store: the API refuses code rights on native,
				// and a grant made earlier on Docker must not count there either
				if err := ap.st.SetGrant(ctx, ap.id, ap.userIDs[role], rights); err != nil {
					t.Fatal(err)
				}
			}
			for _, role := range []string{store.RoleAdmin, store.RoleOperator, store.RoleViewer} {
				c := ap.clients[role]
				var sv struct{ Rights []string }
				if code := c.do("GET", "/api/v1/servers/"+ap.id, nil, &sv); code != 200 {
					t.Fatalf("get server: %d", code)
				}
				for _, right := range store.Rights {
					want := roleTable[runtime][role][right]
					if role != store.RoleAdmin && right == granted && (runtime == "docker" || !slices.Contains(codeRights, right)) {
						want = true
					}
					// files.write implies secrets (writing a file reveals it anyway)
					if role != store.RoleAdmin && right == store.RightSecrets && granted == store.RightFilesWrite && runtime == "docker" {
						want = true
					}
					if got := ap.probe(t, c, right); got != want {
						t.Errorf("%s %s grant=%q: %s allowed=%v, want %v", runtime, role, granted, right, got, want)
					}
					if got := slices.Contains(sv.Rights, right); got != want {
						t.Errorf("%s %s grant=%q: rights field has %s=%v, want %v", runtime, role, granted, right, got, want)
					}
				}
			}
		}
	}
}

func TestAccessAPI(t *testing.T) {
	ap := newAccessPanel(t)
	ctx := context.Background()
	base := "/api/v1/servers/" + ap.id + "/access"
	viewer := ap.userIDs[store.RoleViewer]

	// admin only
	for _, role := range []string{store.RoleOperator, store.RoleViewer} {
		if c := ap.clients[role].do("GET", base, nil, nil); c != 403 {
			t.Errorf("%s lists grants: %d", role, c)
		}
		if c := ap.clients[role].do("PUT", base+"/"+ap.userIDs[role], map[string]any{"rights": []string{"console"}}, nil); c != 403 {
			t.Errorf("%s grants itself: %d", role, c)
		}
	}

	// native: code rights are refused with a clear message
	var p struct{ Detail string }
	if c := ap.admin.do("PUT", base+"/"+viewer, map[string]any{"rights": []string{"console", "files.write"}}, &p); c != 422 || !strings.Contains(p.Detail, "natively") {
		t.Fatalf("files.write on native: %d %q", c, p.Detail)
	}
	for _, r := range []string{"plugins", "sftp"} {
		if c := ap.admin.do("PUT", base+"/"+viewer, map[string]any{"rights": []string{r}}, nil); c != 422 {
			t.Errorf("%s on native: %d", r, c)
		}
	}
	if c := ap.admin.do("PUT", base+"/"+viewer, map[string]any{"rights": []string{"fly"}}, nil); c != 422 {
		t.Errorf("unknown right: %d", c)
	}
	if c := ap.admin.do("PUT", base+"/"+ap.userIDs[store.RoleAdmin], map[string]any{"rights": []string{"console"}}, nil); c != 422 {
		t.Errorf("grant to an admin: %d", c)
	}
	if c := ap.admin.do("PUT", base+"/nobody", map[string]any{"rights": []string{"console"}}, nil); c != 404 {
		t.Errorf("unknown user: %d", c)
	}

	// the "Operator" preset on a viewer, duplicates and order normalised
	var g grantView
	if c := ap.admin.do("PUT", base+"/"+viewer, map[string]any{"rights": []string{"power", "console", "console", "view"}}, &g); c != 200 ||
		!slices.Equal(g.Rights, []string{"view", "console", "power"}) {
		t.Fatalf("grant: %d %+v", c, g)
	}
	var list struct {
		Grants       []grantView         `json:"grants"`
		RoleRights   map[string][]string `json:"role_rights"`
		NativeLocked []string            `json:"native_locked"`
	}
	if c := ap.admin.do("GET", base, nil, &list); c != 200 || len(list.Grants) != 1 || list.Grants[0].Username != "victor" ||
		list.Grants[0].Role != "viewer" || !slices.Equal(list.Grants[0].Effective, []string{"view", "console", "power"}) ||
		!slices.Equal(list.NativeLocked, codeRights) || len(list.RoleRights["operator"]) == 0 {
		t.Fatalf("list: %+v", list)
	}
	if !ap.audited(t, "server.access") {
		t.Error("grant not audited")
	}
	// the viewer can now use power and the console
	if !ap.probe(t, ap.viewer, store.RightPower) || !ap.consoleCanWrite(t, ap.viewer) {
		t.Error("granted viewer cannot use power/console")
	}

	// the users list shows the grant
	var users []struct {
		Username string
		Grants   []userGrant
	}
	ap.admin.do("GET", "/api/v1/users", nil, &users)
	for _, u := range users {
		if u.Username == "victor" && (len(u.Grants) != 1 || u.Grants[0].ServerName != "Survival") {
			t.Errorf("users list grants: %+v", u)
		}
	}

	// on Docker the code rights can be granted; switching back to native makes
	// them stop counting
	if err := ap.st.UpdateServerRuntime(ctx, ap.id, "docker", 0, "", false); err != nil {
		t.Fatal(err)
	}
	if c := ap.admin.do("PUT", base+"/"+viewer, map[string]any{"rights": []string{"files.read", "files.write", "plugins"}}, nil); c != 200 {
		t.Fatalf("files.write on docker: %d", c)
	}
	if !ap.probe(t, ap.viewer, store.RightFilesWrite) {
		t.Error("files.write grant on docker does not work")
	}
	if err := ap.st.UpdateServerRuntime(ctx, ap.id, "native", 0, "", false); err != nil {
		t.Fatal(err)
	}
	var l struct {
		CanWrite     bool `json:"can_write"`
		NativeLocked bool `json:"native_locked"`
	}
	if c := ap.viewer.do("GET", "/api/v1/servers/"+ap.id+"/files", nil, &l); c != 200 || l.CanWrite || !l.NativeLocked {
		t.Errorf("native files list for granted viewer: %d %+v", c, l)
	}
	if c := ap.viewer.do("PUT", "/api/v1/servers/"+ap.id+"/files/content", map[string]string{"path": "x.txt", "content": "x"}, &p); c != 403 || !strings.Contains(p.Detail, "natively") {
		t.Errorf("files.write grant on native: %d %q", c, p.Detail)
	}

	// remove
	if c := ap.admin.do("DELETE", base+"/"+viewer, nil, nil); c != 204 {
		t.Fatalf("remove: %d", c)
	}
	if g, _ := ap.st.GrantFor(ctx, ap.id, viewer); g != nil {
		t.Errorf("grant left after remove: %v", g)
	}
}

// The settings right covers name, hostname, autostart and sleep; memory, the
// runtime and the default server stay admin-only.
func TestAccessSettingsLimits(t *testing.T) {
	ap := newAccessPanel(t)
	base := "/api/v1/servers/" + ap.id
	if c := ap.admin.do("PUT", base+"/access/"+ap.userIDs[store.RoleOperator], map[string]any{"rights": []string{"settings"}}, nil); c != 200 {
		t.Fatal(c)
	}
	op := ap.clients[store.RoleOperator]
	if c := op.do("PATCH", base, map[string]any{"name": "Renamed", "hostname": "mc.example.com", "autostart": true, "sleep": true, "memory_mb": 1024, "default_server": false}, nil); c != 200 {
		t.Errorf("allowed fields: %d", c)
	}
	for _, body := range []map[string]any{{"memory_mb": 2048}, {"runtime": "docker"}, {"cpu_limit": 2.0}, {"default_server": true}} {
		if c := op.do("PATCH", base, body, nil); c != 403 {
			t.Errorf("%v: %d", body, c)
		}
	}
	if c := op.do("DELETE", base, nil, nil); c != 403 {
		t.Errorf("delete with settings right: %d", c)
	}
	if c := op.do("POST", base+"/reinstall", map[string]any{"accept_eula": true}, nil); c != 403 {
		t.Errorf("reinstall with settings right: %d", c)
	}
}

// Grants go with their user and their server.
func TestAccessDeletionCascade(t *testing.T) {
	ap := newAccessPanel(t)
	ctx := context.Background()
	for _, role := range []string{store.RoleOperator, store.RoleViewer} {
		if c := ap.admin.do("PUT", "/api/v1/servers/"+ap.id+"/access/"+ap.userIDs[role], map[string]any{"rights": []string{"settings"}}, nil); c != 200 {
			t.Fatal(c)
		}
	}
	if c := ap.admin.do("DELETE", "/api/v1/users/"+ap.userIDs[store.RoleViewer], nil, nil); c != 204 {
		t.Fatalf("delete user: %d", c)
	}
	if gs, _ := ap.st.Grants(ctx, "", ""); len(gs) != 1 || gs[0].UserID != ap.userIDs[store.RoleOperator] {
		t.Fatalf("after user delete: %+v", gs)
	}
	if c := ap.admin.do("DELETE", "/api/v1/servers/"+ap.id, nil, nil); c != 204 {
		t.Fatalf("delete server: %d", c)
	}
	if gs, _ := ap.st.Grants(ctx, "", ""); len(gs) != 0 {
		t.Fatalf("after server delete: %+v", gs)
	}
}

// A grant given while a console is open closes it, so the client reconnects
// with the new rights; a removed grant does the same.
func TestAccessConsoleRecheck(t *testing.T) {
	ap := newAccessPanel(t)
	ctx := context.Background()
	viewer := ap.userIDs[store.RoleViewer]
	if err := ap.st.SetGrant(ctx, ap.id, viewer, []string{store.RightConsole}); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	u := "ws" + strings.TrimPrefix(ap.viewer.url, "http") + "/api/v1/servers/" + ap.id + "/console"
	ws, _, err := websocket.Dial(cctx, u, &websocket.DialOptions{HTTPClient: ap.viewer.c, HTTPHeader: http.Header{"Origin": {ap.viewer.url}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	var hello map[string]any
	if err := wsjson.Read(cctx, ws, &hello); err != nil || hello["can_write"] != true {
		t.Fatalf("hello: %v %v", hello, err)
	}
	if err := ap.st.SetGrant(ctx, ap.id, viewer, nil); err != nil {
		t.Fatal(err)
	}
	if err := wsjson.Write(cctx, ws, map[string]string{"type": "command", "line": "op mallory"}); err != nil {
		t.Fatal(err)
	}
	for {
		var ev map[string]any
		err := wsjson.Read(cctx, ws, &ev)
		if err == nil {
			continue
		}
		if websocket.CloseStatus(err) != websocket.StatusPolicyViolation {
			t.Fatalf("socket ended with %v, want a policy-violation close", err)
		}
		return
	}
}

// TestRestrictedUser: a restricted operator sees no server until one is
// assigned to them; then the operator role counts there.
func TestRestrictedUser(t *testing.T) {
	ap := newAccessPanel(t)
	op, opID := ap.clients[store.RoleOperator], ap.userIDs[store.RoleOperator]
	base := "/api/v1/servers/" + ap.id

	if c := ap.admin.do("PATCH", "/api/v1/users/"+ap.userIDs[store.RoleAdmin], map[string]any{"restricted": true}, nil); c != 422 {
		t.Fatalf("restricting an admin: %d", c)
	}
	var u struct {
		Role       string `json:"role"`
		Restricted bool   `json:"restricted"`
	}
	if c := ap.admin.do("PATCH", "/api/v1/users/"+opID, map[string]any{"restricted": true}, &u); c != 200 || !u.Restricted || u.Role != store.RoleOperator {
		t.Fatalf("restrict: %d %+v", c, u)
	}

	var list []map[string]any
	if c := op.do("GET", "/api/v1/servers", nil, &list); c != 200 || len(list) != 0 {
		t.Fatalf("list before assignment: %d %d servers", c, len(list))
	}
	for _, p := range []string{base, base + "/files", base + "/backups", base + "/players", base + "/worlds", base + "/logs"} {
		if c := op.do("GET", p, nil, nil); c != 404 {
			t.Fatalf("GET %s before assignment: %d", p, c)
		}
	}
	if c := op.do("POST", base+"/power", map[string]string{"action": "nap"}, nil); c != 404 {
		t.Fatalf("power before assignment: %d", c)
	}
	var ev struct {
		Items []map[string]any `json:"items"`
	}
	if c := op.do("GET", "/api/v1/events", nil, &ev); c != 200 || len(ev.Items) != 0 {
		t.Fatalf("events before assignment: %d %v", c, ev.Items)
	}
	var nodes []map[string]any
	if c := op.do("GET", "/api/v1/nodes", nil, &nodes); c != 200 || len(nodes) != 0 {
		t.Fatalf("nodes before assignment: %d %v", c, nodes)
	}
	// the console is a server route too
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(op.url, "http")+base+"/console",
		&websocket.DialOptions{HTTPClient: op.c, HTTPHeader: http.Header{"Origin": {op.url}}}); err == nil || res == nil || res.StatusCode != 404 {
		t.Fatalf("console before assignment: %v", err)
	}

	// assigned with just "view": the operator role's rights count here
	if c := ap.admin.do("PUT", base+"/access/"+opID, map[string]any{"rights": []string{"view"}}, nil); c != 200 {
		t.Fatalf("assign: %d", c)
	}
	if c := op.do("GET", "/api/v1/servers", nil, &list); c != 200 || len(list) != 1 {
		t.Fatalf("list after assignment: %d %d servers", c, len(list))
	}
	var sv struct {
		Rights []string `json:"rights"`
	}
	if c := op.do("GET", base, nil, &sv); c != 200 || !slices.Contains(sv.Rights, store.RightPower) || slices.Contains(sv.Rights, store.RightSettings) {
		t.Fatalf("server after assignment: %d %v", c, sv.Rights)
	}
	if !ap.probe(t, op, store.RightPower) {
		t.Fatal("power refused after assignment")
	}
	if c := op.do("GET", "/api/v1/nodes", nil, &nodes); c != 200 || len(nodes) != 1 {
		t.Fatalf("nodes after assignment: %d %v", c, nodes)
	}

	// unassigned again: gone
	if c := ap.admin.do("DELETE", base+"/access/"+opID, nil, nil); c != 204 {
		t.Fatalf("unassign: %d", c)
	}
	if c := op.do("GET", base, nil, nil); c != 404 {
		t.Fatalf("server after unassignment: %d", c)
	}
	// lifting the restriction gives the plain role back
	if c := ap.admin.do("PATCH", "/api/v1/users/"+opID, map[string]any{"restricted": false}, nil); c != 200 {
		t.Fatalf("unrestrict: %d", c)
	}
	if c := op.do("GET", base, nil, nil); c != 200 {
		t.Fatalf("server after unrestrict: %d", c)
	}
}
