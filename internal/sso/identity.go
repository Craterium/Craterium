package sso

import (
	"regexp"
	"strings"
)

// Identity is who someone is at the identity server.
type Identity struct {
	Provider string // "oidc" or "ldap"
	// Issuer and Subject identify the account for good: the OIDC issuer and
	// "sub", or the LDAP server URL and the entry's id attribute (or DN).
	Issuer  string
	Subject string
	// Username, Email, Name: what the server says now; they can change.
	Username      string
	Email         string
	EmailVerified bool
	Name          string
	// Groups: names (OIDC) or DNs and common names (LDAP).
	Groups []string
}

// InGroup reports whether the identity is in group (case-insensitive; an LDAP
// group matches by DN or by its first RDN value, "cn=admins,..." by "admins").
func (i *Identity) InGroup(group string) bool {
	group = strings.TrimSpace(group)
	if group == "" {
		return false
	}
	for _, g := range i.Groups {
		if strings.EqualFold(g, group) {
			return true
		}
	}
	return false
}

// Allowed reports whether the identity may sign in under a.
func (a Accounts) Allowed(i *Identity) bool {
	return a.RequiredGroup == "" || i.InGroup(a.RequiredGroup)
}

// Role returns the role the groups give, or "" when no mapped group matches
// (or groups do not decide roles).
func (a Accounts) Role(i *Identity) string {
	switch {
	case a.AdminGroup != "" && i.InGroup(a.AdminGroup):
		return "admin"
	case a.OperatorGroup != "" && i.InGroup(a.OperatorGroup):
		return "operator"
	}
	return ""
}

var usernameChars = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// UsernameCandidates returns panel usernames to try for a new account, best
// first: the server's username and the email's local part; the display name
// or "user" only when neither is usable.
// Each is cut to the panel's rules (2 to 32 characters of letters, digits,
// dot, dash, underscore).
func (i *Identity) UsernameCandidates() []string {
	var out []string
	add := func(s string) {
		s = usernameChars.ReplaceAllString(s, "")
		s = strings.Trim(s, ".-_")
		if len(s) > 32 {
			s = s[:32]
		}
		if len(s) < 2 {
			return
		}
		for _, o := range out {
			if strings.EqualFold(o, s) {
				return
			}
		}
		out = append(out, s)
	}
	add(i.Username)
	if at := strings.IndexByte(i.Email, '@'); at > 0 {
		add(i.Email[:at])
	}
	if len(out) == 0 {
		add(i.Name)
	}
	if len(out) == 0 {
		add("user")
	}
	return out
}
