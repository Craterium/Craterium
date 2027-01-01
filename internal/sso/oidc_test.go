package sso_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Craterium/Craterium/internal/sso"
	"github.com/Craterium/Craterium/internal/sso/ssotest"
)

const redirect = "http://127.0.0.1:1/api/v1/auth/oidc/callback"

func setup(t *testing.T) (*ssotest.Provider, *sso.OIDC, sso.OIDCConfig) {
	t.Helper()
	p := ssotest.New("craterium", "s3cret")
	t.Cleanup(p.Close)
	p.User = ssotest.User{Subject: "u-1", Username: "alice", Email: "alice@example.org", EmailVerified: true, Groups: []string{"craterium-admins"}}
	s := sso.Settings{OIDC: sso.OIDCConfig{Enabled: true, Issuer: p.URL, ClientID: "craterium", ClientSecret: "s3cret"}}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	return p, sso.NewOIDC(), s.OIDC
}

// signIn runs a whole flow and returns what Finish says.
func signIn(t *testing.T, o *sso.OIDC, c sso.OIDCConfig) (*sso.Identity, error) {
	t.Helper()
	ctx := context.Background()
	authURL, state, err := o.Start(ctx, c, redirect, "/", "")
	if err != nil {
		t.Fatal(err)
	}
	code, gotState := authorize(t, authURL)
	if gotState != state {
		t.Fatalf("state %q, want %q", gotState, state)
	}
	fl, ok := o.Flows.Take(state)
	if !ok {
		t.Fatal("flow missing")
	}
	return o.Finish(ctx, c, fl, code)
}

func authorize(t *testing.T, authURL string) (code, state string) {
	t.Helper()
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil || res.StatusCode != http.StatusFound {
		t.Fatalf("authorize: %d %v", res.StatusCode, err)
	}
	return loc.Query().Get("code"), loc.Query().Get("state")
}

func TestOIDCSignIn(t *testing.T) {
	p, o, c := setup(t)
	id, err := signIn(t, o, c)
	if err != nil {
		t.Fatal(err)
	}
	if id.Subject != "u-1" || id.Issuer != p.URL || id.Username != "alice" || !id.EmailVerified || !id.InGroup("Craterium-Admins") {
		t.Fatalf("identity %+v", id)
	}
	// the authorization request carries PKCE, state and nonce
	u, _, _ := o.Start(context.Background(), c, redirect, "/", "")
	q, _ := url.Parse(u)
	for _, k := range []string{"state", "nonce", "code_challenge"} {
		if q.Query().Get(k) == "" {
			t.Errorf("authorization URL without %s", k)
		}
	}
	if q.Query().Get("code_challenge_method") != "S256" {
		t.Error("PKCE method is not S256")
	}
}

func TestOIDCGroupsFromUserinfo(t *testing.T) {
	p, o, c := setup(t)
	p.GroupsInInfo = true
	id, err := signIn(t, o, c)
	if err != nil {
		t.Fatal(err)
	}
	if !id.InGroup("craterium-admins") {
		t.Fatalf("groups from userinfo missing: %+v", id.Groups)
	}
}

func TestOIDCRejects(t *testing.T) {
	other, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	bad := "not-the-nonce"
	cases := []struct {
		name string
		set  func(p *ssotest.Provider)
		want string
	}{
		{"bad signature", func(p *ssotest.Provider) { p.SignWithKey = other }, "signature"},
		{"wrong audience", func(p *ssotest.Provider) { p.Audience = []string{"someone-else"} }, "audience"},
		{"azp missing with several audiences", func(p *ssotest.Provider) { p.Audience = []string{"craterium", "other"} }, "azp"},
		{"expired", func(p *ssotest.Provider) { p.Expiry = -time.Minute }, "expired"},
		{"nonce mismatch", func(p *ssotest.Provider) { p.Nonce = &bad }, "nonce"},
		{"wrong issuer", func(p *ssotest.Provider) { p.Issuer = "https://evil.example" }, "different provider"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, o, c := setup(t)
			tc.set(p)
			_, err := signIn(t, o, c)
			if !errors.Is(err, sso.ErrSignIn) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestOIDCWrongClientSecret(t *testing.T) {
	_, o, c := setup(t)
	c.ClientSecret = "wrong"
	if _, err := signIn(t, o, c); !errors.Is(err, sso.ErrSignIn) {
		t.Fatalf("err = %v", err)
	}
}

func TestOIDCKeyRotation(t *testing.T) {
	p, o, c := setup(t)
	if _, err := signIn(t, o, c); err != nil {
		t.Fatal(err)
	}
	// the provider rotates and drops the old key: the cached key set has an
	// unknown kid and must fetch again
	p.Rotate()
	p.DropOldKeys()
	// go-oidc answers from the fetch of the first sign-in until its goroutine
	// has cleaned up, so right after it the old keys can come back once
	_, err := signIn(t, o, c)
	for i := 0; err != nil && i < 20; i++ {
		time.Sleep(10 * time.Millisecond)
		_, err = signIn(t, o, c)
	}
	if err != nil {
		t.Fatalf("after rotation: %v", err)
	}
}

func TestOIDCCodeAndFlowOnce(t *testing.T) {
	_, o, c := setup(t)
	ctx := context.Background()
	authURL, state, err := o.Start(ctx, c, redirect, "/", "")
	if err != nil {
		t.Fatal(err)
	}
	code, _ := authorize(t, authURL)
	fl, ok := o.Flows.Take(state)
	if !ok {
		t.Fatal("flow missing")
	}
	if _, ok := o.Flows.Take(state); ok {
		t.Fatal("a flow can be taken twice")
	}
	if _, err := o.Finish(ctx, c, fl, code); err != nil {
		t.Fatal(err)
	}
	// the provider refuses a code used before
	if _, err := o.Finish(ctx, c, fl, code); err == nil {
		t.Fatal("a code works twice")
	}
}

func TestOIDCSettingsChangedMidFlow(t *testing.T) {
	_, o, c := setup(t)
	ctx := context.Background()
	authURL, state, _ := o.Start(ctx, c, redirect, "/", "")
	code, _ := authorize(t, authURL)
	fl, _ := o.Flows.Take(state)
	c.ClientID = "other"
	if _, err := o.Finish(ctx, c, fl, code); err == nil {
		t.Fatal("finished with another client id")
	}
}

func TestDiscover(t *testing.T) {
	p, o, _ := setup(t)
	d, err := o.Discover(context.Background(), p.URL)
	if err != nil || d.TokenEndpoint != p.URL+"/token" || len(d.Warnings) != 0 {
		t.Fatalf("%+v %v", d, err)
	}
	if _, err := o.Discover(context.Background(), p.URL+"/nope"); err == nil {
		t.Fatal("discovery of a wrong path worked")
	}
	if _, err := o.Discover(context.Background(), "http://auth.example.org"); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("plain http to a remote host: %v", err)
	}
}

func TestFlowsBounded(t *testing.T) {
	_, o, c := setup(t)
	o.Flows = sso.NewFlows(3)
	var states []string
	for range 5 {
		_, st, err := o.Start(context.Background(), c, redirect, "/", "")
		if err != nil {
			t.Fatal(err)
		}
		states = append(states, st)
	}
	if _, ok := o.Flows.Take(states[0]); ok {
		t.Fatal("oldest flow kept beyond the cap")
	}
	if _, ok := o.Flows.Take(states[4]); !ok {
		t.Fatal("newest flow dropped")
	}
}

func TestSettingsValidate(t *testing.T) {
	bad := []sso.Settings{
		{LocalLogin: "nobody"},
		{OIDC: sso.OIDCConfig{Enabled: true}},
		{OIDC: sso.OIDCConfig{Enabled: true, Issuer: "http://idp.example.org", ClientID: "x"}},
		{OIDC: sso.OIDCConfig{Issuer: "https://idp", Accounts: sso.Accounts{DefaultRole: "admin"}}},
		{LDAP: sso.LDAPConfig{Enabled: true, URL: "ldap://ldap.example.org", Security: "none", BaseDN: "dc=x", BindDN: "cn=x"}},
		{LDAP: sso.LDAPConfig{Enabled: true, URL: "ldap://ldap.example.org", Security: "ldaps", BaseDN: "dc=x", BindDN: "cn=x"}},
		{LDAP: sso.LDAPConfig{Enabled: true, URL: "ldaps://ldap.example.org"}},
		{LDAP: sso.LDAPConfig{URL: "ldaps://h", UserFilter: "objectClass=person"}},
		{LDAP: sso.LDAPConfig{URL: "ldaps://h", DNTemplate: "uid=x"}},
		{LDAP: sso.LDAPConfig{URL: "ldaps://h", UsernameAttr: "uid)(x"}},
		{LDAP: sso.LDAPConfig{URL: "ldaps://h", CACert: "nope"}},
	}
	for i, s := range bad {
		if err := s.Validate(); err == nil {
			t.Errorf("%d: no error for %+v", i, s)
		}
	}
	good := sso.Settings{
		OIDC: sso.OIDCConfig{Enabled: true, Issuer: "https://auth.example.org/application/o/craterium/", ClientID: "c", Scopes: []string{"profile groups", "email"}},
		LDAP: sso.LDAPConfig{Enabled: true, URL: "ldap://ldap.example.org", Security: sso.SecurityStartTLS, DNTemplate: "uid={username},ou=people,dc=example,dc=org"},
	}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	if good.OIDC.Issuer != "https://auth.example.org/application/o/craterium" || strings.Join(good.OIDC.Scopes, " ") != "openid profile groups email" {
		t.Fatalf("normalised: %q %q", good.OIDC.Issuer, good.OIDC.Scopes)
	}
	if !good.OIDC.DefaultRestricted || good.OIDC.DefaultRole != "viewer" {
		t.Fatal("new accounts are not restricted viewers by default")
	}
	if good.LDAP.Issuer() != "ldap://ldap.example.org:389" {
		t.Fatal(good.LDAP.Issuer())
	}
	r := good.Redacted()
	good.OIDC.ClientSecret = "x"
	if r.OIDC.ClientSecret != "" {
		t.Fatal("secret in the public view")
	}
}

func TestUsernameCandidates(t *testing.T) {
	id := &sso.Identity{Username: "Ali ce!", Email: "a.b@example.org", Name: "Alice B"}
	got := strings.Join(id.UsernameCandidates(), ",")
	if got != "Alice,a.b" {
		t.Fatal(got)
	}
	if got := (&sso.Identity{Name: "-"}).UsernameCandidates(); len(got) != 1 || got[0] != "user" {
		t.Fatal(got)
	}
	long := &sso.Identity{Username: strings.Repeat("x", 50)}
	if c := long.UsernameCandidates(); len(c[0]) != 32 {
		t.Fatal(c)
	}
}
