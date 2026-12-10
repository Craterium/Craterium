package httpapi

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"

	"github.com/Craterium/Craterium/internal/sso"
	"github.com/Craterium/Craterium/internal/sso/ssotest"
	"github.com/Craterium/Craterium/internal/store"
)

type ssoPanel struct {
	*testPanel
	idp *ssotest.Provider
	dir *ssotest.Directory
}

// newSSOPanel: a panel with admin alice (password), a fake OIDC provider and
// a fake LDAP directory, both configured but OIDC only turned on.
func newSSOPanel(t *testing.T) *ssoPanel {
	t.Helper()
	p := newPanel(t)
	if c := p.do("POST", "/api/v1/setup", map[string]string{
		"code": p.code, "instance_name": "Test", "public_url": p.url,
		"username": "alice", "display_name": "Alice", "password": "a very good password",
	}, nil); c != 200 {
		t.Fatalf("setup: %d", c)
	}
	idp := ssotest.New("craterium", "client-secret")
	t.Cleanup(idp.Close)
	dir := ssotest.NewDirectory()
	dir.Sample()
	p.srv.sso.ldap.Dial = dir.Dial
	sp := &ssoPanel{testPanel: p, idp: idp, dir: dir}
	sp.configure(t, func(s *sso.Settings) {})
	return sp
}

func (sp *ssoPanel) configure(t *testing.T, mod func(s *sso.Settings)) {
	t.Helper()
	s := sso.Settings{
		OIDC: sso.OIDCConfig{Enabled: true, Issuer: sp.idp.URL, ClientID: "craterium", ClientSecret: "client-secret", Label: "Authentik"},
		LDAP: ssotest.SampleConfig(),
	}
	s.LDAP.Enabled = false
	mod(&s)
	var out map[string]any
	if c := sp.do("PUT", "/api/v1/settings/sso", s, &out); c != 200 {
		t.Fatalf("save sso settings: %d %v", c, out)
	}
}

func noFollow(c *http.Client) *http.Client {
	cc := *c
	cc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cc
}

// oidcLogin runs the browser's part of a sign-in and returns where the panel
// sends it at the end.
func (sp *ssoPanel) oidcLogin(t *testing.T, client *testPanel, path string) string {
	t.Helper()
	var start struct{ URL string }
	if c := client.do("POST", path, map[string]string{}, &start); c != 200 {
		t.Fatalf("start: %d", c)
	}
	res, err := noFollow(client.c).Get(start.URL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	callback := res.Header.Get("Location")
	if !strings.HasPrefix(callback, sp.url+oidcCallbackPath) {
		t.Fatalf("provider sent the browser to %q", callback)
	}
	return follow(t, client, callback)
}

func follow(t *testing.T, client *testPanel, u string) string {
	t.Helper()
	res, err := noFollow(client.c).Get(u)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusSeeOther {
		t.Fatalf("callback: %d", res.StatusCode)
	}
	return res.Header.Get("Location")
}

func (sp *ssoPanel) user(t *testing.T, name string) *store.User {
	t.Helper()
	u, err := sp.srv.store.UserByUsername(context.Background(), name)
	if err != nil {
		t.Fatalf("user %s: %v", name, err)
	}
	return u
}

func (sp *ssoPanel) lastLogin(t *testing.T, userID string) string {
	t.Helper()
	entries, err := sp.srv.store.AuditByUser(context.Background(), userID, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Action == "login" {
			return e.Target
		}
	}
	return ""
}

func TestOIDCInviteAndLogin(t *testing.T) {
	sp := newSSOPanel(t)
	// an invited user without a password
	if c := sp.do("POST", "/api/v1/users", map[string]any{"username": "carol", "role": "operator", "sso_invite": "Carol@Example.org"}, nil); c != 201 {
		t.Fatalf("invite: %d", c)
	}
	carol := newClientLike(sp.testPanel)
	if c := carol.do("POST", "/api/v1/auth/login", map[string]string{"username": "carol", "password": ""}, nil); c != 401 {
		t.Fatalf("password login of an SSO-only user: %d", c)
	}
	// an unverified email does not claim the invitation
	sp.idp.User = ssotest.User{Subject: "sub-carol", Username: "carol", Email: "carol@example.org"}
	if loc := sp.oidcLogin(t, carol, "/api/v1/auth/oidc/start"); loc != "/login?sso_error=unknown" {
		t.Fatalf("unverified email: %q", loc)
	}
	sp.idp.User.EmailVerified = true
	if loc := sp.oidcLogin(t, carol, "/api/v1/auth/oidc/start"); loc != "/" {
		t.Fatalf("after sign-in: %q", loc)
	}
	var me meResponse
	if c := carol.do("GET", "/api/v1/auth/me", nil, &me); c != 200 || me.User.Username != "carol" || me.Password {
		t.Fatalf("me: %d %+v", c, me)
	}
	u := sp.user(t, "carol")
	if got := sp.lastLogin(t, u.ID); got != "oidc" {
		t.Fatalf("audit login target %q", got)
	}
	// the invitation is used up; the identity signs in by subject from now on
	if v, _ := sp.srv.store.SSOInvite(context.Background(), u.ID); v != "" {
		t.Fatal("invitation still there")
	}
	var list struct {
		Users map[string]struct {
			Identities []identityView
			Invite     string
		}
		NoPassword []string `json:"no_password"`
	}
	sp.do("GET", "/api/v1/users/sso", nil, &list)
	if e := list.Users[u.ID]; len(e.Identities) != 1 || e.Identities[0].Subject != "sub-carol" || len(list.NoPassword) != 1 {
		t.Fatalf("users/sso: %+v", list)
	}
	if c := carol.do("GET", "/api/v1/users/sso", nil, nil); c != 403 {
		t.Fatalf("operator reads links: %d", c)
	}
	sp.idp.User.Email = "changed@example.org"
	again := newClientLike(sp.testPanel)
	if loc := sp.oidcLogin(t, again, "/api/v1/auth/oidc/start"); loc != "/" {
		t.Fatalf("second sign-in: %q", loc)
	}
}

func TestOIDCStateAndReplay(t *testing.T) {
	sp := newSSOPanel(t)
	sp.configure(t, func(s *sso.Settings) { s.OIDC.AutoCreate = true })
	sp.idp.User = ssotest.User{Subject: "sub-dave", Username: "dave"}
	b := newClientLike(sp.testPanel)
	var start struct{ URL string }
	b.do("POST", "/api/v1/auth/oidc/start", map[string]string{"next": "/servers"}, &start)
	res, _ := noFollow(b.c).Get(start.URL)
	callback := res.Header.Get("Location")

	// another browser (an attacker's link) cannot finish this sign-in
	other := newClientLike(sp.testPanel)
	if loc := follow(t, other, callback); loc != "/login?sso_error=state" {
		t.Fatalf("other browser: %q", loc)
	}
	// a state that does not match the browser's cookie
	u, _ := url.Parse(callback)
	q := u.Query()
	q.Set("state", "forged")
	u.RawQuery = q.Encode()
	if loc := follow(t, b, u.String()); loc != "/login?sso_error=state" {
		t.Fatalf("forged state: %q", loc)
	}
	// the forged try cleared the cookie: start again, finish, then replay
	loc := sp.oidcLogin(t, b, "/api/v1/auth/oidc/start")
	if loc != "/" {
		t.Fatalf("sign-in: %q", loc)
	}
	if loc := follow(t, b, callback); loc != "/login?sso_error=state" {
		t.Fatalf("replayed callback: %q", loc)
	}
}

func TestOIDCNextPath(t *testing.T) {
	sp := newSSOPanel(t)
	sp.configure(t, func(s *sso.Settings) { s.OIDC.AutoCreate = true })
	sp.idp.User = ssotest.User{Subject: "sub-e", Username: "erin"}
	for next, want := range map[string]string{"/servers/x": "/servers/x", "//evil.example": "/", "https://evil.example": "/", "/\\evil": "/"} {
		b := newClientLike(sp.testPanel)
		var start struct{ URL string }
		b.do("POST", "/api/v1/auth/oidc/start", map[string]string{"next": next}, &start)
		res, _ := noFollow(b.c).Get(start.URL)
		if loc := follow(t, b, res.Header.Get("Location")); loc != want {
			t.Errorf("next %q: %q", next, loc)
		}
	}
}

func TestOIDCBadTokens(t *testing.T) {
	sp := newSSOPanel(t)
	sp.configure(t, func(s *sso.Settings) { s.OIDC.AutoCreate = true })
	sp.idp.User = ssotest.User{Subject: "sub-f", Username: "frank"}
	nonce := "other"
	for name, set := range map[string]func(){
		"audience": func() { sp.idp.Audience = []string{"not-us"} },
		"expired":  func() { sp.idp.Expiry = -time.Minute },
		"nonce":    func() { sp.idp.Nonce = &nonce },
	} {
		set()
		b := newClientLike(sp.testPanel)
		if loc := sp.oidcLogin(t, b, "/api/v1/auth/oidc/start"); loc != "/login?sso_error=failed" {
			t.Errorf("%s: %q", name, loc)
		}
		if c := b.do("GET", "/api/v1/auth/me", nil, nil); c != 401 {
			t.Errorf("%s: signed in", name)
		}
		sp.idp.Audience, sp.idp.Expiry, sp.idp.Nonce = nil, 5*time.Minute, nil
	}
	if _, err := sp.srv.store.UserByUsername(context.Background(), "frank"); err == nil {
		t.Fatal("a user was created from a rejected token")
	}
}

func TestOIDCAutoCreateAndGroups(t *testing.T) {
	sp := newSSOPanel(t)
	sp.configure(t, func(s *sso.Settings) {
		s.OIDC.AutoCreate = true
		s.OIDC.RequiredGroup = "panel"
		s.OIDC.AdminGroup = "panel-admins"
	})
	b := newClientLike(sp.testPanel)
	sp.idp.User = ssotest.User{Subject: "sub-g", Username: "alice", Name: "Not Alice", Groups: []string{"other"}}
	if loc := sp.oidcLogin(t, b, "/api/v1/auth/oidc/start"); loc != "/login?sso_error=group" {
		t.Fatalf("outside the required group: %q", loc)
	}
	sp.idp.User.Groups = []string{"panel"}
	if loc := sp.oidcLogin(t, b, "/api/v1/auth/oidc/start"); loc != "/" {
		t.Fatalf("auto-create: %q", loc)
	}
	var me meResponse
	b.do("GET", "/api/v1/auth/me", nil, &me)
	// "alice" is taken by the local admin: never merged by name
	if me.User.Username == "alice" || !strings.HasPrefix(me.User.Username, "alice-") || me.User.Role != "viewer" || !me.User.Restricted {
		t.Fatalf("created %+v", me.User)
	}
	// the admin group promotes at the next sign-in, and leaving it demotes
	sp.idp.User.Groups = []string{"panel", "panel-admins"}
	sp.oidcLogin(t, b, "/api/v1/auth/oidc/start")
	if u := sp.user(t, me.User.Username); u.Role != "admin" || u.Restricted {
		t.Fatalf("promoted: %+v", u)
	}
	sp.idp.User.Groups = []string{"panel"}
	sp.oidcLogin(t, b, "/api/v1/auth/oidc/start")
	if u := sp.user(t, me.User.Username); u.Role != "viewer" || !u.Restricted {
		t.Fatalf("demoted: %+v", u)
	}
}

func TestOIDCLastAdminNotDemoted(t *testing.T) {
	sp := newSSOPanel(t)
	// alice links her provider account, then groups would make her a viewer
	sp.idp.User = ssotest.User{Subject: "sub-alice", Username: "alice"}
	if loc := sp.oidcLogin(t, sp.testPanel, "/api/v1/account/identities/oidc"); loc != "/account?linked=oidc" {
		t.Fatalf("link: %q", loc)
	}
	sp.configure(t, func(s *sso.Settings) { s.OIDC.AdminGroup = "panel-admins" })
	b := newClientLike(sp.testPanel)
	if loc := sp.oidcLogin(t, b, "/api/v1/auth/oidc/start"); loc != "/" {
		t.Fatalf("sign-in: %q", loc)
	}
	if u := sp.user(t, "alice"); u.Role != "admin" {
		t.Fatal("the last admin was demoted by groups")
	}
}

func TestOIDCSecondFactor(t *testing.T) {
	sp := newSSOPanel(t)
	// alice sets up an authenticator app and links her account
	var en struct{ Secret string }
	sp.do("POST", "/api/v1/account/totp/begin", nil, &en)
	now := time.Now()
	c1, _ := totp.GenerateCode(en.Secret, now)
	if c := sp.do("POST", "/api/v1/account/totp/enable", map[string]string{"code": c1}, nil); c != 204 {
		t.Fatalf("totp: %d", c)
	}
	sp.idp.User = ssotest.User{Subject: "sub-alice", Username: "alice"}
	sp.oidcLogin(t, sp.testPanel, "/api/v1/account/identities/oidc")

	b := newClientLike(sp.testPanel)
	if loc := sp.oidcLogin(t, b, "/api/v1/auth/oidc/start"); loc != "/login?step=totp&next=%2F" {
		t.Fatalf("second factor not asked: %q", loc)
	}
	if c := b.do("GET", "/api/v1/auth/me", nil, nil); c != 401 {
		t.Fatal("signed in before the code")
	}
	c2, _ := totp.GenerateCode(en.Secret, now.Add(30*time.Second))
	if c := b.do("POST", "/api/v1/auth/login/totp", map[string]string{"code": c2}, nil); c != 200 {
		t.Fatalf("code: %d", c)
	}
	if got := sp.lastLogin(t, sp.user(t, "alice").ID); got != "oidc+totp" {
		t.Fatalf("audit %q", got)
	}
	// trusted provider MFA skips the panel's code
	sp.configure(t, func(s *sso.Settings) { s.OIDC.TrustMFA = true })
	b2 := newClientLike(sp.testPanel)
	if loc := sp.oidcLogin(t, b2, "/api/v1/auth/oidc/start"); loc != "/" {
		t.Fatalf("trusted: %q", loc)
	}
}

func TestLinkUnlinkAndLockout(t *testing.T) {
	sp := newSSOPanel(t)
	sp.configure(t, func(s *sso.Settings) { s.OIDC.AutoCreate = true; s.LDAP.Enabled = true })
	// bob only ever signed in through the provider
	bob := newClientLike(sp.testPanel)
	sp.idp.User = ssotest.User{Subject: "sub-bob", Username: "bob"}
	sp.oidcLogin(t, bob, "/api/v1/auth/oidc/start")
	var ids struct {
		Identities []identityView
		Password   bool
	}
	bob.do("GET", "/api/v1/account/identities", nil, &ids)
	if len(ids.Identities) != 1 || ids.Password || !ids.Identities[0].Active {
		t.Fatalf("%+v", ids)
	}
	oidcID := ids.Identities[0].ID
	if c := bob.do("DELETE", "/api/v1/account/identities/"+oidcID, nil, nil); c != 409 {
		t.Fatalf("unlinking the only way in: %d", c)
	}
	// linking the directory account gives a second way
	if c := bob.do("POST", "/api/v1/account/identities/ldap", map[string]string{"username": "bob", "password": "wrong"}, nil); c != 403 {
		t.Fatalf("wrong directory password: %d", c)
	}
	if c := bob.do("POST", "/api/v1/account/identities/ldap", map[string]string{"username": "bob", "password": "bob-pw"}, nil); c != 204 {
		t.Fatalf("link ldap: %d", c)
	}
	// the same directory account cannot be linked by someone else
	if c := sp.do("POST", "/api/v1/account/identities/ldap", map[string]string{"username": "bob", "password": "bob-pw"}, nil); c != 409 {
		t.Fatalf("taken: %d", c)
	}
	if c := bob.do("DELETE", "/api/v1/account/identities/"+oidcID, nil, nil); c != 204 {
		t.Fatalf("unlink with another way left: %d", c)
	}
	// local sign-in for admins only: bob (viewer) has no password anyway; a
	// viewer with a password is refused, the admin is not
	if c := sp.do("POST", "/api/v1/users", map[string]any{"username": "vic", "role": "viewer", "password": "another good password"}, nil); c != 201 {
		t.Fatalf("create vic: %d", c)
	}
	sp.configure(t, func(s *sso.Settings) { s.LocalLogin = sso.LocalAdmins; s.OIDC.AutoCreate = true; s.LDAP.Enabled = true })
	vic := newClientLike(sp.testPanel)
	if c := vic.do("POST", "/api/v1/auth/login", map[string]string{"username": "vic", "password": "another good password"}, nil); c != 401 {
		t.Fatalf("viewer password with local sign-in for admins only: %d", c)
	}
	a := newClientLike(sp.testPanel)
	if c := a.do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": "a very good password"}, nil); c != 200 {
		t.Fatalf("admin break-glass: %d", c)
	}
	var m map[string]any
	newClientLike(sp.testPanel).do("GET", "/api/v1/auth/methods", nil, &m)
	if m["local"] != "admins" || m["ldap"] != true || m["oidc"].(map[string]any)["label"] != "Authentik" {
		t.Fatalf("methods %v", m)
	}
}

func TestSSOSettingsSecretsAndLockout(t *testing.T) {
	sp := newSSOPanel(t)
	var got struct {
		Settings    sso.Public `json:"settings"`
		RedirectURL string     `json:"redirect_url"`
	}
	sp.do("GET", "/api/v1/settings/sso", nil, &got)
	if got.Settings.OIDC.ClientSecret != "" || !got.Settings.OIDCSecretSet || got.RedirectURL != sp.url+oidcCallbackPath {
		t.Fatalf("%+v", got)
	}
	// saving without the secret keeps it
	s := got.Settings.Settings
	s.OIDC.Label = "Keycloak"
	if c := sp.do("PUT", "/api/v1/settings/sso", s, nil); c != 200 {
		t.Fatalf("save: %d", c)
	}
	stored, _ := sp.srv.ssoSettings(context.Background())
	if stored.OIDC.ClientSecret != "client-secret" || stored.OIDC.Label != "Keycloak" {
		t.Fatalf("stored %+v", stored.OIDC)
	}
	// the audit entry names the change, never the secret
	entries, _ := sp.srv.store.AuditByUser(context.Background(), sp.user(t, "alice").ID, 10)
	for _, e := range entries {
		if strings.Contains(e.Detail, "client-secret") {
			t.Fatal("secret in the audit log")
		}
	}
	if c := sp.do("PUT", "/api/v1/settings/sso", map[string]any{"oidc": map[string]any{"enabled": true, "issuer": "http://idp.example.org", "client_id": "x"}}, nil); c != 422 {
		t.Fatalf("plain http issuer: %d", c)
	}

	// an admin who signs in only through the provider cannot turn it off
	sp.configure(t, func(s *sso.Settings) { s.OIDC.AdminGroup = "admins" })
	sp.idp.User = ssotest.User{Subject: "sub-zed", Username: "zed", Groups: []string{"admins"}}
	sp.configure(t, func(s *sso.Settings) { s.OIDC.AdminGroup = "admins"; s.OIDC.AutoCreate = true })
	zed := newClientLike(sp.testPanel)
	sp.oidcLogin(t, zed, "/api/v1/auth/oidc/start")
	if u := sp.user(t, "zed"); u.Role != "admin" {
		t.Fatalf("zed: %+v", u)
	}
	off := sso.Settings{OIDC: sso.OIDCConfig{Issuer: sp.idp.URL, ClientID: "craterium"}}
	if c := zed.do("PUT", "/api/v1/settings/sso", off, nil); c != 409 {
		t.Fatalf("lock-out allowed: %d", c)
	}
	moved := sso.Settings{OIDC: sso.OIDCConfig{Enabled: true, Issuer: "https://other.example.org", ClientID: "craterium"}}
	if c := zed.do("PUT", "/api/v1/settings/sso", moved, nil); c != 409 {
		t.Fatalf("issuer change lock-out allowed: %d", c)
	}
	// alice has a password: she may
	if c := sp.do("PUT", "/api/v1/settings/sso", off, nil); c != 200 {
		t.Fatalf("alice turning it off: %d", c)
	}
	// the API offers no OIDC start while off
	if c := newClientLike(sp.testPanel).do("POST", "/api/v1/auth/oidc/start", map[string]string{}, nil); c != 404 {
		t.Fatalf("start while off: %d", c)
	}
	var test struct {
		OK bool
	}
	sp.do("POST", "/api/v1/settings/sso/oidc/test", map[string]string{"issuer": sp.idp.URL}, &test)
	if !test.OK {
		t.Fatal("discovery test failed")
	}
}

func TestLDAPLoginForm(t *testing.T) {
	sp := newSSOPanel(t)
	sp.configure(t, func(s *sso.Settings) {
		s.LDAP.Enabled = true
		s.LDAP.AutoCreate = true
		s.LDAP.AdminGroup = "craterium-admins"
	})
	b := newClientLike(sp.testPanel)
	var me meResponse
	if c := b.do("POST", "/api/v1/auth/login", map[string]string{"username": "bob", "password": "bob-pw"}, &me); c != 200 || me.User.Username != "bob" || me.User.Role != "viewer" {
		t.Fatalf("ldap login: %d %+v", c, me)
	}
	if got := sp.lastLogin(t, me.User.ID); got != "ldap" {
		t.Fatalf("audit %q", got)
	}
	// the directory's "alice" is not the panel's alice: local first wins with
	// the local password, the directory password signs in another account
	a := newClientLike(sp.testPanel)
	a.do("POST", "/api/v1/auth/login", map[string]string{"username": "alice", "password": "alice-pw"}, &me)
	if me.User.Username == "alice" || me.User.Role != "admin" {
		t.Fatalf("directory alice: %+v", me.User)
	}
	for _, bad := range [][2]string{{"bob", ""}, {"bob", "wrong"}, {"*", "bob-pw"}, {"bob)(uid=*", "bob-pw"}} {
		if c := newClientLike(sp.testPanel).do("POST", "/api/v1/auth/login", map[string]string{"username": bad[0], "password": bad[1]}, nil); c != 401 {
			t.Errorf("%q: %d", bad, c)
		}
	}
	// directory down: a clear message, then back up
	sp.dir.Down = true
	var p struct{ Detail string }
	if c := newClientLike(sp.testPanel).do("POST", "/api/v1/auth/login", map[string]string{"username": "carl", "password": "pw"}, &p); c != 401 || !strings.Contains(p.Detail, "directory") {
		t.Fatalf("down: %d %q", c, p.Detail)
	}
	sp.dir.Down = false
	// the throttle counts directory attempts too
	x := newClientLike(sp.testPanel)
	var last int
	for range 12 {
		last = x.do("POST", "/api/v1/auth/login", map[string]string{"username": "bob", "password": "nope"}, nil)
	}
	if last != 429 {
		t.Fatalf("no throttle: %d", last)
	}
}
