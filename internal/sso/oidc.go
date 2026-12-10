package sso

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// Flow is one sign-in on its way through the identity server: what the
// callback needs to finish it. It lives on the panel (never in the browser)
// and is used once.
type Flow struct {
	State    string
	Nonce    string
	Verifier string // PKCE
	// Issuer and ClientID the flow started with: a settings change in between
	// fails the callback instead of mixing two configurations.
	Issuer   string
	ClientID string
	Redirect string
	// Next is the panel path to open afterwards.
	Next string
	// LinkUser is set when a signed-in user links their account.
	LinkUser string
	Created  time.Time
}

// FlowTTL is how long a started sign-in can be finished.
const FlowTTL = 10 * time.Minute

// Flows holds started sign-ins, keyed by state.
type Flows struct {
	mu  sync.Mutex
	m   map[string]*Flow
	max int
}

// NewFlows keeps at most max started sign-ins (the oldest go first).
func NewFlows(max int) *Flows { return &Flows{m: map[string]*Flow{}, max: max} }

func (f *Flows) put(fl *Flow) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now()
	for k, v := range f.m {
		if now.Sub(v.Created) > FlowTTL {
			delete(f.m, k)
		}
	}
	for len(f.m) >= f.max {
		var oldest string
		for k, v := range f.m {
			if oldest == "" || v.Created.Before(f.m[oldest].Created) {
				oldest = k
			}
		}
		delete(f.m, oldest)
	}
	f.m[fl.State] = fl
}

// Take returns and forgets the flow of state, so a callback works once.
func (f *Flows) Take(state string) (*Flow, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fl, ok := f.m[state]
	if !ok {
		return nil, false
	}
	delete(f.m, state)
	if time.Since(fl.Created) > FlowTTL {
		return nil, false
	}
	return fl, true
}

// SameState compares two state values in constant time.
func SameState(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func random() string {
	b := make([]byte, 32)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// OIDC talks to OpenID Connect providers. Discovery results are cached per
// issuer for an hour; the provider's signing keys are fetched again whenever a
// token names a key id not seen before (key rotation).
type OIDC struct {
	Client *http.Client
	Flows  *Flows
	// Now is the clock for token expiry (tests).
	Now func() time.Time

	mu       sync.Mutex
	provider *oidc.Provider
	issuer   string
	fetched  time.Time
}

// NewOIDC returns a client with a 10 s timeout per request.
func NewOIDC() *OIDC {
	return &OIDC{
		Client: &http.Client{Timeout: 10 * time.Second, Transport: http.DefaultTransport.(*http.Transport).Clone()},
		Flows:  NewFlows(2000),
	}
}

func (o *OIDC) ctx(ctx context.Context) context.Context {
	ctx = oidc.ClientContext(ctx, o.Client)
	return context.WithValue(ctx, oauth2.HTTPClient, o.Client)
}

// Provider returns the discovered provider of issuer, cached for an hour.
func (o *OIDC) Provider(ctx context.Context, issuer string) (*oidc.Provider, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.provider != nil && o.issuer == issuer && time.Since(o.fetched) < time.Hour {
		return o.provider, nil
	}
	// the provider keeps the client for its key set; the request itself is bounded by ctx
	p, err := oidc.NewProvider(o.ctx(ctx), issuer)
	if err != nil {
		return nil, discoveryError(err)
	}
	o.provider, o.issuer, o.fetched = p, issuer, time.Now()
	return p, nil
}

// Forget drops the cached provider (after a settings change).
func (o *OIDC) Forget() {
	o.mu.Lock()
	o.provider = nil
	o.mu.Unlock()
}

func discoveryError(err error) error {
	var mismatch *oidc.IssuerMismatchError
	if errors.As(err, &mismatch) {
		return fmt.Errorf("the provider calls itself %q; use exactly that as the issuer URL", mismatch.Discovered)
	}
	return fmt.Errorf("discovery at <issuer>/.well-known/openid-configuration failed: %v", err)
}

// Discovery is what "Test" shows.
type Discovery struct {
	Issuer           string   `json:"issuer"`
	AuthEndpoint     string   `json:"authorization_endpoint"`
	TokenEndpoint    string   `json:"token_endpoint"`
	UserInfoEndpoint string   `json:"userinfo_endpoint"`
	Scopes           []string `json:"scopes_supported"`
	PKCE             []string `json:"code_challenge_methods_supported"`
	SigningAlgs      []string `json:"id_token_signing_alg_values_supported"`
	// Warnings: things that will not work with this provider.
	Warnings []string `json:"warnings"`
}

// Discover fetches the provider's metadata without caching it.
func (o *OIDC) Discover(ctx context.Context, issuer string) (*Discovery, error) {
	if err := CheckIssuer(issuer); err != nil {
		return nil, err
	}
	p, err := oidc.NewProvider(o.ctx(ctx), issuer)
	if err != nil {
		return nil, discoveryError(err)
	}
	var d Discovery
	if err := p.Claims(&d); err != nil {
		return nil, err
	}
	d.Warnings = []string{}
	if len(d.PKCE) > 0 && !slices.Contains(d.PKCE, "S256") {
		d.Warnings = append(d.Warnings, "The provider does not list PKCE with S256; sign-in may fail.")
	}
	if !strings.HasPrefix(d.TokenEndpoint, "https://") && !strings.HasPrefix(issuer, "http://") {
		d.Warnings = append(d.Warnings, "The token endpoint is not https.")
	}
	return &d, nil
}

func (o *OIDC) oauth(p *oidc.Provider, c OIDCConfig, redirect string) *oauth2.Config {
	return &oauth2.Config{
		ClientID: c.ClientID, ClientSecret: c.ClientSecret,
		Endpoint: p.Endpoint(), RedirectURL: redirect, Scopes: c.Scopes,
	}
}

// Start begins a sign-in: it stores the flow and returns the provider URL to
// send the browser to, and the state the browser must bring back.
func (o *OIDC) Start(ctx context.Context, c OIDCConfig, redirect, next, linkUser string) (authURL, state string, err error) {
	p, err := o.Provider(ctx, c.Issuer)
	if err != nil {
		return "", "", err
	}
	fl := &Flow{
		State: random(), Nonce: random(), Verifier: oauth2.GenerateVerifier(),
		Issuer: c.Issuer, ClientID: c.ClientID, Redirect: redirect,
		Next: next, LinkUser: linkUser, Created: time.Now(),
	}
	o.Flows.put(fl)
	u := o.oauth(p, c, redirect).AuthCodeURL(fl.State, oidc.Nonce(fl.Nonce), oauth2.S256ChallengeOption(fl.Verifier))
	return u, fl.State, nil
}

// ErrSignIn wraps everything that makes a callback fail on the provider's
// side or in the token (the detail goes to the log, not to the browser).
var ErrSignIn = errors.New("sign-in failed")

// Finish exchanges the code, verifies the ID token (signature against the
// provider's keys, issuer, audience, expiry, nonce) and returns the identity.
func (o *OIDC) Finish(ctx context.Context, c OIDCConfig, fl *Flow, code string) (*Identity, error) {
	if fl.Issuer != c.Issuer || fl.ClientID != c.ClientID {
		return nil, fmt.Errorf("%w: the settings changed during the sign-in", ErrSignIn)
	}
	p, err := o.Provider(ctx, c.Issuer)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrSignIn, err)
	}
	tok, err := o.oauth(p, c, fl.Redirect).Exchange(o.ctx(ctx), code, oauth2.VerifierOption(fl.Verifier))
	if err != nil {
		return nil, fmt.Errorf("%w: token exchange: %v", ErrSignIn, err)
	}
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		return nil, fmt.Errorf("%w: the token response has no ID token (is the openid scope allowed?)", ErrSignIn)
	}
	vc := &oidc.Config{ClientID: c.ClientID, Now: o.Now}
	idt, err := p.Verifier(vc).Verify(ctx, raw)
	if err != nil {
		return nil, fmt.Errorf("%w: ID token: %v", ErrSignIn, err)
	}
	if !SameState(idt.Nonce, fl.Nonce) {
		return nil, fmt.Errorf("%w: ID token: nonce does not match", ErrSignIn)
	}
	claims := map[string]any{}
	if err := idt.Claims(&claims); err != nil {
		return nil, fmt.Errorf("%w: ID token claims: %v", ErrSignIn, err)
	}
	// several audiences: the token must name us as the authorized party
	if len(idt.Audience) > 1 {
		if azp, _ := claims["azp"].(string); azp != c.ClientID {
			return nil, fmt.Errorf("%w: ID token: azp %q is not this client", ErrSignIn, azp)
		}
	}
	id := &Identity{Provider: "oidc", Issuer: c.Issuer, Subject: idt.Subject}
	if id.Subject == "" {
		return nil, fmt.Errorf("%w: ID token without sub", ErrSignIn)
	}
	fill(id, claims, c)
	// some providers send groups, email or the username only from userinfo
	if (id.Username == "" || id.Email == "" || claims[c.GroupsClaim] == nil) && p.UserInfoEndpoint() != "" {
		ui, err := p.UserInfo(o.ctx(ctx), oauth2.StaticTokenSource(tok))
		if err == nil && ui.Subject == id.Subject {
			more := map[string]any{}
			if ui.Claims(&more) == nil {
				for k, v := range claims {
					more[k] = v // the signed ID token wins
				}
				fill(id, more, c)
			}
		}
	}
	return id, nil
}

func fill(id *Identity, claims map[string]any, c OIDCConfig) {
	id.Username = str(claims[c.UsernameClaim])
	id.Email = str(claims["email"])
	id.EmailVerified = truthy(claims["email_verified"])
	id.Name = str(claims["name"])
	id.Groups = strs(claims[c.GroupsClaim])
}

func str(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func truthy(v any) bool {
	switch t := v.(type) {
	case bool:
		return t
	case string:
		return strings.EqualFold(t, "true")
	}
	return false
}

// strs reads a claim that is a list of strings, or one string (some providers
// send a single group as a string, or space-separated).
func strs(v any) []string {
	switch t := v.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, e := range t {
			if s, ok := e.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		return strings.Fields(t)
	case json.RawMessage:
		var l []string
		_ = json.Unmarshal(t, &l)
		return l
	}
	return nil
}
