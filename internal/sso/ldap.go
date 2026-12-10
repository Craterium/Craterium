package sso

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/go-ldap/ldap/v3"
)

// ErrBadCredentials: no such user in the directory, or a wrong password.
var ErrBadCredentials = errors.New("wrong username or password")

// LDAPConn is the part of an LDAP connection the panel uses (a seam for tests).
type LDAPConn interface {
	Bind(username, password string) error
	Search(*ldap.SearchRequest) (*ldap.SearchResult, error)
	Close() error
}

// LDAP signs users in against a directory.
type LDAP struct {
	// Dial connects and secures the connection (TLS or StartTLS) as the
	// config says; tests replace it.
	Dial func(ctx context.Context, c LDAPConfig) (LDAPConn, error)
}

// NewLDAP dials real servers: 5 s to connect, 10 s per request.
func NewLDAP() *LDAP { return &LDAP{Dial: DialLDAP} }

type endpoint struct {
	url  string // scheme://host:port
	host string
	tls  bool
}

func (c LDAPConfig) endpoint() (endpoint, error) {
	u, err := url.Parse(c.URL)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		return endpoint{}, errors.New("the server URL must look like ldaps://ldap.example.com or ldap://ldap.example.com:389")
	}
	scheme := strings.ToLower(u.Scheme)
	port := u.Port()
	switch scheme {
	case "ldaps":
		if c.Security != SecurityLDAPS {
			return endpoint{}, errors.New("an ldaps:// URL needs security LDAPS")
		}
		if port == "" {
			port = "636"
		}
	case "ldap":
		if c.Security == SecurityLDAPS {
			return endpoint{}, errors.New("use an ldaps:// URL for LDAPS, or choose StartTLS")
		}
		if c.Security == SecurityNone && !loopbackHost(u.Hostname()) {
			return endpoint{}, errors.New("without TLS passwords travel in the clear: only allowed to localhost; use LDAPS or StartTLS")
		}
		if port == "" {
			port = "389"
		}
	default:
		return endpoint{}, errors.New("the server URL must start with ldaps:// or ldap://")
	}
	host := strings.ToLower(u.Hostname())
	return endpoint{url: scheme + "://" + net.JoinHostPort(host, port), host: host, tls: scheme == "ldaps"}, nil
}

// Issuer is what LDAP identities are stored under: the server's normalised URL.
func (c LDAPConfig) Issuer() string {
	e, err := c.endpoint()
	if err != nil {
		return c.URL
	}
	return e.url
}

func (c LDAPConfig) tlsConfig(host string) (*tls.Config, error) {
	tc := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if c.CACert != "" {
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(c.CACert)) {
			return nil, errors.New("the CA certificate is not a PEM certificate")
		}
		tc.RootCAs = pool
	}
	return tc, nil
}

// DialLDAP connects to the configured server with certificate checks.
func DialLDAP(ctx context.Context, c LDAPConfig) (LDAPConn, error) {
	e, err := c.endpoint()
	if err != nil {
		return nil, err
	}
	tc, err := c.tlsConfig(e.host)
	if err != nil {
		return nil, err
	}
	d := &net.Dialer{Timeout: 5 * time.Second}
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < d.Timeout {
		d.Deadline = dl
	}
	conn, err := ldap.DialURL(e.url, ldap.DialWithDialer(d), ldap.DialWithTLSConfig(tc))
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %w", e.url, cleanLDAPErr(err))
	}
	conn.SetTimeout(10 * time.Second)
	if c.Security == SecurityStartTLS {
		if err := conn.StartTLS(tc); err != nil {
			conn.Close()
			return nil, fmt.Errorf("StartTLS with %s: %w", e.url, cleanLDAPErr(err))
		}
	}
	return conn, nil
}

func cleanLDAPErr(err error) error {
	var le *ldap.Error
	if errors.As(err, &le) && le.Err != nil {
		return le.Err
	}
	return err
}

// validUsername: what may be sent to the directory at all.
func validUsername(u string) bool {
	return u != "" && len(u) <= 256 && utf8.ValidString(u) && !strings.ContainsAny(u, "\x00\r\n")
}

// Authenticate checks username and password against the directory and
// returns the identity. ErrBadCredentials for an unknown user or a wrong
// password; other errors mean the directory could not be asked.
func (l *LDAP) Authenticate(ctx context.Context, c LDAPConfig, username, password string) (*Identity, error) {
	// an empty password is an "unauthenticated bind" that many servers accept
	if !validUsername(username) || password == "" || len(password) > 1024 {
		return nil, ErrBadCredentials
	}
	conn, err := l.Dial(ctx, c)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	return authenticate(conn, c, username, password)
}

func (c LDAPConfig) attrs() []string {
	a := []string{c.UsernameAttr, c.IDAttr, c.DisplayNameAttr, c.EmailAttr}
	if c.GroupBaseDN == "" {
		a = append(a, "memberOf")
	}
	return a
}

func authenticate(conn LDAPConn, c LDAPConfig, username, password string) (*Identity, error) {
	var entry *ldap.Entry
	if c.DNTemplate != "" {
		dn := strings.Replace(c.DNTemplate, "{username}", ldap.EscapeDN(username), 1)
		if err := conn.Bind(dn, password); err != nil {
			return nil, bindErr(err)
		}
		res, err := conn.Search(ldap.NewSearchRequest(dn, ldap.ScopeBaseObject, ldap.NeverDerefAliases, 1, 10, false,
			"(objectClass=*)", c.attrs(), nil))
		if err != nil {
			return nil, fmt.Errorf("read the user's entry: %w", cleanLDAPErr(err))
		}
		if len(res.Entries) != 1 {
			return nil, errors.New("the user's own entry is not readable")
		}
		entry = res.Entries[0]
	} else {
		if err := conn.Bind(c.BindDN, c.BindPassword); err != nil {
			return nil, fmt.Errorf("service account bind: %w", cleanLDAPErr(err))
		}
		var err error
		entry, err = findUser(conn, c, username)
		if err != nil {
			return nil, err
		}
		if err := conn.Bind(entry.DN, password); err != nil {
			return nil, bindErr(err)
		}
	}
	id := identityOf(c, entry)
	if c.GroupBaseDN != "" {
		if c.DNTemplate == "" {
			// the user may not read groups: look them up as the service account
			if err := conn.Bind(c.BindDN, c.BindPassword); err != nil {
				return nil, fmt.Errorf("service account bind: %w", cleanLDAPErr(err))
			}
		}
		groups, err := searchGroups(conn, c, entry.DN)
		if err != nil {
			return nil, err
		}
		id.Groups = groups
	}
	return id, nil
}

func bindErr(err error) error {
	if ldap.IsErrorWithCode(err, ldap.LDAPResultInvalidCredentials) || ldap.IsErrorWithCode(err, ldap.LDAPResultNoSuchObject) {
		return ErrBadCredentials
	}
	return fmt.Errorf("user bind: %w", cleanLDAPErr(err))
}

func findUser(conn LDAPConn, c LDAPConfig, username string) (*ldap.Entry, error) {
	filter := "(&" + c.UserFilter + "(" + c.UsernameAttr + "=" + ldap.EscapeFilter(username) + "))"
	res, err := conn.Search(ldap.NewSearchRequest(c.BaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 2, 10, false,
		filter, c.attrs(), nil))
	if err != nil && !ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
		return nil, fmt.Errorf("user search: %w", cleanLDAPErr(err))
	}
	if res == nil || len(res.Entries) == 0 {
		return nil, ErrBadCredentials
	}
	if len(res.Entries) > 1 || err != nil {
		// two entries for one name: signing in as either would be a guess
		return nil, fmt.Errorf("user search: more than one entry has %s=%s", c.UsernameAttr, username)
	}
	return res.Entries[0], nil
}

func searchGroups(conn LDAPConn, c LDAPConfig, userDN string) ([]string, error) {
	filter := strings.ReplaceAll(c.GroupFilter, "{dn}", ldap.EscapeFilter(userDN))
	res, err := conn.Search(ldap.NewSearchRequest(c.GroupBaseDN, ldap.ScopeWholeSubtree, ldap.NeverDerefAliases, 500, 10, false,
		filter, []string{"cn"}, nil))
	if err != nil && !ldap.IsErrorWithCode(err, ldap.LDAPResultSizeLimitExceeded) {
		return nil, fmt.Errorf("group search: %w", cleanLDAPErr(err))
	}
	var out []string
	if res != nil {
		for _, e := range res.Entries {
			out = appendGroup(out, e.DN)
		}
	}
	return out, nil
}

// appendGroup adds a group's DN and its first RDN value ("admins" for
// "cn=admins,ou=groups,..."), so either can be named in the settings.
func appendGroup(out []string, dn string) []string {
	out = append(out, dn)
	if p, err := ldap.ParseDN(dn); err == nil && len(p.RDNs) > 0 && len(p.RDNs[0].Attributes) > 0 {
		out = append(out, p.RDNs[0].Attributes[0].Value)
	}
	return out
}

func identityOf(c LDAPConfig, e *ldap.Entry) *Identity {
	id := &Identity{
		Provider: "ldap", Issuer: c.Issuer(),
		Username:      e.GetAttributeValue(c.UsernameAttr),
		Email:         e.GetAttributeValue(c.EmailAttr),
		EmailVerified: true, // the directory is the authority for its own entries
		Name:          e.GetAttributeValue(c.DisplayNameAttr),
	}
	raw := e.GetRawAttributeValue(c.IDAttr)
	switch {
	case len(raw) == 0:
		id.Subject = "dn:" + strings.ToLower(e.DN)
	case utf8.Valid(raw) && !strings.ContainsFunc(string(raw), func(r rune) bool { return r < 0x20 }):
		id.Subject = string(raw)
	default:
		id.Subject = hex.EncodeToString(raw) // objectGUID and other binary ids
	}
	if c.GroupBaseDN == "" {
		for _, g := range e.GetAttributeValues("memberOf") {
			id.Groups = appendGroup(id.Groups, g)
		}
	}
	return id
}

// LDAPTest is the outcome of "Test": which steps worked.
type LDAPTest struct {
	OK    bool     `json:"ok"`
	Steps []string `json:"steps"`
	Error string   `json:"error,omitempty"`
	// with a test user
	User   string   `json:"user,omitempty"`
	Groups []string `json:"groups,omitempty"`
	Role   string   `json:"role,omitempty"`
}

// Test connects, binds the service account and, with a username, signs that
// user in (password needed) or, without a password, only searches for them.
func (l *LDAP) Test(ctx context.Context, c LDAPConfig, username, password string) LDAPTest {
	var t LDAPTest
	fail := func(err error) LDAPTest {
		t.Error = capitalize(err.Error()) + "."
		return t
	}
	conn, err := l.Dial(ctx, c)
	if err != nil {
		return fail(err)
	}
	defer conn.Close()
	t.Steps = append(t.Steps, "Connected to "+c.Issuer()+tlsNote(c))
	if c.DNTemplate == "" {
		if err := conn.Bind(c.BindDN, c.BindPassword); err != nil {
			return fail(fmt.Errorf("service account bind: %w", cleanLDAPErr(err)))
		}
		t.Steps = append(t.Steps, "Service account signed in")
	}
	if username != "" {
		var id *Identity
		if password != "" {
			id, err = authenticate(conn, c, username, password)
			if errors.Is(err, ErrBadCredentials) {
				return fail(errors.New("the test user was not found or the password is wrong"))
			}
		} else if c.DNTemplate == "" {
			var e *ldap.Entry
			if e, err = findUser(conn, c, username); err == nil {
				id = identityOf(c, e)
				if c.GroupBaseDN != "" {
					id.Groups, err = searchGroups(conn, c, e.DN)
				}
			}
			if errors.Is(err, ErrBadCredentials) {
				return fail(errors.New("the test user was not found"))
			}
		} else {
			return fail(errors.New("with a bind DN template the test needs the user's password"))
		}
		if err != nil {
			return fail(err)
		}
		t.Steps = append(t.Steps, "Found "+username+" (id "+id.Subject+")")
		t.User, t.Groups = id.Username, id.Groups
		if t.Groups == nil {
			t.Groups = []string{}
		}
		t.Role = c.Role(id)
		if !c.Allowed(id) {
			t.Steps = append(t.Steps, "Not in the required group: this user could not sign in")
		}
	}
	t.OK = true
	return t
}

func tlsNote(c LDAPConfig) string {
	switch c.Security {
	case SecurityLDAPS:
		return " over TLS"
	case SecurityStartTLS:
		return " with StartTLS"
	}
	return " without TLS"
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
