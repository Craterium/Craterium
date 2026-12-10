package httpapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"

	"github.com/Craterium/Craterium/internal/federation"
	"github.com/Craterium/Craterium/internal/store"
)

// Shared servers, the side that runs the server (docs/decisions.md, "Shared
// servers"). An admin makes a share code for one server with a ceiling of
// rights; another panel's admin pastes it there, and that panel claims it
// once (POST /federation/claim) for a credential. With the credential the
// other panel calls this panel's normal server routes for that one server,
// as a principal "share X": a restricted user with no rights of its own
// whose rights are the share's ceiling intersected with what the other panel
// says its signed-in user may do (federation.HeaderRights). Nothing reaches
// this panel unasked: there is no endpoint to offer or request a share.

const (
	maxSharesPerServer = 20
	maxShareLabel      = 64
	shareTouchEvery    = time.Minute
)

// shareCodeHours and shareExpiryDays are what the UI offers.
var (
	shareCodeHours  = []int{1, 24, 72, 168}
	shareExpiryDays = []int{0, 1, 7, 30, 90, 365}
)

// sharePrincipal is the other panel acting through a claimed share.
type sharePrincipal struct {
	id       string
	serverID string
	label    string
	remote   string // the other panel's name
	user     string // its signed-in user, as it says (audit only)
	// forward: the rights the other panel's user has there; nil = not sent
	forward []string
}

func shareFromCtx(ctx context.Context) *sharePrincipal {
	p, _ := ctx.Value(ctxShare).(*sharePrincipal)
	return p
}

// shareRights lists what principal p may do on v now: the share as it is
// stored (it may have been changed or revoked since the request began),
// within federation.SharableRights and what the other panel forwarded, with
// files.write and plugins only on Docker servers as for grants.
func (s *Server) shareRights(ctx context.Context, p *sharePrincipal, v *store.Server) []string {
	if v == nil || v.ID != p.serverID {
		return []string{}
	}
	sh, err := s.store.Share(context.WithoutCancel(ctx), p.id)
	if err != nil || !sh.Claimed() || sh.Paused || sh.Expired(time.Now()) {
		return []string{}
	}
	out := []string{}
	for _, r := range sh.Rights {
		if !slices.Contains(federation.SharableRights, r) || (p.forward != nil && !slices.Contains(p.forward, r)) {
			continue
		}
		if grantHas(sh.Rights, v, r) {
			out = append(out, r)
		}
	}
	// files.write implies secrets, as for users (userCan)
	if slices.Contains(out, store.RightFilesWrite) && !slices.Contains(out, store.RightSecrets) {
		out = store.NormalizeRights(append(out, store.RightSecrets))
	}
	return out
}

// shareCancels ends a share's open requests and WebSockets when it is
// revoked, paused or its rights change.
type shareCancels struct {
	mu sync.Mutex
	n  uint64
	m  map[string]map[uint64]context.CancelFunc
}

func (c *shareCancels) add(id string, cancel context.CancelFunc) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]map[uint64]context.CancelFunc{}
	}
	if c.m[id] == nil {
		c.m[id] = map[uint64]context.CancelFunc{}
	}
	c.n++
	k := c.n
	c.m[id][k] = cancel
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.m[id], k)
		if len(c.m[id]) == 0 {
			delete(c.m, id)
		}
	}
}

func (c *shareCancels) cancel(id string) {
	c.mu.Lock()
	list := c.m[id]
	delete(c.m, id)
	c.mu.Unlock()
	for _, f := range list {
		f()
	}
}

func shareProblem(w http.ResponseWriter, status int, state, detail string) {
	w.Header().Set(federation.HeaderShare, state)
	problem(w, status, detail)
}

// shareAuth authenticates a request that carries a share credential. Like
// API tokens it never falls back to a cookie, and failures are limited per
// address.
func (s *Server) shareAuth(w http.ResponseWriter, r *http.Request, next http.Handler) {
	w.Header().Set(federation.HeaderVersion, strconv.Itoa(federation.Version))
	ip := truncatedIP(r)
	if s.tokenLimit.Exhausted(ip) {
		w.Header().Set("Retry-After", "30")
		problem(w, http.StatusTooManyRequests, "Too many requests with a wrong credential. Wait a minute and try again.")
		return
	}
	v, err := strconv.Atoi(r.Header.Get(federation.HeaderVersion))
	if err != nil || !federation.Supports(v) {
		w.Header().Set(federation.HeaderSupported, strconv.Itoa(federation.MinVersion)+"-"+strconv.Itoa(federation.Version))
		problem(w, http.StatusBadRequest, "This panel shares servers with federation version "+strconv.Itoa(federation.MinVersion)+" to "+
			strconv.Itoa(federation.Version)+". Update the older of the two panels.")
		return
	}
	_, cred, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	cred = strings.TrimSpace(cred)
	sh, err := s.store.ShareByCredential(r.Context(), federation.Hash(cred))
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.internal(w, r, err)
			return
		}
		s.tokenLimit.Allow(ip)
		shareProblem(w, http.StatusUnauthorized, federation.StateRevoked, "The owner stopped sharing this server.")
		return
	}
	if sh.Expired(time.Now()) {
		shareProblem(w, http.StatusUnauthorized, federation.StateExpired, "This share has expired. Ask the owner for a new code.")
		return
	}
	p := &sharePrincipal{id: sh.ID, serverID: sh.ServerID, label: sh.Label, remote: sh.RemoteName}
	if reason := shareBlocked(r, sh); reason != "" {
		problem(w, http.StatusForbidden, reason)
		return
	}
	// leaving a paused share is allowed: the other panel removes it
	if sh.Paused && !(r.Method == http.MethodDelete && r.URL.Path == "/api/v1/federation/share") {
		shareProblem(w, http.StatusForbidden, federation.StatePaused, "The owner paused sharing this server.")
		return
	}
	if h, ok := r.Header[http.CanonicalHeaderKey(federation.HeaderRights)]; ok {
		p.forward = []string{}
		for _, x := range strings.Split(strings.Join(h, ","), ",") {
			p.forward = append(p.forward, strings.TrimSpace(x))
		}
		p.forward = store.NormalizeRights(p.forward)
	}
	p.user = oneLine(r.Header.Get(federation.HeaderUser), 64)
	if sh.LastUsedAt == nil || time.Since(*sh.LastUsedAt) > shareTouchEvery || (p.user != "" && p.user != sh.RemoteUser) {
		if err := s.store.TouchShare(r.Context(), sh.ID, p.user); err != nil {
			s.log.Warn("touch share", "share", sh.ID, "err", err)
		}
	}
	who := sh.RemoteName
	if p.user != "" {
		who += ", " + p.user
	}
	name := p.user
	if name == "" {
		name = "Shared"
	}
	// no local user: audit entries carry no user id, and "via" names the share
	u := &store.User{Username: "share", DisplayName: name + " (" + sh.RemoteName + ")", Role: store.RoleViewer, Restricted: true}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	defer s.shareConns.add(sh.ID, cancel)()
	ctx = context.WithValue(ctx, ctxUser, u)
	ctx = context.WithValue(ctx, ctxShare, p)
	ctx = store.WithAuditVia(ctx, "share "+sh.Label+" ("+who+")")
	next.ServeHTTP(w, r.WithContext(ctx))
}

// shareBlocked says why a share may not call this endpoint ("" = it may):
// its own status and the routes of federation.Allowed on its one server.
func shareBlocked(r *http.Request, sh *store.Share) string {
	p := r.URL.Path
	if c := path.Clean(p); c != p {
		return "Shared servers need a canonical path."
	}
	if p == "/api/v1/federation/share" && (r.Method == http.MethodGet || r.Method == http.MethodDelete) {
		return ""
	}
	rest, ok := strings.CutPrefix(p, "/api/v1/servers/")
	if !ok {
		return "A shared server reaches only that server."
	}
	id, sub, _ := strings.Cut(rest, "/")
	if id != sh.ServerID {
		return "A shared server reaches only that server."
	}
	if !federation.Allowed(r.Method, sub) {
		return "This is not available for shared servers."
	}
	return ""
}

func oneLine(s string, max int) string {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s))
	if utf8.RuneCountInString(s) > max {
		s = string([]rune(s)[:max])
	}
	return s
}

// ---- public: what another panel needs before and for claiming ----

// GET /federation/info: the federation versions this panel speaks.
func (s *Server) federationInfo(w http.ResponseWriter, r *http.Request) {
	e, err := s.settings(r.Context())
	if err != nil {
		s.internal(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"federation": federation.Version, "min_federation": federation.MinVersion, "name": e.InstanceName, "version": s.version,
	})
}

const badShareCode = "This share code is not valid. It may have expired, been used already or been revoked. Ask the owner for a new one."

// dummyHash keeps a lookup of an unknown share as slow as a wrong secret.
var dummyHash = federation.Hash("craterium-no-such-share")

// POST /federation/claim {share_id, secret, name, url, federation}: no
// sign-in, rate limited per address and over all addresses. Answers the
// credential once; the code stops working.
func (s *Server) claimShare(w http.ResponseWriter, r *http.Request) {
	ip := truncatedIP(r)
	if !s.claimLimit.Allow(ip) || !s.claimGlobal.Allow("all") {
		w.Header().Set("Retry-After", "60")
		problem(w, http.StatusTooManyRequests, "Too many share codes tried. Wait a minute and try again.")
		return
	}
	var in struct {
		ShareID    string `json:"share_id"`
		Secret     string `json:"secret"`
		Name       string `json:"name"`
		URL        string `json:"url"`
		Federation int    `json:"federation"`
	}
	if !decode(w, r, &in) {
		return
	}
	w.Header().Set(federation.HeaderVersion, strconv.Itoa(federation.Version))
	if !federation.Supports(in.Federation) {
		w.Header().Set(federation.HeaderSupported, strconv.Itoa(federation.MinVersion)+"-"+strconv.Itoa(federation.Version))
		problem(w, http.StatusBadRequest, "The two panels run Craterium versions that cannot share servers with each other. Update the older one.")
		return
	}
	if !federation.ValidShareID(in.ShareID) || !federation.ValidSecret(in.Secret) {
		problem(w, http.StatusNotFound, badShareCode)
		return
	}
	hash := federation.Hash(in.Secret)
	sh, err := s.store.Share(r.Context(), in.ShareID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internal(w, r, err)
		return
	}
	want := dummyHash
	if sh != nil && sh.CodeHash != nil {
		want = sh.CodeHash
	}
	match := subtle.ConstantTimeCompare(want, hash) == 1
	now := time.Now()
	if sh == nil || !match || sh.CodeExpired(now) || sh.Paused {
		problem(w, http.StatusNotFound, badShareCode)
		return
	}
	v, err := s.store.Server(r.Context(), sh.ServerID)
	if err != nil {
		problem(w, http.StatusNotFound, badShareCode)
		return
	}
	cred, prefix, credHash := federation.NewCredential()
	name, remoteURL := oneLine(in.Name, 64), oneLine(in.URL, 256)
	if name == "" {
		name = "Another panel"
	}
	if err := s.store.ClaimShare(r.Context(), sh.ID, hash, credHash, prefix, name, remoteURL, now); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			problem(w, http.StatusNotFound, badShareCode)
			return
		}
		s.internal(w, r, err)
		return
	}
	e, _ := s.settings(r.Context())
	ctx := store.WithAuditVia(r.Context(), "share "+sh.Label+" ("+name+")")
	s.store.Audit(ctx, "", "share.claimed", v.ID, sh.Label+" by "+name+" "+remoteURL)
	writeJSON(w, http.StatusOK, map[string]any{
		"credential": cred, "share_id": sh.ID, "server_id": v.ID, "server_name": v.Name, "label": sh.Label, "rights": sh.Rights,
		"federation": federation.Version, "panel": map[string]string{"name": e.InstanceName, "version": s.version},
	})
}

// GET /federation/share: the share and its server as the other panel sees
// them; the other panel polls this.
func (s *Server) federationShare(w http.ResponseWriter, r *http.Request) {
	p := shareFromCtx(r.Context())
	if p == nil {
		problem(w, http.StatusUnauthorized, "Send a share credential.")
		return
	}
	sh, err := s.store.Share(r.Context(), p.id)
	if err != nil {
		shareProblem(w, http.StatusUnauthorized, federation.StateRevoked, "The owner stopped sharing this server.")
		return
	}
	v, err := s.store.Server(r.Context(), sh.ServerID)
	if err != nil {
		shareProblem(w, http.StatusUnauthorized, federation.StateRevoked, "The owner stopped sharing this server.")
		return
	}
	s.loadPlayerLimits(r.Context(), []*store.Server{v})
	e, _ := s.settings(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"share":      map[string]any{"id": sh.ID, "label": sh.Label, "rights": s.shareRights(r.Context(), &sharePrincipal{id: sh.ID, serverID: sh.ServerID}, v), "expires_at": sh.ExpiresAt},
		"server":     s.viewServerFor(r, v, s.nodeNames(r.Context())),
		"panel":      map[string]string{"name": e.InstanceName, "version": s.version},
		"federation": federation.Version,
	})
}

// DELETE /federation/share: the other panel removed the shared server.
func (s *Server) leaveShare(w http.ResponseWriter, r *http.Request) {
	p := shareFromCtx(r.Context())
	if p == nil {
		problem(w, http.StatusUnauthorized, "Send a share credential.")
		return
	}
	if err := s.store.DeleteShare(r.Context(), p.id); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), "", "share.left", p.serverID, p.label)
	// after the answer: this request is one of the share's own
	defer s.shareConns.cancel(p.id)
	w.WriteHeader(http.StatusNoContent)
}

// ---- admin API: the shares of a server ----

type shareView struct {
	*store.Share
	// Status: waiting (code not claimed yet), code_expired, active, paused, expired
	Status string `json:"status"`
}

func viewShare(sh *store.Share) shareView {
	now := time.Now()
	st := "active"
	switch {
	case !sh.Claimed() && sh.CodeExpired(now):
		st = "code_expired"
	case !sh.Claimed():
		st = "waiting"
	case sh.Expired(now):
		st = "expired"
	case sh.Paused:
		st = "paused"
	}
	return shareView{Share: sh, Status: st}
}

// GET /servers/{id}/shares
func (s *Server) listShares(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	list, err := s.store.Shares(r.Context(), v.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	out := make([]shareView, 0, len(list))
	for _, sh := range list {
		out = append(out, viewShare(sh))
	}
	writeJSON(w, http.StatusOK, map[string]any{"shares": out, "sharable": federation.SharableRights, "public_url": s.publicURL(r)})
}

// shareRightsIn checks a requested ceiling: sharable rights only, view
// always, secrets with files.write, no code rights on a native server.
func shareRightsIn(v *store.Server, in []string) ([]string, string) {
	for _, x := range in {
		if !slices.Contains(federation.SharableRights, x) {
			return nil, "This right cannot be shared: " + x + "."
		}
	}
	out := store.NormalizeRights(append(slices.Clone(in), store.RightView))
	if slices.Contains(out, store.RightFilesWrite) {
		out = store.NormalizeRights(append(out, store.RightSecrets))
	}
	if v.Runtime != "docker" {
		for _, x := range out {
			if slices.Contains(codeRights, x) {
				return nil, "This server runs natively, as the panel's own user: " + x + " would let the other panel place code this panel runs. Switch the server to Docker to share it."
			}
		}
	}
	return out, ""
}

// POST /servers/{id}/shares {label, rights, code_hours, expires_days}: the
// answer has the code, the only time it is shown.
func (s *Server) createShare(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	var in struct {
		Label       string   `json:"label"`
		Rights      []string `json:"rights"`
		CodeHours   int      `json:"code_hours"`
		ExpiresDays int      `json:"expires_days"`
	}
	if !decode(w, r, &in) {
		return
	}
	in.Label = strings.TrimSpace(in.Label)
	if in.Label == "" || utf8.RuneCountInString(in.Label) > maxShareLabel || strings.ContainsAny(in.Label, "\r\n\t") {
		problem(w, http.StatusUnprocessableEntity, "Give the share a name of up to 64 characters on one line, for example who it is for.")
		return
	}
	if in.CodeHours == 0 {
		in.CodeHours = 24
	}
	if !slices.Contains(shareCodeHours, in.CodeHours) {
		problem(w, http.StatusUnprocessableEntity, "The code can be valid for 1, 24, 72 or 168 hours.")
		return
	}
	if !slices.Contains(shareExpiryDays, in.ExpiresDays) {
		problem(w, http.StatusUnprocessableEntity, "The share can end after 1, 7, 30, 90 or 365 days, or never (0).")
		return
	}
	rights, msg := shareRightsIn(v, in.Rights)
	if msg != "" {
		problem(w, http.StatusUnprocessableEntity, msg)
		return
	}
	n, err := s.store.CountShares(r.Context(), v.ID)
	if err != nil {
		s.internal(w, r, err)
		return
	}
	if n >= maxSharesPerServer {
		problem(w, http.StatusConflict, "This server has 20 shares. Revoke some first.")
		return
	}
	secret := federation.NewSecret()
	now := time.Now().UTC().Truncate(time.Second)
	codeExp := now.Add(time.Duration(in.CodeHours) * time.Hour)
	sh := &store.Share{ID: store.NewID(), ServerID: v.ID, Label: in.Label, Rights: rights, CodeHash: federation.Hash(secret), CodeExpiresAt: &codeExp,
		CreatedBy: userFrom(r).ID}
	if in.ExpiresDays > 0 {
		exp := now.AddDate(0, 0, in.ExpiresDays)
		sh.ExpiresAt = &exp
	}
	if err := s.store.CreateShare(r.Context(), sh); err != nil {
		s.internal(w, r, err)
		return
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "share.created", v.ID, in.Label+": "+strings.Join(rights, ","))
	pub := s.publicURL(r)
	code := federation.Code{URL: strings.TrimRight(pub, "/"), ShareID: sh.ID, Secret: secret}.String()
	writeJSON(w, http.StatusCreated, map[string]any{"share": viewShare(sh), "code": code, "public_url": pub})
}

func (s *Server) loadShare(w http.ResponseWriter, r *http.Request, v *store.Server) *store.Share {
	sh, err := s.store.Share(r.Context(), chi.URLParam(r, "share"))
	if errors.Is(err, store.ErrNotFound) || (err == nil && sh.ServerID != v.ID) {
		problem(w, http.StatusNotFound, "No such share.")
		return nil
	}
	if err != nil {
		s.internal(w, r, err)
		return nil
	}
	return sh
}

// PATCH /servers/{id}/shares/{share} {label?, rights?, paused?}: a change
// of rights or pausing ends the other panel's open consoles at once; they
// reconnect with what is left.
func (s *Server) updateShare(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	sh := s.loadShare(w, r, v)
	if sh == nil {
		return
	}
	var in struct {
		Label  *string   `json:"label"`
		Rights *[]string `json:"rights"`
		Paused *bool     `json:"paused"`
	}
	if !decode(w, r, &in) {
		return
	}
	var changes []string
	if in.Label != nil {
		l := strings.TrimSpace(*in.Label)
		if l == "" || utf8.RuneCountInString(l) > maxShareLabel || strings.ContainsAny(l, "\r\n\t") {
			problem(w, http.StatusUnprocessableEntity, "Give the share a name of up to 64 characters on one line.")
			return
		}
		if l != sh.Label {
			changes = append(changes, "name "+l)
			sh.Label = l
		}
	}
	cut := false
	if in.Rights != nil {
		rights, msg := shareRightsIn(v, *in.Rights)
		if msg != "" {
			problem(w, http.StatusUnprocessableEntity, msg)
			return
		}
		if !slices.Equal(rights, sh.Rights) {
			changes = append(changes, "rights "+strings.Join(rights, ","))
			sh.Rights = rights
			cut = true
		}
	}
	if in.Paused != nil && *in.Paused != sh.Paused {
		sh.Paused = *in.Paused
		changes = append(changes, map[bool]string{true: "paused", false: "resumed"}[sh.Paused])
		cut = cut || sh.Paused
	}
	if len(changes) > 0 {
		if err := s.store.UpdateShare(r.Context(), sh); err != nil {
			s.internal(w, r, err)
			return
		}
		s.store.Audit(r.Context(), userFrom(r).ID, "share.updated", v.ID, sh.Label+": "+strings.Join(changes, ", "))
	}
	if cut {
		s.shareConns.cancel(sh.ID)
	}
	writeJSON(w, http.StatusOK, viewShare(sh))
}

// DELETE /servers/{id}/shares/{share}: the code or credential stops working
// and the other panel's open requests and consoles end now.
func (s *Server) deleteShare(w http.ResponseWriter, r *http.Request) {
	v := s.loadServer(w, r)
	if v == nil {
		return
	}
	sh := s.loadShare(w, r, v)
	if sh == nil {
		return
	}
	if err := s.store.DeleteShare(r.Context(), sh.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
		s.internal(w, r, err)
		return
	}
	s.shareConns.cancel(sh.ID)
	detail := sh.Label
	if sh.RemoteName != "" {
		detail += " (" + sh.RemoteName + ")"
	}
	s.store.Audit(r.Context(), userFrom(r).ID, "share.revoked", v.ID, detail)
	w.WriteHeader(http.StatusNoContent)
}
