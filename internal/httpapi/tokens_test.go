package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
)

// newToken creates an API token for the signed-in client c and returns it.
func newToken(t *testing.T, c *testPanel, name, scope string, servers ...string) string {
	t.Helper()
	var out struct {
		Secret string
		Token  struct {
			ID, Prefix string
		}
	}
	if servers == nil {
		servers = []string{}
	}
	if code := c.do("POST", "/api/v1/account/tokens", map[string]any{"name": name, "scope": scope, "expires_days": 30, "servers": servers}, &out); code != 201 {
		t.Fatalf("create token %s: %d", name, code)
	}
	if !strings.HasPrefix(out.Secret, out.Token.Prefix) {
		t.Fatalf("secret %q does not start with prefix %q", out.Secret, out.Token.Prefix)
	}
	return out.Secret
}

// bearer calls the API with a token: no cookies, no Origin, like a script.
func bearer(t *testing.T, base, token, method, path string, body, out any) int {
	t.Helper()
	res := bearerRaw(t, base, token, method, path, body, nil)
	defer res.Body.Close()
	if out != nil {
		json.NewDecoder(res.Body).Decode(out)
	}
	return res.StatusCode
}

func bearerRaw(t *testing.T, base, token, method, path string, body any, header http.Header) *http.Response {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, base+path, rd)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestAPITokenLifecycle(t *testing.T) {
	ap := newAccessPanel(t)
	admin := ap.clients[store.RoleAdmin]
	ctx := context.Background()

	// bad input
	for _, in := range []map[string]any{
		{"name": "", "scope": "read", "expires_days": 0},
		{"name": "x", "scope": "admin", "expires_days": 0},
		{"name": "x", "scope": "read", "expires_days": 7},
		{"name": "x", "scope": "read", "expires_days": 0, "servers": []string{"no-such"}},
	} {
		if c := admin.do("POST", "/api/v1/account/tokens", in, nil); c != 422 {
			t.Errorf("create %v: %d, want 422", in, c)
		}
	}

	secret := newToken(t, admin, "CI", store.ScopeFull)
	var me struct{ User struct{ Username string } }
	if c := bearer(t, admin.url, secret, "GET", "/api/v1/auth/me", nil, &me); c != 200 || me.User.Username != "alice" {
		t.Fatalf("me with token: %d %+v", c, me)
	}

	// listed without the secret or its hash, with the last use
	var list []map[string]any
	if c := admin.do("GET", "/api/v1/account/tokens", nil, &list); c != 200 || len(list) != 1 {
		t.Fatalf("list: %d %v", c, list)
	}
	raw, _ := json.Marshal(list)
	if strings.Contains(string(raw), secret) || strings.Contains(string(raw), "hash") {
		t.Fatalf("list leaks the token: %s", raw)
	}
	if list[0]["last_used_at"] == nil || list[0]["expires_at"] == nil || list[0]["prefix"] != secret[:10] {
		t.Fatalf("list entry: %v", list[0])
	}
	id := list[0]["id"].(string)

	// only the hash is stored
	tok, err := ap.st.APITokenByHash(ctx, auth.HashToken(secret))
	if err != nil || tok.ID != id {
		t.Fatalf("by hash: %v %v", tok, err)
	}

	// an action with the token is marked in the audit log
	if c := bearer(t, admin.url, secret, "PATCH", "/api/v1/servers/"+ap.id, map[string]any{"name": "Renamed"}, nil); c != 200 {
		t.Fatalf("rename with token: %d", c)
	}
	entries, _ := ap.st.AuditFor(ctx, ap.id, 5)
	if len(entries) == 0 || entries[0].Action != "server.updated" || entries[0].Via != "token CI" {
		t.Fatalf("audit: %+v", entries)
	}
	ev, _ := ap.st.QueryAudit(ctx, store.AuditQuery{Actions: []string{"server.updated"}, Limit: 1})
	if len(ev) != 1 || ev[0].UserName != "Alice (token CI)" {
		t.Fatalf("audit actor: %+v", ev)
	}
	created, _ := ap.st.QueryAudit(ctx, store.AuditQuery{Actions: []string{"token.created"}, Limit: 1})
	if len(created) != 1 || created[0].Target != id {
		t.Fatalf("token.created: %+v", created)
	}

	// wrong and garbage tokens
	for _, bad := range []string{"crt_" + strings.Repeat("A", 43), "nonsense", ""} {
		res := bearerRaw(t, admin.url, "", "GET", "/api/v1/auth/me", nil, http.Header{"Authorization": {"Bearer " + bad}})
		res.Body.Close()
		if res.StatusCode != 401 || res.Header.Get("WWW-Authenticate") == "" {
			t.Fatalf("bad token %q: %d", bad, res.StatusCode)
		}
	}

	// someone else cannot revoke it; the owner can
	viewer := ap.clients[store.RoleViewer]
	if c := viewer.do("DELETE", "/api/v1/account/tokens/"+id, nil, nil); c != 404 {
		t.Fatalf("revoke someone else's: %d", c)
	}
	if c := admin.do("DELETE", "/api/v1/account/tokens/"+id, nil, nil); c != 204 {
		t.Fatalf("revoke: %d", c)
	}
	if c := bearer(t, admin.url, secret, "GET", "/api/v1/auth/me", nil, nil); c != 401 {
		t.Fatalf("revoked token: %d", c)
	}
	revoked, _ := ap.st.QueryAudit(ctx, store.AuditQuery{Actions: []string{"token.revoked"}, Limit: 1})
	if len(revoked) != 1 || revoked[0].Target != id {
		t.Fatalf("token.revoked: %+v", revoked)
	}

	// expiry
	expSecret, prefix, hash := auth.NewAPIToken()
	past := time.Now().Add(-time.Minute)
	if err := ap.st.CreateAPIToken(ctx, &store.APIToken{UserID: ap.userIDs[store.RoleAdmin], Name: "old", Prefix: prefix, TokenHash: hash,
		Scope: store.ScopeFull, ExpiresAt: &past}); err != nil {
		t.Fatal(err)
	}
	var p struct{ Detail string }
	if c := bearer(t, admin.url, expSecret, "GET", "/api/v1/auth/me", nil, &p); c != 401 || !strings.Contains(p.Detail, "expired") {
		t.Fatalf("expired token: %d %s", c, p.Detail)
	}

	// admins see and revoke everyone's tokens; others do not
	vSecret := newToken(t, viewer, "viewer's", store.ScopeRead)
	if c := viewer.do("GET", "/api/v1/tokens", nil, nil); c != 403 {
		t.Fatalf("viewer lists all tokens: %d", c)
	}
	var all []struct{ ID, Username, Name string }
	if c := admin.do("GET", "/api/v1/tokens", nil, &all); c != 200 || len(all) != 2 {
		t.Fatalf("all tokens: %d %+v", c, all)
	}
	for _, x := range all {
		if x.Username == "victor" {
			if c := admin.do("DELETE", "/api/v1/tokens/"+x.ID, nil, nil); c != 204 {
				t.Fatalf("admin revokes: %d", c)
			}
		}
	}
	if c := bearer(t, admin.url, vSecret, "GET", "/api/v1/auth/me", nil, nil); c != 401 {
		t.Fatalf("token revoked by admin: %d", c)
	}

	// deleting the user ends their tokens
	oSecret := newToken(t, ap.clients[store.RoleOperator], "op", store.ScopeFull)
	if c := admin.do("DELETE", "/api/v1/users/"+ap.userIDs[store.RoleOperator], nil, nil); c != 204 {
		t.Fatalf("delete user: %d", c)
	}
	if c := bearer(t, admin.url, oSecret, "GET", "/api/v1/servers", nil, nil); c != 401 {
		t.Fatalf("token of a deleted user: %d", c)
	}
}

func TestAPITokenRights(t *testing.T) {
	ap := newAccessPanel(t)
	ctx := context.Background()
	admin, op, viewer := ap.clients[store.RoleAdmin], ap.clients[store.RoleOperator], ap.clients[store.RoleViewer]
	power := "/api/v1/servers/" + ap.id + "/power"
	nap := map[string]string{"action": "nap"} // past the rights check: 422

	// a viewer's full token cannot do more than the viewer
	vFull := newToken(t, viewer, "v", store.ScopeFull)
	if c := bearer(t, viewer.url, vFull, "POST", power, nap, nil); c != 403 {
		t.Fatalf("viewer token power: %d", c)
	}
	// an operator's full token has the operator's rights
	oFull := newToken(t, op, "o", store.ScopeFull)
	if c := bearer(t, op.url, oFull, "POST", power, nap, nil); c != 422 {
		t.Fatalf("operator token power: %d", c)
	}
	// a read-only token only reads
	oRead := newToken(t, op, "o-read", store.ScopeRead)
	if c := bearer(t, op.url, oRead, "POST", power, nap, nil); c != 403 {
		t.Fatalf("read token power: %d", c)
	}
	var sv struct{ Rights []string }
	if c := bearer(t, op.url, oRead, "GET", "/api/v1/servers/"+ap.id, nil, &sv); c != 200 || !slices.Equal(sv.Rights, []string{store.RightView, store.RightFilesRead}) {
		t.Fatalf("read token rights: %d %v", c, sv.Rights)
	}
	// GET routes that need more than reading are refused to it too
	if c := bearer(t, op.url, oRead, "GET", "/api/v1/servers/"+ap.id+"/backups/no-such/download", nil, nil); c != 403 {
		t.Fatalf("read token backup download: %d", c)
	}
	// and so are sockets, which need a session
	if c := bearer(t, op.url, oFull, "GET", "/api/v1/servers/"+ap.id+"/console", nil, nil); c != 401 {
		t.Fatalf("console socket with a token: %d", c)
	}

	// rights are checked live: an operator turned viewer loses power at once
	if c := admin.do("PATCH", "/api/v1/users/"+ap.userIDs[store.RoleOperator], map[string]string{"role": "viewer"}, nil); c != 200 {
		t.Fatalf("demote: %d", c)
	}
	if c := bearer(t, op.url, oFull, "POST", power, nap, nil); c != 403 {
		t.Fatalf("demoted operator's token power: %d", c)
	}

	// a token limited to some servers sees and reaches only those
	other := &store.Server{NodeID: "", Name: "Creative", Runtime: "native", Software: "paper", Kind: "server",
		MCVersion: "1.21.10", Build: "1", MemoryMB: 1024, Port: 30002, InstallState: store.InstallInstalled}
	cur, _ := ap.st.Server(ctx, ap.id)
	other.NodeID = cur.NodeID
	if err := ap.st.CreateServer(ctx, other, ""); err != nil {
		t.Fatal(err)
	}
	aOne := newToken(t, admin, "one", store.ScopeFull, ap.id)
	var list []struct{ ID string }
	if c := bearer(t, admin.url, aOne, "GET", "/api/v1/servers", nil, &list); c != 200 || len(list) != 1 || list[0].ID != ap.id {
		t.Fatalf("limited list: %d %+v", c, list)
	}
	if c := bearer(t, admin.url, aOne, "GET", "/api/v1/servers/"+other.ID, nil, nil); c != 403 {
		t.Fatalf("limited token, other server: %d", c)
	}
	if c := bearer(t, admin.url, aOne, "POST", "/api/v1/servers/"+other.ID+"/power", nap, nil); c != 403 {
		t.Fatalf("limited token, other server power: %d", c)
	}
	if c := bearer(t, admin.url, aOne, "POST", power, nap, nil); c != 422 {
		t.Fatalf("limited token, own server power: %d", c)
	}
	if c := bearer(t, admin.url, aOne, "GET", "/api/v1/nodes", nil, nil); c != 403 {
		t.Fatalf("limited token, nodes: %d", c)
	}
}

func TestAPITokenBlockedEndpoints(t *testing.T) {
	ap := newAccessPanel(t)
	admin := ap.clients[store.RoleAdmin]
	tok := newToken(t, admin, "admin full", store.ScopeFull)
	base := "/api/v1/servers/" + ap.id
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/v1/account/tokens", map[string]any{"name": "x", "scope": "full", "expires_days": 0}},
		{"GET", "/api/v1/account/tokens", nil},
		{"POST", "/api/v1/account/password", map[string]string{"current": "a very good password", "new": "an even better password"}},
		{"POST", "/api/v1/account/passkeys/begin", map[string]string{}},
		{"POST", "/api/v1/account/totp/begin", map[string]string{}},
		{"GET", "/api/v1/tokens", nil},
		{"GET", "/api/v1/users", nil},
		{"POST", "/api/v1/users", map[string]string{"username": "eve", "role": "admin", "password": "a long enough password"}},
		{"GET", "/api/v1/settings", nil},
		{"POST", "/api/v1/update/check", map[string]string{}},
		{"POST", "/api/v1/update/apply", map[string]string{}},
		{"POST", "/api/v1/auth/logout", map[string]string{}},
		{"POST", "/api/v1/nodes", map[string]string{"name": "n"}},
		{"PUT", base + "/access/" + ap.userIDs[store.RoleViewer], map[string]any{"rights": []string{"power"}}},
		{"POST", base + "/sftp/password", map[string]string{}},
		{"POST", base + "/database/phpmyadmin", map[string]string{}},
		{"GET", "/api/v1/notifications/channels", nil},
		{"GET", "/api/v1/servers/../users", nil},
	} {
		if code := bearer(t, admin.url, tok, c.method, c.path, c.body, nil); code != 403 {
			t.Errorf("%s %s with a token: %d, want 403", c.method, c.path, code)
		}
	}
	// the same admin token still manages servers
	if code := bearer(t, admin.url, tok, "GET", base+"/backups", nil, nil); code != 200 {
		t.Fatalf("backups with admin token: %d", code)
	}
	// the password did not change
	if c := newClientLike(admin).do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": "a very good password"}, nil); c != 200 {
		t.Fatalf("login after blocked password change: %d", c)
	}
}

func TestAPITokenCSRF(t *testing.T) {
	ap := newAccessPanel(t)
	admin := ap.clients[store.RoleAdmin]
	tok := newToken(t, admin, "csrf", store.ScopeFull)
	power := "/api/v1/servers/" + ap.id + "/power"
	evil := http.Header{"Origin": {"https://evil.example"}, "Sec-Fetch-Site": {"cross-site"}}

	// a bearer request is not a CSRF risk: the origin checks do not apply
	res := bearerRaw(t, admin.url, tok, "POST", power, map[string]string{"action": "nap"}, evil)
	res.Body.Close()
	if res.StatusCode != 422 {
		t.Fatalf("bearer from another origin: %d, want 422", res.StatusCode)
	}

	// a cookie session from another origin is still blocked
	req, _ := http.NewRequest("POST", admin.url+power, strings.NewReader(`{"action":"nap"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "https://evil.example")
	res, err := admin.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != 403 {
		t.Fatalf("cookie from another origin: %d, want 403", res.StatusCode)
	}

	// an Authorization header never falls back to the cookie: a wrong token
	// or another scheme with a valid session cookie is 401
	for _, h := range []string{"Bearer crt_" + strings.Repeat("x", 43), "Basic YWxpY2U6cGFzcw=="} {
		req, _ := http.NewRequest("POST", admin.url+power, strings.NewReader(`{"action":"nap"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", admin.url)
		req.Header.Set("Authorization", h)
		res, err := admin.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 401 {
			t.Fatalf("cookie plus %q: %d, want 401", h, res.StatusCode)
		}
	}
}

func TestAPITokenFailuresRateLimited(t *testing.T) {
	ap := newAccessPanel(t)
	admin := ap.clients[store.RoleAdmin]
	good := newToken(t, admin, "good", store.ScopeRead)
	bad := "crt_" + strings.Repeat("b", 43)
	limited := false
	for range 30 {
		if c := bearer(t, admin.url, bad, "GET", "/api/v1/servers", nil, nil); c == 429 {
			limited = true
			break
		}
	}
	if !limited {
		t.Fatal("no 429 after 30 wrong tokens")
	}
	// the address is blocked for a while, good token or not
	if c := bearer(t, admin.url, good, "GET", "/api/v1/servers", nil, nil); c != 429 {
		t.Fatalf("good token while blocked: %d", c)
	}
}
