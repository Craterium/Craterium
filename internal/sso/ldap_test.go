package sso_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Craterium/Craterium/internal/sso"
	"github.com/Craterium/Craterium/internal/sso/ssotest"
)

func ldapSetup(t *testing.T, mod func(*sso.LDAPConfig)) (*ssotest.Directory, *sso.LDAP, sso.LDAPConfig) {
	t.Helper()
	d := ssotest.NewDirectory()
	d.Sample()
	c := ssotest.SampleConfig()
	if mod != nil {
		mod(&c)
	}
	s := sso.Settings{LDAP: c}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	return d, &sso.LDAP{Dial: d.Dial}, s.LDAP
}

func TestLDAPSearchThenBind(t *testing.T) {
	_, l, c := ldapSetup(t, nil)
	id, err := l.Authenticate(context.Background(), c, "alice", "alice-pw")
	if err != nil {
		t.Fatal(err)
	}
	if id.Subject != "11111111-2222-3333-4444-555555555555" || id.Issuer != "ldaps://ldap.example.org:636" ||
		id.Username != "alice" || id.Email != "alice@example.org" || id.Name != "Alice A" || !id.InGroup("craterium-admins") {
		t.Fatalf("%+v", id)
	}
	for _, bad := range [][2]string{{"alice", "wrong"}, {"alice", ""}, {"nobody", "x"}, {"", "x"}} {
		if _, err := l.Authenticate(context.Background(), c, bad[0], bad[1]); !errors.Is(err, sso.ErrBadCredentials) {
			t.Errorf("%q/%q: %v", bad[0], bad[1], err)
		}
	}
}

func TestLDAPFilterInjection(t *testing.T) {
	d, l, c := ldapSetup(t, nil)
	// unescaped, "*" would match every user and ")(uid=*" would widen the filter
	for _, name := range []string{"*", "al*", "alice)(uid=*", "*)(|(uid=*"} {
		if _, err := l.Authenticate(context.Background(), c, name, "alice-pw"); !errors.Is(err, sso.ErrBadCredentials) {
			t.Errorf("%q: %v", name, err)
		}
	}
	for _, f := range d.Filters {
		if strings.Contains(f, "uid=*") || strings.Contains(f, "uid=al*") {
			t.Errorf("unescaped filter %q", f)
		}
	}
}

func TestLDAPGroupSearch(t *testing.T) {
	_, l, c := ldapSetup(t, func(c *sso.LDAPConfig) {
		c.GroupBaseDN = "ou=groups,dc=example,dc=org"
		c.AdminGroup = "craterium-admins"
	})
	id, err := l.Authenticate(context.Background(), c, "alice", "alice-pw")
	if err != nil {
		t.Fatal(err)
	}
	if !id.InGroup("cn=craterium-admins,ou=groups,dc=example,dc=org") || c.Role(id) != "admin" {
		t.Fatalf("groups %v", id.Groups)
	}
	id, err = l.Authenticate(context.Background(), c, "bob", "bob-pw")
	if err != nil || len(id.Groups) != 0 || c.Role(id) != "" {
		t.Fatalf("bob: %+v %v", id, err)
	}
}

func TestLDAPDirectBind(t *testing.T) {
	_, l, c := ldapSetup(t, func(c *sso.LDAPConfig) {
		c.BindDN, c.BindPassword, c.BaseDN = "", "", ""
		c.DNTemplate = "uid={username},ou=people,dc=example,dc=org"
	})
	id, err := l.Authenticate(context.Background(), c, "bob", "bob-pw")
	if err != nil || id.Username != "bob" {
		t.Fatalf("%+v %v", id, err)
	}
	// DN special characters are escaped, not interpreted
	if _, err := l.Authenticate(context.Background(), c, "bob,ou=people", "bob-pw"); !errors.Is(err, sso.ErrBadCredentials) {
		t.Fatalf("DN injection: %v", err)
	}
}

func TestLDAPServiceAccountWrong(t *testing.T) {
	_, l, c := ldapSetup(t, func(c *sso.LDAPConfig) { c.BindPassword = "nope" })
	if _, err := l.Authenticate(context.Background(), c, "alice", "alice-pw"); err == nil || errors.Is(err, sso.ErrBadCredentials) {
		t.Fatalf("a broken service account looks like a wrong password: %v", err)
	}
	if res := l.Test(context.Background(), c, "", ""); res.OK || !strings.Contains(res.Error, "Service account") {
		t.Fatalf("%+v", res)
	}
}

func TestLDAPTest(t *testing.T) {
	_, l, c := ldapSetup(t, func(c *sso.LDAPConfig) { c.RequiredGroup = "craterium-admins" })
	res := l.Test(context.Background(), c, "bob", "")
	if !res.OK || len(res.Steps) != 4 || !strings.Contains(res.Steps[3], "Not in the required group") {
		t.Fatalf("%+v", res)
	}
	res = l.Test(context.Background(), c, "alice", "wrong")
	if res.OK {
		t.Fatalf("%+v", res)
	}
}

func TestLDAPSCertificate(t *testing.T) {
	// an LDAPS listener with a test certificate: the handshake must check it
	srv := httptest.NewUnstartedServer(nil)
	srv.StartTLS()
	srv.Close()
	cert := srv.TLS.Certificates[0]
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{cert}})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				_ = c.(*tls.Conn).Handshake()
				buf := make([]byte, 1)
				c.Read(buf)
				c.Close()
			}(c)
		}
	}()
	c := sso.LDAPConfig{URL: "ldaps://" + ln.Addr().String(), Security: sso.SecurityLDAPS}
	if _, err := sso.DialLDAP(context.Background(), c); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("untrusted certificate accepted: %v", err)
	}
	leaf, _ := x509.ParseCertificate(cert.Certificate[0])
	c.CACert = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Raw}))
	conn, err := sso.DialLDAP(context.Background(), c)
	if err != nil {
		t.Fatalf("with the CA: %v", err)
	}
	conn.Close()
}
