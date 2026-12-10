package ssotest

import (
	"context"
	"errors"
	"strings"
	"sync"

	ber "github.com/go-asn1-ber/asn1-ber"
	"github.com/go-ldap/ldap/v3"

	"github.com/Craterium/Craterium/internal/sso"
)

// Directory is an in-memory LDAP directory behind sso.LDAPConn. It evaluates
// the filters the panel sends (and, or, not, equality, presence, substrings),
// so an injected filter would change what it finds.
type Directory struct {
	mu      sync.Mutex
	entries map[string]*Entry // by lower-case DN
	// Filters records every search filter.
	Filters []string
	// Down makes Dial fail.
	Down bool
}

// Entry is one directory entry; Password "" cannot bind.
type Entry struct {
	DN       string
	Password string
	Attrs    map[string][]string
}

func NewDirectory() *Directory { return &Directory{entries: map[string]*Entry{}} }

func (d *Directory) Add(e *Entry) {
	d.mu.Lock()
	d.entries[strings.ToLower(e.DN)] = e
	d.mu.Unlock()
}

// Dial is an sso.LDAP Dial func.
func (d *Directory) Dial(ctx context.Context, c sso.LDAPConfig) (sso.LDAPConn, error) {
	if d.Down {
		return nil, errors.New("connect: connection refused")
	}
	return &dirConn{d: d}, nil
}

type dirConn struct {
	d     *Directory
	bound string
}

func (c *dirConn) Close() error { return nil }

func (c *dirConn) Bind(dn, pw string) error {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	e, ok := c.d.entries[strings.ToLower(dn)]
	if !ok {
		return ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("invalid credentials"))
	}
	if pw == "" || e.Password == "" || e.Password != pw {
		return ldap.NewError(ldap.LDAPResultInvalidCredentials, errors.New("invalid credentials"))
	}
	c.bound = e.DN
	return nil
}

func (c *dirConn) Search(r *ldap.SearchRequest) (*ldap.SearchResult, error) {
	c.d.mu.Lock()
	defer c.d.mu.Unlock()
	if c.bound == "" {
		return nil, ldap.NewError(ldap.LDAPResultInsufficientAccessRights, errors.New("bind first"))
	}
	c.d.Filters = append(c.d.Filters, r.Filter)
	f, err := ldap.CompileFilter(r.Filter)
	if err != nil {
		return nil, ldap.NewError(ldap.LDAPResultFilterError, err)
	}
	base := strings.ToLower(r.BaseDN)
	res := &ldap.SearchResult{}
	for k, e := range c.d.entries {
		switch r.Scope {
		case ldap.ScopeBaseObject:
			if k != base {
				continue
			}
		default:
			if k != base && !strings.HasSuffix(k, ","+base) {
				continue
			}
		}
		if !match(f, e) {
			continue
		}
		attrs := map[string][]string{}
		for _, a := range r.Attributes {
			for name, v := range e.Attrs {
				if strings.EqualFold(name, a) {
					attrs[a] = v
				}
			}
		}
		res.Entries = append(res.Entries, ldap.NewEntry(e.DN, attrs))
		if r.SizeLimit > 0 && len(res.Entries) > r.SizeLimit {
			return res, ldap.NewError(ldap.LDAPResultSizeLimitExceeded, errors.New("size limit"))
		}
	}
	return res, nil
}

func values(e *Entry, attr string) []string {
	if strings.EqualFold(attr, "objectClass") {
		if v, ok := e.Attrs["objectClass"]; ok {
			return v
		}
	}
	for k, v := range e.Attrs {
		if strings.EqualFold(k, attr) {
			return v
		}
	}
	return nil
}

func match(p *ber.Packet, e *Entry) bool {
	switch p.Tag {
	case ldap.FilterAnd:
		for _, c := range p.Children {
			if !match(c, e) {
				return false
			}
		}
		return true
	case ldap.FilterOr:
		for _, c := range p.Children {
			if match(c, e) {
				return true
			}
		}
		return false
	case ldap.FilterNot:
		return !match(p.Children[0], e)
	case ldap.FilterPresent:
		return len(values(e, ber.DecodeString(p.Data.Bytes()))) > 0
	case ldap.FilterEqualityMatch:
		attr := ber.DecodeString(p.Children[0].Data.Bytes())
		want := ber.DecodeString(p.Children[1].Data.Bytes())
		for _, v := range values(e, attr) {
			if strings.EqualFold(v, want) {
				return true
			}
		}
		return false
	case ldap.FilterSubstrings:
		attr := ber.DecodeString(p.Children[0].Data.Bytes())
		for _, v := range values(e, attr) {
			rest := strings.ToLower(v)
			ok := true
			for _, part := range p.Children[1].Children {
				s := strings.ToLower(ber.DecodeString(part.Data.Bytes()))
				switch part.Tag {
				case ldap.FilterSubstringsInitial:
					ok = ok && strings.HasPrefix(rest, s)
					rest = strings.TrimPrefix(rest, s)
				case ldap.FilterSubstringsFinal:
					ok = ok && strings.HasSuffix(rest, s)
				default:
					i := strings.Index(rest, s)
					ok = ok && i >= 0
					if i >= 0 {
						rest = rest[i+len(s):]
					}
				}
			}
			if ok {
				return true
			}
		}
		return false
	}
	return false
}

// Sample fills a small directory: a service account, alice (admins group),
// bob (no groups) and the groups.
func (d *Directory) Sample() {
	d.Add(&Entry{DN: "cn=svc,dc=example,dc=org", Password: "svc-pw", Attrs: map[string][]string{"objectClass": {"person"}}})
	d.Add(&Entry{DN: "uid=alice,ou=people,dc=example,dc=org", Password: "alice-pw", Attrs: map[string][]string{
		"objectClass": {"person", "inetOrgPerson"}, "uid": {"alice"}, "cn": {"Alice A"}, "mail": {"alice@example.org"},
		"entryUUID": {"11111111-2222-3333-4444-555555555555"},
		"memberOf":  {"cn=craterium-admins,ou=groups,dc=example,dc=org"},
	}})
	d.Add(&Entry{DN: "uid=bob,ou=people,dc=example,dc=org", Password: "bob-pw", Attrs: map[string][]string{
		"objectClass": {"person"}, "uid": {"bob"}, "cn": {"Bob B"}, "entryUUID": {"bbbbbbbb-2222-3333-4444-555555555555"},
	}})
	d.Add(&Entry{DN: "cn=craterium-admins,ou=groups,dc=example,dc=org", Attrs: map[string][]string{
		"objectClass": {"groupOfNames"}, "cn": {"craterium-admins"}, "member": {"uid=alice,ou=people,dc=example,dc=org"},
	}})
}

// SampleConfig is an LDAP config for Sample (search then bind).
func SampleConfig() sso.LDAPConfig {
	return sso.LDAPConfig{
		Enabled: true, URL: "ldaps://ldap.example.org", Security: sso.SecurityLDAPS,
		BindDN: "cn=svc,dc=example,dc=org", BindPassword: "svc-pw", BaseDN: "ou=people,dc=example,dc=org",
	}
}
