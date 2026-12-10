// Package ssotest is an in-process OpenID Connect provider for tests:
// discovery, JWKS, an authorization endpoint that consents at once, a token
// endpoint that checks PKCE and the client, and userinfo. Knobs on Provider
// make it misbehave (wrong key, audience, nonce, expiry). Not for production.
package ssotest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"
)

// User is who signs in at the provider.
type User struct {
	Subject       string
	Username      string
	Email         string
	EmailVerified bool
	Name          string
	Groups        []string
}

// Provider is a fake OpenID Connect provider.
type Provider struct {
	*httptest.Server
	ClientID     string
	ClientSecret string

	mu   sync.Mutex
	keys []key // keys[0] signs; all are published
	// User signs in at the next authorization request.
	User User
	// misbehaviour for the next tokens
	Audience     []string // "" = the client id
	Nonce        *string  // nil = the one from the authorization request
	Expiry       time.Duration
	SignWithKey  *ecdsa.PrivateKey // a key not in the JWKS
	Issuer       string            // "" = the server URL
	GroupsInInfo bool              // groups only from userinfo
	// Codes counts issued codes; Tokens counts successful token requests.
	Codes, Tokens int

	codes map[string]grant
}

type key struct {
	id   string
	priv *ecdsa.PrivateKey
}

type grant struct {
	clientID, redirect, nonce, challenge string
	user                                 User
}

// New starts a provider with one signing key.
func New(clientID, clientSecret string) *Provider {
	p := &Provider{ClientID: clientID, ClientSecret: clientSecret, codes: map[string]grant{}, Expiry: 5 * time.Minute}
	p.Rotate()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", p.discovery)
	mux.HandleFunc("GET /jwks", p.jwks)
	mux.HandleFunc("GET /authorize", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("GET /userinfo", p.userinfo)
	p.Server = httptest.NewServer(mux)
	return p
}

// Rotate adds a new signing key in front; the old ones stay published.
func (p *Provider) Rotate() {
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	p.mu.Lock()
	p.keys = append([]key{{id: fmt.Sprintf("k%d", len(p.keys)+1), priv: priv}}, p.keys...)
	p.mu.Unlock()
}

// DropOldKeys unpublishes every key but the newest.
func (p *Provider) DropOldKeys() {
	p.mu.Lock()
	p.keys = p.keys[:1]
	p.mu.Unlock()
}

func (p *Provider) discovery(w http.ResponseWriter, r *http.Request) {
	u := p.URL
	writeJSON(w, map[string]any{
		"issuer":                                u,
		"authorization_endpoint":                u + "/authorize",
		"token_endpoint":                        u + "/token",
		"userinfo_endpoint":                     u + "/userinfo",
		"jwks_uri":                              u + "/jwks",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"ES256"},
		"code_challenge_methods_supported":      []string{"S256"},
		"scopes_supported":                      []string{"openid", "profile", "email", "groups"},
	})
}

func (p *Provider) jwks(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var set jose.JSONWebKeySet
	for _, k := range p.keys {
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: &k.priv.PublicKey, KeyID: k.id, Algorithm: "ES256", Use: "sig"})
	}
	writeJSON(w, set)
}

func random() string {
	b := make([]byte, 16)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// authorize consents at once and sends the browser back with a code.
func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if q.Get("client_id") != p.ClientID || q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
		http.Error(w, "bad authorization request", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	code := random()
	p.codes[code] = grant{clientID: q.Get("client_id"), redirect: q.Get("redirect_uri"), nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), user: p.User}
	p.Codes++
	p.mu.Unlock()
	back, _ := url.Parse(q.Get("redirect_uri"))
	v := back.Query()
	v.Set("code", code)
	v.Set("state", q.Get("state"))
	back.RawQuery = v.Encode()
	http.Redirect(w, r, back.String(), http.StatusFound)
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	id, secret, ok := r.BasicAuth()
	if ok {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if id != p.ClientID || secret != p.ClientSecret {
		w.WriteHeader(http.StatusUnauthorized)
		writeJSON(w, map[string]string{"error": "invalid_client"})
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	code := r.PostForm.Get("code")
	g, ok := p.codes[code]
	delete(p.codes, code) // single use
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || g.redirect != r.PostForm.Get("redirect_uri") || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]string{"error": "invalid_grant"})
		return
	}
	iss := p.Issuer
	if iss == "" {
		iss = p.URL
	}
	var aud any = p.ClientID
	if len(p.Audience) > 0 {
		aud = p.Audience
	}
	nonce := g.nonce
	if p.Nonce != nil {
		nonce = *p.Nonce
	}
	now := time.Now()
	claims := map[string]any{
		"iss": iss, "sub": g.user.Subject, "aud": aud, "nonce": nonce,
		"iat": now.Unix(), "exp": now.Add(p.Expiry).Unix(),
		"preferred_username": g.user.Username, "email": g.user.Email, "email_verified": g.user.EmailVerified,
		"name": g.user.Name,
	}
	if !p.GroupsInInfo {
		claims["groups"] = g.user.Groups
	}
	k := p.keys[0]
	priv, kid := k.priv, k.id
	if p.SignWithKey != nil {
		priv = p.SignWithKey
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: priv}, (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", kid))
	if err != nil {
		panic(err)
	}
	payload, _ := json.Marshal(claims)
	jws, err := signer.Sign(payload)
	if err != nil {
		panic(err)
	}
	raw, _ := jws.CompactSerialize()
	access := "at-" + random()
	p.codes["access:"+access] = g
	p.Tokens++
	writeJSON(w, map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": 300, "id_token": raw})
}

func (p *Provider) userinfo(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	defer p.mu.Unlock()
	tok := r.Header.Get("Authorization")
	if len(tok) < 8 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	g, ok := p.codes["access:"+tok[7:]]
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	writeJSON(w, map[string]any{"sub": g.user.Subject, "groups": g.user.Groups, "email": g.user.Email,
		"email_verified": g.user.EmailVerified, "preferred_username": g.user.Username})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
