// Package sso signs users in through an identity server: OpenID Connect
// (Authentik, Authelia, Keycloak and any other provider with discovery) and
// LDAP (OpenLDAP, Active Directory, lldap, ...). It answers who someone is at
// the identity server; linking that to a panel account, sessions and rights
// stay in internal/httpapi. See docs/decisions.md, "Single sign-on".
package sso

import (
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"
)

// SettingKey is the settings row that holds Settings as JSON.
const SettingKey = "sso"

// Local sign-in policies.
const (
	LocalEveryone = "everyone" // password and passkey for every user (default)
	LocalAdmins   = "admins"   // only admins sign in with a password or passkey
)

// LDAP order of the shared sign-in form.
const (
	OrderLocalFirst = "local_first"
	OrderLDAPFirst  = "ldap_first"
)

// Settings is everything an admin configures for single sign-on.
type Settings struct {
	// LocalLogin decides who may still sign in with a password or passkey.
	// Admins always can: it is the way back in when the identity server is down.
	LocalLogin string     `json:"local_login"`
	OIDC       OIDCConfig `json:"oidc"`
	LDAP       LDAPConfig `json:"ldap"`
}

// Accounts decides what happens to someone the panel does not know yet, and
// which role the identity server's groups give.
type Accounts struct {
	// AutoCreate creates a panel account at the first sign-in of an unknown
	// identity; off, only linked or invited users get in.
	AutoCreate bool `json:"auto_create"`
	// DefaultRole and DefaultRestricted apply to created accounts.
	DefaultRole       string `json:"default_role"`
	DefaultRestricted bool   `json:"default_restricted"`
	// RequiredGroup: only members may sign in this way ("" = everyone).
	RequiredGroup string `json:"required_group"`
	// AdminGroup and OperatorGroup map groups to roles at every sign-in
	// (both "" = roles are managed in the panel).
	AdminGroup    string `json:"admin_group"`
	OperatorGroup string `json:"operator_group"`
}

// MapsRoles reports whether groups decide the role.
func (a Accounts) MapsRoles() bool { return a.AdminGroup != "" || a.OperatorGroup != "" }

// OIDCConfig configures one OpenID Connect provider.
type OIDCConfig struct {
	Enabled      bool     `json:"enabled"`
	Issuer       string   `json:"issuer"`
	ClientID     string   `json:"client_id"`
	ClientSecret string   `json:"client_secret"`
	Scopes       []string `json:"scopes"`
	// Label is the button text after "Sign in with".
	Label         string `json:"label"`
	UsernameClaim string `json:"username_claim"`
	GroupsClaim   string `json:"groups_claim"`
	// TrustMFA skips the panel's authenticator app after an OIDC sign-in:
	// the identity server is trusted to ask for a second factor.
	TrustMFA bool `json:"trust_mfa"`
	Accounts
}

// LDAP connection security.
const (
	SecurityLDAPS    = "ldaps"
	SecurityStartTLS = "starttls"
	// SecurityNone sends passwords in the clear: only to a loopback address.
	SecurityNone = "none"
)

// LDAPConfig configures one LDAP directory.
type LDAPConfig struct {
	Enabled bool `json:"enabled"`
	// URL is ldap://host[:port] or ldaps://host[:port].
	URL      string `json:"url"`
	Security string `json:"security"`
	// CACert is PEM; "" uses the system's roots.
	CACert string `json:"ca_cert"`
	// Search then bind: the service account finds the user's entry.
	BindDN       string `json:"bind_dn"`
	BindPassword string `json:"bind_password"`
	BaseDN       string `json:"base_dn"`
	UserFilter   string `json:"user_filter"`
	// DNTemplate binds directly as e.g. "uid={username},ou=people,dc=example,dc=org"
	// (no service account; the user's own bind reads their entry).
	DNTemplate      string `json:"dn_template"`
	UsernameAttr    string `json:"username_attr"`
	IDAttr          string `json:"id_attr"`
	DisplayNameAttr string `json:"display_name_attr"`
	EmailAttr       string `json:"email_attr"`
	// Groups: searched under GroupBaseDN with GroupFilter ({dn} = the user's
	// DN), or the user's memberOf values when GroupBaseDN is "".
	GroupBaseDN string `json:"group_base_dn"`
	GroupFilter string `json:"group_filter"`
	// Order of the shared username and password form.
	Order string `json:"order"`
	Accounts
}

// Defaults fills in empty values.
func (s *Settings) Defaults() {
	if s.LocalLogin == "" {
		s.LocalLogin = LocalEveryone
	}
	o := &s.OIDC
	if len(o.Scopes) == 0 {
		o.Scopes = []string{"openid", "profile", "email"}
	}
	if o.Label == "" {
		o.Label = "single sign-on"
	}
	if o.UsernameClaim == "" {
		o.UsernameClaim = "preferred_username"
	}
	if o.GroupsClaim == "" {
		o.GroupsClaim = "groups"
	}
	l := &s.LDAP
	if l.Security == "" {
		l.Security = SecurityLDAPS
	}
	if l.UsernameAttr == "" {
		l.UsernameAttr = "uid"
	}
	if l.UserFilter == "" {
		l.UserFilter = "(objectClass=person)"
	}
	if l.IDAttr == "" {
		l.IDAttr = "entryUUID"
	}
	if l.DisplayNameAttr == "" {
		l.DisplayNameAttr = "cn"
	}
	if l.EmailAttr == "" {
		l.EmailAttr = "mail"
	}
	if l.GroupFilter == "" {
		l.GroupFilter = "(|(member={dn})(uniqueMember={dn}))"
	}
	if l.Order == "" {
		l.Order = OrderLocalFirst
	}
	for _, a := range []*Accounts{&o.Accounts, &l.Accounts} {
		if a.DefaultRole == "" {
			a.DefaultRole = "viewer"
			a.DefaultRestricted = true
		}
	}
}

// Load reads the settings from the settings table (missing = defaults, all off).
func Load(kv map[string]string) Settings {
	var s Settings
	if raw := kv[SettingKey]; raw != "" {
		_ = json.Unmarshal([]byte(raw), &s)
	}
	s.Defaults()
	return s
}

// Encode is the value stored under SettingKey.
func (s Settings) Encode() string {
	b, _ := json.Marshal(s)
	return string(b)
}

// Validate checks the settings and trims them. Errors are shown to the admin.
func (s *Settings) Validate() error {
	s.Defaults()
	if s.LocalLogin != LocalEveryone && s.LocalLogin != LocalAdmins {
		return errors.New("password sign-in must be everyone or admins")
	}
	if err := s.OIDC.validate(); err != nil {
		return fmt.Errorf("OpenID Connect: %w", err)
	}
	if err := s.LDAP.validate(); err != nil {
		return fmt.Errorf("LDAP: %w", err)
	}
	return nil
}

func trim(ps ...*string) {
	for _, p := range ps {
		*p = strings.TrimSpace(*p)
	}
}

func tooLong(max int, vs ...string) bool {
	for _, v := range vs {
		if len(v) > max {
			return true
		}
	}
	return false
}

func (a *Accounts) validate() error {
	trim(&a.RequiredGroup, &a.AdminGroup, &a.OperatorGroup)
	switch a.DefaultRole {
	case "admin":
		// a new account as admin from any identity server account is too easy to get wrong
		return errors.New("new accounts can be operator or viewer; use an admin group for admins")
	case "operator", "viewer":
	default:
		return errors.New("the role of new accounts must be operator or viewer")
	}
	if tooLong(512, a.RequiredGroup, a.AdminGroup, a.OperatorGroup) {
		return errors.New("a group name is too long")
	}
	return nil
}

func (o *OIDCConfig) validate() error {
	trim(&o.Issuer, &o.ClientID, &o.Label, &o.UsernameClaim, &o.GroupsClaim)
	o.Issuer = strings.TrimRight(o.Issuer, "/")
	if tooLong(512, o.Issuer, o.ClientID, o.UsernameClaim, o.GroupsClaim) || len(o.ClientSecret) > 1024 {
		return errors.New("one of the values is too long")
	}
	if utf8.RuneCountInString(o.Label) > 40 {
		return errors.New("the button label is at most 40 characters")
	}
	scopes := []string{"openid"}
	for _, sc := range o.Scopes {
		for _, f := range strings.Fields(sc) {
			if !slices.Contains(scopes, f) {
				scopes = append(scopes, f)
			}
		}
	}
	if len(scopes) > 20 {
		return errors.New("at most 20 scopes")
	}
	o.Scopes = scopes
	if err := o.Accounts.validate(); err != nil {
		return err
	}
	if o.Issuer != "" {
		if err := CheckIssuer(o.Issuer); err != nil {
			return err
		}
	}
	if !o.Enabled {
		return nil
	}
	if o.Issuer == "" || o.ClientID == "" {
		return errors.New("issuer URL and client ID are needed")
	}
	return nil
}

// CheckIssuer requires https, or http to a loopback address (a provider on
// the same host, and tests): the client secret and the user's tokens travel
// on this connection.
func CheckIssuer(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return errors.New("the issuer must be a URL like https://auth.example.com/application/o/craterium/")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !loopbackHost(u.Hostname()) {
			return errors.New("the issuer must use https (http only for localhost)")
		}
	default:
		return errors.New("the issuer must use https")
	}
	return nil
}

func loopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func (l *LDAPConfig) validate() error {
	trim(&l.URL, &l.BindDN, &l.BaseDN, &l.UserFilter, &l.DNTemplate, &l.UsernameAttr, &l.IDAttr,
		&l.DisplayNameAttr, &l.EmailAttr, &l.GroupBaseDN, &l.GroupFilter, &l.CACert)
	if tooLong(1024, l.URL, l.BindDN, l.BaseDN, l.UserFilter, l.DNTemplate, l.GroupBaseDN, l.GroupFilter, l.BindPassword) ||
		tooLong(64, l.UsernameAttr, l.IDAttr, l.DisplayNameAttr, l.EmailAttr) || len(l.CACert) > 64<<10 {
		return errors.New("one of the values is too long")
	}
	for _, a := range []string{l.UsernameAttr, l.IDAttr, l.DisplayNameAttr, l.EmailAttr} {
		if !attrName(a) {
			return fmt.Errorf("%q is not an attribute name", a)
		}
	}
	switch l.Security {
	case SecurityLDAPS, SecurityStartTLS, SecurityNone:
	default:
		return errors.New("security must be ldaps, starttls or none")
	}
	if l.Order != OrderLocalFirst && l.Order != OrderLDAPFirst {
		return errors.New("order must be local_first or ldap_first")
	}
	if l.CACert != "" {
		if !x509.NewCertPool().AppendCertsFromPEM([]byte(l.CACert)) {
			return errors.New("the CA certificate is not a PEM certificate")
		}
	}
	for name, f := range map[string]string{"user filter": l.UserFilter, "group filter": l.GroupFilter} {
		if !strings.HasPrefix(f, "(") || !strings.HasSuffix(f, ")") {
			return fmt.Errorf("the %s must be in parentheses, like (objectClass=person)", name)
		}
	}
	if l.DNTemplate != "" && strings.Count(l.DNTemplate, "{username}") != 1 {
		return errors.New("the bind DN template must contain {username} once")
	}
	if err := l.Accounts.validate(); err != nil {
		return err
	}
	if l.URL != "" {
		if _, err := l.endpoint(); err != nil {
			return err
		}
	}
	if !l.Enabled {
		return nil
	}
	if l.URL == "" {
		return errors.New("the server URL is needed")
	}
	if l.DNTemplate == "" && (l.BaseDN == "" || l.BindDN == "") {
		return errors.New("a search base and a service account are needed, or a bind DN template")
	}
	return nil
}

// attrName: an LDAP attribute description (letters, digits, hyphens; or an OID).
func attrName(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == ';') {
			return false
		}
	}
	return true
}

// Public is what GET /settings/sso shows: secrets only as "set".
type Public struct {
	Settings
	OIDCSecretSet bool `json:"oidc_client_secret_set"`
	LDAPSecretSet bool `json:"ldap_bind_password_set"`
}

// Redacted hides the secrets.
func (s Settings) Redacted() Public {
	p := Public{Settings: s, OIDCSecretSet: s.OIDC.ClientSecret != "", LDAPSecretSet: s.LDAP.BindPassword != ""}
	p.OIDC.ClientSecret = ""
	p.LDAP.BindPassword = ""
	return p
}
