package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Craterium/Craterium/internal/federation"
	"github.com/Craterium/Craterium/internal/store"
)

// sharedPanels: an owner panel running "Survival" and a recipient panel,
// two real HTTP servers.
type sharedPanels struct {
	owner, recipient *filesPanel
}

func newSharedPanels(t *testing.T) *sharedPanels {
	t.Helper()
	return &sharedPanels{owner: newFilesPanel(t), recipient: newFilesPanel(t)}
}

// share makes a share code on the owner.
func (sp *sharedPanels) share(t *testing.T, label string, rights ...string) (code, id string) {
	t.Helper()
	var out struct {
		Code  string
		Share struct{ ID string }
	}
	if c := sp.owner.admin.do("POST", "/api/v1/servers/"+sp.owner.id+"/shares", map[string]any{"label": label, "rights": rights, "code_hours": 24}, &out); c != 201 {
		t.Fatalf("create share: %d", c)
	}
	if !strings.HasPrefix(out.Code, federation.CodePrefix) {
		t.Fatalf("code %q", out.Code)
	}
	return out.Code, out.Share.ID
}

type remoteOut struct {
	ID, Status, Message, Name string
	Rights                    []string
}

// add pastes a code on the recipient.
func (sp *sharedPanels) add(t *testing.T, code string, allowPrivate bool) (remoteOut, int) {
	t.Helper()
	var out remoteOut
	c := sp.recipient.admin.do("POST", "/api/v1/shared-servers", map[string]any{"code": code, "allow_private": allowPrivate}, &out)
	return out, c
}

type sharedServer struct {
	ID, Name, State string
	Rights          []string
	Shared          *struct {
		OwnerName string `json:"owner_name"`
		Status    string
		Message   string
	}
}

func TestSharedServerEndToEnd(t *testing.T) {
	sp := newSharedPanels(t)
	ctx := context.Background()
	owner, rec := sp.owner, sp.recipient

	// the owner's server runs natively: no code rights in a share
	if c := owner.admin.do("POST", "/api/v1/servers/"+owner.id+"/shares", map[string]any{"label": "x", "rights": []string{"files.write"}}, nil); c != 422 {
		t.Fatalf("files.write on a native server: %d", c)
	}
	if c := owner.admin.do("POST", "/api/v1/servers/"+owner.id+"/shares", map[string]any{"label": "x", "rights": []string{"backups"}}, nil); c != 422 {
		t.Fatalf("backups is not sharable: %d", c)
	}
	// viewers cannot share
	if c := owner.viewer.do("POST", "/api/v1/servers/"+owner.id+"/shares", map[string]any{"label": "x", "rights": []string{"view"}}, nil); c != 403 && c != 404 {
		t.Fatalf("viewer shares: %d", c)
	}

	code, shareID := sp.share(t, "Friends", "console", "power", "files.read", "config")

	// a loopback owner needs the private-network switch
	if _, c := sp.add(t, code, false); c != 422 {
		t.Fatalf("loopback owner without the switch: %d", c)
	}
	// garbage is refused before anything is sent
	if _, c := sp.add(t, "crt-share:nonsense", true); c != 422 {
		t.Fatalf("bad code: %d", c)
	}
	added, c := sp.add(t, code, true)
	if c != 201 || added.Status != store.RemoteOK || added.Name != "Survival" {
		t.Fatalf("add: %d %+v", c, added)
	}
	lid := added.ID
	if want := []string{"view", "console", "power", "files.read", "config"}; !slices.Equal(added.Rights, want) {
		t.Fatalf("ceiling %v, want %v", added.Rights, want)
	}
	// replay: the code works once
	if _, c := sp.add(t, code, true); c != 422 {
		t.Fatalf("replayed code: %d", c)
	}

	// the owner sees who claimed it
	var shares struct {
		Shares []struct {
			ID, Status string
			RemoteName string `json:"remote_name"`
		}
	}
	owner.admin.do("GET", "/api/v1/servers/"+owner.id+"/shares", nil, &shares)
	if len(shares.Shares) != 1 || shares.Shares[0].Status != "active" || shares.Shares[0].RemoteName != "Test" {
		t.Fatalf("owner's shares: %+v", shares)
	}

	// the recipient's admin sees and uses it
	var list []sharedServer
	rec.admin.do("GET", "/api/v1/servers", nil, &list)
	var found *sharedServer
	for i := range list {
		if list[i].ID == lid {
			found = &list[i]
		}
	}
	if found == nil || found.Shared == nil || found.Name != "Survival" {
		t.Fatalf("server list: %+v", list)
	}
	var one sharedServer
	if c := rec.admin.do("GET", "/api/v1/servers/"+lid, nil, &one); c != 200 || one.ID != lid || one.Shared == nil || one.Shared.Status != "ok" {
		t.Fatalf("get shared server: %d %+v", c, one)
	}
	if !slices.Equal(one.Rights, []string{"view", "console", "power", "files.read", "config"}) {
		t.Fatalf("admin rights on the shared server: %v", one.Rights)
	}
	var files struct{ Entries []struct{ Name string } }
	if c := rec.admin.do("GET", "/api/v1/servers/"+lid+"/files?path=", nil, &files); c != 200 || len(files.Entries) == 0 {
		t.Fatalf("list files through the share: %d %+v", c, files)
	}
	// the ceiling holds on the owner: no files.write
	if c := rec.admin.do("PUT", "/api/v1/servers/"+lid+"/files/content", map[string]any{"path": "x.txt", "content": "hi"}, nil); c != 403 {
		t.Fatalf("write without files.write: %d", c)
	}
	// and routes outside the federation surface stay away
	for _, p := range []string{"/backups", "/schedules", "/sftp", "/database", "/worlds", "/shares"} {
		if c := rec.admin.do("GET", "/api/v1/servers/"+lid+p, nil, nil); c != 403 {
			t.Fatalf("GET %s on a shared server: %d", p, c)
		}
	}
	if c := rec.admin.do("DELETE", "/api/v1/servers/"+lid, nil, nil); c != 403 {
		t.Fatalf("delete a shared server's owner copy: %d", c)
	}
	// a write that is in the ceiling is audited on the owner with the share and the remote user
	if c := rec.admin.do("PUT", "/api/v1/servers/"+lid+"/coc", map[string]any{"enabled": false, "languages": map[string]any{}}, nil); c != 200 {
		t.Fatalf("code of conduct through the share: %d", c)
	}
	entries, _ := owner.st.RecentAudit(ctx, []string{"coc.update", "share.claimed"}, 10)
	var sawCoC, sawClaim bool
	for _, e := range entries {
		if e.Action == "coc.update" && e.UserID == "" && strings.Contains(e.UserName, "share Friends") && strings.Contains(e.UserName, "Alice") {
			sawCoC = true
		}
		if e.Action == "share.claimed" {
			sawClaim = true
		}
	}
	if !sawCoC || !sawClaim {
		t.Fatalf("owner audit: %+v", entries)
	}

	// the credential itself: one server, the federation surface, a version
	remotes, _ := rec.st.RemoteServers(ctx)
	cred := remotes[0].Credential
	ver := http.Header{federation.HeaderVersion: {"1"}}
	for _, p := range []string{"/api/v1/servers", "/api/v1/users", "/api/v1/settings", "/api/v1/auth/me", "/api/v1/nodes", "/api/v1/servers/" + owner.id + "/access",
		"/api/v1/servers/" + owner.id + "/backups", "/api/v1/servers/other/files"} {
		res := bearerRaw(t, owner.admin.url, cred, "GET", p, nil, ver)
		res.Body.Close()
		if res.StatusCode != 403 {
			t.Fatalf("credential on %s: %d", p, res.StatusCode)
		}
	}
	res := bearerRaw(t, owner.admin.url, cred, "GET", "/api/v1/servers/"+owner.id+"/files", nil, ver)
	res.Body.Close()
	if res.StatusCode != 200 {
		t.Fatalf("credential on its server: %d", res.StatusCode)
	}
	res = bearerRaw(t, owner.admin.url, cred, "GET", "/api/v1/servers/"+owner.id+"/files", nil, http.Header{federation.HeaderVersion: {"99"}})
	res.Body.Close()
	if res.StatusCode != 400 || res.Header.Get(federation.HeaderSupported) != "1-1" {
		t.Fatalf("unknown federation version: %d %q", res.StatusCode, res.Header.Get(federation.HeaderSupported))
	}
	// the forwarded rights only narrow
	res = bearerRaw(t, owner.admin.url, cred, "GET", "/api/v1/servers/"+owner.id+"/files", nil, http.Header{federation.HeaderVersion: {"1"}, federation.HeaderRights: {"view"}})
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatalf("forwarded rights without files.read: %d", res.StatusCode)
	}
	res = bearerRaw(t, owner.admin.url, cred, "PUT", "/api/v1/servers/"+owner.id+"/files/content", map[string]any{"path": "x.txt", "content": "hi"},
		http.Header{federation.HeaderVersion: {"1"}, federation.HeaderRights: {"view,files.read,files.write"}})
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatalf("forwarded rights above the ceiling: %d", res.StatusCode)
	}

	// local users on the recipient: nothing until an admin grants it, never more than the owner shares
	if c := rec.viewer.do("GET", "/api/v1/servers/"+lid, nil, nil); c != 404 {
		t.Fatalf("viewer without a grant: %d", c)
	}
	list = nil
	rec.viewer.do("GET", "/api/v1/servers", nil, &list)
	for _, s := range list {
		if s.ID == lid {
			t.Fatal("viewer sees the shared server without a grant")
		}
	}
	victor := rec.viewerID(t)
	if c := rec.admin.do("PUT", "/api/v1/servers/"+lid+"/access/"+victor, map[string]any{"rights": []string{"files.write"}}, nil); c != 422 {
		t.Fatalf("grant above the owner's ceiling: %d", c)
	}
	if c := rec.viewer.do("PUT", "/api/v1/servers/"+lid+"/access/"+victor, map[string]any{"rights": []string{"view"}}, nil); c != 403 {
		t.Fatalf("viewer grants themselves: %d", c)
	}
	if c := rec.admin.do("PUT", "/api/v1/servers/"+lid+"/access/"+victor, map[string]any{"rights": []string{"view"}}, nil); c != 200 {
		t.Fatalf("grant view: %d", c)
	}
	var acc struct {
		Grants []struct{ Rights []string }
		Locked []string `json:"native_locked"`
	}
	rec.admin.do("GET", "/api/v1/servers/"+lid+"/access", nil, &acc)
	if len(acc.Grants) != 1 || !slices.Contains(acc.Locked, "files.write") || slices.Contains(acc.Locked, "console") {
		t.Fatalf("access list: %+v", acc)
	}
	if c := rec.viewer.do("GET", "/api/v1/servers/"+lid, nil, &one); c != 200 || !slices.Equal(one.Rights, []string{"view"}) {
		t.Fatalf("viewer with view: %d %v", c, one.Rights)
	}
	for _, try := range []struct{ method, path string }{{"GET", "/files"}, {"POST", "/power"}, {"POST", "/command"}} {
		var body any
		if try.method == "POST" {
			body = map[string]string{"action": "start", "command": "op victor"}
		}
		if c := rec.viewer.do(try.method, "/api/v1/servers/"+lid+try.path, body, nil); c != 403 {
			t.Fatalf("viewer %s %s on the shared server: %d", try.method, try.path, c)
		}
	}
	// the viewer's console is read-only
	if consoleWritable(t, rec.viewer, lid) {
		t.Fatal("viewer can write to the shared console")
	}
	// API tokens of the recipient do not reach shared servers
	tok := newToken(t, rec.admin, "ci", "full")
	if c := bearer(t, rec.admin.url, tok, "GET", "/api/v1/servers/"+lid, nil, nil); c != 403 {
		t.Fatalf("token on a shared server: %d", c)
	}

	// pause: requests are refused with a clear state, resume brings it back
	if c := owner.admin.do("PATCH", "/api/v1/servers/"+owner.id+"/shares/"+shareID, map[string]any{"paused": true}, nil); c != 200 {
		t.Fatalf("pause: %d", c)
	}
	if c := rec.admin.do("GET", "/api/v1/servers/"+lid+"/files", nil, nil); c != 403 {
		t.Fatalf("files while paused: %d", c)
	}
	rec.admin.do("GET", "/api/v1/servers/"+lid, nil, &one)
	if one.Shared.Status != store.RemotePaused || one.State != "unknown" {
		t.Fatalf("paused view: %+v", one.Shared)
	}
	owner.admin.do("PATCH", "/api/v1/servers/"+owner.id+"/shares/"+shareID, map[string]any{"paused": false}, nil)
	rec.srv.pollRemote(ctx, lid)
	if c := rec.admin.do("GET", "/api/v1/servers/"+lid+"/files", nil, nil); c != 200 {
		t.Fatalf("files after resume: %d", c)
	}

	// an open console closes as soon as the owner revokes the share
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(cctx, "ws"+strings.TrimPrefix(rec.admin.url, "http")+"/api/v1/servers/"+lid+"/console",
		&websocket.DialOptions{HTTPClient: rec.admin.c, HTTPHeader: http.Header{"Origin": {rec.admin.url}}})
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	var hello map[string]any
	if err := wsjson.Read(cctx, ws, &hello); err != nil || hello["type"] != "history" || hello["can_write"] != true {
		t.Fatalf("console through the share: %v %v", hello, err)
	}
	if c := owner.admin.do("DELETE", "/api/v1/servers/"+owner.id+"/shares/"+shareID, nil, nil); c != 204 {
		t.Fatalf("revoke: %d", c)
	}
	start := time.Now()
	for {
		var m map[string]any
		if err := wsjson.Read(cctx, ws, &m); err != nil {
			break
		}
	}
	if time.Since(start) > 5*time.Second {
		t.Fatalf("console stayed open %v after the revoke", time.Since(start))
	}
	if c := rec.admin.do("GET", "/api/v1/servers/"+lid+"/files", nil, nil); c != 410 {
		t.Fatalf("files after revoke: %d", c)
	}
	rec.admin.do("GET", "/api/v1/servers/"+lid, nil, &one)
	if one.Shared.Status != store.RemoteRevoked || !strings.Contains(one.Shared.Message, "stopped sharing") {
		t.Fatalf("revoked view: %+v", one.Shared)
	}
	// the list still loads, and the admin removes it
	if c := rec.admin.do("GET", "/api/v1/servers", nil, nil); c != 200 {
		t.Fatalf("list after revoke: %d", c)
	}
	if c := rec.admin.do("DELETE", "/api/v1/shared-servers/"+lid, nil, nil); c != 204 {
		t.Fatalf("remove: %d", c)
	}
	if c := rec.admin.do("GET", "/api/v1/servers/"+lid, nil, nil); c != 404 {
		t.Fatalf("removed server: %d", c)
	}
}

func TestShareCodeExpiryAndLeave(t *testing.T) {
	sp := newSharedPanels(t)
	ctx := context.Background()
	owner := sp.owner

	// an expired code is refused, and stays unclaimed
	secret := federation.NewSecret()
	past := time.Now().Add(-time.Minute)
	sh := &store.Share{ID: store.NewID(), ServerID: owner.id, Label: "Old", Rights: []string{"view"}, CodeHash: federation.Hash(secret), CodeExpiresAt: &past}
	if err := owner.st.CreateShare(ctx, sh); err != nil {
		t.Fatal(err)
	}
	old := federation.Code{URL: owner.admin.url, ShareID: sh.ID, Secret: secret}.String()
	if _, c := sp.add(t, old, true); c != 422 {
		t.Fatalf("expired code: %d", c)
	}
	if got, _ := owner.st.Share(ctx, sh.ID); got.Claimed() {
		t.Fatal("expired code was claimed")
	}

	// the recipient removing a server ends the share on the owner too
	code, id := sp.share(t, "Leaving")
	added, c := sp.add(t, code, true)
	if c != 201 {
		t.Fatalf("add: %d", c)
	}
	if c := sp.recipient.admin.do("DELETE", "/api/v1/shared-servers/"+added.ID, nil, nil); c != 204 {
		t.Fatalf("remove: %d", c)
	}
	if _, err := owner.st.Share(ctx, id); err != store.ErrNotFound {
		t.Fatalf("share after the recipient left: %v", err)
	}
}

func TestShareClaimRateLimit(t *testing.T) {
	sp := newSharedPanels(t)
	owner := sp.owner
	_, id := sp.share(t, "Target")
	var last int
	for i := 0; i < 8; i++ {
		last = bearer(t, owner.admin.url, "", "POST", "/api/v1/federation/claim", map[string]any{
			"share_id": id, "secret": federation.NewSecret(), "name": "x", "url": "https://x.example", "federation": 1,
		}, nil)
		if i < 5 && last != 404 {
			t.Fatalf("guess %d: %d", i, last)
		}
	}
	if last != 429 {
		t.Fatalf("brute force not limited: %d", last)
	}
	// the share was not claimed by any guess
	if sh, _ := owner.st.Share(context.Background(), id); sh.Claimed() {
		t.Fatal("claimed by a guess")
	}
}

func TestSharedServerVersionSkew(t *testing.T) {
	rec := newFilesPanel(t)
	// a panel that only speaks a future federation version
	future := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/federation/info" {
			writeJSON(w, 200, map[string]any{"federation": 7, "min_federation": 5, "name": "Future", "version": "9.0.0"})
			return
		}
		t.Errorf("claimed although the versions do not match: %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	defer future.Close()
	code := federation.Code{URL: future.URL, ShareID: store.NewID(), Secret: federation.NewSecret()}.String()
	var out struct{ Detail string }
	if c := rec.admin.do("POST", "/api/v1/shared-servers", map[string]any{"code": code, "allow_private": true}, &out); c != 409 || !strings.Contains(out.Detail, "newer") {
		t.Fatalf("future owner: %d %q", c, out.Detail)
	}
	// an owner that is not reachable at all
	future.Close()
	if c := rec.admin.do("POST", "/api/v1/shared-servers", map[string]any{"code": code, "allow_private": true}, &out); c != 502 {
		t.Fatalf("unreachable owner: %d %q", c, out.Detail)
	}
}

func TestSharedServerUnreachableBackoff(t *testing.T) {
	sp := newSharedPanels(t)
	code, _ := sp.share(t, "Flaky", "files.read")
	added, c := sp.add(t, code, true)
	if c != 201 {
		t.Fatalf("add: %d", c)
	}
	// point the shared server at a closed port: polls back off, requests fail fast
	dead := httptest.NewServer(http.NotFoundHandler())
	deadURL := dead.URL
	dead.Close()
	rec := sp.recipient
	rec.srv.remotes.mu.Lock()
	rec.srv.remotes.m[added.ID].rs.OwnerURL = deadURL
	rec.srv.remotes.mu.Unlock()
	ctx := context.Background()
	rec.srv.pollRemote(ctx, added.ID)
	e1, _ := rec.srv.remote(ctx, added.ID)
	rec.srv.pollRemote(ctx, added.ID)
	e2, _ := rec.srv.remote(ctx, added.ID)
	if e1.rs.Status != store.RemoteUnreachable || e2.failures != 2 || !e2.nextPoll.After(e1.nextPoll) || time.Until(e2.nextPoll) < 55*time.Second {
		t.Fatalf("backoff: %s %d %v %v", e2.rs.Status, e2.failures, time.Until(e1.nextPoll), time.Until(e2.nextPoll))
	}
	var one sharedServer
	if c := rec.admin.do("GET", "/api/v1/servers/"+added.ID, nil, &one); c != 200 || one.Shared.Status != store.RemoteUnreachable || one.State != "unknown" {
		t.Fatalf("unreachable view: %d %+v", c, one.Shared)
	}
	if c := rec.admin.do("GET", "/api/v1/servers/"+added.ID+"/files", nil, nil); c != 502 {
		t.Fatalf("files while unreachable: %d", c)
	}
}

// consoleWritable opens a server's console and reports whether commands are allowed.
func consoleWritable(t *testing.T, c *testPanel, id string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(c.url, "http")+"/api/v1/servers/"+id+"/console",
		&websocket.DialOptions{HTTPClient: c.c, HTTPHeader: http.Header{"Origin": {c.url}}})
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
