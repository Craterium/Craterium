package httpapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/Craterium/Craterium/internal/auth"
	"github.com/Craterium/Craterium/internal/store"
)

const ceremonyCookie = "crt_webauthn"

// waUser adapts a store.User to webauthn.User.
type waUser struct {
	u     *store.User
	creds []webauthn.Credential
}

func (w *waUser) WebAuthnID() []byte                         { return w.u.WebAuthnHandle }
func (w *waUser) WebAuthnName() string                       { return w.u.Username }
func (w *waUser) WebAuthnDisplayName() string                { return displayName(w.u) }
func (w *waUser) WebAuthnCredentials() []webauthn.Credential { return w.creds }

func displayName(u *store.User) string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Username
}

func (s *Server) loadWAUser(r *http.Request, u *store.User) (*waUser, error) {
	pks, err := s.store.Passkeys(r.Context(), u.ID)
	if err != nil {
		return nil, err
	}
	wu := &waUser{u: u}
	for _, pk := range pks {
		var c webauthn.Credential
		if err := json.Unmarshal([]byte(pk.Data), &c); err != nil {
			return nil, err
		}
		wu.creds = append(wu.creds, c)
	}
	return wu, nil
}

// webAuthn is built per request because the public URL can change in the panel.
func (s *Server) webAuthn(r *http.Request) (*webauthn.WebAuthn, error) {
	pub, err := url.Parse(s.publicURL(r))
	if err != nil {
		return nil, err
	}
	e, err := s.settings(r.Context())
	if err != nil {
		return nil, err
	}
	return webauthn.New(&webauthn.Config{
		RPID:          pub.Hostname(),
		RPDisplayName: e.InstanceName,
		RPOrigins:     s.allowedOrigins(r),
	})
}

// ---- ceremony state between begin and finish ----

type ceremony struct {
	data   *webauthn.SessionData
	userID string // empty for discoverable login
	until  time.Time
}

type ceremonyStore struct {
	mu        sync.Mutex
	m         map[string]ceremony
	lastSweep time.Time
}

// maxCeremonies bounds the store: beginning a passkey login needs no account,
// so anyone can add entries.
const maxCeremonies = 10000

func newCeremonyStore() *ceremonyStore { return &ceremonyStore{m: map[string]ceremony{}} }

func (c *ceremonyStore) put(v ceremony) string {
	id, _ := auth.NewToken("")
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if now.Sub(c.lastSweep) > 10*time.Second || len(c.m) >= maxCeremonies {
		c.lastSweep = now
		for k, e := range c.m {
			if now.After(e.until) {
				delete(c.m, k)
			}
		}
	}
	// still full: drop an arbitrary entry (map order is random), so a flood
	// cannot lock everyone out for the whole ceremony lifetime
	for k := range c.m {
		if len(c.m) < maxCeremonies {
			break
		}
		delete(c.m, k)
	}
	c.m[id] = v
	return id
}

func (c *ceremonyStore) take(id string) (ceremony, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v, ok := c.m[id]
	delete(c.m, id)
	if !ok || time.Now().After(v.until) {
		return ceremony{}, false
	}
	return v, true
}

func (s *Server) startCeremony(w http.ResponseWriter, r *http.Request, data *webauthn.SessionData, userID string) {
	id := s.ceremonies.put(ceremony{data: data, userID: userID, until: time.Now().Add(5 * time.Minute)})
	http.SetCookie(w, &http.Cookie{Name: ceremonyCookie, Value: id, Path: "/api/v1/", MaxAge: 300, HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteStrictMode})
}

func (s *Server) finishCeremony(w http.ResponseWriter, r *http.Request) (ceremony, bool) {
	c, err := r.Cookie(ceremonyCookie)
	http.SetCookie(w, &http.Cookie{Name: ceremonyCookie, Value: "", Path: "/api/v1/", MaxAge: -1, HttpOnly: true, Secure: s.secure(r), SameSite: http.SameSiteStrictMode})
	if err != nil {
		return ceremony{}, false
	}
	return s.ceremonies.take(c.Value)
}

// ---- registration (signed in) ----

func (s *Server) passkeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	wa, err := s.webAuthn(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	wu, err := s.loadWAUser(r, userFrom(r))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var exclude []protocol.CredentialDescriptor
	for _, c := range wu.creds {
		exclude = append(exclude, c.Descriptor())
	}
	creation, data, err := wa.BeginRegistration(wu,
		webauthn.WithResidentKeyRequirement(protocol.ResidentKeyRequirementRequired),
		webauthn.WithExclusions(exclude),
	)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.startCeremony(w, r, data, wu.u.ID)
	writeJSON(w, http.StatusOK, creation)
}

func (s *Server) passkeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	cer, ok := s.finishCeremony(w, r)
	if !ok || cer.userID != u.ID {
		problem(w, http.StatusConflict, "Passkey setup expired. Try again.")
		return
	}
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" {
		name = "Passkey"
	}
	if utf8.RuneCountInString(name) > 64 {
		problem(w, http.StatusUnprocessableEntity, "Name is too long (64 characters max).")
		return
	}
	wa, err := s.webAuthn(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	wu, err := s.loadWAUser(r, u)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	cred, err := wa.FinishRegistration(wu, *cer.data, r)
	if err != nil {
		problem(w, http.StatusBadRequest, "The passkey could not be verified: "+webauthnErr(err))
		return
	}
	data, _ := json.Marshal(cred)
	pk := &store.Passkey{ID: store.NewID(), UserID: u.ID, Name: name, CredentialID: cred.ID, Data: string(data)}
	if err := s.store.CreatePasskey(r.Context(), pk); errors.Is(err, store.ErrConflict) {
		problem(w, http.StatusConflict, "This passkey is already registered.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), u.ID, "passkey.added", pk.ID, name)
	pk.CreatedAt = time.Now().UTC()
	writeJSON(w, http.StatusCreated, pk)
}

func (s *Server) listPasskeys(w http.ResponseWriter, r *http.Request) {
	pks, err := s.store.Passkeys(r.Context(), userFrom(r).ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, pks)
}

func (s *Server) deletePasskey(w http.ResponseWriter, r *http.Request) {
	u := userFrom(r)
	id := chi.URLParam(r, "id")
	if err := s.store.DeletePasskey(r.Context(), u.ID, id); errors.Is(err, store.ErrNotFound) {
		problem(w, http.StatusNotFound, "Passkey not found.")
		return
	} else if err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), u.ID, "passkey.removed", id, "")
	w.WriteHeader(http.StatusNoContent)
}

// ---- passwordless login ----

func (s *Server) passkeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	if !s.loginLimit.Allow("pkbegin:" + truncatedIP(r)) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	wa, err := s.webAuthn(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	assertion, data, err := wa.BeginDiscoverableLogin(webauthn.WithUserVerification(protocol.VerificationRequired))
	if err != nil {
		s.internal(w, r, err)
		return
	}
	s.startCeremony(w, r, data, "")
	writeJSON(w, http.StatusOK, assertion)
}

func (s *Server) passkeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	if !s.loginLimit.Allow("ip:" + truncatedIP(r)) {
		problem(w, http.StatusTooManyRequests, "Too many attempts. Wait a minute and try again.")
		return
	}
	cer, ok := s.finishCeremony(w, r)
	if !ok || cer.userID != "" {
		problem(w, http.StatusConflict, "Sign-in expired. Try again.")
		return
	}
	wa, err := s.webAuthn(r)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	var found *waUser
	cred, err := wa.FinishDiscoverableLogin(func(rawID, userHandle []byte) (webauthn.User, error) {
		u, err := s.store.UserByWebAuthnHandle(r.Context(), userHandle)
		if err != nil {
			return nil, err
		}
		wu, err := s.loadWAUser(r, u)
		if err != nil {
			return nil, err
		}
		for _, c := range wu.creds {
			if bytes.Equal(c.ID, rawID) {
				found = wu
				return wu, nil
			}
		}
		return nil, errors.New("unknown credential")
	}, *cer.data, r)
	if err != nil || found == nil {
		problem(w, http.StatusUnauthorized, "This passkey is not registered here.")
		return
	}
	if cred.Authenticator.CloneWarning {
		s.log.Warn("passkey clone warning", "user", found.u.Username)
	}
	if c, err := s.ssoSettings(r.Context()); err != nil {
		s.internal(w, r, err)
		return
	} else if !localAllowed(c, found.u) {
		problem(w, http.StatusForbidden, "Passkeys and passwords are for admins only here. "+ssoHint(c))
		return
	}
	data, _ := json.Marshal(cred)
	_ = s.store.UpdatePasskeyAfterLogin(r.Context(), cred.ID, string(data))
	if err := s.startSessionVia(w, r, found.u.ID, false, methodPasskey); err != nil {
		s.internal(w, r, err)
		return
	}
	s.noteLogin(r.Context(), found.u, truncatedIP(r))
	s.store.Audit(r.Context(), found.u.ID, "login", "passkey", truncatedIP(r))
	s.respondMe(w, r, found.u)
}

func webauthnErr(err error) string {
	var pe *protocol.Error
	if errors.As(err, &pe) && pe.DevInfo != "" {
		return pe.DevInfo
	}
	return err.Error()
}
